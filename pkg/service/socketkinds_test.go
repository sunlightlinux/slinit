package service

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func kindSvc(t *testing.T, name string, perms int, listens ...string) *ProcessService {
	t.Helper()
	set, _ := newTestSet()
	svc := NewProcessService(set, name)
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.Record().SetSocketDetails(listens[0], perms, -1, -1)
	svc.Record().SetSocketPaths(listens)
	set.AddService(svc)
	return svc
}

func sockType(t *testing.T, f *os.File) int {
	t.Helper()
	typ, err := unix.GetsockoptInt(int(f.Fd()), unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil {
		t.Fatalf("SO_TYPE: %v", err)
	}
	return typ
}

// unix:@name is an abstract stream socket: reachable by its name, no
// file anywhere, gone when the listener closes.
func TestSocketAbstractStream(t *testing.T) {
	name := fmt.Sprintf("@slinit-test-%d-stream", os.Getpid())
	svc := kindSvc(t, "abs", 0, "unix:"+name)
	if err := svc.openSocket(); err != nil {
		t.Fatal(err)
	}
	if typ := sockType(t, svc.socketFD); typ != unix.SOCK_STREAM {
		t.Errorf("type %d, want SOCK_STREAM", typ)
	}
	c, err := net.Dial("unix", name)
	if err != nil {
		t.Fatalf("cannot connect to the abstract socket: %v", err)
	}
	c.Close()
	if len(svc.socketFiles) != 0 {
		t.Errorf("recorded socket files %v for an abstract socket", svc.socketFiles)
	}
	svc.closeSocket()
	if c, err := net.Dial("unix", name); err == nil {
		c.Close()
		t.Error("still listening after closeSocket")
	}
}

// unixgram: a datagram socket, by path (mode from socket-permissions,
// the file removed at close) or abstract.
func TestSocketUnixDatagram(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "d.sock")
	abs := fmt.Sprintf("@slinit-test-%d-dgram", os.Getpid())
	svc := kindSvc(t, "dgram", 0o640, "unixgram:"+path, "unixgram:"+abs)
	if err := svc.openSocket(); err != nil {
		t.Fatal(err)
	}
	fds := append([]*os.File{svc.socketFD}, svc.socketFDs...)
	if len(fds) != 2 {
		t.Fatalf("%d fds, want 2", len(fds))
	}
	for i, f := range fds {
		if typ := sockType(t, f); typ != unix.SOCK_DGRAM {
			t.Errorf("fd %d type %d, want SOCK_DGRAM", i, typ)
		}
	}
	if st, err := os.Stat(path); err != nil || st.Mode()&os.ModeSocket == 0 || st.Mode().Perm() != 0o640 {
		t.Errorf("socket file: %v %v, want a socket with mode 0640", st, err)
	}
	for i, addr := range []string{path, abs} {
		c, err := net.Dial("unixgram", addr)
		if err != nil {
			t.Fatalf("dial %s: %v", addr, err)
		}
		c.Write([]byte("ping"))
		c.Close()
		buf := make([]byte, 16)
		n, _, err := unix.Recvfrom(int(fds[i].Fd()), buf, 0)
		if err != nil || string(buf[:n]) != "ping" {
			t.Errorf("%s: read %q %v", addr, buf[:max(n, 0)], err)
		}
	}
	svc.closeSocket()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("the datagram socket file is left after close: %v", err)
	}
}

