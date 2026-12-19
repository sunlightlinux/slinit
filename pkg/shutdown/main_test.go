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
// start: SyncInChild then syncs in-process, through the syncFunc a test
// has put in place, and no test syncs the host by way of a child.
func TestMain(m *testing.M) {
	syncChildStandIn()
	tmp, err := os.MkdirTemp("", "slinit-shutdown-test")
	if err != nil {
		panic(err)
	}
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
