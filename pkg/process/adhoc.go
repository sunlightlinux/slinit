package process

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// Ad-hoc command execution that survives PID 1's orphan reaper.
//
// slinit as PID 1 reaps on SIGCHLD with Wait4(-1, WNOHANG) in a loop,
// which collects ANY zombie — including a child that os/exec is in the
// middle of waiting on. When that happens cmd.Wait() returns
// "waitid: no child processes" (ECHILD) and the caller sees a failure
// for a command that ran perfectly. StartProcess has guarded against
// this for managed service children since the lost-exit-status fix, by
// registering the pid with DefaultExitRouter so the reaper hands the
// real status back. Every other command the daemon runs — the
// env-generator, ready-check, health-check, cron, logrotate's
// processor, exec-conditions, boot and shutdown hooks, rc.local, ifup
// — called cmd.Run()/Output() directly and had no such guard.
//
// The window is narrow, because the reaper only runs when a SIGCHLD is
// delivered and cmd.Wait() is normally already parked in waitid when the
// kernel wakes it. Narrow is not closed: a tight reaper loop takes the
// child about 80% of the time, and functional case 163-env-generator —
// whose service is restarted while other children are exiting — failed
// in CI and in roughly one local run in seven, reporting
// "SLINIT_EG_TEST missing from env" because the generator's output was
// thrown away with the phantom error.
//
// RunAdhoc and OutputAdhoc stand in for cmd.Run() and cmd.Output() and
// take the routed status when cmd.Wait() has none to give.

// adhocExitError reports a non-zero exit reconstructed from a status the
// orphan reaper routed back to us. It is deliberately NOT an
// *exec.ExitError: that type can only be built from an os.ProcessState,
// which cannot be synthesised outside os/exec. Callers that want the
// code should use ExitCodeOf rather than a type assertion.
type adhocExitError struct {
	status syscall.WaitStatus
}

func (e *adhocExitError) Error() string {
	if e.status.Signaled() {
		return fmt.Sprintf("signal: %v", e.status.Signal())
	}
	return fmt.Sprintf("exit status %d", e.status.ExitStatus())
}

// ExitCode returns the process exit code, or -1 when it was signalled.
func (e *adhocExitError) ExitCode() int {
	if e.status.Signaled() {
		return -1
	}
	return e.status.ExitStatus()
}

// ExitStatusError is the error RunAdhoc gives for a command that ended with
// ws: nil for exit code 0.
func ExitStatusError(ws syscall.WaitStatus) error {
	if ws.Exited() && ws.ExitStatus() == 0 {
		return nil
	}
	return &adhocExitError{status: ws}
}

// ExitCodeOf extracts an exit code from an error returned by RunAdhoc or
// OutputAdhoc, covering both the os/exec error and the reconstructed
// one. It returns ok=false when err does not carry an exit status at
// all, which is the honest answer for an exec failure or an I/O error —
// the caller must not read that as "exited 0".
func ExitCodeOf(err error) (code int, ok bool) {
	if err == nil {
		return 0, true
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), true
	}
	var ae *adhocExitError
	if errors.As(err, &ae) {
		return ae.ExitCode(), true
	}
	return 0, false
}

// WaitStatusOf is ExitCodeOf with the whole wait status, so a caller can
// tell a signal from an exit: the exit code of either error is -1 for a
// signal, and which one is lost. ok is false, as there, when err carries
// no status.
func WaitStatusOf(err error) (ws syscall.WaitStatus, ok bool) {
	if err == nil {
		return 0, true
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		ws, ok = ee.Sys().(syscall.WaitStatus)
		return ws, ok
	}
	var ae *adhocExitError
	if errors.As(err, &ae) {
		return ae.status, true
	}
	return 0, false
}

// RunAdhoc is cmd.Run() for a command run inside the daemon: it starts
// the command, registers the child with the exit router so PID 1's
// reaper cannot silently take it, and waits.
//
// Pass a cmd that has not been started. Everything else about it —
// Stdout, Stderr, Env, Dir, the context from CommandContext — behaves
// as it does under cmd.Run().
func RunAdhoc(cmd *exec.Cmd) error {
	return RunAdhocStarted(cmd, nil)
}

