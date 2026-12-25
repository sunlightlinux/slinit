package control

import (
	"errors"
	"net"
	"testing"
	"time"

	"golang.org/x/sys/unix"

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
