package shutdown

import (
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// A sync that hangs (a dead NFS or iSCSI server) cannot be abandoned by
// leaving it on a thread when what follows is execve: the kernel ends
// every other thread of the process before the new image starts, and a
// thread in an uninterruptible wait inside sync(2) does not end, so the
// execve waits with it, for ever. reboot(2) waits for no thread, which is
// why Execute and the crash path can leave their sync behind on one
// (syncUntilStalled). Where slinit goes on to exec — the soft reboot —
// or goes on living — a boot failure, which can lead to a soft reboot
// later — the sync runs in a child process, as systemd's shutdown runs
// it (sync_with_progress): a child that hangs is killed if it can be and
// left behind if it cannot, and holds up nothing.
//
// Go cannot fork without exec, so the child is slinit itself, run again
// with SyncHelperArg as its only argument: main calls RunSyncHelper
// before anything else.

// SyncHelperArg is the argument that makes slinit sync and exit.
const SyncHelperArg = "--slinit-internal-sync"

// RunSyncHelper is the child's side: when args (os.Args) ask for it, it
// syncs and exits. Never as PID 1, whatever the command line says: a
// PID 1 that exits is a kernel panic.
func RunSyncHelper(args []string) {
	if len(args) != 2 || args[1] != SyncHelperArg || os.Getpid() == 1 {
		return
	}
	helperSync()
	os.Exit(0)
}

// helperSync is what the child calls. A test replaces it.
var helperSync = syscall.Sync

// syncChildCmd makes the command of the sync child. A test replaces it.
var syncChildCmd = func() *exec.Cmd {
	// The running image, which knows the argument whatever a package
	// update has since put at slinit's path; that path where /proc is
	// not mounted. An image that does not know the argument exits
	// non-zero.
	exe := "/proc/self/exe"
	if _, err := os.Stat(exe); err != nil {
		exe = os.Args[0]
	}
	return newSyncChildCmd(exe)
}

// newSyncChildCmd is the sync child's command: no environment, and no
// descriptor of PID 1's. The child can hang for the life of the machine,
// and what it held would stay open as long: a listening socket nobody
// could bind again, the watchdog device. It gets /dev/null on 0 to 2 and
// nothing else, which holds as long as everything PID 1 opens is
// close-on-exec (TestPID1FdsAreCloseOnExec in cmd/slinit).
func newSyncChildCmd(exe string) *exec.Cmd {
	cmd := exec.Command(exe, SyncHelperArg)
	cmd.Env = []string{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	cmd.ExtraFiles = []*os.File{}
	return cmd
}

// SyncInChild syncs in a child process and waits for it while the sync
// makes progress, as syncBounded does for a sync on a thread; a child
// that stalls is killed. Where no child can be had (no executable to
// run, no process to spare), or it fails, there is no sync, and the log
// says so: never one on a thread of this process, which is what both
// callers must not have. The soft reboot goes on to execve; a failed
// boot goes on living (the recovery service, the menu's "restart the
// boot") and can be soft-rebooted later, and a thread left in sync(2)
// would hang that execve. Nothing is lost that a sync would have saved
// from the kernel: neither caller is followed by a reset, and the page
// cache is written out as ever. It reports whether the sync finished.
func SyncInChild(logger *logging.Logger) bool {
	cmd := syncChildCmd()
	process.PrepareAdhoc(cmd)
	if err := cmd.Start(); err != nil {
		logger.Error("Syncing filesystems: no child process to sync in (%v), continuing without a sync", err)
		return false
	}
	pid := cmd.Process.Pid
	done := make(chan struct{})
	var werr error
	crashguard.Go("shutdown.SyncInChild wait", func() {
		werr = process.WaitAdhoc(cmd)
		close(done)
	})
	if !awaitSync(done, nil) {
		logger.Error("Syncing filesystems: no progress for %v, killing the sync (PID %d) and continuing without it",
			time.Duration(syncStallChecks)*syncCheckInterval, pid)
		// It dies if its wait in the kernel can be interrupted, and is
		// reaped then by the goroutine above, or after an exec by the
		// next slinit, whose child it still is.
		_ = cmd.Process.Kill()
		return false
	}
	if werr != nil {
		logger.Error("Syncing filesystems: the sync child (PID %d) failed (%v), continuing without a sync", pid, werr)
		return false
	}
	logger.Debug("Synced filesystems (child PID %d)", pid)
	return true
}
