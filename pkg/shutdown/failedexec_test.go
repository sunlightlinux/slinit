package shutdown

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// When the exec fails, the image that is running has to finish the job, and
// its catch-all logger is stopped by then: the line that says so went
// straight to the console, and on a stopped one nothing came after it.
func TestAFailedExecGoesOnBesideAStoppedConsole(t *testing.T) {
	for _, c := range []struct {
		name string
		run  func(logger *logging.Logger, cal *logging.CatchAllLogger)
	}{
		{"soft reboot", func(logger *logging.Logger, cal *logging.CatchAllLogger) {
			// What cmd/slinit does.
			if err := SoftReboot(logger, cal); err != nil {
				logger.Error("Soft reboot failed: %v, falling back to hard reboot", err)
			}
			Execute(service.ShutdownReboot, logger)
		}},
		{"fresh image", func(logger *logging.Logger, cal *logging.CatchAllLogger) {
			staleImageFunc = func() bool { return true }
			beforeFreshImage = func() { cal.StopWithin(catchAllStopTimeout) }
			Execute(service.ShutdownReboot, logger)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := fakeCrash(t)
			freshImageHooks(t, 1, false)
			freshImageFunc = execFreshImage
			execFunc = func(string, []string, []string) error { return syscall.ENOEXEC }
			origGrace, origStop, origDelay := killGracePeriod, catchAllStopTimeout, rebootDelay
			t.Cleanup(func() { killGracePeriod, catchAllStopTimeout, rebootDelay = origGrace, origStop, origDelay })
			killGracePeriod, catchAllStopTimeout, rebootDelay = 0, 10*time.Millisecond, 0

			onStoppedConsole(t)
			cal, err := logging.StartCatchAll(filepath.Join(t.TempDir(), "catch-all.log"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cal.Stop) // after the terminal is gone
			reachesReboot(t, f, c.name, func() { c.run(logging.New(logging.LevelInfo), cal) })
		})
	}
}
