package shutdown

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestMain keeps every test off the host's system-sleep and
// system-shutdown directories: a test that suspends or shuts down
// through the mocks would otherwise run the scripts a systemd host has
// installed there (mdadm.shutdown on this one).
func TestMain(m *testing.M) {
	// This binary standing in for the sync child (syncchild_test.go).
	syncChildStandIn()
	// The tests make directories the code under test then refuses when
	// group or others can write to them, so their mode must not depend
	// on the umask of whoever runs the suite: a Jenkins agent has 002.
	unix.Umask(0o022)
	sleepHookDirs = nil
	shutdownHookDirs = nil
	// The tests' hook files are the test user's, not root's.
	hookFileTrusted = func(string, os.FileInfo) bool { return true }
	dirTrusted = func(os.FileInfo) bool { return true }
	linkTrusted = func(os.FileInfo) bool { return true }
	// Temporary directories may be on a nosuid /tmp; the filesystem
	// checks have tests of their own (realFsStat).
	fsStat = func(string) (unix.Statfs_t, error) { return unix.Statfs_t{}, nil }
	tmp := isolateFromHost()
	code := m.Run()
	os.RemoveAll(tmp)
	os.Exit(code)
}

// productionShutdownHookPaths is the list the package ships with, for
// the test of that list.
var productionShutdownHookPaths []string

// testConsole collects what the crash path would have written to
// /dev/console.
var testConsole struct {
	sync.Mutex
	bytes.Buffer
}

// isolateFromHost points every seam and path that reaches the machine at
// a fake, for the whole package: a test that forgets one of them, or a
// mutation of the code under test, then meets the fake and not the host.
// A test that needs the real thing (the namespace tests) sets it itself.
// What the seams cannot cover is refused in the code for anything but
// PID 1: kill(-1), mount, umount and swapoff. It returns the directory
// that holds the fakes.
func isolateFromHost() string {
	// A copy of this binary that a test starts, and may kill, makes its
	// directory in this one's, which removes it.
	const parent = "SLINIT_SHUTDOWN_TEST_DIR"
	tmp, err := os.MkdirTemp(os.Getenv(parent), "slinit-shutdown-test")
	if err != nil {
		panic(err)
	}
	os.Setenv(parent, tmp)

	// The processes of this machine: none to be seen.
	procRoot = filepath.Join(tmp, "proc")

	// Signals, sync, reboot, exec.
	killFunc = func(int, syscall.Signal) error { return syscall.EPERM }
	syncFunc = func() {}
	// No sync child: SyncInChild then does not sync at all.
	syncChildCmd = func() *exec.Cmd { return exec.Command(filepath.Join(tmp, "no-sync-child")) }
	helperSync = func() {}
	rebootFunc = func(int) error { return syscall.EPERM }
	exitFunc = func(code int) { panic("a test reached the exit of PID 1") }
	restart2Func = func(string) error { return syscall.EPERM }
	execFunc = func(string, []string, []string) error { return syscall.EPERM }
	// No test binary is a stale image, whatever replaced it on disk; the
	// tests of the fresh image say so themselves (freshImageHooks).
	staleImageFunc = func() bool { return false }
	settimeofdayFunc = func(time.Time) error { return syscall.EPERM }

	// The hardware watchdog's feeder.
	watchdogSuspend, watchdogResume, watchdogFeed = func() {}, func() {}, func() {}
	watchdogDisarm = func() {}
	// No crash shell, whatever this machine's command line says, and
	// never the real one: it is started on /dev/console.
	crashShellWanted = func() bool { return false }
	startCrashShell = func() func() { return nil }

	// Mounts and swap, and the tables they are read from.
	unmountFunc = func(string, int) error { return syscall.EPERM }
	mountFunc = func(string, string, string, uintptr, string) error { return syscall.EPERM }
	swapoffFunc = func(string) error { return syscall.EPERM }
	inContainerFunc = func() bool { return false }
	loopDetachFunc = func(string) error { return syscall.EPERM }
	sysBlockPath = filepath.Join(tmp, "sys-block")
	unmountProcPath = filepath.Join(tmp, "mounts")
	swapsProcPath = filepath.Join(tmp, "swaps")

	// utmp/wtmp, wall, the console.
	logoutAllUsersFunc = func() int { return 0 }
	logShutdownFunc = func() bool { return true }
	wallEnabled = false
	ttyListFunc = func() []string { return nil }
	consoleSink = func(msg string) {
		testConsole.Lock()
		testConsole.WriteString(msg)
		testConsole.Unlock()
	}

	// Files of the host.
	clockTimestampPath = filepath.Join(tmp, "clock")
	rebootParamPath = filepath.Join(tmp, "reboot-param")
	containerResultsDir = filepath.Join(tmp, "container-results")
	powerStatePath = filepath.Join(tmp, "power-state")
	powerDiskPath = filepath.Join(tmp, "power-disk")
	watchdogOpenFunc = func(string) (int, error) { return -1, syscall.ENOENT }
	watchdogIoctlFunc = func(int, uintptr, uintptr) error { return syscall.ENOTTY }

	// Hooks the host has installed.
	productionShutdownHookPaths = shutdownHookPaths
	shutdownHookPaths = nil
	sleepHookPaths = nil
	powerHookPaths = nil
	powerStatusPaths = nil
	return tmp
}

// resetCrashState lets one test process run the crash path again.
func resetCrashState() {
	crashLatch.Store(false)
	endCrashDeadline()
	curCrashDeadline.Store(nil)
	shutdownNoted.Store(0)
}
