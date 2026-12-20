package shutdown

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// rebootEnd runs end with a reboot(2) that answers as answer says and
// returns what was called, up to the exit, the CAD_ON of the final hold
// or the reboot that worked.
func rebootEnd(t *testing.T, answer func(cmd int) error, end func()) []string {
	t.Helper()
	origReboot, origExit, origGetpid := rebootFunc, exitFunc, getpidFunc
	t.Cleanup(func() { rebootFunc, exitFunc, getpidFunc = origReboot, origExit, origGetpid })
	getpidFunc = func() int { return 1 }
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
	exitFunc = func(code int) {
		calls <- fmt.Sprintf("exit %d", code)
		finish()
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
	for _, errno := range []syscall.Errno{syscall.EINVAL, syscall.EBUSY} {
		got := rebootEnd(t, func(cmd int) error {
			if cmd == 0x45584543 {
				return errno
			}
			return nil
		}, func() { finishShutdown(service.ShutdownKexec, testLogger()) })
		if want := []string{cmdKexec, cmdRestart}; !reflect.DeepEqual(got, want) {
			t.Errorf("%v: calls %v, want %v", errno, got, want)
		}
	}
}

// Without CAP_SYS_BOOT the PID 1 of a container held for ever, and the
// container with it.
func TestRefusedRebootEndsTheContainer(t *testing.T) {
	orig := inContainerFunc
	t.Cleanup(func() { inContainerFunc = orig })
	for name, end := range map[string]func(){
		"graceful":  func() { finishShutdown(service.ShutdownPoweroff, testLogger()) },
		"immediate": func() { ExecuteImmediate(service.ShutdownPoweroff, testLogger()) },
	} {
		inContainerFunc = func() bool { return true }
		if got, want := rebootEnd(t, refuse(syscall.EPERM), end), []string{cmdOff, "exit 0"}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s, in a container: calls %v, want %v", name, got, want)
		}
		// On a machine the exit of PID 1 is a kernel panic. It holds, and
		// Ctrl+Alt+Del works again.
		inContainerFunc = func() bool { return false }
		if got, want := rebootEnd(t, refuse(syscall.EPERM), end), []string{cmdOff, cmdCADOn}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s, on a machine: calls %v, want %v", name, got, want)
		}
	}
	// Another error is no reason to exit, in a container either.
	inContainerFunc = func() bool { return true }
	got := rebootEnd(t, refuse(syscall.EINVAL), func() { finishShutdown(service.ShutdownPoweroff, testLogger()) })
	if slices.Contains(got, "exit 0") {
		t.Errorf("EINVAL: calls %v, want no exit", got)
	}
}

// What the shutdown logged last is written out before each call that may be
// the end of the process.
func TestTheLogIsWrittenOutBeforeTheEnd(t *testing.T) {
	origCont, origFlush, origSync := inContainerFunc, beforeReboot, syncFunc
	origWtmp, origClock := wtmpEnabled, clockTimestampPath
	t.Cleanup(func() {
		inContainerFunc, beforeReboot, syncFunc = origCont, origFlush, origSync
		wtmpEnabled, clockTimestampPath = origWtmp, origClock
	})
	syncFunc = func() {}
	wtmpEnabled, clockTimestampPath = false, filepath.Join(t.TempDir(), "clock")
	inContainerFunc = func() bool { return true }
	var written atomic.Bool
	beforeReboot = func() { written.Store(true) }
	for name, end := range map[string]func(){
		"graceful": func() { finishShutdown(service.ShutdownPoweroff, testLogger()) },
		"forced":   func() { ExecuteForce(service.ShutdownPoweroff, testLogger()) },
	} {
		for _, errno := range []syscall.Errno{0, syscall.EPERM} {
			written.Store(false)
			got := rebootEnd(t, func(cmd int) error {
				if cmd == syscall.LINUX_REBOOT_CMD_CAD_ON {
					return syscall.EINVAL // not the end rebootEnd waits for
				}
				if !written.Swap(false) {
					t.Errorf("%s: reboot call with the log not written out", name)
				}
				if errno != 0 {
					return errno
				}
				return nil
			}, end)
			if errno == syscall.EPERM && (!slices.Contains(got, "exit 0") || !written.Load()) {
				t.Errorf("%s, refused: calls %v, log written out before the exit: %v", name, got, written.Load())
			}
		}
	}
}
