package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// fmtLogger keeps what was logged, formatted, by level.
type fmtLogger struct {
	testLogger
	mu          sync.Mutex
	errs, infos []string
}

func (l *fmtLogger) Error(format string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errs = append(l.errs, fmt.Sprintf(format, args...))
}

func (l *fmtLogger) Info(format string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.infos = append(l.infos, fmt.Sprintf(format, args...))
}

func (l *fmtLogger) logged() (errs, infos string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.errs, "\n"), strings.Join(l.infos, "\n")
}

// openWithOpts opens the given socket-listen entries for a service with
// the options o, as a start would.
func openWithOpts(t *testing.T, o SocketOptions, paths ...string) (*ProcessService, *fmtLogger) {
	t.Helper()
	log := &fmtLogger{}
	set := NewServiceSet(log)
	s := NewProcessService(set, "opts")
	s.Record().SetSocketDetails(paths[0], 0, -1, -1)
	s.Record().SetSocketPaths(paths)
	s.Record().SetSocketOptions(o)
	if err := s.openSocket(); err != nil {
		t.Fatalf("openSocket: %v", err)
	}
	t.Cleanup(s.closeSocket)
	return s, log
}

func (s *ProcessService) listenFDs() []int {
	fds := []int{int(s.socketFD.Fd())}
	for _, f := range s.socketFDs {
		fds = append(fds, int(f.Fd()))
	}
	return fds
}

func getInt(t *testing.T, fd, level, opt int) int {
	t.Helper()
	v, err := unix.GetsockoptInt(fd, level, opt)
	if err != nil {
		t.Fatalf("getsockopt(%d, %d): %v", level, opt, err)
	}
	return v
}

// Every option is read back from the kernel on each kind of listener
// slinit opens: a Unix stream socket, TCP and UDP.
func TestSocketOptionsApplied(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	o := SocketOptions{
		PassCredentials: true, PassSecurity: true, PassPacketInfo: true, KeepAlive: true,
		ReceiveBuffer: 48 * 1024, SendBuffer: 40 * 1024,
	}
	s, log := openWithOpts(t, o, sock, "tcp4:127.0.0.1:0", "udp4:127.0.0.1:0", "udp6:[::1]:0")
	fds := s.listenFDs()
	for i, fd := range fds {
		if getInt(t, fd, unix.SOL_SOCKET, unix.SO_KEEPALIVE) != 1 {
			t.Errorf("listener %d: SO_KEEPALIVE off", i)
		}
		// The kernel stores twice what was asked; 48K and 40K are under
		// the default rmem_max/wmem_max, so no FORCE (and no root) is
		// needed for them.
		if v := getInt(t, fd, unix.SOL_SOCKET, unix.SO_RCVBUF); v != 2*48*1024 {
			t.Errorf("listener %d: SO_RCVBUF %d, want %d", i, v, 2*48*1024)
		}
		if v := getInt(t, fd, unix.SOL_SOCKET, unix.SO_SNDBUF); v != 2*40*1024 {
			t.Errorf("listener %d: SO_SNDBUF %d, want %d", i, v, 2*40*1024)
		}
	}
	// SO_PASSCRED and SO_PASSSEC on the Unix socket. Linux 6.16 took
	// them away from inet sockets (EOPNOTSUPP), where they never did
	// anything; older kernels accept them there.
	if getInt(t, fds[0], unix.SOL_SOCKET, unix.SO_PASSCRED) != 1 {
		t.Error("unix: SO_PASSCRED off")
	}
	if getInt(t, fds[0], unix.SOL_SOCKET, unix.SO_PASSSEC) != 1 {
		t.Error("unix: SO_PASSSEC off")
	}
	if getInt(t, fds[1], unix.IPPROTO_IP, unix.IP_PKTINFO) != 1 {
		t.Error("tcp4: IP_PKTINFO off")
	}
	if getInt(t, fds[2], unix.IPPROTO_IP, unix.IP_PKTINFO) != 1 {
		t.Error("udp4: IP_PKTINFO off")
	}
	if getInt(t, fds[3], unix.IPPROTO_IPV6, unix.IPV6_RECVPKTINFO) != 1 {
		t.Error("udp6: IPV6_RECVPKTINFO off")
	}
	// What does not apply to a kind of socket — packet info on the Unix
	// one, and the pass options on inet ones where the kernel refuses
	// them — is logged at info level, never as an error.
	errs, infos := log.logged()
	if errs != "" {
		t.Errorf("errors logged: %s", errs)
	}
	if !strings.Contains(infos, s.Record().socketPaths[0]+": failed to set packet info socket option, ignoring") {
		t.Errorf("packet info on the Unix socket not noted: %q", infos)
	}
}

