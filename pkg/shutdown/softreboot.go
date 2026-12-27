package shutdown

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
	"github.com/sunlightlinux/slinit/pkg/snapshot"
)

// Mockable exec function for testing.
var execFunc = syscall.Exec

// knowsStoredFDs is process.KnowsStoredFDs. For tests.
var knowsStoredFDs = process.KnowsStoredFDs

// catchAllStopTimeout bounds the wait for the catch-all logger's last lines
// before the exec: a little more than the five seconds it gives a slow
// console itself.
var catchAllStopTimeout = 7 * time.Second

// statFunc is a mockable os.Stat for testing the snapshot-detection branch.
var statFunc = os.Stat

// errLateWrite is why a soft reboot becomes a full one (lateWriteStuck).
var errLateWrite = errors.New("a write or a close that does not end would hold up the exec")

// SoftReboot performs a soft reboot by re-executing slinit with the same
// arguments. This restarts the init system without rebooting the kernel.
//
// The sequence is:
//  1. Resolve exec path while /proc is still mounted
//  2. Run shutdown hook (if any) — hook may do its own cleanup
//  3. Kill what is left, write the last of the journal, sync filesystems
//  4. Drain the catch-all and put fd 1/2 back on the console
//  5. Re-exec slinit with original arguments (plus a --restore-from-snapshot
//     pointer if the event loop dropped a snapshot)
//
// Unlike a hard reboot/halt, soft reboot does NOT unmount filesystems or kill
// all processes. Filesystems must remain mounted and writable so the new slinit
// instance can create its control socket and load services normally.
//
// cal is the outgoing instance's catch-all logger, or nil when it was never
// started (-B, or a start failure). See step 4 below for why it matters.
//
// If the exec fails, an error is returned and the caller should fall back
// to a hard reboot.
func SoftReboot(logger *logging.Logger, cal *logging.CatchAllLogger) error {
	logger.Notice("Performing soft reboot...")
	process.ReleaseDescriptorReserve()

	// Resolve the executable path NOW, before services stop and /proc
	// may become unavailable. As PID 1, /proc may not be mounted at
	// package init time, so we resolve here while it's still available.
	execPath, err := os.Executable()
	if err != nil {
		// Fallback: os.Args[0] — the kernel always passes the absolute
		// path when launching PID 1.
		execPath = os.Args[0]
		logger.Debug("os.Executable() failed (%v), using os.Args[0]=%s", err, execPath)
	}

	// Run shutdown hook if configured. For soft reboot we do NOT unmount
	// filesystems ourselves — keeping them mounted and writable is required
	// so the re-exec'd slinit can create its control socket.
	runHookFunc(service.ShutdownSoftReboot, logger)

	// Sweep whatever is still running, the same way a hard shutdown
	// does — and this is the point of the whole function, not tidiness.
	//
	// A soft reboot keeps the kernel and the mounts; nothing kills the
	// old userspace for us. Every service has been stopped by now, but
	// "stopped" means the signal was sent, not that the process has
	// finished dying, and an impatient shutdown (`now`, `--fast`,
	// `--superfast`) deliberately does not wait. Anything still alive
	// when execFunc fires survives into the next generation, where the
	// new PID 1 does not know about it, cannot supervise it, and still
	// has to live with whatever it holds.
	//
	// That is how nginx broke the following boot in the demo VM:
	// `nginx -s quit` lost the race to an impatient shutdown, the
	// daemon group was signalled but not waited for, and a surviving
	// process kept port 80 — so the next generation's nginx exited 1
	// with "launcher exited with code 1". Sporadic, because it is a
	// race against the re-exec.
	//
	// The hard-shutdown path has always called this; the soft-reboot
	// path never did. systemd's soft-reboot kills everything too: the
	// only things meant to cross the boundary are handed over
	// explicitly, like the fd store, or left on a filesystem, like the
	// snapshot below.
	// The main log reaches syslog through a queue; flush it while the
	// syslog daemon is still alive — the sweep below kills it, and the
	// exec would drop whatever is left. Bounded; a no-op without syslog.
	logger.CloseSyslog()

	// The exec would drop the utmp clears still queued for the services
	// just stopped, leaving their entries behind in the next generation.
	flushQueuedUtmp(logger)
	// The sweep ends every login, and the next generation writes a boot
	// record to wtmp. Without these before it, last(1) shows the
	// sessions as ended by a crash.
	if wtmpEnabled {
		writeShutdownRecords(logger)
	}
	KillAllProcesses(logger)
	settleUtmpWrites(logger)
	if lateWriteStuck.Load() {
		return errLateWrite // a sync now would only wait for that disk
	}

	// What is dirty goes out first, for as long as that makes progress:
	// the journal's tail below is synced within a fixed time, and that of
	// a slow disk with gigabytes to write would pass with the data of
	// others. See SyncInChild for why in a child.
	SyncInChild(logger)

	// After that sync: with the disk's queue written out, a small write
	// that still does not end is on a disk that does not answer.
	settleStateWrites(logger)
	if lateWriteStuck.Load() {
		return errLateWrite
	}

	// What was logged since the journal daemon stopped is only in this
	// image's ring buffer, which goes with it at the exec.
	writeJournalTail(logger)
	if lateWriteStuck.Load() {
		// The exec would wait for that thread, for good if the file
		// system does not come back. A reboot waits for nothing.
		return errLateWrite
	}

	// Sync filesystems to flush any pending writes before re-exec, the
	// journal's tail and what the sweep left among them. In a
	// child process: a sync that hangs on a thread of this one would
	// hang the exec below with it (see SyncInChild).
	SyncInChild(logger)
	// Once more, for one a control connection has begun since. And what
	// the exec would close is closed before it.
	settleStateWrites(logger)
	carried := carryFDs()
	defer func() { carried.Close() }() // no exec: a full reboot follows, with children of its own
	if carried != nil && !takesStoredFDs(execPath, logger) {
		if lateWriteStuck.Load() {
			return errLateWrite // the exec would wait for that read
		}
		logger.Warn("%s is a slinit before 4.25.0: the descriptors that services have stored are not passed on", execPath)
		carried.Close()
		carried = nil
	}
	beforeExec()
	settleCloses(logger)
	if lateWriteStuck.Load() {
		return errLateWrite
	}

	// If a soft-reboot snapshot was written (by eventloop.OnPreShutdown),
	// hand it to the new slinit binary via --restore-from-snapshot. This
	// is what makes manual activations / pins / triggers / global env
	// survive the in-place exec.
	argv := softRebootArgv(dropFdFlags(os.Args), snapshot.SoftRebootPath)

	logger.Notice("Re-executing %s", execPath)

	// Hand the next generation a console on fd 1/2, not this generation's
	// catch-all pipe. Those fds survive execve, and the pipe's reader (our
	// drain goroutine) does not, so without this the new slinit inherits a
	// write end nobody reads. cmd/slinit already repairs the fds by opening
	// /dev/console before StartCatchAll, but it does so too late for
	// isTerminal(1), which is sampled at the top of main: the new instance
	// concludes it is not on a terminal and silently drops the boot
	// console's ANSI colour and the clear-line that separates the boot
	// cascade from the [STOPPD] teardown. Observed as a missing blank line
	// after "Shutting down slinit (...)" in a soft-rebooted generation.
	//
	// It also drains the pipe, so the last lines of this generation reach
	// the log file instead of dying with the process image.
	//
	// The last thing before the exec, and bounded. The stop waits for the
	// pipe's end, which every process that inherited stdout holds back:
	// made before the sweep, a service an impatient shutdown had not
	// waited for, or a daemon that had left its service, kept the soft
	// reboot waiting for ever. And what is logged after it goes straight
	// to the console, where a write to one that has stopped (Ctrl-S, XOFF
	// on a serial line) does not return.
	cal.StopWithin(catchAllStopTimeout)
	// Should the exec fail, the caller logs that and reboots.
	logger.GuardConsole(stderrPath)

	if carried != nil {
		if lockForks() {
			executed, err := execCarrying(execPath, argv, carried)
			if executed {
				return err
			}
			logger.Error("Stored descriptors for after the soft reboot: %v, going on without them", err)
		} else {
			logger.Error("Stored descriptors for after the soft reboot: a child process has been starting for %v, going on without them", forkLockWait)
		}
		// Before the exec closes them itself, which may take for ever.
		carried.Close()
		settleCloses(logger)
		if lateWriteStuck.Load() {
			return errLateWrite
		}
	}

	// Re-exec slinit with the same arguments and environment.
	// syscall.Exec replaces the current process image entirely.
	// If successful, this function never returns.
	return execFunc(execPath, argv, os.Environ())
}

