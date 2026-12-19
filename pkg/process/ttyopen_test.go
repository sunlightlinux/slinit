package process

import (
	"os"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// slinit opens a service's terminal under its scheduling lock. A terminal
// whose output is stalled (Ctrl-S, flow control) held the reset sequence,
// and a serial line with no carrier the open itself.
func TestSetupTTYDoesNotWaitForTheTerminal(t *testing.T) {
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("no pty support: %v", err)
	}
	defer func() { unix.Close(master) }()
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave := "/dev/pts/" + strconv.Itoa(n)
	holder, err := unix.Open(slave, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(holder)
	buf := make([]byte, 4096)
	for err == nil {
		_, err = unix.Write(holder, buf)
	}
	if err != unix.EAGAIN {
		t.Fatalf("filling the terminal: %v", err)
	}

	orig := ttyOpen
	defer func() { ttyOpen = orig }()
	ttyOpen = func(path string, mode int, perm uint32) (int, error) {
		if mode&unix.O_NONBLOCK == 0 {
			t.Error("opened to wait for carrier")
		}
		return orig(path, mode, perm)
	}
	type result struct {
		f   *os.File
		err error
	}
	done := make(chan result, 1)
	go func() {
		f, err := setupTTY(ExecParams{TTYPath: slave, TTYReset: true})
		done <- result{f, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		defer r.f.Close()
		flags, err := unix.FcntlInt(r.f.Fd(), unix.F_GETFL, 0)
		if err != nil || flags&unix.O_NONBLOCK != 0 {
			t.Errorf("the service's terminal is non-blocking (flags %#x, %v)", flags, err)
		}
	case <-time.After(3 * time.Second):
		t.Error("setupTTY waits for a stalled terminal")
		// Lets go of the write that hangs.
		unix.Close(master)
		master = -1
		<-done
	}
}
