package shutdown

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/statefile"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
	"github.com/sunlightlinux/slinit/pkg/utmp"
)

const (
	// DefaultKillGracePeriod is the default time to wait between SIGTERM and
	// SIGKILL when killing all remaining processes during shutdown.
	DefaultKillGracePeriod = 3 * time.Second

	// EmergencyShutdownTimeout is the maximum time to wait for services to
	// stop before forcing a shutdown.
	EmergencyShutdownTimeout = 90 * time.Second
)

// killGracePeriod is the configured time between SIGTERM and SIGKILL.
// Settable via SetKillGracePeriod (--shutdown-grace flag).
var killGracePeriod = DefaultKillGracePeriod

// SetKillGracePeriod overrides the default SIGTERM→SIGKILL grace period.
func SetKillGracePeriod(d time.Duration) {
	if d < 0 {
		d = 0
	}
	killGracePeriod = d
}

// KillGracePeriod returns the current SIGTERM→SIGKILL grace period.
func KillGracePeriod() time.Duration {
	return killGracePeriod
}

// syncEnabled and wtmpEnabled gate the corresponding steps in Execute so
// slinit-shutdown can honour systemd-style --no-sync / --no-wtmp flags.
// Default: enabled (traditional shutdown behaviour).
var (
	syncEnabled = true
	wtmpEnabled = true
)

// finalSleep is the s6-linux-init-maker `-q` analogue: an optional
// pause after the SIGKILL wave and before umountall so pending fs
// writes (journal, flash-backed rewrites) have a beat to flush before
// we tear the filesystem down. Default 0 = disabled, matching the
// existing zero-cost path.
var finalSleep time.Duration

// minimumUptime is systemd v261's MinimumUptimeSec= anti-boot-loop
// floor. When set (non-zero) and Execute() fires before the system has
// been up for at least this long, the delta is slept off before the
// destructive sequence starts. Prevents tight reboot loops from
// burning flash / CI harnesses when a broken start-up unit trips into
// an immediate reboot. Default 0 = disabled (no floor).
var minimumUptime time.Duration

// uptimeFunc reads current system uptime (/proc/uptime) at check
// time. Overridable for tests so the boot-loop guard can be exercised
// without waiting real seconds.
var uptimeFunc = readUptime

// SetSyncEnabled toggles the pre-reboot syscall.Sync() call in Execute.
// Disable with `slinit-shutdown -n` / `--no-sync` for a fast unclean exit.
func SetSyncEnabled(v bool) { syncEnabled = v }

// SetWtmpEnabled toggles the utmp/wtmp write in Execute.
// Disable with `slinit-shutdown -d` / `--no-wtmp` to skip the shutdown record.
func SetWtmpEnabled(v bool) { wtmpEnabled = v }

// SetFinalSleep configures the post-SIGKILL / pre-umount settle
// pause. 0 (default) preserves the current zero-cost fast path.
func SetFinalSleep(d time.Duration) { finalSleep = d }

// SetMinimumUptime configures the anti-boot-loop floor. Passed by the
// daemon from --minimum-uptime-sec (or system.conf equivalent). Zero
// disables the check.
func SetMinimumUptime(d time.Duration) { minimumUptime = d }

// persistJournalTail writes the part of this boot's journal that the
// journal daemon did not persist — it stops before the shutdown ends.
// nil when cmd/slinit has nothing to wire (no journal buffer).
var persistJournalTail func(logger *logging.Logger)

// SetJournalTailPersister installs the function Execute and SoftReboot
// call once every other process is gone, while the filesystems are still writable.
func SetJournalTailPersister(fn func(logger *logging.Logger)) { persistJournalTail = fn }

// releaseLogFile lets go of the file PID 1 logs to (--log-file), so the
// file system it is on can be unmounted or remounted read-only. nil
// when cmd/slinit has no such file.
var releaseLogFile func()

// SetLogFileReleaser installs the function Execute calls before the
// shutdown hook and the unmount pass. What is logged after it has to go
// somewhere that is not a file: the console.
func SetLogFileReleaser(fn func()) { releaseLogFile = fn }

// flushUtmp waits, at most the given time, for utmp writes the service
// set still has queued (the clears of the services the shutdown just
// stopped) and reports whether they finished. nil when cmd/slinit has
// nothing to wire.
var flushUtmp func(timeout time.Duration) bool

// utmpFlushTimeout bounds flushUtmp: a utmp write waits up to 10 s for a
// lock any local reader can hold, and the shutdown must not wait on that.
//
// It is also what utmp writes left behind get once more after the sweep,
// which ends such a reader (settleUtmpWrites). A var for tests.
var utmpFlushTimeout = 5 * time.Second

// utmpLeft waits for the utmp and wtmp writes that were left behind, each
// for at most the given time, and reports whether it ended.
var utmpLeft []func(time.Duration) bool

// settleUtmpWrites looks again, after the sweep and before an exec, at the
// utmp and wtmp writes that were left behind. One that only waited for a reader's lock ends now;
// another is stuck in the file system, where nothing may execute beside it
// (lateWriteStuck).
func settleUtmpWrites(logger *logging.Logger) {
	left := utmpLeft
	utmpLeft = nil
	for _, ended := range left {
		if !ended(utmpFlushTimeout) {
			lateWriteStuck.Store(true)
			logger.Error("A utmp or wtmp write does not end, going on beside it")
			return
		}
	}
}

