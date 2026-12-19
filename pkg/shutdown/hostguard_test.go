package shutdown

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	// The sweep goes process by process when a storage daemon stays.
	if err := pid1Kill(os.Getpid(), 0); err != syscall.EPERM {
		t.Errorf("pid1Kill(self, 0) = %v, want EPERM", err)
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

// `slinit-shutdown --system` runs the unmount pass as root without being
// PID 1 and says so with AllowOutsidePID1. Without that call the real
// mount calls refuse; with it they act. Run as root of a mount namespace
// of its own (not a PID namespace: the point is a pid that is not 1), on
// a tmpfs the test itself mounted there.
func TestAllowOutsidePID1LetsTheMountCallsAct(t *testing.T) {
	if os.Getenv("SLINIT_TEST_OPTIN_NS") == "" {
		parentNS, err := os.Readlink("/proc/self/ns/mnt")
		if err != nil {
			t.Skipf("cannot name our mount namespace: %v", err)
		}
		if _, err := exec.LookPath("unshare"); err != nil {
			t.Skip("unshare not available")
		}
		if exec.Command("unshare", "-Urm", "true").Run() != nil {
			t.Skip("unshare -Urm not permitted here")
		}
		cmd := exec.Command("unshare", "-Urm",
			os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.count=1")
		cmd.Env = append(os.Environ(), "SLINIT_TEST_OPTIN_NS=1", "SLINIT_TEST_PARENT_MNTNS="+parentNS)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("in namespace: %v\n%s", err, out)
		}
		if strings.Contains(string(out), "--- SKIP") {
			t.Skipf("skipped in namespace:\n%s", out)
		}
		return
	}
	if ns, err := os.Readlink("/proc/self/ns/mnt"); err != nil || ns == os.Getenv("SLINIT_TEST_PARENT_MNTNS") {
		t.Skipf("not in a mount namespace of our own (%q, %v)", ns, err)
	}
	if os.Geteuid() != 0 || os.Getpid() == 1 {
		t.Skipf("want root that is not PID 1 (euid %d, pid %d)", os.Geteuid(), os.Getpid())
	}
	dir := t.TempDir()
	if err := unix.Mount("none", dir, "tmpfs", 0, ""); err != nil {
		t.Skipf("cannot mount a tmpfs here: %v", err)
	}
	readOnly := func() bool {
		var st unix.Statfs_t
		if err := unix.Statfs(dir, &st); err != nil {
			t.Fatal(err)
		}
		return st.Flags&unix.ST_RDONLY != 0
	}

	// Not asked for: refused, nothing changes.
	if err := pid1Mount("", dir, "", unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != syscall.EPERM {
		t.Errorf("remount without the opt-in = %v, want EPERM", err)
	}
	if readOnly() {
		t.Error("remounted read-only without the opt-in")
	}
	if err := pid1Unmount(dir, 0); err != syscall.EPERM {
		t.Errorf("unmount without the opt-in = %v, want EPERM", err)
	}
	if countMounts(t, dir) != 1 {
		t.Fatal("unmounted without the opt-in")
	}

	AllowOutsidePID1()
	t.Cleanup(func() { outsidePID1Allowed.Store(false) })
	if err := pid1Mount("", dir, "", unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
		t.Errorf("remount with the opt-in: %v", err)
	}
	if !readOnly() {
		t.Error("not read-only after the remount")
	}
	if err := pid1Unmount(dir, 0); err != nil {
		t.Errorf("unmount with the opt-in: %v", err)
	}
	if countMounts(t, dir) != 0 {
		t.Error("still mounted")
	}
	// swapoff of what is no swap area gets past the guard to the kernel:
	// EINVAL (or EPERM from the kernel itself in a user namespace), where
	// the guard's answer was checked above for the other two.
	if err := pid1Swapoff(filepath.Join(dir, "missing")); err == nil {
		t.Error("swapoff of a missing file succeeded")
	}
	// The sweep stays PID 1's, opt-in or not.
	if err := pid1Kill(-1, 0); err != syscall.EPERM {
		t.Errorf("pid1Kill(-1, 0) with the opt-in = %v, want EPERM", err)
	}
}
