package journal

import (
	"encoding/binary"
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

func pidfdCmsg(fd int) []byte {
	b := make([]byte, unix.CmsgSpace(4))
	binary.NativeEndian.PutUint64(b, uint64(unix.CmsgLen(4)))
	binary.NativeEndian.PutUint32(b[8:], unix.SOL_SOCKET)
	binary.NativeEndian.PutUint32(b[12:], unix.SCM_PIDFD)
	binary.NativeEndian.PutUint32(b[16:], uint32(int32(fd)))
	return b
}

// reapedPidfd is the pidfd of a process that has exited and been reaped.
func reapedPidfd(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	fd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if err != nil {
		t.Skipf("no pidfd_open: %v", err)
	}
	return fd
}

func TestSenderGone(t *testing.T) {
	self, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		t.Skipf("no pidfd_open: %v", err)
	}
	defer unix.Close(self)
	gone := reapedPidfd(t)
	defer unix.Close(gone)
	for _, c := range []struct {
		name string
		oob  []byte
		want bool
	}{
		{"alive", pidfdCmsg(self), false},
		{"reaped", pidfdCmsg(gone), true},
		{"reaped before it was received", pidfdCmsg(-int(unix.ESRCH)), true},
		{"the same, on older kernels", pidfdCmsg(-int(unix.EINVAL)), true},
		{"no descriptor to be had", pidfdCmsg(-int(unix.EMFILE)), false},
		{"an older kernel", nil, false},
	} {
		if got := SenderGone(c.oob); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A pid that is another process's by the time /proc is read: the message
// keeps the pid the kernel gave and gets nobody's name. The test process
// stands for the one that took the pid over.
func TestSyslogDoesNotNameAReusedPID(t *testing.T) {
	r, buf, _ := newTestSyslog(t)
	r.self = -1
	cred := unix.UnixCredentials(&unix.Ucred{Pid: int32(os.Getpid()), Uid: uint32(os.Getuid())})
	r.handle([]byte("<14>x: alive"), cred)
	r.handle([]byte("<14>x: gone"), append(cred, pidfdCmsg(reapedPidfd(t))...))
	evs := waitEvents(t, buf, 2)
	if e := evs[0]; e.Comm == "" || e.Exe == "" {
		t.Fatalf("no identity for a live sender: %q %q", e.Comm, e.Exe)
	}
	if e := evs[1]; e.Pid != os.Getpid() || e.Comm != "" || e.Exe != "" {
		t.Errorf("pid %d named %q %q, want the pid and no name", e.Pid, e.Comm, e.Exe)
	}
}

// Every datagram brings a descriptor: none may be left open, in PID 1 of
// all processes, also when the message is dropped.
func TestSyslogClosesSenderPidfds(t *testing.T) {
	r, _, _ := newTestSyslog(t)
	count := func() int {
		ents, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(ents)
	}
	uid := uint32(os.Getuid())
	for name, c := range map[string]struct {
		self int
		msg  string
	}{"logged or over the limit": {-1, "<14>x: m"}, "its own": {os.Getpid(), "<14>x: m"}, "empty": {-1, ""}} {
		r.self = c.self
		cred := unix.UnixCredentials(&unix.Ucred{Pid: int32(os.Getpid()), Uid: uid})
		before := count()
		for range 300 {
			fd, err := unix.PidfdOpen(os.Getpid(), 0)
			if err != nil {
				t.Skipf("no pidfd_open: %v", err)
			}
			r.handle([]byte(c.msg), append(cred[:len(cred):len(cred)], pidfdCmsg(fd)...))
		}
		if n := count(); n > before+20 {
			t.Errorf("%s: %d descriptors open after 300 messages, %d before", name, n, before)
		}
	}
}

// The socket asks the kernel for the pidfd.
func TestSyslogSocketPassesPidfd(t *testing.T) {
	r, _, _ := newTestSyslog(t)
	raw, err := r.conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	_ = raw.Control(func(fd uintptr) {
		v, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PASSPIDFD)
		if err != nil {
			t.Skipf("no SO_PASSPIDFD: %v", err)
		}
		if v != 1 {
			t.Error("SO_PASSPIDFD is not set")
		}
	})
}