// SetUtmpFlusher installs flushUtmp.
func SetUtmpFlusher(fn func(timeout time.Duration) bool) { flushUtmp = fn }

// flushQueuedUtmp lets the queued utmp writes land before the shutdown's
// own utmp/wtmp records, and before the reboot or exec that would lose
// them.
func flushQueuedUtmp(logger *logging.Logger) {
	if flushUtmp != nil && !flushUtmp(utmpFlushTimeout) {
		logger.Warn("utmp writes still queued after %v; going on without them", utmpFlushTimeout)
		utmpLeft = append(utmpLeft, flushUtmp)
	}
}

// writeShutdownRecords closes every login session in utmp and wtmp and
// appends the shutdown record, waiting at most utmpFlushTimeout for it.
// Both files are readable by every local user, and a reader may hold a
// shared lock on them: glibc then waits 10 s for the write lock, per
// record, so one session after another the shutdown stood still - before
// the kill-all that would have ended the reader. The records are worth
// less than the shutdown; the write is left behind.
func writeShutdownRecords(logger *logging.Logger) {
	done := make(chan struct{})
	n := 0
	logout, logShutdown := logoutAllUsersFunc, logShutdownFunc
	crashguard.Go("shutdown.writeShutdownRecords", func() {
		n = logout()
		logShutdown()
		close(done)
	})
	select {
	case <-done:
		if n > 0 {
			logger.Info("Logged out %d active session(s)", n)
		}
	case <-time.After(utmpFlushTimeout):
		logger.Warn("utmp/wtmp shutdown records not written after %v; going on without them", utmpFlushTimeout)
		utmpLeft = append(utmpLeft, func(limit time.Duration) bool {
			select {
			case <-done:
				return true
			case <-time.After(limit):
				return false
			}
		})
	}
}

// rebootDelay is finit-parity for the `reboot-delay = N` global
// option: an operator-configurable pause after the shutdown-hook
// completes but before the kernel reboot syscall fires. Zero
// (default) preserves the existing zero-overhead path.
//
// Use case is embedded — some SoCs / PMICs need a few seconds of
// quiescent bus traffic before a hard reset triggers cleanly, or
// external watchdog hardware wants time to see the "shutdown
// initiated" signal before it takes over.
var rebootDelay time.Duration

// SetRebootDelay tunes the pre-reboot-syscall pause. Clamped to
// [0, 60s] — longer means the shutdown looks like a hang to
// anyone watching, which defeats the point.
func SetRebootDelay(d time.Duration) {
	if d < 0 {
		d = 0
	}
	if d > 60*time.Second {
		d = 60 * time.Second
	}
	rebootDelay = d
}

// sleepFunc is the sleep primitive used between SIGKILL and umount.
// Overridable for tests so unit tests don't have to sleep.
var sleepFunc = time.Sleep

// shutdownHookDirs are systemd's and elogind's system-shutdown
// directories: scripts packages install to run as the very last thing
// before the machine goes down (a firmware flag, an LED, a disk spun
// down), called `script halt|poweroff|reboot|kexec`. Precedence and
// masking as for sleepHookDirs.
var shutdownHookDirs = []string{
	"/etc/elogind/system-shutdown",
	"/etc/systemd/system-shutdown",
	"/usr/libexec/elogind/system-shutdown", // Void's elogind: rootlibexecdir
	"/usr/lib/elogind/system-shutdown",
	"/usr/lib/systemd/system-shutdown",
}

// runShutdownHookDirs runs the system-shutdown scripts; a soft-reboot
// and a container stop are not the machine going down, and run none.
// It reports whether any script ran.
func runShutdownHookDirs(st service.ShutdownType, logger *logging.Logger) bool {
	if _, kernel := KernelShutdownCmd(st); !kernel {
		return false
	}
	scripts := hookDirScripts(shutdownHookDirs)
	runHookDir(scripts, []string{shutdownTypeArg(st)}, EmergencyShutdownTimeout, logger)
	return len(scripts) > 0
}

// shutdownHookPaths is the list of paths to search for a shutdown hook script.
// The first executable hook found is used; the rest are ignored. dinit-compat
// paths trail slinit's own so a slinit-native install always wins, but a
// dinit → slinit migrant with an existing hook keeps it working silently
// (mirrors the /etc/dinit/environment fallback in cmd/slinit/main.go).
// dinit lookup order: /etc/dinit/shutdown-hook, /lib/dinit/shutdown-hook
// (src/shutdown.cc:580-583).
var shutdownHookPaths = []string{
	"/etc/slinit/shutdown-hook",
	"/lib/slinit/shutdown-hook",
	"/etc/dinit/shutdown-hook",
	"/lib/dinit/shutdown-hook",
}

// Mockable syscall functions for testing.
var (
	killFunc = pid1Kill
	// getpidFunc exists so the tests that legitimately exercise the
	// kill(-1) sweep can claim to be PID 1, while every other test —
	// and anything else that is not init — is refused by the guard in
	// KillAllProcesses.
	getpidFunc         = os.Getpid
	syncFunc           = syscall.Sync
	rebootFunc         = syscall.Reboot
	restart2Func       = restart2
	runHookFunc        = runShutdownHook
	logoutAllUsersFunc = utmp.LogoutAllUsers
	logShutdownFunc    = utmp.LogShutdown
)

