package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The total cap follows RLIMIT_NOFILE: a quarter of it, between 16 and
// sd-varlink's 4096, a sixteenth of that (at least 4) kept for root.
func TestVarlinkConnLimits(t *testing.T) {
	for _, c := range []struct {
		nofile         uint64
		total, reserve int
	}{
		{8, 16, 4},
		{256, 64, 4},
		{1024, 256, 16},
		{4096, 1024, 64},
		{524288, 4096, 256},
	} {
		if total, reserve := varlinkConnLimits(c.nofile); total != c.total || reserve != c.reserve {
			t.Errorf("nofile %d: %d/%d, want %d/%d", c.nofile, total, reserve, c.total, c.reserve)
		}
	}
}

// Many uids, each under its own cap (a user's subordinate uids), fill
// the unprivileged part and no more; root still gets the reserve, then
// nobody gets anything; a release frees a slot.
func TestVarlinkAdmitRootReserve(t *testing.T) {
	s := &varlinkServer{conns: map[uint32]int{}, maxConns: 6, rootReserve: 2}
	for uid := uint32(100000); uid < 100004; uid++ {
		if why := s.admit(uid); why != "" {
			t.Fatalf("uid %d: %s", uid, why)
		}
	}
	if why := s.admit(100004); why == "" {
		t.Fatal("an unprivileged uid took a slot kept for root")
	}
	for i := 0; i < 2; i++ {
		if why := s.admit(0); why != "" {
			t.Fatalf("root, slot %d of the reserve: %s", i, why)
		}
	}
	if why := s.admit(0); why == "" {
		t.Fatal("root went past the total")
	}
	s.release(0)
	s.release(0)
	if why := s.admit(100004); why == "" {
		t.Fatal("root's freed slots went to an unprivileged uid")
	}
	s.release(100000)
	if why := s.admit(100004); why != "" {
		t.Fatalf("after a release: %s", why)
	}
	if s.total != 4 || len(s.conns) != 4 {
		t.Errorf("total %d, uids %v", s.total, s.conns)
	}

	// The per-uid cap still holds under the total.
	orig := varlinkPerUIDMax
	varlinkPerUIDMax = 1
	t.Cleanup(func() { varlinkPerUIDMax = orig })
	s = &varlinkServer{conns: map[uint32]int{}, maxConns: 100, rootReserve: 4}
	if s.admit(1000) != "" || s.admit(1000) == "" {
		t.Error("per-uid cap not applied")
	}
}

// Through the socket: with RLIMIT_NOFILE 64 the server takes 16
// connections, 12 of them unprivileged; the 13th of one uid with no
// per-uid cap in the way is closed unanswered.
func TestVarlinkTotalCapServes(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may use the reserve")
	}
	origN, origU := varlinkNofile, varlinkPerUIDMax
	varlinkNofile = func() uint64 { return 64 }
	varlinkPerUIDMax = 1000
	t.Cleanup(func() { varlinkNofile, varlinkPerUIDMax = origN, origU })
	path := vlServe(t, &manager{})
	var held []*vlClient
	for i := 0; i < 12; i++ {
		v := vlDial(t, path)
		if _, e := v.call("org.varlink.service.GetInfo", nil); e != "" {
			t.Fatalf("connection %d: %s", i, e)
		}
		held = append(held, v)
	}
	if v := vlDial(t, path); !v.closed() {
		t.Fatal("a 13th unprivileged connection was served")
	}
	held[0].c.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		v := vlDial(t, path)
		if v.trySend(`{"method":"org.varlink.service.GetInfo"}`) == nil {
			if _, err := v.recv(); err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the slot of a closed connection was not freed")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRateLog(t *testing.T) {
	var r rateLog
	t0 := time.Unix(1000, 0)
	if ok, n := r.allow(t0); !ok || n != 0 {
		t.Fatalf("first: %v %d", ok, n)
	}
	for i := 1; i <= 99; i++ {
		if ok, _ := r.allow(t0.Add(time.Duration(i) * 100 * time.Millisecond)); ok {
			t.Fatalf("line %d let through within the interval", i)
		}
	}
	if ok, n := r.allow(t0.Add(varlinkLogInterval)); !ok || n != 99 {
		t.Errorf("after the interval: %v, %d held back, want 99", ok, n)
	}
}

