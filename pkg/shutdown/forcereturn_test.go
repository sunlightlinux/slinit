package shutdown

import (
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// `reboot -f` and `slinit-shutdown -f` run ExecuteForce in a process of
// their own, and both callers exit 1 when it returns ("so the caller
// notices something went wrong"). It never returned: a reboot syscall
// refused with EPERM - a user without CAP_SYS_BOOT, a container - left
// the command parked in InfiniteHold for good, with SIGINT and SIGTERM
// held, so only SIGKILL got the shell back. Holding is right for PID 1
// only, which must not exit.
func TestExecuteForceReturnsWhenNotPID1(t *testing.T) {
	origGetpid, origSync, origReboot := getpidFunc, syncFunc, rebootFunc
	origLogout, origLogShut := logoutAllUsersFunc, logShutdownFunc
	t.Cleanup(func() {
		getpidFunc, syncFunc, rebootFunc = origGetpid, origSync, origReboot
		logoutAllUsersFunc, logShutdownFunc = origLogout, origLogShut
	})
	getpidFunc = func() int { return 4242 }
	syncFunc = func() {}
	rebootFunc = func(int) error { return syscall.EPERM }
	logoutAllUsersFunc = func() int { return 0 }
	logShutdownFunc = func() bool { return true }

	done := make(chan struct{})
	go func() {
		ExecuteForce(service.ShutdownReboot, logging.New(logging.LevelError))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ExecuteForce did not return after the reboot syscall failed in a process that is not PID 1")
	}
}