// knowsStoredFDsWait is more than process.KnowsStoredFDs takes on a disk that
// is only slow. A var for tests.
var knowsStoredFDsWait = 15 * time.Second

// takesStoredFDs is knowsStoredFDs for a disk that may not answer: past the
// limit its read is left behind, and lateWriteStuck set, as an exec would wait
// for that thread.
func takesStoredFDs(path string, logger *logging.Logger) bool {
	knows := knowsStoredFDs
	answer := make(chan bool, 1)
	crashguard.Go("shutdown.takesStoredFDs", func() { answer <- knows(path) })
	timer := time.NewTimer(knowsStoredFDsWait)
	defer timer.Stop()
	select {
	case yes := <-answer:
		return yes
	case <-timer.C:
		lateWriteStuck.Store(true)
		logger.Error("Reading %s: not done after %v, going on without it", path, knowsStoredFDsWait)
		return false
	}
}

// execCarrying executes path with the descriptors of carried open. It returns
// only when the exec failed, or with false when it was not tried. The caller
// has locked the forks (lockForks). They are free again on every way out, a
// panic as well: the reboot after it starts children.
func execCarrying(path string, argv []string, carried *process.Carried) (executed bool, err error) {
	defer syscall.ForkLock.RUnlock()
	defer func() { _ = carried.Inherit(false) }()
	if err := carried.Inherit(true); err != nil {
		return false, err
	}
	argv = injectFlag(argv, "--"+process.StoredFDsOption+"=", strconv.Itoa(carried.List()))
	return true, execFunc(path, argv, os.Environ())
}

