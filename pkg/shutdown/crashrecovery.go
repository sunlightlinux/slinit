package shutdown

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/bootmode"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
	"github.com/sunlightlinux/slinit/pkg/watchdog"
	"golang.org/x/sys/unix"
)

// CrashPauseFn, when non-nil, is called with `true` on entry to the
// crash path as PID 1 (and again by spawnCrashShell
// before SIGHUP + sulogin drop), and left set — the reboot syscall
// terminates the whole process, so unpausing after the shell exits
// is moot. Wired by main.go to serviceSet.SetCrashPause so a
// restart=yes tty svc cannot respawn its shell while sulogin holds
// /dev/console (would deadlock the operator with two readers
// competing for keystrokes — seen live in QEMU).
//
// Package-level variable rather than a param on CrashRecovery
// because CrashRecovery is registered via `defer` at main() entry,
// long before ServiceSet exists; a variable let main.go poke the
// wiring later. Nil-safe: production builds that don't wire it
// simply skip the pause step (with the two-shell race still
// possible in the post-boot panic path — the goroutine-panic
// wrappers cover most cases before this ever runs).
var CrashPauseFn func(paused bool)

// CrashRecovery is a deferred function that catches panics in the main
// goroutine and performs emergency cleanup. When running as PID 1, a panic
// would leave the system without an init process and hang forever. This
// safety net (inspired by s6-linux-init's "crash script") ensures that:
//   - Bare metal / PID 1: log to /dev/console → kill all → sync → reboot
//   - Container mode: log to stderr → exit(111)
//
// Usage: defer shutdown.CrashRecovery(isPID1, containerMode)
func CrashRecovery(isPID1, containerMode bool) {
	r := recover()
	if r == nil {
		return
	}
	crashed(isPID1, containerMode, fmt.Sprintf("slinit: FATAL PANIC: %v\n", r), "")
}

// GoroutineCrashed is CrashRecovery for a panic on a goroutine other
// than main, where a deferred call of main's sees nothing: the handler
// cmd/slinit gives internal/crash as PID 1. name says which goroutine
// and stack is where it panicked; both go where the panic message goes,
// since after the reboot (or the container's exit) nothing else will
// say. It does not return.
func GoroutineCrashed(isPID1, containerMode bool, name string, value any, stack []byte) {
	crashed(isPID1, containerMode,
		fmt.Sprintf("slinit: FATAL PANIC in %s: %v\n", name, value),
		string(bytes.TrimRight(stack, "\n"))+"\n")
	// crashed returns nowhere as PID 1 or in a container; anything else
	// has no handler installed. Should that change: never return.
	os.Exit(111)
}

// shutdownNoted is the shutdown under way, as a service.ShutdownType.
var shutdownNoted atomic.Int32

// NoteShutdown records that a shutdown of type st has begun. A crash
// from then on ends the way that shutdown would have: a machine being
// powered off or halted must not come back up because slinit panicked
// on the way down. Called when the services begin to stop, and by
// Execute.
func NoteShutdown(st service.ShutdownType) { shutdownNoted.Store(int32(st)) }

// crashRebootCmd is how the crash path ends: the power-off or halt
// already under way, else a reboot. Not a kexec and not a soft reboot,
// which would be this slinit again.
func crashRebootCmd() int {
	switch service.ShutdownType(shutdownNoted.Load()) {
	case service.ShutdownPoweroff:
		return syscall.LINUX_REBOOT_CMD_POWER_OFF
	case service.ShutdownHalt:
		return syscall.LINUX_REBOOT_CMD_HALT
	}
	return syscall.LINUX_REBOOT_CMD_RESTART
}

// CrashFlush, when non-nil, is called before a crash that ends in an
// exit writes its message: cmd/slinit stops the catch-all logger with
// it, bounded, which puts fd 2 back on the standard error slinit was
// started with and drains what was written before the crash. Without
// that the message went into the logger's pipe and the exit came before
// anything read it: a container gone with status 111 and not a byte in
// the runtime's log.
var CrashFlush func()

