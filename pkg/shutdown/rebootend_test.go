package shutdown

import (
	"fmt"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// rebootEnd runs end with a reboot(2) that answers as answer says and
// returns what was called, up to the CAD_ON of the final hold or the
// reboot that worked. Everything before the reboot call is faked, as in
// TestExecuteKexecFallsBackToNormalReboot.
func rebootEnd(t *testing.T, answer func(cmd int) error, end func()) []string {
	t.Helper()
	origReboot, origGetpid := rebootFunc, getpidFunc
	origKill, origSync, origHook := killFunc, syncFunc, runHookFunc
	origLogout, origLogshut, origGrace := logoutAllUsersFunc, logShutdownFunc, killGracePeriod
	origUmount, origMount, origSwapoff := unmountFunc, mountFunc, swapoffFunc
	t.Cleanup(func() {
		rebootFunc, getpidFunc = origReboot, origGetpid
		killFunc, syncFunc, runHookFunc = origKill, origSync, origHook
		logoutAllUsersFunc, logShutdownFunc, killGracePeriod = origLogout, origLogshut, origGrace
		unmountFunc, mountFunc, swapoffFunc = origUmount, origMount, origSwapoff
	})
	getpidFunc = func() int { return 1 }
	killFunc = func(int, syscall.Signal) error { return nil }
	syncFunc = func() {}
	runHookFunc = func(service.ShutdownType, *logging.Logger) bool { return true }
	logoutAllUsersFunc = func() int { return 0 }
	logShutdownFunc = func() bool { return true }
	killGracePeriod = 0
	unmountFunc = func(string, int) error { return syscall.EPERM }
	mountFunc = func(string, string, string, uintptr, string) error { return syscall.EPERM }
	swapoffFunc = func(string) error { return syscall.EPERM }
	calls := make(chan string, 16)
	done := make(chan struct{})
	finish := func() {
		close(done)
		select {} // the process is gone, or holds
	}
	rebootFunc = func(cmd int) error {
		calls <- fmt.Sprintf("%#x", cmd)
		err := answer(cmd)
		if err == nil {
			finish()
		}
		return err
	}
	go end()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("no end reached")
	}
	close(calls)
	var got []string
	for c := range calls {
		got = append(got, c)
	}
	return got
}

const (
	cmdKexec   = "0x45584543"
	cmdRestart = "0x1234567"
	cmdOff     = "0x4321fedc"
	cmdCADOn   = "0x89abcdef"
)

// refuse answers err to everything but CAD_ON.
func refuse(err error) func(int) error {
	return func(cmd int) error {
		if cmd == syscall.LINUX_REBOOT_CMD_CAD_ON {
			return nil
		}
		return err
	}
}

// Only a kexec refused with EINVAL fell back to a reboot; after any other
// refusal the machine was left standing, with everything killed and
// unmounted.
func TestAnyFailedKexecEndsInAReboot(t *testing.T) {
	for name, end := range map[string]func(){
		"graceful":  func() { Execute(service.ShutdownKexec, testLogger()) },
		"immediate": func() { ExecuteImmediate(service.ShutdownKexec, testLogger()) },
	} {
		for _, errno := range []syscall.Errno{syscall.EINVAL, syscall.EBUSY} {
			got := rebootEnd(t, func(cmd int) error {
				if cmd == 0x45584543 {
					return errno
				}
				return nil
			}, end)
			if want := []string{cmdKexec, cmdRestart}; !reflect.DeepEqual(got, want) {
				t.Errorf("%s, %v: calls %v, want %v", name, errno, got, want)
			}
		}
	}
}

// After a reboot call that failed, Ctrl+Alt+Del did nothing: it was still
// turned into a signal, which nobody reads by then. Before the final hold
// the key goes back to the kernel.
func TestRefusedRebootGivesCtrlAltDelBack(t *testing.T) {
	for name, end := range map[string]func(){
		"graceful":  func() { Execute(service.ShutdownPoweroff, testLogger()) },
		"immediate": func() { ExecuteImmediate(service.ShutdownPoweroff, testLogger()) },
	} {
		if got, want := rebootEnd(t, refuse(syscall.EPERM), end), []string{cmdOff, cmdCADOn}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: calls %v, want %v", name, got, want)
		}
	}
}