// forkLockWait is what a fork under way gets to end before the exec. A var
// for tests.
var forkLockWait = 2 * time.Second

// lockForks keeps this process from starting a child until
// syscall.ForkLock.RUnlock, and reports whether it could. A fork holds the
// lock, and one that hangs would hold up the soft reboot for good. The
// descriptors are then not passed on: a service that opens its socket again
// refuses clients for a moment, a stranger that has inherited it keeps the
// service from starting.
func lockForks() bool {
	for end := time.Now().Add(forkLockWait); !syscall.ForkLock.TryRLock(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			return false
		}
	}
	return true
}

// softRebootArgv returns args extended with the flags the new slinit
// needs to consume a snapshot left behind by the outgoing instance:
//
//   - --restore-from-snapshot=<path> tells the new daemon what to read.
//   - --run-mode=keep is mandatory: the snapshot lives on /run/, and
//     the default `mount` mode would stack a fresh tmpfs over /run,
//     hiding the file before the daemon ever opens it. Found in
//     practice during the first soft-reboot demo — without this the
//     restore silently no-ops with "No snapshot at /run/...".
//
// Both flags are idempotent: if the operator (or a previous chained
// soft-reboot) already passed them, the values are rewritten in place
// rather than appended a second time, which would confuse flag.Parse.
//
// If no snapshot file is present at path, args is returned unchanged —
// a soft-reboot triggered before any state was captured falls back to
// a clean boot, which is the right default.
func softRebootArgv(args []string, path string) []string {
	if path == "" {
		return args
	}
	if _, err := statFunc(path); err != nil {
		return args
	}
	return injectFlag(injectFlag(args, "--restore-from-snapshot=", path),
		"--run-mode=", "keep")
}

// injectFlag rewrites or appends `<prefix><value>` in args. Used by
// softRebootArgv to set both --restore-from-snapshot and --run-mode
// without duplicating either when chained.
// injectFlag puts prefix+value immediately after argv[0], dropping any
// stale copy of the same flag from anywhere in the list.
//
// Position 1 is the whole point. This used to append, and appending is
// broken on any real installation: the kernel hands init its own
// command-line words as POSITIONAL arguments, so argv looks like
//
//	slinit slinit.debug quiet loglevel=3 fbcon=nodefer --restore-from-snapshot=… --run-mode=keep
//
// and Go's flag package stops parsing at the first non-flag argument.
// Both injected flags landed in flag.Args() and were never seen.
// Measured: with that argv, restore-from-snapshot parses as "" and
// run-mode as the default "mount". So every soft reboot silently lost
// the operator intent the snapshot exists to carry — global env, manual
// activations, pins, triggers — and also ignored --run-mode=keep, which
// made slinit re-stage /run and stack a fresh tmpfs per generation.
// None of it logged, because the code that would log was never reached.
//
// It survived because the demo VM invokes slinit with no positional
// arguments, so the only environment the mechanism was exercised in was
// the only one where the bug could not appear.
//
// Not "before the first positional": an argument that does not start
// with '-' may be the VALUE of a preceding flag (`-log-level info`), and
// inserting ahead of it would hand that flag the wrong value. Index 1 is
// always ahead of every positional and never splits a flag from its
// value.
//
// A stale copy is dropped rather than replaced in place, because a
// second soft reboot inherits the previous generation's argv: replacing
// in position would leave the flag exactly where it cannot be parsed.
func injectFlag(args []string, prefix, value string) []string {
	if len(args) == 0 {
		return []string{prefix + value}
	}
	// A copy left behind comes after ours and wins.
	rest := dropFlag(args, strings.TrimSuffix(strings.TrimLeft(prefix, "-"), "="))[1:]
	out := make([]string, 0, len(rest)+2)
	out = append(out, args[0], prefix+value)
	return append(out, rest...)
}

// dropFdFlags takes out the options that name a descriptor slinit was
// started with, --ready-fd, --wait-fd and --stored-fds. All are closed by the time of
// a soft reboot, and the number is by then one the new image has given
// to something of its own, the Go runtime's epoll descriptor for one:
// the socket path was written to that, and it was closed.
func dropFdFlags(args []string) []string {
	for _, name := range []string{"F", "ready-fd", "W", "wait-fd", process.StoredFDsOption} {
		args = dropFlag(args, name)
	}
	return args
}

// dropFlag returns args without the option name and its value, in every
// spelling slinit accepts: one dash or two, the value after '=' or as
// the next word. args[0] stays.
func dropFlag(args []string, name string) []string {
	if len(args) == 0 {
		return args
	}
	out := make([]string, 0, len(args))
	out = append(out, args[0])
	rest := args[1:]
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if a == "-"+name || a == "--"+name {
			i++ // and its value
			continue
		}
		if strings.HasPrefix(a, "-"+name+"=") || strings.HasPrefix(a, "--"+name+"=") {
			continue
		}
		out = append(out, a)
	}
	return out
}