// biggestCreateSession is the largest call pam_slinit can make: 64
// ExtraDeviceAccess IDs of 128 characters and every PAM item long.
func biggestCreateSession() []byte {
	ids := make([]string, maxExtraDevices)
	for i := range ids {
		ids[i] = fmt.Sprintf("%03d", i) + strings.Repeat("x", 125)
	}
	long := func(n int) string { return strings.Repeat("a", n) }
	b, _ := json.Marshal(map[string]any{
		"method": "io.systemd.Login.CreateSession",
		"parameters": map[string]any{
			"UID": 1000, "PID": map[string]any{"pid": 4242, "pidfdId": uint64(1) << 40, "bootId": strings.Repeat("0", 32)},
			"Service": long(255), "Type": "wayland", "Class": "user", "Desktop": long(255),
			"Seat": "seat0", "VTNr": 2, "TTY": "/dev/" + long(4090), "Display": long(1024),
			"Remote": true, "RemoteUser": long(256), "RemoteHost": long(1025),
			"ExtraDeviceAccess": ids,
		},
	})
	return b
}

func TestVarlinkLimitsFitTheBiggestCall(t *testing.T) {
	msg := biggestCreateSession()
	if len(msg) >= varlinkMaxMessage/2 {
		t.Errorf("the biggest CreateSession is %d bytes, too close to the %d limit", len(msg), varlinkMaxMessage)
	}
	c, err := parseVarlinkCall(msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, verr := parseCreateParams(c.Params); verr != nil {
		t.Fatalf("%s %v", verr.Name, verr.Params)
	}

	// Past 64 KiB a message is not read: the connection is closed.
	path := vlServe(t, &manager{})
	v := vlDial(t, path)
	// The server may close before the last byte is written (EPIPE): for
	// a peer that is not root it stops reading at 4 KiB.
	_ = v.trySend(`{"method":"org.varlink.service.GetInfo","parameters":{"x":"` + strings.Repeat("a", 65<<10) + `"}}`)
	if !v.closed() {
		t.Error("a 65 KiB message was read")
	}

	// A peer that is not root may send 4 KiB: all it may call is small.
	if os.Getuid() == 0 {
		return
	}
	v = vlDial(t, path)
	if _, e := v.call("org.varlink.service.GetInfo", map[string]any{"x": strings.Repeat("a", 3<<10)}); e == "" {
		t.Error("an unknown parameter was accepted") // read, then refused: under the limit
	}
	v = vlDial(t, path)
	if _, err := v.c.Write([]byte(`{"method":"org.varlink.service.GetInfo","parameters":{"x":"` + strings.Repeat("a", 5<<10) + `"}}` + "\x00")); err != nil {
		t.Fatal(err)
	}
	if !v.closed() {
		t.Error("a 5 KiB message from a user was read")
	}
}

// The mode goes on the socket, never through a symlink to something
// else.
func TestChmodSocketNoFollow(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := chmodSocket(link, 0o666); err == nil {
		t.Error("chmod through a symlink")
	}
	if err := chmodSocket(victim, 0o666); err == nil {
		t.Error("chmod of a regular file")
	}
	if fi, _ := os.Stat(victim); fi.Mode().Perm() != 0o600 {
		t.Errorf("target now %v", fi.Mode())
	}
}

func TestCheckJSONShape(t *testing.T) {
	var keys bytes.Buffer
	keys.WriteString(`{"method":"a.B","parameters":{`)
	for i := 0; keys.Len() < varlinkMaxMessage-32; i++ {
		if i > 0 {
			keys.WriteByte(',')
		}
		fmt.Fprintf(&keys, `"%x":0`, i)
	}
	keys.WriteString(`}}`)
	var arr bytes.Buffer
	arr.WriteString(`{"method":"a.B","parameters":{"Id":[`)
	for arr.Len() < varlinkMaxMessage-8 {
		arr.WriteString("0,")
	}
	arr.WriteString(`0]}}`)
	deep := `{"method":"a.B","parameters":{"a":` + strings.Repeat("[", 40) + strings.Repeat("]", 40) + `}}`
	for name, msg := range map[string]string{"keys": keys.String(), "array": arr.String(), "deep": deep} {
		if _, err := parseVarlinkCall([]byte(msg)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	// Brackets and commas inside strings, escaped quotes too, are text.
	inStr := `{"method":"a.B","parameters":{"x":"` + strings.Repeat(`,[{\"`, 2000) + `"}}`
	if _, err := parseVarlinkCall([]byte(inStr)); err != nil {
		t.Errorf("punctuation in a string: %v", err)
	}
	if err := checkJSONShape([]byte(`[1,2,3]`), 3, 1); err != nil {
		t.Errorf("at the limits: %v", err)
	}
	if checkJSONShape([]byte(`[1,2,3,4]`), 3, 1) == nil || checkJSONShape([]byte(`[[1]]`), 3, 1) == nil {
		t.Error("past the limits")
	}
}

// One method name of the peer's making cannot write log lines of its
// own: it is quoted and cut short.
func TestVarlinkDebugLogQuoted(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	m := &manager{}
	m.debug.Store(true)
	s := newVarlinkServer(m)
	method := "a.B\nslinit-logind: forged line\n" + strings.Repeat("x", 4096)
	s.dispatch(&varlinkCall{Method: method, peer: &varlinkPeer{uid: 1000, pid: 1}})
	os.Stderr = orig
	w.Close()
	out, _ := io.ReadAll(r)
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"a.B\nslinit-logind: forged line\n`) {
		t.Errorf("logged %d lines:\n%s", len(lines), out)
	}
	if len(out) > 1024 {
		t.Errorf("logged %d bytes for one call", len(out))
	}
}

// The socket goes only into a directory of ours that nobody else can
// write; only a stale socket is removed; the mode is set on the socket,
// never through a symlink.
func TestVarlinkListenPathChecks(t *testing.T) {
	listen := func(path string) error {
		s := newVarlinkServer(&manager{})
		err := s.listen(path)
		if err == nil {
			s.close()
		}
		return err
	}
	base := t.TempDir()

	// A missing directory is made, 0755.
	path := filepath.Join(base, "systemd", "io.systemd.Login")
	if err := listen(path); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Dir(path)); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("made directory: %v %v", fi, err)
	}

	// The socket is 0666, whatever the umask.
	s := newVarlinkServer(&manager{})
	if err := s.listen(path); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode().Type() != os.ModeSocket || fi.Mode().Perm() != 0o666 {
		t.Errorf("socket: %v %v", fi, err)
	}
	// A stale socket (one nobody listens on any more) is replaced.
	stale := filepath.Join(base, "stale")
	if err := os.Mkdir(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	fd, _ := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: filepath.Join(stale, "io.systemd.Login")}); err != nil {
		t.Fatal(err)
	}
	unix.Close(fd)
	if err := listen(filepath.Join(stale, "io.systemd.Login")); err != nil {
		t.Errorf("stale socket: %v", err)
	}

	// One whose queue of connections is full is alive.
	busy := filepath.Join(base, "busy", "io.systemd.Login")
	if err := os.Mkdir(filepath.Dir(busy), 0o755); err != nil {
		t.Fatal(err)
	}
	newSock := func() int {
		fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { unix.Close(fd) })
		return fd
	}
	bfd, addr := newSock(), &unix.SockaddrUnix{Name: busy}
	if err := unix.Bind(bfd, addr); err != nil {
		t.Fatal(err)
	}
	if err := unix.Listen(bfd, 0); err != nil {
		t.Fatal(err)
	}
	var cerr error
	for i := 0; i < 100 && cerr == nil; i++ {
		cerr = unix.Connect(newSock(), addr)
	}
	if cerr != unix.EAGAIN {
		t.Fatalf("setup: connecting to a full queue: %v, want EAGAIN", cerr)
	}
	if err := listen(busy); err == nil {
		t.Error("the socket of an instance with a full queue was taken")
	}

	// A live one, another instance's, is left alone: the second
	// instance does not serve, and the first keeps its socket.
	second := newVarlinkServer(&manager{})
	if err := second.listen(path); err == nil {
		second.close()
		t.Error("a second instance took a live socket")
	}
	if c, err := net.Dial("unix", path); err != nil {
		t.Errorf("the first instance lost its socket: %v", err)
	} else {
		c.Close()
	}
	s.close()

	// A symlink where the socket goes is neither removed nor followed.
	victim := filepath.Join(base, "victim")
	if err := os.WriteFile(victim, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ldir := filepath.Join(base, "link")
	os.Mkdir(ldir, 0o755)
	if err := os.Symlink(victim, filepath.Join(ldir, "io.systemd.Login")); err != nil {
		t.Fatal(err)
	}
	if err := listen(filepath.Join(ldir, "io.systemd.Login")); err == nil {
		t.Error("listened in place of a symlink")
	}
	if fi, err := os.Lstat(filepath.Join(ldir, "io.systemd.Login")); err != nil || fi.Mode().Type() != os.ModeSymlink {
		t.Errorf("the symlink was removed: %v %v", fi, err)
	}
	if fi, _ := os.Stat(victim); fi.Mode().Perm() != 0o600 {
		t.Errorf("the symlink's target is now %v", fi.Mode())
	}
	// Nor is a regular file.
	fdir := filepath.Join(base, "file")
	os.Mkdir(fdir, 0o755)
	os.WriteFile(filepath.Join(fdir, "io.systemd.Login"), []byte("keep"), 0o644)
	if err := listen(filepath.Join(fdir, "io.systemd.Login")); err == nil {
		t.Error("listened in place of a regular file")
	}
	if b, _ := os.ReadFile(filepath.Join(fdir, "io.systemd.Login")); string(b) != "keep" {
		t.Error("the regular file was removed")
	}

	// The directory: a symlink to one, one others can write, one of
	// another owner.
	rdir := filepath.Join(base, "rdir")
	os.Mkdir(rdir, 0o755)
	os.Symlink(rdir, filepath.Join(base, "dirlink"))
	if err := listen(filepath.Join(base, "dirlink", "io.systemd.Login")); err == nil {
		t.Error("listened in a symlinked directory")
	}
	odir := filepath.Join(base, "open")
	os.Mkdir(odir, 0o755)
	os.Chmod(odir, 0o777)
	if err := listen(filepath.Join(odir, "io.systemd.Login")); err == nil {
		t.Error("listened in a world-writable directory")
	}
	origOwner := varlinkDirOwner
	varlinkDirOwner = func() int { return os.Geteuid() + 1 }
	t.Cleanup(func() { varlinkDirOwner = origOwner })
	if err := listen(filepath.Join(rdir, "io.systemd.Login")); err == nil {
		t.Error("listened in a directory of another owner")
	}
}