// beforeSweep runs before all processes are killed.
var beforeSweep = func() {}

// SetBeforeSweep installs the function that keeps slinit from starting
// processes from then on. The stop of the services does the same, but a
// shutdown can come without one (the menu of a failed boot).
func SetBeforeSweep(fn func()) { beforeSweep = fn }

// pid1Kill is kill(2) for PID 1 only: it serves the sweep, in one step
// (pid -1) or process by process. Every caller is PID 1 and says so with
// a check of its own (getpidFunc, which a test may fake); this one asks
// the kernel, so that no test and no stray caller can reach the real
// sweep whatever the seams point at.
func pid1Kill(pid int, sig syscall.Signal) error {
	if os.Getpid() != 1 {
		return syscall.EPERM
	}
	return syscall.Kill(pid, sig)
}

// Sync can hang for good: a dead NFS or CIFS server holds its dirty pages
// for ever. These bound the wait the way systemd's shutdown does
// (sync_with_progress): give up after syncStallChecks intervals in a row
// in which the dirty and writeback totals in /proc/meminfo did not
// shrink, and leave the sync running behind.
var (
	syncCheckInterval = 10 * time.Second
	syncStallChecks   = 3
	meminfoPath       = "/proc/meminfo"
	// syncBlindTimeout is what a sync gets when /proc/meminfo cannot be
	// read and progress cannot be told from a stall. Five minutes: long
	// enough for a slow disk to take what a crash left dirty (minutes
	// at USB-stick speeds), and half the ten the hardware watchdog is
	// left armed for over a shutdown, so a sync that does hang is given
	// up while there is still time to reboot in order.
	syncBlindTimeout = 5 * time.Minute
)

// syncBounded runs syncFunc, returning when it finishes or when it has
// stopped making progress.
// It reports whether the sync finished.
func syncBounded(logger *logging.Logger) bool {
	if syncUntilStalled() {
		return true
	}
	logger.Error("Syncing filesystems: no progress for %v, continuing without it",
		time.Duration(syncStallChecks)*syncCheckInterval)
	return false
}

// syncUntilStalled is syncBounded without the log line, for the crash
// path, which has no logger left to trust.
func syncUntilStalled() bool { return syncUntilStalledStep(nil) }

// syncUntilStalledStep is syncUntilStalled that calls step (if not nil)
// before the wait and after each progress check.
func syncUntilStalledStep(step func()) bool {
	done := make(chan struct{})
	sync := syncFunc
	crashguard.Go("shutdown.syncUntilStalled", func() {
		sync()
		close(done)
	})
	return awaitSync(done, step)
}

// awaitSync waits for a sync running elsewhere (a goroutine, a child
// process) to close done, for as long as it makes progress. It reports
// whether the sync finished. step, if not nil, is called before the
// wait and after each check.
func awaitSync(done <-chan struct{}, step func()) bool {
	prev := uint64(1<<64 - 1)
	var blindSince time.Time
	for stalls := 0; stalls < syncStallChecks; {
		if step != nil {
			step()
		}
		select {
		case <-done:
			return true
		case <-time.After(syncCheckInterval):
		}
		cur, ok := pendingWritebackKB()
		if !ok {
			// Nothing to tell progress by (the crash path can run
			// with no /proc). Not a stall: the sync gets one flat
			// allowance instead.
			if blindSince.IsZero() {
				blindSince = time.Now()
			}
			if time.Since(blindSince) >= syncBlindTimeout {
				return false
			}
			continue
		}
		blindSince = time.Time{}
		if cur < prev {
			stalls = 0
			prev = cur
		} else {
			stalls++
		}
	}
	return false
}

// pendingWritebackKB sums Dirty, Writeback and NFS_Unstable from
// /proc/meminfo: the data a sync still has to write.
func pendingWritebackKB() (uint64, bool) {
	data, err := os.ReadFile(meminfoPath)
	if err != nil {
		return 0, false
	}
	var sum uint64
	found := false
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "Dirty:", "Writeback:", "NFS_Unstable:":
			if v, err := strconv.ParseUint(f[1], 10, 64); err == nil {
				sum += v
				found = true
			}
		}
	}
	return sum, found
}

