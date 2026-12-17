package service

import (
	"context"
	"os/exec"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// finishHook is the finish-command (systemd's ExecStopPost=) of a
// scripted or bgprocess service; a process service has its own among its
// state hooks (statehook.go). It is run once for each run of the service
// that launched its command, from Stopped (ServiceRecord.Stopped asks
// finishBeforeStopped), so after the stop-command, after a start that
// failed or was cancelled, and before a restart. A start that launched
// nothing (a condition skipped it, the program could not be executed)
// has nothing to clean up after.
//
// As a process service's hooks do, it runs off queueMu, and the service
// stays STOPPING until it is done: not restarted, not reloaded, not
// unloaded (stateHookBusy, RunningStateHook), and a start asked for
// meanwhile follows it.
type finishHook struct {
	finishCommand []string
	hookTimeout   time.Duration
	// finishDue: a command was launched and its finish-command has not
	// been started yet. finishExit is how that command ended, Vanished
	// where slinit cannot know (a daemon), and finishStopExit how the
	// stop-command did, nil if none ran.
	finishDue      bool
	finishExit     process.ChildExit
	finishStopExit *process.ChildExit
	finishRun      atomic.Pointer[stateHook]
}

// SetFinishCommand sets the finish command (runs after the service ends).
func (f *finishHook) SetFinishCommand(cmd []string) { f.finishCommand = cmd }

// SetHookTimeout sets the bound for the finish command. Values <= 0
// select the default.
func (f *finishHook) SetHookTimeout(d time.Duration) { f.hookTimeout = d }

func (f *finishHook) launched() {
	f.finishDue, f.finishExit, f.finishStopExit = true, process.ChildExit{Vanished: true}, nil
}

// stateHookRunning, RunningStateHook and cancelStateHook are
// ProcessService's, for the one hook these types have.
func (f *finishHook) stateHookRunning() bool { return f.finishRun.Load() != nil }

func (f *finishHook) RunningStateHook() string {
	if h := f.finishRun.Load(); h != nil {
		return h.kind.String()
	}
	return ""
}

func (f *finishHook) cancelStateHook() {
	if h := f.finishRun.Load(); h != nil {
		h.cancel()
	}
}

// finishBeforeStopped starts the finish-command if this run still owes
// one, and reports whether the service has to stay as it is until that
// is done; then is called under queueMu after it. Caller holds queueMu.
func (f *finishHook) finishBeforeStopped(sr *ServiceRecord, prepare func(cmd *exec.Cmd), then func()) bool {
	if f.stateHookRunning() {
		return true
	}
	due := f.finishDue
	f.finishDue = false
	if !due || len(f.finishCommand) == 0 {
		return false
	}
	if sr.services.finalKill.Load() {
		sr.services.logger.Info("Service '%s': %s not run: processes are being killed", sr.serviceName, hookFinish)
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &stateHook{kind: hookFinish, cancel: cancel, done: make(chan struct{})}
	timeout := f.hookTimeout
	if timeout <= 0 {
		timeout = defaultFinishTimeout
	}
	run := sr.prepareFinishCommand(ctx, f.finishCommand, f.finishExit, timeout, func(cmd *exec.Cmd) {
		prepare(cmd)
		cmd.Env = append(slices.Clip(cmd.Env), f.resultEnv(sr)...)
	})
	f.finishRun.Store(h)
	// Published first, checked after: KillActiveServices does the two
	// the other way round (startStateHookLocked).
	if sr.services.finalKill.Load() {
		cancel()
	}
	crashguard.Go("service.finishBeforeStopped", func() {
		defer close(h.done)
		_ = run()
		cancel()
		sr.services.queueMu.Lock()
		defer sr.services.queueMu.Unlock()
		f.finishRun.Store(nil)
		then()
		sr.services.processQueuesLocked()
	})
	return true
}

// resultEnv is serviceResultEnv for a command that is judged as systemd
// judges a oneshot's and a forking launcher's: no signal is a clean end
// unless success-exit-status lists it, and a stop-command that failed is
// the result when nothing failed before it. process-stops is about a main
// process; none of these has one to end. Caller holds queueMu.
func (f *finishHook) resultEnv(sr *ServiceRecord) []string {
	verdict, primary := sr.failedBySlinitResult, sr.failureConditions.Primary
	if primary == FailOnProcessStop {
		primary = FailOnProcessError
	}
	if verdict == "" && primary != FailNever && !sr.failedBySlinit {
		verdict = commandResult(f.finishExit, sr.successExit)
		if verdict == "" && f.finishStopExit != nil {
			verdict = commandResult(*f.finishStopExit, sr.successExit)
		}
	}
	return serviceResultEnv(verdict, sr.failedBySlinit, &f.finishExit, sr.successExit, primary)
}

// commandResult is systemd's result word for a command that failed, ""
// for one that did not or whose end is not known.
func commandResult(exit process.ChildExit, success SuccessExitStatus) string {
	switch {
	case exit.Vanished || success.CleanChild(exit):
		return ""
	case exit.Signaled() && exit.Status.CoreDump():
		return "core-dump"
	case exit.Signaled():
		return "signal"
	}
	return "exit-code"
}

// prepareFinishCommand builds the finish-command argv for exit, which it
// gets as two more arguments, the exit code and the signal number, and
// returns the function that runs it, bounded by timeout and ended early
// by parent; failures are logged, and the error is returned for the
// caller's information only. prepare sets the user, the directory and the
// environment. Everything is read from the service here, so a caller
// holding queueMu can let it go before the run.
func (sr *ServiceRecord) prepareFinishCommand(parent context.Context, argv []string, exit process.ChildExit,
	timeout time.Duration, prepare func(cmd *exec.Cmd)) func() error {
	exitCode, waitStatus := "-1", "0"
	if exit.Exited() {
		exitCode = strconv.Itoa(exit.Status.ExitStatus())
	}
	if exit.Signaled() {
		waitStatus = strconv.Itoa(int(exit.Status.Signal()))
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	cmd := newHookCmd(ctx, append(slices.Clone(argv), exitCode, waitStatus))
	prepare(cmd)
	// systemd's SuccessExitStatus= covers ExecStopPost= too.
	success, name, logger := sr.SuccessExit(), sr.serviceName, sr.services.logger

	return func() error {
		defer cancel()
		logger.Info("Service '%s': running finish-command", name)
		err := annotateHookTimeout(process.RunAdhoc(cmd), ctx, timeout)
		if err != nil && !isECHILDErr(err) && !success.CleanRun(ctx, err) {
			// RunAdhoc registers the child with the exit router, so the
			// PID-1 reaper claiming the zombie first no longer turns a
			// clean run into "waitid: no child processes". The ECHILD
			// check stays as a fallback for the case where the router has
			// no status either: the finish-command still ran, and a
			// spurious failure line on every shutdown of a runit-style
			// service is the worse outcome.
			logger.Error("Service '%s': finish-command failed: %v", name, err)
			return err
		}
		return nil
	}
}