// RunAdhocStarted is RunAdhoc that calls started with the child's PID
// once it runs, before the wait. Another goroutine that wants the PID
// must get it this way: reading cmd.Process while Start sets it is a
// data race.
func RunAdhocStarted(cmd *exec.Cmd, started func(pid int)) error {
	// When Stdout or Stderr is not a file, os/exec copies it through a
	// pipe and Wait waits for EOF on that pipe — which a child the
	// command leaves in the background holds open. A hook, an action
	// or a generator that ran `daemon &` kept the caller waiting for as
	// long as the daemon lived. Bound that wait unless the caller chose
	// its own WaitDelay; the command's own exit status is unaffected.
	defaultDelay := cmd.WaitDelay == 0
	if defaultDelay {
		cmd.WaitDelay = AdhocOutputDelay
	}
	PrepareAdhoc(cmd)
	if len(cmd.Args) > 0 && (cmd.SysProcAttr == nil || cmd.SysProcAttr.Chroot == "") {
		findInOwnPath(cmd, cmd.Args[0])
	}
	status, err := adhocThroughRunner(cmd)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		if status != nil {
			status.close()
		}
		return err
	}
	if started != nil {
		started(cmd.Process.Pid)
	}
	var execErr error
	if status != nil {
		execErr = status.wait()
	}
	err = waitAdhoc(cmd)
	if cmd.ProcessState == nil {
		// PID 1's reaper collected the child, so cmd.Wait() failed and
		// os keeps the Process's pidfd until a GC: hundreds of them
		// under a busy health check. Here, unlike in WaitAdhoc, the
		// wait has returned and nobody else holds cmd, so Release is
		// safe — but it sets Pid to -1, and callers kill the group by
		// -cmd.Process.Pid after this returns (cron), so put it back.
		pid := cmd.Process.Pid
		_ = cmd.Process.Release()
		cmd.Process.Pid = pid
	}
	if execErr != nil {
		return execErr
	}
	if defaultDelay && errors.Is(err, exec.ErrWaitDelay) {
		// The command exited 0; only its output outlived it.
		return nil
	}
	return err
}

// AdhocOutputDelay is how long RunAdhoc and its kin keep reading a
// command's output after it exits, by default. A var for tests.
var AdhocOutputDelay = 2 * time.Second

