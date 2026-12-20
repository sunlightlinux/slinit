package shutdown

import (
	"fmt"
	"os"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// stoppedTTY is the path of a terminal whose output is stopped, as after
// Ctrl-S or an XOFF from the other end of a serial line.
func stoppedTTY(t *testing.T) string {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pty here: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("unlockpt: %v", err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("ptsname: %v", err)
	}
	path := fmt.Sprintf("/dev/pts/%d", n)
	ctl, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open the slave: %v", err)
	}
	if err := unix.IoctlSetInt(int(ctl.Fd()), unix.TCXONC, unix.TCOOFF); err != nil {
		t.Fatalf("TCOOFF: %v", err)
	}
	// Closing the master ends a write still waiting on the terminal.
	t.Cleanup(func() { master.Close(); ctl.Close() })
	return path
}

// onStoppedConsole puts fd 1 and 2 on such a terminal for the test.
func onStoppedConsole(t *testing.T) {
	t.Helper()
	keepStdio(t)
	tty, err := os.OpenFile(stoppedTTY(t), os.O_WRONLY|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	for _, fd := range []int{1, 2} {
		if err := util.Dup2(int(tty.Fd()), fd); err != nil {
			t.Fatal(err)
		}
	}
}

// The fresh image that finishes a shutdown logs to the console itself.
// Its first line to one that had stopped did not return, and PID 1 stood
// there with nothing unmounted.
func TestAStoppedConsoleDoesNotHoldTheFreshImage(t *testing.T) {
	f := fakeCrash(t)
	origDelay := rebootDelay
	t.Cleanup(func() { rebootDelay = origDelay })
	onStoppedConsole(t)
	resumeState(t, service.ShutdownPoweroff) // puts back what Resume sets
	state := fmt.Sprintf(`{"type":%d,"sync":true,"console_level":%d}`, service.ShutdownPoweroff, logging.LevelInfo)
	reachesReboot(t, f, "on a stopped console", func() { _ = Resume(state) })
}