// unixpacket: a sequenced-packet socket that listens and accepts.
func TestSocketUnixSeqpacket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.sock")
	svc := kindSvc(t, "seq", 0o600, "unixpacket:"+path)
	if err := svc.openSocket(); err != nil {
		t.Fatal(err)
	}
	defer svc.closeSocket()
	if typ := sockType(t, svc.socketFD); typ != unix.SOCK_SEQPACKET {
		t.Fatalf("type %d, want SOCK_SEQPACKET", typ)
	}
	ln, err := net.FileListener(svc.socketFD)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			done <- err.Error()
			return
		}
		defer c.Close()
		b := make([]byte, 16)
		n, _ := c.Read(b)
		done <- string(b[:n])
	}()
	c, err := net.Dial("unixpacket", path)
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("hello"))
	c.Close()
	select {
	case got := <-done:
		if got != "hello" {
			t.Errorf("accepted and read %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Error("no connection accepted")
	}
}

// fifo: made with the socket mode, opened O_RDWR|O_NONBLOCK as
// systemd's fifo_address_create does, an existing one reused, left in
// place when the service stops; a symlink or a regular file at the path
// is refused.
func TestSocketFIFO(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run", "f.fifo")
	svc := kindSvc(t, "fifo", 0o660, "fifo:"+path)
	if err := svc.openSocket(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("no FIFO at the path: %v %v", st, err)
	}
	if st.Mode().Perm() != 0o660 {
		t.Errorf("mode %o, want 0660", st.Mode().Perm())
	}
	fl, err := unix.FcntlInt(svc.socketFD.Fd(), unix.F_GETFL, 0)
	if err != nil || fl&unix.O_ACCMODE != unix.O_RDWR || fl&unix.O_NONBLOCK == 0 {
		t.Errorf("fd flags %#x %v, want O_RDWR|O_NONBLOCK", fl, err)
	}
	if fd, err := unix.FcntlInt(svc.socketFD.Fd(), unix.F_GETFD, 0); err != nil || fd&unix.FD_CLOEXEC == 0 {
		t.Errorf("fd flags %#x %v: not close-on-exec in slinit", fd, err)
	}
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	w.WriteString("data")
	w.Close()
	buf := make([]byte, 8)
	n, err := unix.Read(int(svc.socketFD.Fd()), buf)
	if err != nil || string(buf[:n]) != "data" {
		t.Errorf("read %q %v", buf[:max(n, 0)], err)
	}
	svc.closeSocket()
	if st, err := os.Lstat(path); err != nil || st.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("the FIFO is not left in place at close: %v %v", st, err)
	}
	// The same FIFO again.
	if err := svc.openSocket(); err != nil {
		t.Fatalf("an existing FIFO: %v", err)
	}
	svc.closeSocket()

	// Not a FIFO.
	reg := filepath.Join(dir, "reg")
	os.WriteFile(reg, nil, 0o644)
	svc = kindSvc(t, "fifo-reg", 0, "fifo:"+reg)
	if err := svc.openSocket(); err == nil {
		t.Error("a regular file was taken for a FIFO")
		svc.closeSocket()
	}
	link := filepath.Join(dir, "link")
	os.Symlink(path, link)
	svc = kindSvc(t, "fifo-link", 0, "fifo:"+link)
	if err := svc.openSocket(); err == nil {
		t.Error("a symlink to a FIFO was followed")
		svc.closeSocket()
	}
}

// An existing FIFO is used only if slinit could have left it: the owner
// and mode a new one would have, as systemd's fifo_address_create checks.
// One a user pre-created, or made of another mode, is refused and left
// as it is, and a FIFO slinit made is used again at the next start, with
// or without socket-permissions.
func TestSocketFIFOExisting(t *testing.T) {
	old := unix.Umask(0o022)
	defer unix.Umask(old)
	mode := func(p string) os.FileMode { st, _ := os.Lstat(p); return st.Mode().Perm() }

	// Left by a stop, used again, with and without socket-permissions.
	for _, perms := range []int{0, 0o660} {
		path := filepath.Join(t.TempDir(), "f")
		svc := kindSvc(t, "fifo-restart", perms, "fifo:"+path)
		for i := 0; i < 3; i++ {
			if err := svc.openSocket(); err != nil {
				t.Fatalf("perms %o, start %d: %v", perms, i, err)
			}
			svc.closeSocket()
		}
	}

	// A FIFO of another mode is refused and its mode kept.
	path := filepath.Join(t.TempDir(), "f")
	unix.Mkfifo(path, 0o600)
	os.Chmod(path, 0o666)
	svc := kindSvc(t, "fifo-mode", 0o640, "fifo:"+path)
	if err := svc.openSocket(); err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "exists") {
		t.Errorf("a FIFO of mode 0666 where 0640 is wanted: %v", err)
		svc.closeSocket()
	}
	if m := mode(path); m != 0o666 {
		t.Errorf("a refused FIFO's mode became %o", m)
	}
	// The default mode is 0666 less the umask, so 0666 is wrong and 0644 right.
	svc = kindSvc(t, "fifo-default", 0, "fifo:"+path)
	if err := svc.openSocket(); err == nil {
		t.Error("a 0666 FIFO taken where the default is 0644")
		svc.closeSocket()
	}
	os.Chmod(path, 0o644)
	if err := svc.openSocket(); err != nil {
		t.Errorf("a FIFO of the default mode: %v", err)
	} else {
		svc.closeSocket()
	}

	// Another owner: only root can make one, as a test.
	if os.Geteuid() == 0 {
		other := filepath.Join(t.TempDir(), "f")
		unix.Mkfifo(other, 0o644)
		os.Chown(other, 4242, 4242)
		svc = kindSvc(t, "fifo-owner", 0, "fifo:"+other)
		if err := svc.openSocket(); err == nil {
			t.Error("a FIFO of another owner was used")
			svc.closeSocket()
		}
		st, _ := os.Lstat(other)
		if u := st.Sys().(*syscall.Stat_t).Uid; u != 4242 {
			t.Errorf("a refused FIFO was chowned to %d", u)
		}
		// With socket-uid, the FIFO slinit chowned is its own at a restart.
		mine := filepath.Join(t.TempDir(), "f")
		svc = kindSvc(t, "fifo-uid", 0, "fifo:"+mine)
		svc.Record().SetSocketDetails("fifo:"+mine, 0, 4242, 4242)
		for i := 0; i < 2; i++ {
			if err := svc.openSocket(); err != nil {
				t.Fatalf("socket-uid, start %d: %v", i, err)
			}
			svc.closeSocket()
		}
		if st, _ := os.Lstat(mine); st.Sys().(*syscall.Stat_t).Uid != 4242 {
			t.Error("socket-uid was not applied to a new FIFO")
		}
	} else {
		t.Log("not root: the owner cases are skipped")
	}

	// A FIFO that is not ours by owner, as far as a user can tell: one made
	// with socket-uid naming somebody else is refused when that is not who
	// owns it.
	mine := filepath.Join(t.TempDir(), "f")
	unix.Mkfifo(mine, 0o644)
	os.Chmod(mine, 0o644)
	svc = kindSvc(t, "fifo-wrong-uid", 0, "fifo:"+mine)
	svc.Record().SetSocketDetails("fifo:"+mine, 0, os.Geteuid()+1, -1)
	if err := svc.openSocket(); err == nil {
		t.Error("a FIFO of another owner than socket-uid was used")
		svc.closeSocket()
	}
}

