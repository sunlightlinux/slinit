package shutdown

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/logging"
)

// keepStdio puts fd 1 and 2 back when the test ends.
func keepStdio(t *testing.T) {
	t.Helper()
	savedOut, err := syscall.Dup(1)
	if err != nil {
		t.Fatal(err)
	}
	savedErr, err := syscall.Dup(2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		util.Dup2(savedOut, 1)
		util.Dup2(savedErr, 2)
		syscall.Close(savedOut)
		syscall.Close(savedErr)
	})
}

// What a soft reboot says on its way to the exec goes through the
// catch-all logger, which a stopped console does not hold up: after its
// stop, a line goes straight to the console. And the stop waits for the
// end of a pipe that any process with slinit's stdout holds open, so it
// comes after the sweep and with a limit.
func TestSoftRebootDoesNotWaitForAHeldPipe(t *testing.T) {
	keepStdio(t)
	origPid, origKill, origGrace, origExec, origStop := getpidFunc, killFunc, killGracePeriod, execFunc, catchAllStopTimeout
	t.Cleanup(func() {
		getpidFunc, killFunc, killGracePeriod, execFunc, catchAllStopTimeout = origPid, origKill, origGrace, origExec, origStop
	})
	getpidFunc = func() int { return 1 }
	killGracePeriod = 0

	for _, c := range []struct {
		name    string
		killed  bool
		timeout time.Duration
	}{
		// The limit is out of the test's reach: it has to be the sweep
		// that ends the wait.
		{"by a process the sweep ends", true, time.Hour},
		{"by one it cannot end", false, 10 * time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			catchAllStopTimeout = c.timeout
			cal, err := logging.StartCatchAll(filepath.Join(t.TempDir(), "catch-all.log"))
			if err != nil {
				t.Fatal(err)
			}
			held, err := syscall.Dup(1) // what the process inherited
			if err != nil {
				t.Fatal(err)
			}
			open := true
			release := func() {
				if open {
					open = false
					syscall.Close(held)
				}
			}
			killFunc = func(_ int, sig syscall.Signal) error {
				if c.killed && sig == syscall.SIGKILL {
					release()
				}
				return syscall.ESRCH
			}
			execed := make(chan struct{})
			execFunc = func(string, []string, []string) error { close(execed); return nil }
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				_ = SoftReboot(testLogger(), cal)
			}()
			select {
			case <-execed:
			case <-time.After(30 * time.Second):
				t.Error("the soft reboot never reached the exec")
				release()
			}
			<-returned
			release()
			cal.Stop()
		})
	}
}
