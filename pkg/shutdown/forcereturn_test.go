package shutdown

import (
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/process"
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

// openEventfds counts this process's eventfds, which the descriptor reserve
// is made of.
func openEventfds(t *testing.T) int {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, fd := range fds {
		if l, _ := os.Readlink("/proc/self/fd/" + fd.Name()); l == "anon_inode:[eventfd]" {
			n++
		}
	}
	return n
}

// A forced reboot and a soft reboot give up the descriptor reserve before
// they need a descriptor, as Execute does.
func TestOtherWaysDownReleaseTheReserve(t *testing.T) {
	origSync, origReboot, origKill, origExec, origHook := syncFunc, rebootFunc, killFunc, execFunc, runHookFunc
	origGetpid, origLogout, origLogShut := getpidFunc, logoutAllUsersFunc, logShutdownFunc
	t.Cleanup(func() {
		syncFunc, rebootFunc, killFunc, execFunc, runHookFunc = origSync, origReboot, origKill, origExec, origHook
		getpidFunc, logoutAllUsersFunc, logShutdownFunc = origGetpid, origLogout, origLogShut
	})
	getpidFunc = func() int { return 4242 }
	syncFunc = func() {}
	killFunc = func(int, syscall.Signal) error { return syscall.ESRCH }
	logoutAllUsersFunc = func() int { return 0 }
	held := -1
	look := func() {
		if held < 0 {
			held = openEventfds(t)
		}
	}
	rebootFunc = func(int) error { return syscall.EPERM }
	execFunc = func(string, []string, []string) error { return nil }
	logShutdownFunc = func() bool { look(); return true }
	runHookFunc = func(service.ShutdownType, *logging.Logger) bool { look(); return false }
	t.Cleanup(process.ReleaseDescriptorReserve)
	for name, down := range map[string]func(){
		"forced":      func() { ExecuteForce(service.ShutdownReboot, logging.New(logging.LevelError)) },
		"soft reboot": func() { _ = SoftReboot(testLogger(), nil) },
	} {
		held = -1
		before := openEventfds(t)
		process.HoldDescriptorReserve()
		if openEventfds(t) <= before {
			t.Fatal("setup: no reserve")
		}
		down()
		if held != before {
			t.Errorf("%s: %d eventfds open on the way down, want %d: the reserve is still held (-1: not looked)", name, held, before)
		}
		process.ReleaseDescriptorReserve()
	}
}