// Execute performs the full shutdown sequence after all services have stopped.
// It kills remaining processes, runs the shutdown hook (if present), performs
// filesystem cleanup, syncs, and issues the appropriate reboot syscall.
// This function should only be called when running as PID 1.
// It does not return under normal circumstances.
func Execute(shutdownType service.ShutdownType, logger *logging.Logger) {
	NoteShutdown(shutdownType)
	// The hook, the mount table and the final sync need descriptors, and
	// a PID 1 that is being shut down may have run out of them.
	process.ReleaseDescriptorReserve()
	loadRebootParam(shutdownType)
	// KillAllProcesses below will kill(-1, SIGKILL) every non-init process,
	// including any shell that fork/exec'd us. When the session leader dies
	// the kernel delivers SIGHUP to the rest of the session — us included.
	// Go's default action for SIGHUP terminates the process, so without
	// this an interactive `reboot -f` from a user shell dies silently at
	// the SIGKILL sweep and never reaches the reboot syscall. PID 1 has no
	// controlling tty so this is a no-op there; running it unconditionally
	// keeps the two entry paths symmetric.
	holdShutdownSignals()

	logger.Notice("Executing shutdown: %s", shutdownType)

	// NOTE: system-down hooks fire earlier, from cmd/slinit's
	// OnPreShutdown wiring — that's the seam BEFORE
	// eventloop.StopAllServices runs, i.e. when services are truly
	// still up. Placing them here would be misleading: by the time
	// shutdown.Execute is called, the state-machine teardown has
	// already completed and only the reboot(2) syscall remains.

	// Anti-boot-loop floor (systemd v261 MinimumUptimeSec=). When a
	// shutdown fires earlier than the configured floor, sleep the
	// delta before touching processes/filesystems. Keeps a broken
	// start-up unit from immediately re-tripping into the reboot
	// syscall in a tight loop that would burn flash / CI harnesses.
	if minimumUptime > 0 {
		if up, err := uptimeFunc(); err == nil && up < minimumUptime {
			wait := minimumUptime - up
			logger.Notice("Boot-loop guard: uptime %v < minimum %v, delaying shutdown by %v",
				up, minimumUptime, wait)
			sleepFunc(wait)
		}
	}

	// Broadcast a final wall notice to any logged-in users.
	WallShutdownNotice(shutdownType, 0, logger)

	// Mark every active login session as closed in utmp+wtmp so that
	// last(1) shows clean logout boundaries across the reboot. Doing
	// this before KillAllProcesses means the utmp/wtmp files are still
	// on a writable filesystem and no logger has been torn down.
	// Gated by wtmpEnabled (systemd's -d / --no-wtmp on reboot(8)).
	flushQueuedUtmp(logger)
	if wtmpEnabled {
		writeShutdownRecords(logger)
	}

	// Write out what is dirty before the sweep, as systemd's shutdown
	// does: a process with data to fsync then has its grace period for
	// its own, not for what others left in the page cache, before the
	// SIGKILL. And a step after this one that hangs until the hardware
	// watchdog resets the machine no longer costs unwritten data. In a
	// child, as a sync that hangs on a thread would hold up the exec of
	// the fresh image; only slinit itself can be that child.
	if syncEnabled && freshImageAllowed.Load() && !inContainerFunc() {
		SyncInChild(logger)
	}

	// Kill all remaining processes
	KillAllProcesses(logger)

	// Everything logged since the journal daemon stopped — the last
	// services going down, the sweep above — exists only in our ring
	// buffer. Write it out while the filesystems are still read-write.
	writeJournalTail(logger)

	// Persist current time for next boot's clock guard, while the
	// filesystems are still writable: unmountAll ends by remounting /
	// read-only.
	saveClock(logger)

	// Settle pause (s6-linux-init-maker -q): give journals and other
	// flash-backed writers a beat to finish before umountall unwinds
	// the fs. Zero (default) skips the sleep entirely.
	if finalSleep > 0 {
		logger.Info("Settle pause: sleeping %v before umount", finalSleep)
		sleepFunc(finalSleep)
	}

	// An image that holds deleted files (slinit or libc was updated)
	// keeps their filesystem from going read-only; the rest runs from a
	// fresh one then. See freshimage.go.
	continueInFreshImage(shutdownType, logger)

	// A log file open for writing keeps its file system from being
	// unmounted and from going read-only, for the hook's `umount -a -r`
	// as for our own pass. After the fresh image was tried, not before:
	// that one has no log file open (the descriptors are close-on-exec),
	// and this puts the catch-all logger's pipe on the log file's
	// descriptor, with which the stop of that logger before the exec
	// would never see the pipe's end.
	if releaseLogFile != nil {
		releaseLogFile()
	}

	finishShutdown(shutdownType, logger)
}

// finishShutdown is the last part of Execute: the shutdown hook, swapoff
// and the unmounts, the sync and the reboot call. It needs nothing of
// the image that ran the first part but what finalState carries, so a
// fresh image can run it. It does not return.
func finishShutdown(shutdownType service.ShutdownType, logger *logging.Logger) {
	crashguard.TestPoint("shutdown-finish")

	// Run shutdown hook; if it exits 0, it handled umount/swapoff itself
	hookHandledCleanup := runHookFunc(shutdownType, logger)

	// If hook didn't handle cleanup (or wasn't found), do it ourselves
	if !hookHandledCleanup {
		unmountAll(logger) // and swapoff
	}

	// Sync filesystems to minimize data loss. Skipped when the caller
	// asks for a fast exit via systemd's -n / --no-sync.
	synced := false
	if syncEnabled {
		logger.Info("Syncing filesystems...")
		synced = syncBounded(logger)
	} else {
		logger.Info("Skipping filesystem sync (--no-sync)")
	}

	// systemd's and elogind's system-shutdown scripts, at the point
	// systemd-shutdown runs them: everything unmounted or read-only,
	// right before the syscall. systemd syncs once more after them, as
	// a script may have written (a firmware flag, a log on a file system
	// it remounted); not after a sync that hung, which would only hang
	// again.
	if runShutdownHookDirs(shutdownType, logger) && synced {
		syncBounded(logger)
	}

	// finit-parity `reboot-delay = N`: quiescent pause before the
	// reboot syscall for boards whose reset path needs settle time.
	// Fires AFTER services are stopped + hook ran, so a watchdog
	// pet or PMIC signal has a stable environment. Skipped on the
	// force-exit path (ExecuteForce) — an operator asking for -f
	// explicitly opted out of graceful pacing.
	if rebootDelay > 0 {
		logger.Notice("reboot-delay: pausing %v before reboot syscall", rebootDelay)
		sleepFunc(rebootDelay)
	}

	// finit-parity: when slinit.reboot-watchdog is armed on the
	// kernel cmdline (or SetWatchdogReboot toggled the flag), arm the
	// hardware WDT before the reboot(2) syscall so the peripheral
	// resets the board when the syscall path is unreliable. WDT reset
	// is reboot-shaped only (can't power off, halt, softreboot,
	// kexec); other shutdown types fall through to the syscall path
	// untouched.
	if watchdogRebootEnabled && shutdownType == service.ShutdownReboot {
		if err := armWatchdogAndWait(logger); err != nil {
			logger.Error("reboot-watchdog: %v — falling back to reboot(2) syscall", err)
		}
		// Fall through either way — either the WDT fired (we're
		// gone) or it didn't (armWatchdogAndWait returned after the
		// timeout window, or open/ioctl failed). reboot(2) is the
		// safety net so a dead WDT doesn't wedge shutdown forever.
	}
	beforeReboot()
	rebootOrFallBack(shutdownType, logger)

	// If we get here, the reboot syscall failed.
	// PID 1 must never exit, so hold indefinitely.
	holdAfterFailure(logger)
}