// The zero value leaves every option where the kernel puts it.
func TestSocketOptionsZeroChangesNothing(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	s, _ := openWithOpts(t, SocketOptions{}, sock, "tcp4:127.0.0.1:0")
	fds := s.listenFDs()
	for _, opt := range []int{unix.SO_PASSCRED, unix.SO_PASSSEC, unix.SO_KEEPALIVE} {
		if getInt(t, fds[0], unix.SOL_SOCKET, opt) != 0 {
			t.Errorf("unix: option %d on without being asked for", opt)
		}
	}
	if getInt(t, fds[1], unix.SOL_SOCKET, unix.SO_KEEPALIVE) != 0 {
		t.Error("tcp: SO_KEEPALIVE on without being asked for")
	}
	if getInt(t, fds[1], unix.IPPROTO_IP, unix.IP_PKTINFO) != 0 {
		t.Error("tcp: IP_PKTINFO on without being asked for")
	}
}

// socket-backlog re-listens a stream listener with the backlog asked for.
// TCP_INFO reports a listener's maximum backlog in tcpi_sacked.
func TestSocketBacklog(t *testing.T) {
	s, _ := openWithOpts(t, SocketOptions{Backlog: 7}, "tcp4:127.0.0.1:0", "udp4:127.0.0.1:0")
	fds := s.listenFDs()
	info, err := unix.GetsockoptTCPInfo(fds[0], unix.IPPROTO_TCP, unix.TCP_INFO)
	if err != nil {
		t.Fatal(err)
	}
	if info.Sacked != 7 {
		t.Errorf("tcp backlog %d, want 7", info.Sacked)
	}

	s, _ = openWithOpts(t, SocketOptions{}, "tcp4:127.0.0.1:0")
	info, err = unix.GetsockoptTCPInfo(s.listenFDs()[0], unix.IPPROTO_TCP, unix.TCP_INFO)
	if err != nil {
		t.Fatal(err)
	}
	// Without the option the backlog is what it always was: Go's
	// listen(2) with net.core.somaxconn.
	b, err := os.ReadFile("/proc/sys/net/core/somaxconn")
	if err != nil {
		t.Skip(err)
	}
	if want := strings.TrimSpace(string(b)); strconv.FormatUint(uint64(info.Sacked), 10) != want {
		t.Errorf("no socket-backlog: backlog %d, want somaxconn %s", info.Sacked, want)
	}
}

// A refused option does not fail the socket: the service still gets
// its listener, and the refusal is logged. SO_PASSSEC is refused by
// nothing on Linux, so the refusal comes from an absurd buffer size
// that the parser would never let through.
func TestSocketOptionRefusalIsLoggedNotFatal(t *testing.T) {
	o := SocketOptions{ReceiveBuffer: 1 << 40}
	s, log := openWithOpts(t, o, "tcp4:127.0.0.1:0")
	if s.socketFD == nil {
		t.Fatal("no listener after a refused option")
	}
	if errs, _ := log.logged(); !strings.Contains(errs, "failed to set SO_RCVBUF/SO_RCVBUFFORCE socket option, ignoring") {
		t.Errorf("refusal not logged as an error: %q", errs)
	}
}

