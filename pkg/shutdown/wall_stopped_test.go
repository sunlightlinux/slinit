package shutdown

import (
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A terminal whose output is stopped (a user pressed Ctrl-S, IXON is on
// by default) must not hold Wall for ever: Wall runs in PID 1, from the
// control connection that schedules a shutdown, holding the server's
// scheduledMu. The tty is opened O_NONBLOCK, but os.OpenFile puts the fd
// in Go's poller, so a write that gets EAGAIN waits for POLLOUT, and a
// stopped tty never reports it.
func TestWallStoppedTTYDoesNotBlock(t *testing.T) {
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no ptmx: %v", err)
	}
	defer ptmx.Close()
	if err := unix.IoctlSetPointerInt(int(ptmx.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(ptmx.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf("pts/%d", n)
	slave, err := os.OpenFile("/dev/"+line, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	// What Ctrl-S does with IXON: stop the terminal's output.
	if err := unix.IoctlSetInt(int(slave.Fd()), unix.TCXONC, unix.TCOOFF); err != nil {
		t.Fatal(err)
	}

	origDir, origList, origHost := ttyDir, ttyListFunc, hostnameFunc
	t.Cleanup(func() { ttyDir, ttyListFunc, hostnameFunc = origDir, origList, origHost })
	ttyDir = "/dev"
	ttyListFunc = func() []string { return []string{line} }
	hostnameFunc = func() (string, error) { return "testhost", nil }

	done := make(chan struct{})
	go func() {
		Wall("The system is going down", nil)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		// Let the blocked write go so the test binary can exit.
		_ = unix.IoctlSetInt(int(slave.Fd()), unix.TCXONC, unix.TCOON)
		<-done
		t.Fatal("Wall blocked on a terminal with its output stopped (Ctrl-S)")
	}
}