// crashExit ends a crash where there is nothing to reboot: the message
// on standard error, exit status 111.
func crashExit(msg string) {
	if CrashFlush != nil {
		CrashFlush()
	}
	// fd 2 itself: os.Stderr is replaced when the logger stops.
	for b := []byte(msg); len(b) > 0; {
		n, err := syscall.Write(2, b)
		if err != nil && err != syscall.EINTR {
			break
		}
		if n > 0 {
			b = b[n:]
		}
	}
	os.Exit(111)
}

// crashLatch is taken by the first crash. See crashed.
var crashLatch atomic.Bool

// crashed is the rest of the crash path, after the panic was recovered.
// summary is the line that says what happened; stack, which may be
// empty, is where.
func crashed(isPID1, containerMode bool, summary, stack string) {
	// Once. A panic on main and one on another goroutine, or two that
	// internal/crashguard did not see as one, must not sweep, sync and
	// reboot beside each other (nor open two crash shells): whoever
	// comes second waits for the end with the first.
	if !crashLatch.CompareAndSwap(false, true) {
		select {}
	}

	if containerMode {
		// Container mode: write to stderr and exit with failure code.
		crashExit(summary + stack + "slinit: container init crashed, exiting\n")
	}

	// The rest kills everything and reboots. Only PID 1 gets there,
	// whatever the caller passed.
	if getpidFunc() != 1 {
		isPID1 = false
	}

	if !isPID1 {
		// Non-PID1 system manager: just write to stderr and exit.
		crashExit(summary + stack)
	}

	// PID 1 crash recovery: last-resort emergency reboot.
	//
	// Nothing below may hold it up for good. A kernel panic, which is
	// what a panic of PID 1 was before there was a crash path, is ended
	// by panic=N or the hardware watchdog; a crash path that hangs (a
	// console that takes no more, a system call that does not return)
	// with the watchdog still fed is a machine that is up and dead. So:
	// a deadline armed anew for each step ends in the reboot call
	// whatever this goroutine is doing, and the watchdog is fed for as
	// long as that deadline has not passed and no longer: the feeder,
	// which feeds by the clock alone, stops here.
	rebootCmd := crashRebootCmd()
	watchdogSuspend()
	// The monitors are still running and will see everything die in
	// the sweep below: without this they start the `restart = yes`
	// services again while the sync is waited for.
	if CrashPauseFn != nil {
		CrashPauseFn(true)
	}
	startCrashDeadline(rebootCmd)
	crashStep()

	// Write directly to /dev/console since stdout/stderr may be broken.
	// The line that says what happened first and by itself: on a slow
	// console the stack after it may be cut short, the line not.
	writeConsole(summary)
	if stack != "" {
		writeConsoleFor(stack, consoleStackTimeout)
	}

	// systemd.crash_shell parity: if slinit.crash-shell is on the
	// kernel cmdline, drop into a sulogin on /dev/console FIRST so the
	// operator can inspect the state. Best-effort: broken /proc or
	// missing sulogin fall through to the emergency reboot path.
	if crashShellWanted() {
		crashStep()
		writeConsole("slinit: crash-shell enabled — spawning shell on /dev/console (exit to reboot)\n")
		// Getting the shell up is a step like any other: a console
		// that cannot be opened must not hold the path there.
		if wait := startCrashShell(); wait != nil {
			// An operator at a prompt is not a hang: no deadline,
			// and the watchdog fed by the clock, for as long as
			// the shell runs.
			armCrashDeadline(0)
			watchdogResume()
			wait()
			watchdogSuspend()
		}
		crashStep()
		writeConsole("slinit: crash-shell exited; proceeding with emergency reboot\n")
	}

	crashStep()
	writeConsole(crashNotice(rebootCmd))

	// Kill every process except ourselves (PID 1).
	// kill(-1, SIGKILL) sends to all processes except the caller.
	crashStep()
	killFunc(-1, syscall.SIGKILL)

	// Sync filesystems to minimize data loss, for as long as the sync
	// gets anywhere: one that hangs (a server that is gone) must not
	// keep a machine without an init from rebooting. The wait has its
	// own bound; the deadline is for the wait itself getting stuck.
	if !syncUntilStalledStep(func() {
		armCrashDeadline(syncCheckInterval + crashStepTimeout)
	}) {
		crashStep()
		writeConsole("slinit: sync is making no progress, rebooting without it\n")
	}

	// Once more: a start already under way when the set was paused
	// got through, and so did whatever a dying process left behind.
	killFunc(-1, syscall.SIGKILL)

	// Force immediate reboot. This does not return. The deadline ends
	// here, and the feeding with it: all it could do is make the same
	// call.
	endCrashDeadline()
	disarmForCrashEnd(rebootCmd)
	err := rebootFunc(rebootCmd)
	if err != nil {
		writeConsole(fmt.Sprintf("slinit: reboot syscall failed: %v\n", err))
	}

	// If reboot failed, halt instead.
	rebootFunc(syscall.LINUX_REBOOT_CMD_HALT)

	// Absolute last resort: block forever (PID 1 must never exit).
	// The watchdog stays unfed, and resets the machine if there is one.
	select {}
}

