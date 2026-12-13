package shutdown

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// The real calls behind the seams refuse anything that is not PID 1, so
// a test (or a mutation of one) that loses its fake cannot signal every
// process or unmount what the host's mount table lists. Each call here
// is harmless should the refusal be missing: signal 0, and paths that do
// not exist.
func TestRealCallsRefuseOutsidePID1(t *testing.T) {
	if os.Getpid() == 1 {
		t.Skip("running as PID 1")
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if err := pid1Kill(-1, 0); err != syscall.EPERM {
		t.Errorf("pid1Kill(-1, 0) = %v, want EPERM", err)
	}
	if err := pid1Kill(os.Getpid(), 0); err != nil {
		t.Errorf("pid1Kill(self, 0) = %v; only the sweep is refused", err)
	}
	if err := pid1Unmount(missing, 0); err != syscall.EPERM {
		t.Errorf("pid1Unmount = %v, want EPERM", err)
	}
	if err := pid1Mount("", missing, "", unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != syscall.EPERM {
		t.Errorf("pid1Mount = %v, want EPERM", err)
	}
	if err := pid1Swapoff(missing); err != syscall.EPERM {
		t.Errorf("pid1Swapoff = %v, want EPERM", err)
	}
}

// CrashRecovery kills everything and reboots only as PID 1, whatever its
// caller passes for isPID1: elsewhere it reports and exits.
func TestCrashRecoveryRefusesOutsidePID1(t *testing.T) {
	marker := os.Getenv("SLINIT_TEST_CRASH_MARKER")
	if marker != "" {
		touch := func(what string) { os.WriteFile(marker+"."+what, nil, 0o644) }
		killFunc = func(int, syscall.Signal) error { touch("kill"); return nil }
		syncFunc = func() { touch("sync") }
		rebootFunc = func(int) error { touch("reboot"); return nil }
		func() {
			defer CrashRecovery(true, false)
			panic("test crash, claimed to be PID 1")
		}()
		return
	}
	marker = filepath.Join(t.TempDir(), "did")
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashRecoveryRefusesOutsidePID1$")
	cmd.Env = append(os.Environ(), "SLINIT_TEST_CRASH_MARKER="+marker)
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 111 {
		t.Errorf("exit = %v, want status 111", err)
	}
	for _, what := range []string{"kill", "sync", "reboot"} {
		if _, err := os.Stat(marker + "." + what); err == nil {
			t.Errorf("CrashRecovery reached %s outside PID 1", what)
		}
	}
}