// A connection can outlive the process that made it, in a child that was
// handed it. The process is not then looked for by its number, which may be
// another's by now: whoever has it would be the peer, and be made a
// session's leader, or have their session released.
func TestVarlinkPeerGoneIsNotLookedUpByNumber(t *testing.T) {
	const env = "SLINIT_LOGIND_TEST_CONNECT"
	if path := os.Getenv(env); path != "" {
		if err := unix.Connect(3, &unix.SockaddrUnix{Name: path}); err != nil {
			t.Fatal(err)
		}
		return
	}
	dir, err := os.MkdirTemp("", "vl") // t.TempDir can be too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	sock := os.NewFile(uintptr(fd), "socket")
	defer sock.Close()
	child := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	child.Env = append(os.Environ(), env+"="+path)
	child.ExtraFiles = []*os.File{sock}
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("the child that connects: %v\n%s", err, out)
	}
	if err := l.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	c, err := l.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	peer, err := peerCred(c)
	if err != nil {
		t.Fatal(err)
	}
	if peer.pid != int32(child.Process.Pid) {
		t.Fatalf("peer %d, want the child %d", peer.pid, child.Process.Pid)
	}
	raw, err := c.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	_ = raw.Control(func(s uintptr) { _, err = unix.GetsockoptInt(int(s), unix.SOL_SOCKET, soPeerPidfd) })
	if errors.Is(err, unix.ENOPROTOOPT) {
		t.Skip("no SO_PEERPIDFD")
	}
	// The child has been reaped, and its number is this process's, say.
	peer.pid = int32(os.Getpid())
	// Either the kernel refuses (EINVAL on 6.12), or it gives a pidfd of
	// the process that has gone, which names no process (later kernels).
	if got, err := peer.pidfd(); err == nil {
		pid, perr := pidFromPidfd(got)
		unix.Close(got)
		if perr == nil {
			t.Errorf("a peer that has gone is process %d", pid)
		}
	}
}

