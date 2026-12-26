package process

import (
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// notifyGoneEnv names the socket TestNotifyGoneHelper sends to.
const notifyGoneEnv = "SLINIT_TEST_NOTIFY_GONE"

// TestNotifyGoneHelper is the sender of TestNotifyMessageSenderGone, in a
// process of its own.
func TestNotifyGoneHelper(t *testing.T) {
	path := os.Getenv(notifyGoneEnv)
	if path == "" {
		t.Skip("run by TestNotifyMessageSenderGone")
	}
	c, err := net.Dial("unixgram", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("READY=1")); err != nil {
		t.Fatal(err)
	}
}

// A pidfd of a process that has been reaped is told from one that cannot
// be read.
func TestPidfdInfoGone(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
	if err != nil {
		_ = cmd.Wait()
		t.Skipf("pidfd_open: %v", err)
	}
	defer unix.Close(fd)
	_ = cmd.Wait()
	if pid, gone := pidfdInfo(fd); pid != 0 || !gone {
		t.Errorf("reaped process: %d %v, want 0 true", pid, gone)
	}
	if pid, gone := pidfdInfo(-1); pid != 0 || gone {
		t.Errorf("no descriptor: %d %v, want 0 false", pid, gone)
	}
}

// A message read after its sender was reaped says so: the pid in its
// credentials may be another process's by then. One from a process that is
// still there does not.
func TestNotifyMessageSenderGone(t *testing.T) {
	old := notifySocketRoot
	SetNotifySocketRoot(t.TempDir())
	defer SetNotifySocketRoot(old)
	l, err := NewNotifySocketListener("gone", uint32(os.Getuid()), uint32(os.Getgid()))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Stop()
	rc, err := l.conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	pass := 0
	_ = rc.Control(func(fd uintptr) { pass, _ = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PASSPIDFD) })
	if pass != 1 {
		t.Skip("no SO_PASSPIDFD (Linux 6.5)")
	}

	// Sent and reaped before the listener reads anything.
	cmd := exec.Command(os.Args[0], "-test.run=^TestNotifyGoneHelper$")
	cmd.Env = append(os.Environ(), notifyGoneEnv+"="+l.Path())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sender: %v %s", err, strings.TrimSpace(string(out)))
	}
	c, err := net.Dial("unixgram", l.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("READY=1")); err != nil {
		t.Fatal(err)
	}
	h := make(credHandler, 2)
	l.Start(h)
	for _, want := range []struct {
		pid  int
		gone bool
	}{{cmd.Process.Pid, true}, {os.Getpid(), false}} {
		select {
		case m := <-h:
			if m.SenderPID != want.pid || m.SenderGone != want.gone {
				t.Errorf("sender %d gone %v, want %d %v", m.SenderPID, m.SenderGone, want.pid, want.gone)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no message")
		}
	}
}
