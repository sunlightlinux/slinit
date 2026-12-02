package shutdown

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
)

// TestContainerModeIgnoresJobControlSignals: in container mode slinit can
// sit in a background process group of a terminal, and a tty ioctl of its
// own is then answered with SIGTTOU; caught, the call is restarted for
// ever, ignored it goes through. InitContainer leaves the job-control
// signals ignored, as it did before PID 1 on a machine began to catch
// them. Run in a process of its own, since dispositions are the process's.
func TestContainerModeIgnoresJobControlSignals(t *testing.T) {
	if os.Getenv("SLINIT_TEST_INITCONTAINER") == "1" {
		clockFloor = time.Time{}
		if err := InitContainer(logging.New(logging.LevelError)); err != nil {
			fmt.Printf("InitContainer: %v\n", err)
		}
		for _, sig := range []syscall.Signal{syscall.SIGTSTP, syscall.SIGTTIN, syscall.SIGTTOU, syscall.SIGPIPE} {
			if !signal.Ignored(sig) {
				fmt.Printf("signal %d is not ignored\n", int(sig))
			}
		}
		os.Exit(0)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestContainerModeIgnoresJobControlSignals$")
	cmd.Env = append(os.Environ(), "SLINIT_TEST_INITCONTAINER=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helper: %v", err)
	}
	if len(out) != 0 {
		t.Errorf("after InitContainer:\n%s", out)
	}
}