// slinitctl show lists the options under systemd's names.
func TestSocketOptionsShow(t *testing.T) {
	o := SocketOptions{FDNames: []string{"a", "b"}, PassCredentials: true, ReceiveBuffer: 4096, Backlog: 9}
	var b strings.Builder
	o.show(func(k, v string) { b.WriteString(k + "=" + v + "\n") })
	want := "FileDescriptorName=a b\nPassCredentials=yes\nReceiveBuffer=4096\nBacklog=9\n"
	if b.String() != want {
		t.Errorf("show:\n%s\nwant:\n%s", b.String(), want)
	}
}

// socket-symlinks: made after bind, removed on close, and never at the
// cost of something already at the name.
func TestSocketSymlinks(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "run", "s.sock")
	made := filepath.Join(dir, "deep", "er", "link") // directories created
	stale := filepath.Join(dir, "stale")             // a symlink to the socket left by a crash
	file := filepath.Join(dir, "file")               // a regular file: not clobbered
	elsewhere := filepath.Join(dir, "elsewhere")     // a symlink to something else: not replaced
	if err := os.Symlink(sock, stale); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", elsewhere); err != nil {
		t.Fatal(err)
	}

	s, log := openWithOpts(t, SocketOptions{Symlinks: []string{made, stale, file, elsewhere}}, sock, "tcp4:127.0.0.1:0")
	for _, l := range []string{made, stale} {
		if got, err := os.Readlink(l); err != nil || got != sock {
			t.Errorf("%s -> %q (%v), want %s", l, got, err, sock)
		}
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "keep" {
		t.Errorf("regular file at a symlink's name changed: %q, %v", b, err)
	}
	if got, _ := os.Readlink(elsewhere); got != "/etc/passwd" {
		t.Errorf("foreign symlink replaced: -> %q", got)
	}
	// Said, but no error: /dev/log is taken on every start of systemd-journald.
	errs, notices := log.logged()
	if strings.Contains(errs, "exists and is not") {
		t.Errorf("a taken name is an error: %q", errs)
	}
	for _, l := range []string{file, elsewhere} {
		if !strings.Contains(notices, l+" exists and is not a symlink to "+sock) {
			t.Errorf("%s not reported: %q", l, notices)
		}
	}
	if strings.Contains(errs, made) || strings.Contains(errs, stale+" ") {
		t.Errorf("a symlink that was made reported as failed: %q", errs)
	}

	// The service replaced one of its symlinks with a file of its own
	// while it ran: closing must not remove that.
	if err := os.Remove(stale); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.closeSocket()
	if _, err := os.Lstat(made); !os.IsNotExist(err) {
		t.Errorf("%s still there after close: %v", made, err)
	}
	for _, l := range []string{stale, file, elsewhere} {
		if _, err := os.Lstat(l); err != nil {
			t.Errorf("%s removed on close: %v", l, err)
		}
	}
}

// LINK=TARGET points a link at one of several sockets, and its directory is
// made with that socket's mode; the stop removes both.
func TestSocketSymlinksEachToItsSocket(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	la, lb := filepath.Join(dir, "la", "l"), filepath.Join(dir, "lb", "l")
	s, _ := openWithOpts(t, SocketOptions{Symlinks: []string{la + "=" + a, lb + "=" + b}, DirectoryModes: []uint32{0o755, 0o700}}, a, "unixgram:"+b)
	for link, want := range map[string]string{la: a, lb: b} {
		if got, err := os.Readlink(link); got != want {
			t.Errorf("%s -> %q (%v), want %q", link, got, err, want)
		}
	}
	for d, want := range map[string]os.FileMode{"la": 0o755, "lb": 0o700} {
		if st, err := os.Stat(filepath.Join(dir, d)); err != nil || st.Mode().Perm() != want {
			t.Errorf("directory %s: %v, %v, want mode %o", d, st, err, want)
		}
	}
	s.closeSocket()
	for _, link := range []string{la, lb} {
		if _, err := os.Lstat(link); err == nil {
			t.Errorf("%s is still there", link)
		}
	}
}