// The leader lookup, which reads every record, is skipped for an
// unprivileged uid with no session, and is done without sessionMu, so
// ReleaseSession from outside any session never makes CreateSession
// wait.
func TestVarlinkPeerSessionLeaderLookup(t *testing.T) {
	withSession(t, "c1", 1000)
	pid := uint32(os.Getpid())
	if err := writeJSONAtomic(sessionFile("c7"), SessionRecord{ID: "c7", UserID: 4242, LeaderPID: pid}); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(userFile(4242)), 0o755)
	if id := varlinkPeerSession(pid, 4243); id != "" {
		t.Errorf("uid with no session: %q, want no lookup", id)
	}
	if id := varlinkPeerSession(pid, 0); id != "c7" {
		t.Errorf("root: %q", id)
	}
	if err := writeJSONAtomic(userFile(4242), map[string]any{}); err != nil {
		t.Fatal(err)
	}
	sessionMu.Lock()
	done := make(chan string, 1)
	go func() { done <- varlinkPeerSession(pid, 4242) }()
	select {
	case id := <-done:
		if id != "c7" {
			t.Errorf("uid with a session: %q", id)
		}
	case <-time.After(5 * time.Second):
		sessionMu.Unlock()
		<-done
		t.Fatal("the leader lookup waits for sessionMu")
	}
	sessionMu.Unlock()
}