// exitFunc is os.Exit. For tests.
var exitFunc = os.Exit

// rebootOrFallBack makes the reboot call for st. It returns only when
// that failed, which it has logged.
//
// A kexec that fails ends in a normal reboot, as systemd's does: an
// operator who asked to reboot did not ask to stop for good. The usual
// reason is that no kernel was loaded (EINVAL), but the kernel refuses
// for others too, a load still in progress among them (EBUSY).
//
// The PID 1 of a container started without the container option may lack
// CAP_SYS_BOOT, as under Docker by default. Its exit is what ends the
// container, as systemd does it; held, the container stayed up with
// nothing in it until the runtime killed it.
func rebootOrFallBack(st service.ShutdownType, logger *logging.Logger) {
	err := rebootSystem(st)
	if err != nil && st == service.ShutdownKexec {
		if errors.Is(err, syscall.EINVAL) {
			logger.Error("kexec reboot: no kernel pre-loaded (use `kexec -l <kernel>` before `slinitctl shutdown kexec`); falling back to normal reboot")
		} else {
			logger.Error("kexec reboot failed: %v; falling back to normal reboot", err)
		}
		err = rebootSystem(service.ShutdownReboot)
	}
	if errors.Is(err, syscall.EPERM) && getpidFunc() == 1 && inContainerFunc() {
		logger.Notice("No permission to reboot in this container; exiting, which stops it")
		beforeReboot()
		exitFunc(0)
	}
	if err != nil {
		logger.Error("Reboot syscall failed: %v", err)
	}
}

// holdAfterFailure is the end of a shutdown whose reboot call failed.
// Ctrl+Alt+Del goes back to the kernel: everything is down and nothing
// reads the signal it was turned into, so the key did nothing and only
// the power button was left.
func holdAfterFailure(logger *logging.Logger) {
	logger.Error("Shutdown failed, holding indefinitely (Ctrl+Alt+Del resets the machine)")
	_ = rebootFunc(syscall.LINUX_REBOOT_CMD_CAD_ON)
	InfiniteHold()
}

// heldSignals receives the SIGHUP, SIGTERM and SIGINT the shutdown paths
// keep from ending the process; never read (a full channel drops).
var heldSignals = make(chan os.Signal, 1)

