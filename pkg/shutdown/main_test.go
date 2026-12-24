package shutdown

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// TestMain lets this binary stand in for the sync child
// (syncchild_test.go) and gives every other test a child that cannot
// start: SyncInChild then does not sync at all, and no test syncs the
// host by way of a child.
func TestMain(m *testing.M) {
	syncChildStandIn()
	// A copy of this binary that a test starts, and may kill, makes its
	// directory in this one's, which removes it.
	const parent = "SLINIT_SHUTDOWN_TEST_DIR"
	tmp, err := os.MkdirTemp(os.Getenv(parent), "slinit-shutdown-test")
	if err != nil {
		panic(err)
	}
	os.Setenv(parent, tmp)
	syncChildCmd = func() *exec.Cmd { return exec.Command(filepath.Join(tmp, "no-sync-child")) }
	helperSync = func() {}
	// The host of the tests may itself be a container.
	inContainerFunc = func() bool { return false }
	// No test reaches the host's mounts, swap or loop devices by leaving
	// a seam as it was: unmountAll disables swap and detaches loop
	// devices too, and the tests may run as root.
	unmountFunc = func(string, int) error { return syscall.EPERM }
	mountFunc = func(string, string, string, uintptr, string) error { return syscall.EPERM }
	swapoffFunc = func(string) error { return syscall.EPERM }
	loopDetachFunc = func(string) error { return syscall.EPERM }
	ownsMachineFunc = func() bool { return true }
	unmountProcPath = filepath.Join(tmp, "mounts")
	swapsProcPath = filepath.Join(tmp, "swaps")
	sysBlockPath = filepath.Join(tmp, "sys-block")
	code := m.Run()
	os.RemoveAll(tmp)
	os.Exit(code)
}