// The real liveness check: a pidfd for a process that has been reaped
// no longer holds its pid.
func TestVarlinkLeaderAlive(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := uint32(cmd.Process.Pid)
	fd, err := unix.PidfdOpen(int(pid), 0)
	if err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		t.Skipf("no pidfd: %v", err)
	}
	defer unix.Close(fd)
	if !leaderStillPinned(fd, pid) {
		t.Error("a live leader taken for dead")
	}
	cmd.Process.Kill()
	cmd.Wait()
	if leaderStillPinned(fd, pid) {
		t.Error("a reaped leader taken for alive")
	}
}

// A leader that is gone by the time the session is made: the session
// is ended again and the call fails, rather than a session left whose
// leader number may name another process.
func TestVarlinkCreateSessionLeaderGone(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	vl, err := m.startVarlink()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vl.close(); vl.wg.Wait() })
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	leader := uint32(cmd.Process.Pid)
	orig := leaderStillPinned
	leaderStillPinned = func(fd int, pid uint32) bool {
		cmd.Process.Kill()
		cmd.Wait()
		return orig(fd, pid)
	}
	t.Cleanup(func() { leaderStillPinned = orig })
	v := vlDial(t, varlinkSocketPath)
	p, e := v.call("io.systemd.Login.CreateSession", map[string]any{
		"UID": 0, "PID": map[string]any{"pid": leader}, "Type": "tty", "Class": "user",
	})
	if e != vlErrSystem || p["errno"] != float64(unix.ESRCH) {
		t.Errorf("CreateSession for a leader gone: %q %v, want io.systemd.System ESRCH", e, p)
	}
	files, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*.json"))
	if len(files) != 0 {
		t.Errorf("records left: %v", files)
	}
}