// crashNotice is the line before the sweep.
func crashNotice(cmd int) string {
	switch cmd {
	case syscall.LINUX_REBOOT_CMD_POWER_OFF:
		return "slinit: PID 1 crashed during a poweroff — killing all processes and powering off\n"
	case syscall.LINUX_REBOOT_CMD_HALT:
		return "slinit: PID 1 crashed during a halt — killing all processes and halting\n"
	}
	return "slinit: PID 1 crashed — killing all processes and rebooting\n"
}

// The crash path's own bounds.
var (
	// crashStepTimeout is what one step of the crash path gets before
	// the deadline reboots past it: the report on the console (a line
	// and the stack, bounded by consoleWriteTimeout and
	// consoleStackTimeout, far less together), the start of the crash
	// shell, the sweep, the reboot call - a few system calls each,
	// none of which waits for anything. The sync
	// arms it again at each of its progress checks, syncCheckInterval
	// apart, so it bounds one check, not the sync, which stops by its
	// own rules (three checks without progress, or five minutes with no
	// /proc/meminfo to tell by).
	crashStepTimeout = 15 * time.Second
	// crashDeadlineTick is how often the deadline is looked at.
	crashDeadlineTick = 250 * time.Millisecond
	// consoleWriteTimeout bounds one line to /dev/console: a line of
	// the crash path is at most a few hundred bytes, which a 9600 baud
	// console (960 bytes a second) takes in well under this.
	consoleWriteTimeout = time.Second
	// consoleStackTimeout bounds the stack, up to 8 KiB. A 38400 baud
	// console takes that in two seconds; a slower one gets the part
	// that fits, and the lines after it all the same.
	consoleStackTimeout = 3 * time.Second
	// crashDisarmTimeout is what the disarming of the watchdog gets
	// before a halt or power-off goes on without it.
	crashDisarmTimeout = time.Second

	// The watchdog feeder, for tests to watch.
	watchdogSuspend = watchdog.SuspendFeeding
	watchdogResume  = watchdog.ResumeFeeding
	watchdogFeed    = watchdog.Feed
	watchdogDisarm  = watchdog.Disarm
)

// disarmForCrashEnd disarms the hardware watchdog before a crash path
// ends in a halt or a power-off, as a shutdown of that type does: armed,
// it would reset the halted machine and bring it back up. Before a
// reboot it stays armed, and resets the machine if the reboot hangs.
//
// The disarming takes the feeder's lock, which a ping stuck in the
// driver holds for good: it gets crashDisarmTimeout, and the halt or
// power-off is called with or without it.
func disarmForCrashEnd(cmd int) {
	if cmd == syscall.LINUX_REBOOT_CMD_RESTART {
		return
	}
	done := make(chan struct{})
	crashguard.Go("shutdown.disarmForCrashEnd", func() {
		watchdogDisarm()
		close(done)
	})
	select {
	case <-done:
	case <-time.After(crashDisarmTimeout):
	}
}

// crashStep begins a step of the crash path: the deadline is armed anew.
func crashStep() {
	armCrashDeadline(crashStepTimeout)
}

// crashDeadline is the deadline of one crash path: when it fires, in
// Unix nanoseconds; 0 while suspended, -1 when over. fired is set when
// it has passed: nothing arms it again after that.
type crashDeadline struct {
	at    atomic.Int64
	fired atomic.Bool
}