// OutputAdhoc is cmd.Output() with the same guard. cmd.Stdout must be
// nil, as with Output().
func OutputAdhoc(cmd *exec.Cmd) ([]byte, error) {
	if cmd.Stdout != nil {
		return nil, errors.New("process: OutputAdhoc: Stdout already set")
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err := RunAdhoc(cmd)
	return stdout.Bytes(), err
}

// CombinedOutputAdhoc is cmd.CombinedOutput() with the same guard.
func CombinedOutputAdhoc(cmd *exec.Cmd) ([]byte, error) {
	if cmd.Stdout != nil {
		return nil, errors.New("process: CombinedOutputAdhoc: Stdout already set")
	}
	if cmd.Stderr != nil {
		return nil, errors.New("process: CombinedOutputAdhoc: Stderr already set")
	}
	var both bytes.Buffer
	cmd.Stdout = &both
	cmd.Stderr = &both
	err := RunAdhoc(cmd)
	return both.Bytes(), err
}

// WaitAdhoc is cmd.Wait() with the same guard, for callers that need
// Start and Wait apart — a pipe to drain, say. Registration is then
// later than RunAdhoc's, but the router holds a status reaped before
// anyone registered, which is what that table exists for.
//
// Call PrepareAdhoc on cmd before starting it, or the wait holds an OS
// thread for as long as the child runs. A cmd that was started must be
// passed to WaitAdhoc: it owns the pidfd PrepareAdhoc asked for.
func WaitAdhoc(cmd *exec.Cmd) error { return waitAdhoc(cmd) }

// PrepareAdhoc asks cmd.Start for a pidfd of the child, made by clone
// itself, which WaitAdhoc parks on in the netpoller instead of holding a
// thread in waitid. It must come after any assignment to cmd.SysProcAttr.
//
// The pidfd has to come from clone: one opened by pid after Start may
// name another process, should PID 1's reaper have collected the child
// and its pid been reused in between, and the wait then lasted as long
// as that process did.
func PrepareAdhoc(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// -1 stays if the kernel cannot provide one (< 5.2) or Start fails:
	// syscall closes the pidfd and resets it when exec fails, and os
	// keeps a dup of its own for cmd.Process, so this one is ours.
	pidfd := -1
	cmd.SysProcAttr.PidFD = &pidfd
}

// takeAdhocPidfd returns the pidfd PrepareAdhoc obtained for cmd, or -1,
// and leaves -1 in its place: the caller now owns it and must close it.
func takeAdhocPidfd(cmd *exec.Cmd) int {
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.PidFD == nil {
		return -1
	}
	fd := *cmd.SysProcAttr.PidFD
	*cmd.SysProcAttr.PidFD = -1
	return fd
}

// waitAdhoc waits for an already-started cmd, preferring cmd.Wait()'s
// own answer and falling back to the router when it has none.
//
// Registration happens after Start, which is the earliest the pid
// exists; the router holds a status reaped in between, so arriving late
// is survivable. cmd.Wait() is still left to do the work in the common
// case: it also drains the Stdout/Stderr copy goroutines, and it does
// that even when the wait itself failed, so a stolen child's output is
// complete — only its status is missing.
func waitAdhoc(cmd *exec.Cmd) error {
	pid := cmd.Process.Pid
	routed := DefaultExitRouter.Register(pid)
	// Only this registration: the child is reaped before its output ends,
	// and the number may have gone to another child by then.
	defer DefaultExitRouter.unregisterIf(pid, routed)

	// cmd.Wait() blocks in waitid, holding an OS thread until the child
	// exits: for an output logger, for as long as its service runs, and
	// a thread is a task the kernel may refuse the runtime. Wait for the
	// exit in the netpoller first, on the pidfd clone made: it names
	// this child even if the reaper has already collected it.
	if fd := takeAdhocPidfd(cmd); fd >= 0 {
		parkOnPidfd(fd)
	}

	type result struct {
		err   error
		known bool // err (or its absence) reflects a real wait status
	}
	waitDone := make(chan result, 1)
	crashguard.Go("process.waitAdhoc", func() {
		err := cmd.Wait()
		var ee *exec.ExitError
		switch {
		case err == nil:
			waitDone <- result{nil, true}
		case errors.As(err, &ee), errors.Is(err, exec.ErrWaitDelay):
			// ErrWaitDelay: the child was reaped and exited 0; only
			// its I/O outlived cmd.WaitDelay.
			waitDone <- result{err, true}
		case cmd.ProcessState != nil:
			// cmd.Wait() reaped the child but reports something else
			// in place of its status: ctx.Err() when the context ended
			// and Cancel claimed success — a hook's kill(-pgid) does,
			// on a group whose leader just exited — or a copy error.
			// The status is known; the router will never see it.
			waitDone <- result{err, true}
		default:
			// No status: either the reaper took the child (ECHILD) or
			// something else went wrong. Say so rather than passing a
			// phantom failure to the caller. The Process keeps its
			// pidfd until a GC: Release would close it, but it also
			// sets cmd.Process.Pid to -1 under callers that kill the
			// group by -cmd.Process.Pid afterwards (cron, the logger
			// supervisor), which then signalled 1 instead.
			waitDone <- result{err, false}
		}
	})

	res := <-waitDone
	if res.known {
		return res.err
	}
	// cmd.Wait() lost the child. The real status went to the reaper,
	// which routes it here — already in the router's pending table, or
	// arriving within microseconds.
	select {
	case status := <-routed:
		if status.Signaled() || status.ExitStatus() != 0 {
			return &adhocExitError{status: status}
		}
		return nil
	case <-time.After(waitStatusGrace):
		// Should be unreachable; keep the original error rather than
		// inventing success, and be loud about why.
		fmt.Fprintf(os.Stderr,
			"slinit: pid %d: ad-hoc command status lost — cmd.Wait() gave "+
				"none and none was routed within %s: %v\n",
			pid, waitStatusGrace, res.err)
		return res.err
	}
}

// KilledChildGrace is what UntilKilled's callers give a child to end once it
// was killed at its time limit. More than their WaitDelay, after which os/exec
// closes the pipes of one that has ended.
const KilledChildGrace = 5 * time.Second

// ErrUnkillable is UntilKilled's error for a child that outlives its kill.
var ErrUnkillable = errors.New("killed, but it does not end (stuck in the kernel?); left behind")

// UntilKilled runs wait, which waits for a child that is killed when ctx
// ends, and gives up grace after that. A kill does not end a process in an
// uninterruptible wait in the kernel, for a disk that does not answer say,
// and a time limit that then goes on waiting for the exit is none: at boot
// or in a shutdown, PID 1 waited for good.
//
// wait goes on, on a goroutine and without a thread, and reaps the child
// should it end. On ErrUnkillable what the child writes to is still in use.
func UntilKilled(ctx context.Context, grace time.Duration, wait func() error) error {
	done := make(chan error, 1)
	crashguard.Go("process.UntilKilled", func() { done <- wait() })
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	t := time.NewTimer(grace)
	defer t.Stop()
	select {
	case err := <-done:
		return err
	case <-t.C:
		return ErrUnkillable
	}
}