// socket-symlinks to a FIFO, as systemd-initctl.socket's /dev/initctl
// points at /run/initctl: the link is made to the FIFO's path.
func TestSocketSymlinkToFIFO(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "initctl")
	link := filepath.Join(dir, "dev", "initctl")
	openWithOpts(t, SocketOptions{Symlinks: []string{link}}, "fifo:"+fifo)
	if got, err := os.Readlink(link); err != nil || got != fifo {
		t.Errorf("%s -> %q (%v), want %s", link, got, err, fifo)
	}
}

// One Unix stream socket path beside other nodes (a FIFO first here):
// the links point at the stream socket, as they did before the FIFO
// counted, not at the first node.
func TestSocketSymlinkOldShapeToStreamSocket(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "f")
	sock := filepath.Join(dir, "a.sock")
	link := filepath.Join(dir, "link")
	openWithOpts(t, SocketOptions{Symlinks: []string{link}}, "fifo:"+fifo, sock)
	if got, err := os.Readlink(link); err != nil || got != sock {
		t.Errorf("%s -> %q (%v), want %s", link, got, err, sock)
	}
}

// A relative socket-listen is bound relative to slinit's working
// directory, so its symlinks hold the absolute path, not the relative
// one, which would resolve relative to the symlink's own directory.
func TestSocketSymlinkToRelativeSocket(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	link := filepath.Join(dir, "sub", "link")
	openWithOpts(t, SocketOptions{Symlinks: []string{link}}, "rel.sock")
	if got, err := os.Readlink(link); err != nil || got != filepath.Join(dir, "rel.sock") {
		t.Errorf("%s -> %q (%v), want %s", link, got, err, filepath.Join(dir, "rel.sock"))
	}
}