// curCrashDeadline is the crash path's, once it has started one.
var curCrashDeadline atomic.Pointer[crashDeadline]

// armCrashDeadline sets the deadline d from now; 0 suspends it.
func armCrashDeadline(d time.Duration) {
	c := curCrashDeadline.Load()
	if c == nil || c.fired.Load() {
		return
	}
	if d == 0 {
		c.at.Store(0)
		return
	}
	c.at.Store(time.Now().Add(d).UnixNano())
}

// endCrashDeadline ends the deadline's goroutines.
func endCrashDeadline() {
	if c := curCrashDeadline.Load(); c != nil {
		c.at.Store(-1)
	}
}

// startCrashDeadline starts the two goroutines of the deadline.
//
// One reboots with cmd when the deadline passes: a sweep and the reboot
// call, nothing that can wait.
//
// The other feeds the hardware watchdog, at once and then every
// crashDeadlineTick, for as long as the deadline is armed and has not
// passed. So the watchdog is fed while the path gets from step to step,
// however long a step may rightly take (the sync, with a watchdog
// timeout shorter than its progress checks), and no longer when a step
// has hung past the deadline or the deadline is over: then the hardware
// ends what the reboot call could not. It is a goroutine of its own
// because a ping can hang in the driver, and must not take the reboot
// with it. While the deadline is suspended (the crash shell) it does
// not feed: the feeder does, by the clock.
//
// Bare go statements on purpose: this is the guard of the crash path,
// and must not itself lead into it (the latch would park it). Should
// one panic, the process ends, which for PID 1 is the kernel panic the
// crash path stood in for.
func startCrashDeadline(cmd int) {
	c := &crashDeadline{}
	curCrashDeadline.Store(c)
	tick := crashDeadlineTick
	go func() {
		for {
			time.Sleep(tick)
			at := c.at.Load()
			if at < 0 {
				return
			}
			if at == 0 || time.Now().UnixNano() < at {
				continue
			}
			c.fired.Store(true)
			killFunc(-1, syscall.SIGKILL)
			disarmForCrashEnd(cmd)
			rebootFunc(cmd)
			rebootFunc(syscall.LINUX_REBOOT_CMD_HALT)
			return
		}
	}()
	feed := watchdogFeed
	go func() {
		for {
			at := c.at.Load()
			if at < 0 || c.fired.Load() {
				return
			}
			if at > 0 && time.Now().UnixNano() < at {
				feed()
			}
			time.Sleep(tick)
		}
	}()
}

// consoleSink, when set, takes what writeConsole would put on
// /dev/console. For tests.
var consoleSink func(msg string)

// consolePath is the console of the crash path. A test replaces it.
var consolePath = "/dev/console"

// writeConsole writes one line directly to /dev/console.
// Errors are silently ignored — this is a last-resort path.
func writeConsole(msg string) { writeConsoleFor(msg, consoleWriteTimeout) }

// writeConsoleFor writes a message to /dev/console and gives it bound.
//
// It never blocks: a serial console with flow control and nobody
// listening, or a pty nobody reads, takes a few kilobytes and then no
// more, and a blocking write there kept a crashed PID 1 from ever
// rebooting. The console is opened O_NONBLOCK (and O_NOCTTY: PID 1 must
// not acquire it) and what has not been taken when the bound is up is
// dropped. Only that: the next message is tried again with a bound of
// its own, so that a console too slow for the stack still shows the
// lines after it. The callers keep the sum of the bounds of a step
// under crashStepTimeout.
func writeConsoleFor(msg string, bound time.Duration) {
	if consoleSink != nil {
		consoleSink(msg)
		return
	}
	fd, err := unix.Open(consolePath, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		// Fall back to stderr, which may block as well: not waited for.
		done := make(chan struct{})
		crashguard.Go("shutdown.writeConsole stderr", func() {
			os.Stderr.WriteString(msg)
			close(done)
		})
		select {
		case <-done:
		case <-time.After(bound):
		}
		return
	}
	defer unix.Close(fd)
	b := []byte(msg)
	deadline := time.Now().Add(bound)
	for len(b) > 0 {
		n, err := unix.Write(fd, b)
		if n > 0 {
			b = b[n:]
			continue
		}
		if err == unix.EINTR {
			continue
		}
		if err != unix.EAGAIN {
			return
		}
		left := time.Until(deadline)
		if left <= 0 {
			return
		}
		unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}, int(left/time.Millisecond)+1)
		// A terminal that reports room it then refuses: no spinning.
		time.Sleep(5 * time.Millisecond)
	}
}