// holdShutdownSignals keeps SIGHUP, SIGTERM and SIGINT from ending the
// process carrying out a shutdown, and ignores SIGPIPE.
//
// The three are caught, not ignored: SIG_IGN survives execve, and the
// shutdown hook and the system-shutdown scripts started after this
// began with them ignored - a script cannot trap a signal ignored on
// entry, and `timeout cmd` in a hook could not stop cmd with its
// SIGTERM, holding the shutdown for good. A caught signal is reset to
// the default at exec, as systemd resets every signal for its
// system-shutdown scripts.
func holdShutdownSignals() {
	signal.Notify(heldSignals, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	signal.Ignore(syscall.SIGPIPE)
}

// ExecuteForce performs the minimal "get out now" shutdown path used by
// systemd's reboot -f: utmp shutdown record, filesystem sync, and the
// kernel reboot syscall. Services are NOT stopped and filesystems are
// NOT unmounted — this matches reboot(8)'s documented contract:
// "In most cases, filesystems are not properly unmounted before shutdown."
//
// Deliberate omissions vs. Execute (verified against systemd's
// systemctl-compat-halt.c halt_main → halt_now):
//   - no wall broadcast (systemd only walls via the logind path, which
//     -f skips entirely);
//   - no kill(-1); the reboot syscall is what stops everything;
//   - no umount / swapoff / shutdown-hook.
//
// Callers: `/sbin/reboot -f`, `slinit-shutdown -f`, which exit 1 when it
// returns: outside PID 1 it does return if the syscall fails. PID 1's own shutdown
// flow uses Execute instead, which stops services and unmounts before
// the reboot syscall.
func ExecuteForce(shutdownType service.ShutdownType, logger *logging.Logger) {
	NoteShutdown(shutdownType)
	process.ReleaseDescriptorReserve()
	loadRebootParam(shutdownType)
	// Insurance against a session-leader SIGHUP if the caller ever ends
	// up in a killed pgroup — cheap, harmless on PID 1.
	holdShutdownSignals()

	logger.Notice("Forced shutdown: %s (filesystems not unmounted)", shutdownType)
	// Say so when the kernel has no such operation: it will be halted
	// instead, and an operator who asked for a soft-reboot deserves to
	// read why the machine went away.
	if _, kernel := KernelShutdownCmd(shutdownType); !kernel {
		logger.Error("%s is not a kernel operation; halting instead", shutdownType)
	}

	// utmp/wtmp shutdown record (respects --no-wtmp via SetWtmpEnabled).
	// systemd only writes when its own systemd-update-utmp is absent;
	// slinit has no such helper, so we always write unless -d.
	flushQueuedUtmp(logger)
	if wtmpEnabled {
		writeShutdownRecords(logger)
	}

	// Persist the clock timestamp — the file is small and the write is
	// cheap; skipping it would cost the next boot a false-positive on
	// the clock regression guard.
	saveClock(logger)

	// Sync unless -n / --no-sync. systemd's `reboot -ff` (double force)
	// skips sync — same effect here via `reboot -f -n`.
	if syncEnabled {
		logger.Info("Syncing filesystems...")
		syncBounded(logger)
	} else {
		logger.Info("Skipping filesystem sync (--no-sync)")
	}

	// Re-enable Ctrl+Alt+Del so if the reboot syscall itself somehow
	// fails, the operator still has a kernel-level escape hatch. systemd
	// does the same in halt_now(). Errors are non-fatal.
	_ = rebootFunc(syscall.LINUX_REBOOT_CMD_CAD_ON)

	beforeReboot()
	rebootOrFallBack(shutdownType, logger)
	logger.Error("Forced shutdown syscall returned unexpectedly")
	// PID 1 must not exit. `reboot -f` and `slinit-shutdown -f` run this
	// in a process of their own and exit 1 when it returns; held, a
	// refused syscall (no CAP_SYS_BOOT) parked the command for good.
	if getpidFunc() != 1 {
		return
	}
	InfiniteHold()
}

// ExecuteImmediate is the shortest path there is: the reboot syscall,
// and nothing before it.
//
// Compared with ExecuteForce, which is already the `reboot -f` path, it
// also drops the filesystem sync, the utmp/wtmp shutdown record and the
// clock timestamp. That leaves no step between the operator's request
// and the kernel, which is the point — and the danger: anything a
// process has written but the kernel has not flushed is lost, and the
// next boot sees an unclean filesystem. systemd's equivalent is
// `reboot -ff`.
//
// Caller: `slinitctl shutdown <type> --superfast`.
func ExecuteImmediate(shutdownType service.ShutdownType, logger *logging.Logger) {
	loadRebootParam(shutdownType)
	holdShutdownSignals()

	// One line, because an operator reading the console afterwards
	// should know the filesystems were never synced.
	logger.Notice("Immediate shutdown: %s (no sync, no unmount — unwritten data is lost)", shutdownType)
	// Say so when the kernel has no such operation: it will be halted
	// instead, and an operator who asked for a soft-reboot deserves to
	// read why the machine went away.
	if _, kernel := KernelShutdownCmd(shutdownType); !kernel {
		logger.Error("%s is not a kernel operation; halting instead", shutdownType)
	}

	rebootOrFallBack(shutdownType, logger)
	logger.Error("Immediate shutdown syscall returned unexpectedly")
	holdAfterFailure(logger)
}

// KillAllProcesses sends SIGTERM to all processes, waits for the configured
// grace period, then sends SIGKILL. This mirrors dinit's process cleanup in
// shutdown.cc. The storage daemons of the root file system are left running
// (internal/killsweep).
//
// The function of SetBeforeSweep comes first, so that slinit starts nothing
// in place of what is killed.
func KillAllProcesses(logger *logging.Logger) {
	// kill(-1, ...) signals every process the caller may signal. From
	// PID 1 that is the system, which is the intent; from anything else
	// it is the user's whole session, which never is.
	//
	// This guard is not defensive decoration. Adding the sweep to the
	// soft-reboot path made five existing tests — which call SoftReboot
	// and do not replace killFunc — send SIGTERM and then SIGKILL to
	// everything the developer running `go test` owned. A function
	// whose only correct caller is PID 1 should say so itself rather
	// than rely on every caller and every test knowing.
	if pid := getpidFunc(); pid != 1 {
		logger.Debug("KillAllProcesses: not PID 1 (pid %d) — refusing kill(-1)", pid)
		return
	}

	beforeSweep()

	grace := killGracePeriod

	logger.Info("Sending SIGTERM to all processes (grace %v)...", grace)
	started := sweep().Started()
	sweep().Signal(syscall.SIGTERM, logger)
	sweep().Wake(logger)

	// The hangup that ends an interactive shell ends the programs started
	// from it as well, so those that save on SIGTERM go first; but half of
	// the grace is the shell's, to write its history.
	hungUp, again := false, time.Duration(0)
	waitForExit(grace, func(left time.Duration) {
		switch {
		case !hungUp && (left <= grace/2 || !sweep().Saving(started)):
			hungUp, again = true, left-hangUpAgainAfter
			sweep().HangUp(started, logger)
		case hungUp && again > 0 && left <= again:
			again = 0
			sweep().HangUpAgain(logger)
		}
	})

	logger.Info("Sending SIGKILL to remaining processes...")
	sweep().Signal(syscall.SIGKILL, logger)

	// SIGKILL is not instant, and nothing else reaps any more: the event
	// loop that did has returned. Without this the shutdown hook was
	// started next to the dying, and every one of them stayed a zombie
	// holding a task slot until the reboot. Under a task limit (a fork
	// bomb, a pids cgroup) the hook's own fork then failed with EAGAIN and
	// the hook never ran. dinit's PID 1 goes on reaping while its shutdown
	// runs; systemd's shutdown waits for and reaps the killed processes.
	waitForExit(grace, nil)
}

// hangUpAgainAfter is how long after the hangup a shell that has missed it
// gets another.
var hangUpAgainAfter = time.Second

// killPollInterval is how often waitForExit looks for survivors.
var killPollInterval = 50 * time.Millisecond

// survivorsFunc reports whether a process is left to wait for.
var survivorsFunc = userProcessesLeft

// waitForExit waits up to grace for every process to be gone. The grace is the
// most a process gets to finish, not a delay: a fixed sleep made every reboot,
// poweroff and soft reboot take three seconds with nothing left to wait for.
// each, if set, is called at every look, at least once, with what is left
// of the grace.
func waitForExit(grace time.Duration, each func(left time.Duration)) {
	defer reapFunc()
	deadline := time.Now().Add(grace)
	for {
		left := time.Until(deadline)
		if each != nil {
			each(left)
		}
		if left <= 0 {
			return
		}
		reapFunc()
		if !survivorsFunc() {
			return
		}
		time.Sleep(killPollInterval)
	}
}

// reapFunc collects the children that have exited.
var reapFunc = reapExited

// reapExited reaps every exited child, as the event loop's SIGCHLD
// handler did while it ran. A child someone still waits for is routed
// to them. Only PID 1 reaps: from a test binary Wait4(-1) would take
// other tests' children.
func reapExited() {
	if os.Getpid() != 1 {
		return
	}
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if pid <= 0 || err != nil {
			return
		}
		process.DefaultExitRouter.Route(pid, ws)
	}
}