// The sockets of every kind are the LISTEN_FDS the service is handed, in
// order.
func TestSocketKindsPassedToChild(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	set, _ := newTestSet()
	svc := NewProcessService(set, "kinds")
	svc.SetCommand([]string{"/bin/sh", "-c",
		`if [ "$LISTEN_FDS" = 4 ] && [ -p /proc/self/fd/3 ] && [ -S /proc/self/fd/4 ] && [ -S /proc/self/fd/5 ] && [ -S /proc/self/fd/6 ]; then echo ok > ` +
			marker + `; fi; sleep 60`})
	listens := []string{"fifo:" + filepath.Join(dir, "f"), "unixgram:" + filepath.Join(dir, "d"),
		"unixpacket:" + filepath.Join(dir, "p"), fmt.Sprintf("unix:@slinit-test-%d-child", os.Getpid())}
	svc.Record().SetSocketDetails(listens[0], 0o600, -1, -1)
	svc.Record().SetSocketPaths(listens)
	set.AddService(svc)
	set.StartService(svc)
	defer set.StopService(svc)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(marker); strings.TrimSpace(string(b)) == "ok" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("the child did not see a FIFO, a datagram, a seqpacket and an abstract stream as fds 3 to 6")
}

func TestCheckSocketListen(t *testing.T) {
	long := "@" + strings.Repeat("x", 108)
	for _, tc := range []struct {
		v    string
		fail bool
	}{
		{"/run/x.sock", false}, {"tcp:[::]:80", false}, {"udp:0.0.0.0:53", false},
		{"unix:@abstract", false}, {"unixgram:@abstract", false}, {"unixgram:/run/d", false},
		{"unixpacket:/run/p", false}, {"unixpacket:@p", false}, {"fifo:/run/f", false},
		{"unix:/run/x", true}, // a path alone is a Unix stream socket
		{"unix:", true}, {"unix:@", true}, {"unixgram:", true}, {"unixpacket:@", true}, {"fifo:", true},
		{"unix:" + long, true},
	} {
		if err := CheckSocketListen(tc.v); (err != nil) != tc.fail {
			t.Errorf("%q: %v, fail want %v", tc.v, err, tc.fail)
		}
	}
	for v, want := range map[string]bool{
		"unixgram:/d": true, "unixgram:@d": true, "fifo:/f": true, "unixpacket:/p": false, "unix:@a": false,
		"udp:[::]:1": true, "/run/s": false, "tcp:[::]:1": false,
	} {
		if got := SocketListenNoAccept(v); got != want {
			t.Errorf("SocketListenNoAccept(%q) = %v, want %v", v, got, want)
		}
	}
}