// crashShellWanted reports whether slinit.crash-shell is on the kernel
// command line. A test replaces it.
var crashShellWanted = func() bool {
	opts, err := bootmode.ParseFromProc()
	return err == nil && opts.CrashShell
}

// startCrashShell is spawnCrashShell. A test replaces it.
var startCrashShell = spawnCrashShell

// openCrashConsole opens the console for the crash shell. Without
// blocking: the open of a serial line waits for its carrier where the
// line is not marked local, and that wait would be the crash path's.
// The shell then gets it in blocking mode, as a shell expects.
func openCrashConsole(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := unix.SetNonblock(fd, false); err != nil {
		unix.Close(fd)
		return nil, &os.PathError{Op: "fcntl", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

// spawnCrashShell forks sulogin (or /bin/sh) on /dev/console and
// returns the function that blocks until the operator exits it, nil
// when no shell was started. Used from the CrashRecovery path when
// slinit.crash-shell is on the kernel cmdline (systemd.crash_shell
// parity). Best-effort: no shell binary → nil → emergency
// reboot proceeds. Never returns an error since we're already on the
// last-resort crash path.
//
// Starting and waiting are apart because only the wait is the
// operator's time: everything up to the started shell runs under the
// crash path's deadline.
func spawnCrashShell() (wait func()) {
	candidates := []string{"/sbin/sulogin", "/bin/sulogin", "/bin/sh", "/usr/bin/sh"}
	var shell string
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			shell = p
			break
		}
	}
	if shell == "" {
		writeConsole("slinit: crash-shell: no sulogin or /bin/sh found; skipping\n")
		return nil
	}
	// Freeze the service state machine so restart=yes services (tty
	// svc in particular) do NOT respawn while sulogin holds the tty.
	// Without this the sighup below kicks bash off /dev/console, the
	// event loop sees the exit and calls callBringUp → new bash on
	// same tty → two-shell race. CrashPauseFn is nil-safe (production
	// builds may not wire it).
	if CrashPauseFn != nil {
		CrashPauseFn(true)
	}

	// Kill every existing process so nothing competes for /dev/console
	// with our sulogin. SIGHUP was tried first (send terminals a
	// hangup, let shells exit cleanly) but on Alpine bash --login
	// somewhere between kernel signal delivery and Go runtime signal
	// masking failed to actually die — leaving two shells racing on
	// the tty. SIGKILL is bulletproof: caught / ignored / masked all
	// bypassed. We're already on the crash path headed for a hard
	// reboot; grace for daemons isn't the priority here, a working
	// sulogin is.
	//
	// kill(-1, SIGKILL) sends SIGKILL to every process the caller
	// can signal — everything except us (PID 1). Small sleep lets
	// the kernel actually deliver + reap before we grab the tty fd,
	// preventing a race where /dev/console still shows the outgoing
	// controlling-tty owner.
	killFunc(-1, syscall.SIGKILL)
	time.Sleep(200 * time.Millisecond)

	tty, err := openCrashConsole(consolePath)
	if err != nil {
		writeConsole(fmt.Sprintf("slinit: crash-shell: %v\n", err))
		return nil
	}
	cmd := exec.Command(shell)
	cmd.Stdin = tty
	cmd.Stdout = tty
	cmd.Stderr = tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	process.PrepareAdhoc(cmd)
	if err := cmd.Start(); err != nil {
		tty.Close()
		writeConsole(fmt.Sprintf("slinit: crash-shell: %s: %v\n", shell, err))
		return nil
	}
	return func() {
		_ = process.WaitAdhoc(cmd) // operator exit is expected; ignore error
		tty.Close()
	}
}