// userProcessesLeft looks in /proc, as kill(-1, 0) cannot answer: it counts
// kernel threads, so it never reports ESRCH on a running kernel. When /proc
// cannot be read or does not show us, the answer is yes, which keeps the whole
// grace: a process cut short is worse than a slow shutdown.
func userProcessesLeft() bool {
	pids, _, ok := sweep().Processes()
	return !ok || len(pids) > 0
}

// rebootArgument is the argument a reboot passes to the kernel
// (SetRebootArgument), empty for a plain reboot.
var rebootArgument atomic.Pointer[string]

// SetRebootArgument sets the argument the next reboot hands the kernel
// through LINUX_REBOOT_CMD_RESTART2, as systemd's RebootArgument= does:
// the boot loader or firmware reads it (a recovery mode, a slot to boot).
// It comes from the failure-action or success-action of a service with
// reboot-argument set; "" clears it.
func SetRebootArgument(arg string) { rebootArgument.Store(&arg) }

// rebootParamPath is where systemd keeps a reboot argument asked for
// from outside PID 1: login1's SetRebootParameter and `systemctl reboot
// ARG` write it, systemd-shutdown reads it. A var for the tests.
var rebootParamPath = "/run/systemd/reboot-param"

// loadRebootParam takes the argument from rebootParamPath for a reboot
// when no service action set one, which wins as the more specific
// request. Read at the start of the shutdown, before /run is unmounted,
// and consumed: the file is removed, so a parameter asked for once does
// not ride along with every later reboot — /run survives a soft-reboot,
// and a plain `reboot` days later must not boot into "recovery".
func loadRebootParam(st service.ShutdownType) {
	// A kexec is read too: one the kernel refuses ends in a reboot (see
	// rebootOrFallBack), which carries the parameter as systemd's does.
	if st != service.ShutdownReboot && st != service.ShutdownKexec {
		return
	}
	b, err := statefile.Read(rebootParamPath, 4096) // a FIFO there must not hold the shutdown
	if err != nil {
		return
	}
	_ = os.Remove(rebootParamPath)
	if rebootArg() != "" {
		return
	}
	// The first line, as systemd reads it (read_one_line_file).
	line, _, _ := strings.Cut(string(b), "\n")
	if arg := strings.TrimSpace(line); arg != "" {
		SetRebootArgument(arg)
	}
}

func rebootArg() string {
	if p := rebootArgument.Load(); p != nil {
		return *p
	}
	return ""
}