// A reload that changes socket-symlinks or socket-listen while the
// socket is open must not strand the links made at open: openSocket
// does not run again for it, so close removes what open made, not what
// the configuration now says.
func TestSocketSymlinksSurviveReload(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reload func(s *ProcessService, dir string)
	}{
		{"symlinks changed", func(s *ProcessService, dir string) {
			s.Record().SetSocketOptions(SocketOptions{Symlinks: []string{filepath.Join(dir, "b")}})
		}},
		{"socket-listen changed", func(s *ProcessService, dir string) {
			other := filepath.Join(dir, "other.sock")
			s.Record().SetSocketDetails(other, 0, -1, -1)
			s.Record().SetSocketPaths([]string{other})
		}},
		{"symlinks dropped", func(s *ProcessService, dir string) {
			s.Record().SetSocketOptions(SocketOptions{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			a := filepath.Join(dir, "a")
			s, _ := openWithOpts(t, SocketOptions{Symlinks: []string{a}}, filepath.Join(dir, "s.sock"))
			if _, err := os.Readlink(a); err != nil {
				t.Fatalf("not made: %v", err)
			}
			tc.reload(s, dir)
			s.closeSocket()
			if _, err := os.Lstat(a); !os.IsNotExist(err) {
				t.Errorf("%s left behind after a reload and close: %v", a, err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "b")); !os.IsNotExist(err) {
				t.Errorf("a link from the new configuration exists without being made: %v", err)
			}
		})
	}
}

// The directory a link was made in is checked at removal: when it was
// replaced (here by a symlink to another directory holding a link of
// the same name and target), the link there is not slinit's.
func TestSocketSymlinkDirSwapped(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "s.sock")
	link := filepath.Join(dir, "d", "link")
	s, _ := openWithOpts(t, SocketOptions{Symlinks: []string{link}}, sock)

	decoy := filepath.Join(dir, "decoy")
	if err := os.MkdirAll(decoy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sock, filepath.Join(decoy, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "d"), filepath.Join(dir, "d.old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(decoy, filepath.Join(dir, "d")); err != nil {
		t.Fatal(err)
	}
	s.closeSocket()
	if _, err := os.Lstat(filepath.Join(decoy, "link")); err != nil {
		t.Errorf("link through a swapped directory removed: %v", err)
	}

	// The same with a real directory put in its place.
	os.Remove(filepath.Join(dir, "d"))
	s, _ = openWithOpts(t, SocketOptions{Symlinks: []string{link}}, sock)
	if err := os.Rename(filepath.Join(dir, "d"), filepath.Join(dir, "d.old2")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sock, link); err != nil {
		t.Fatal(err)
	}
	s.closeSocket()
	if _, err := os.Lstat(link); err != nil {
		t.Errorf("link in a replacement directory removed: %v", err)
	}
}

// socket-set-environment: once the service's socket is open its
// assignments are in the manager's environment, so a service started
// after it (here, one depending on it) finds the socket.
func TestSocketSetEnvironmentPublishes(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	sock, out := filepath.Join(dir, "bus"), filepath.Join(dir, "env")
	bus := NewProcessService(set, "bus")
	bus.SetCommand([]string{"/bin/sleep", "60"})
	bus.Record().SetSocketDetails(sock, 0o600, -1, -1)
	bus.Record().SetSocketPaths([]string{sock})
	bus.Record().SetSocketOptions(SocketOptions{SetEnvironment: []string{"SLINIT_TEST_BUS=unix:path=" + sock}})
	set.AddService(bus)
	client := NewProcessService(set, "client")
	client.SetCommand([]string{"/bin/sh", "-c", "echo \"$SLINIT_TEST_BUS\" > " + out + "; exec sleep 60"})
	client.Record().AddDep(bus, DepRegular)
	set.AddService(client)
	t.Cleanup(func() {
		set.StopService(client)
		set.StopService(bus)
		mustState(t, bus, StateStopped, 3*time.Second)
	})
	set.StartService(client)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(out); err == nil && strings.HasSuffix(string(b), "\n") {
			if got := strings.TrimSpace(string(b)); got != "unix:path="+sock {
				t.Errorf("client saw %q, want the bus address", got)
			}
			// Configuration, not the operator's intent: a soft reboot
			// does not carry it over.
			for _, kv := range set.OperatorGlobalEnv() {
				if strings.HasPrefix(kv, "SLINIT_TEST_BUS=") {
					t.Errorf("socket-set-environment counted as an operator setenv: %q", kv)
				}
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("client never wrote its environment (bus %v, client %v)", bus.State(), client.State())
}

// The assignments are made when the sockets open, not at every bring-up:
// an automatic restart keeps the socket, and must not undo an operator's
// unsetenv-global made since.
func TestSocketSetEnvironmentOncePerOpening(t *testing.T) {
	set, _ := newTestSet()
	sock := filepath.Join(t.TempDir(), "bus")
	bus := NewProcessService(set, "bus")
	bus.SetCommand([]string{"/bin/sleep", "60"})
	bus.autoRestart = RestartAlways
	bus.Record().SetSocketDetails(sock, 0o600, -1, -1)
	bus.Record().SetSocketPaths([]string{sock})
	bus.Record().SetSocketOptions(SocketOptions{SetEnvironment: []string{"SLINIT_TEST_ONCE=1"}})
	set.AddService(bus)
	t.Cleanup(func() { set.StopService(bus); mustState(t, bus, StateStopped, 3*time.Second) })
	set.StartService(bus)
	if got := waitState(t, bus, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("bus %v", got)
	}
	has := func() bool {
		for _, kv := range set.GlobalEnv() {
			if kv == "SLINIT_TEST_ONCE=1" {
				return true
			}
		}
		return false
	}
	if !has() {
		t.Fatal("not set when the socket opened")
	}
	set.GlobalUnsetEnv("SLINIT_TEST_ONCE")
	pid := bus.PID()
	syscall.Kill(pid, syscall.SIGKILL)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && (bus.PID() == pid || bus.PID() <= 0 || bus.State() != StateStarted) {
		time.Sleep(20 * time.Millisecond)
	}
	if bus.PID() == pid || bus.State() != StateStarted {
		t.Fatalf("no automatic restart (state %v)", bus.State())
	}
	if has() {
		t.Error("the restart, with the socket kept open, set the variable again")
	}
}

// socket-priority and socket-timestamping are read back from the kernel.
func TestSocketPriorityTimestamping(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	for _, tc := range []struct {
		o        SocketOptions
		prio     int
		us, ns   bool
		describe string
	}{
		{SocketOptions{Priority: 6 + 1, Timestamping: "us"}, 6, true, false, "6, us"},
		{SocketOptions{Priority: 3 + 1, Timestamping: "ns"}, 3, false, true, "3, ns"},
		{SocketOptions{}, 0, false, false, "unset"},
	} {
		s, log := openWithOpts(t, tc.o, sock, "udp4:127.0.0.1:0")
		for i, fd := range s.listenFDs() {
			if v := getInt(t, fd, unix.SOL_SOCKET, unix.SO_PRIORITY); v != tc.prio {
				t.Errorf("%s: listener %d: SO_PRIORITY %d, want %d", tc.describe, i, v, tc.prio)
			}
			// The kernel answers SO_TIMESTAMP only when it is not the ns form.
			us, ns := getInt(t, fd, unix.SOL_SOCKET, unix.SO_TIMESTAMP) != 0, getInt(t, fd, unix.SOL_SOCKET, unix.SO_TIMESTAMPNS) != 0
			if us != tc.us || ns != tc.ns {
				t.Errorf("%s: listener %d: SO_TIMESTAMP %v, SO_TIMESTAMPNS %v", tc.describe, i, us, ns)
			}
		}
		if errs, _ := log.logged(); errs != "" {
			t.Errorf("%s: errors logged: %s", tc.describe, errs)
		}
		s.closeSocket()
	}
}

// socket-directory-mode is the mode of each directory made for a socket, a
// FIFO and a socket-symlink; one that is there already keeps its own.
func TestSocketDirectoryMode(t *testing.T) {
	old := unix.Umask(0o022)
	defer unix.Umask(old)
	for _, tc := range []struct {
		mode []uint32
		want os.FileMode
	}{{[]uint32{0o700}, 0o700}, {[]uint32{0o711}, 0o711}, {nil, 0o755}} {
		base := t.TempDir()
		if err := os.Chmod(base, 0o755); err != nil {
			t.Fatal(err)
		}
		o := SocketOptions{DirectoryModes: tc.mode, Symlinks: []string{filepath.Join(base, "l/link")}}
		openWithOpts(t, o, filepath.Join(base, "a/b/s.sock"))
		openWithOpts(t, SocketOptions{DirectoryModes: tc.mode}, "fifo:"+filepath.Join(base, "f/pipe"))
		for _, d := range []string{"a", "a/b", "l", "f"} {
			fi, err := os.Stat(filepath.Join(base, d))
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != tc.want {
				t.Errorf("socket-directory-mode %04o: %s is %04o, want %04o", tc.mode, d, fi.Mode().Perm(), tc.want)
			}
		}
		if fi, err := os.Stat(base); err != nil || fi.Mode().Perm() != 0o755 {
			t.Errorf("the directory that was there: %v, %v", fi.Mode(), err)
		}
	}
}

// With socket-non-blocking every listener reaches the child with O_NONBLOCK,
// which the Fd() that os/exec calls on it must not take away.
func TestSocketNonBlocking(t *testing.T) {
	dir := t.TempDir()
	for _, on := range []bool{true, false} {
		s, _ := openWithOpts(t, SocketOptions{NonBlocking: on}, filepath.Join(dir, "s"), "tcp4:127.0.0.1:0", "udp4:127.0.0.1:0")
		for i, f := range append([]*os.File{s.socketFD}, s.socketFDs...) {
			c := exec.Command("/bin/sh", "-c", "sed -n 's/^flags:[[:space:]]*//p' /proc/self/fdinfo/3")
			c.ExtraFiles = []*os.File{f}
			out, err := c.Output()
			if err != nil {
				t.Fatal(err)
			}
			flags, err := strconv.ParseUint(strings.TrimSpace(string(out)), 8, 32)
			if err != nil {
				t.Fatal(err)
			}
			if got := flags&unix.O_NONBLOCK != 0; got != on {
				t.Errorf("socket-non-blocking %v: listener %d has flags %o", on, i, flags)
			}
		}
		s.closeSocket()
	}
}
