package control

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/internal/unixsock/unixsocktest"
)

// What a client attaches holds up neither the accept loop, which refuses the
// connections over a user's share, nor Stop.
func TestReadOnlySocketDoesNotWaitForDescriptors(t *testing.T) {
	s, _, ro := setupROServer(t)
	func() {
		s.mu.Lock()         // nothing is read yet
		defer s.mu.Unlock() // Send may skip the test, whose cleanup stops s
		for range roMaxPerUID + 2 {
			unixsocktest.Send(t, ro, unix.SOCK_STREAM, "x", unixsocktest.SlowToClose(t))
		}
	}()
	unixsocktest.Within(t, 20*time.Second, "an answer", func() {
		for {
			c := connectTest(t, ro)
			_ = WritePacket(c, CmdQueryVersion, nil)
			_, _, err := ReadPacket(c)
			c.Close()
			if err == nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	})
	s.mu.Lock()
	unixsocktest.Send(t, ro, unix.SOCK_STREAM, "x", unixsocktest.SlowToClose(t))
	time.AfterFunc(20*time.Millisecond, s.mu.Unlock)
	unixsocktest.Within(t, 20*time.Second, "Stop", func() { s.Stop() })
}

// The close of the old listener may end after Reopen has bound the new one:
// it leaves the new one's path alone.
func TestReopenKeepsTheReadOnlySocket(t *testing.T) {
	s, _, ro := setupROServer(t)
	old, late := s.roListener.(*net.UnixListener), make(chan struct{})
	s.roDone = late // the close waits for this
	if err := s.Reopen(); err != nil {
		t.Fatal(err)
	}
	close(late)
	unixsocktest.Within(t, 20*time.Second, "the old listener is closed", func() {
		for !errors.Is(old.SetDeadline(time.Time{}), net.ErrClosed) {
			time.Sleep(time.Millisecond)
		}
	})
	c := connectTest(t, ro)
	defer c.Close()
	if err := WritePacket(c, CmdQueryVersion, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadPacket(c); err != nil {
		t.Error(err)
	}
}

// A switch-root closes the process's sockets for its exec. When that fails,
// Reopen has both control sockets answer again. In a child, whose sockets are
// its own.
func TestReopenAfterReleaseSockets(t *testing.T) {
	const child = "SLINIT_TEST_REOPEN_RELEASED"
	if os.Getenv(child) == "" {
		cmd := exec.Command("/proc/self/exe", "-test.run=^TestReopenAfterReleaseSockets$", "-test.timeout=60s")
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	s, _, ro := setupROServer(t)
	unixsock.ReleaseSockets()
	if !unixsock.Settle(20 * time.Second) {
		t.Fatal("closes are still under way")
	}
	if c, err := net.Dial("unix", ro); err == nil {
		c.Close()
		t.Fatal("setup: the socket is still open")
	}
	if err := s.Reopen(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{s.sockPath, ro} {
		c := connectTest(t, path)
		if err := WritePacket(c, CmdQueryVersion, nil); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadPacket(c); err != nil {
			t.Errorf("%s: %v", path, err)
		}
		c.Close()
	}
}