// restart2 is reboot(2) with LINUX_REBOOT_CMD_RESTART2 and arg, which
// syscall.Reboot cannot pass.
func restart2(arg string) error {
	b, err := unix.BytePtrFromString(arg)
	if err != nil {
		return err
	}
	_, _, errno := unix.Syscall6(unix.SYS_REBOOT, unix.LINUX_REBOOT_MAGIC1, unix.LINUX_REBOOT_MAGIC2,
		unix.LINUX_REBOOT_CMD_RESTART2, uintptr(unsafe.Pointer(b)), 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// rebootSystem maps a ShutdownType to the appropriate Linux reboot command
// and issues the syscall. A reboot with an argument set goes through
// RESTART2; a kernel that refuses it (an architecture or firmware without
// support) still gets the plain reboot the operator asked for.
func rebootSystem(shutdownType service.ShutdownType) error {
	cmd, _ := KernelShutdownCmd(shutdownType)
	if arg := rebootArg(); shutdownType == service.ShutdownReboot && arg != "" {
		if err := restart2Func(arg); err == nil {
			return nil
		}
	}
	return rebootFunc(cmd)
}

// KernelShutdownCmd maps a shutdown type to the reboot(2) command that
// performs it, and reports whether the kernel performs it at all.
//
// It does not for every type: a soft-reboot re-executes slinit in place
// and ShutdownRemain keeps the machine up, both entirely in userspace.
// Handing one of those to reboot(2) used to halt the machine, because
// the mapping quietly fell through to HALT — `slinitctl shutdown
// softreboot --fast` printed "reboot: System halted" and the box was
// gone. Callers that can avoid the syscall should ask first; the halt
// stays as the last resort for a caller already committed to it.
func KernelShutdownCmd(shutdownType service.ShutdownType) (cmd int, kernel bool) {
	switch shutdownType {
	case service.ShutdownHalt:
		return syscall.LINUX_REBOOT_CMD_HALT, true
	case service.ShutdownPoweroff:
		return syscall.LINUX_REBOOT_CMD_POWER_OFF, true
	case service.ShutdownReboot:
		return syscall.LINUX_REBOOT_CMD_RESTART, true
	case service.ShutdownKexec:
		// LINUX_REBOOT_CMD_KEXEC: reboot using a previously loaded kexec kernel.
		// The constant 0x45584543 is defined in linux/reboot.h but not in Go's syscall package.
		return 0x45584543, true
	default:
		return syscall.LINUX_REBOOT_CMD_HALT, false
	}
}

// InfiniteHold blocks the calling goroutine forever.
// PID 1 must never exit; this is used as a last resort when the
// reboot syscall fails or when ShutdownRemain is requested.
func InfiniteHold() {
	select {}
}

// shutdownTypeArg returns the string argument passed to the shutdown hook
// script, matching dinit's convention.
func shutdownTypeArg(st service.ShutdownType) string {
	switch st {
	case service.ShutdownReboot:
		return "reboot"
	case service.ShutdownHalt:
		return "halt"
	case service.ShutdownPoweroff:
		return "poweroff"
	case service.ShutdownSoftReboot:
		return "soft"
	case service.ShutdownKexec:
		return "kexec"
	default:
		return "halt"
	}
}

// runShutdownHook searches for and executes a shutdown hook script.
// The hook receives the shutdown type as its first argument.
// Returns true if the hook was found, executed, and exited with status 0
// (meaning the hook handled umount/swapoff itself).
// Returns false if no hook was found, it failed to execute, or exited non-zero.
func runShutdownHook(shutdownType service.ShutdownType, logger *logging.Logger) bool {
	// Find the first executable hook
	var hookPath string
	for _, path := range shutdownHookPaths {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		// Check if it's a regular file and executable (any execute bit)
		if !info.Mode().IsRegular() {
			continue
		}
		if info.Mode().Perm()&0111 == 0 {
			logger.Debug("Shutdown hook %s exists but is not executable", path)
			continue
		}
		hookPath = path
		break
	}

	if hookPath == "" {
		logger.Debug("No shutdown hook found")
		return false
	}

	arg := shutdownTypeArg(shutdownType)
	logger.Notice("Running shutdown hook: %s %s", hookPath, arg)

	// Wait for the hook to exit, not for its output pipe: without
	// WaitDelay, Wait blocks until EOF, so a hook that started anything
	// in the background wedged shutdown for good. The hook itself is
	// given as long as it takes, as dinit gives it — it may be an fsck
	// or a backup, and killing it mid-write is the worse failure.
	cmd := exec.Command(hookPath, arg)
	ownProcessGroup(cmd)
	cmd.WaitDelay = 2 * time.Second
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output

	err := process.RunAdhoc(cmd)
	if errors.Is(err, exec.ErrWaitDelay) {
		// The hook itself exited 0; only its output pipe outlived it.
		logger.Warn("Shutdown hook left a process holding its output open")
		err = nil
	}

	// Log any output from the hook
	if output.Len() > 0 {
		for _, line := range bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n")) {
			if len(line) > 0 {
				logger.Info("shutdown-hook: %s", string(line))
			}
		}
	}

	if err != nil {
		logger.Error("Shutdown hook failed: %v", err)
		return false
	}

	logger.Notice("Shutdown hook completed successfully (cleanup handled by hook)")
	return true
}

// readUptime returns the system uptime by reading /proc/uptime (first
// field, seconds since boot as a float). Returns an error on any read
// or parse failure — the caller treats that as "unknown, skip guard".
func readUptime() (time.Duration, error) {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, err
	}
	first, _, ok := strings.Cut(strings.TrimSpace(string(data)), " ")
	if !ok {
		first = strings.TrimSpace(string(data))
	}
	secs, err := strconv.ParseFloat(first, 64)
	if err != nil {
		return 0, err
	}
	return time.Duration(secs * float64(time.Second)), nil
}
