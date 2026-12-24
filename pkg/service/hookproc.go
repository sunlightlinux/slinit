package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// newHookCmd builds the exec.Cmd for a command slinit runs on a
// service's behalf — a hook, a ready-check, the env-generator — and ties
// its lifetime to ctx the way cron-command does: the command gets a
// process group of its own and, when ctx ends, the whole group is
// SIGKILLed.
//
// exec.CommandContext alone kills only the direct child. A hook such as
// `sh -c "sleep 60; :"` that outran hook-timeout lost its shell and left
// the sleep running, reparented to PID 1 with nobody watching it, while
// the log said the hook had been killed. A command that exits by itself
// may still leave a daemon behind; only an ended context sweeps the
// group.
//
// WaitDelay is left to RunAdhoc, whose default bounds how long a child
// that kept the output open can hold the wait.
func newHookCmd(ctx context.Context, argv []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	setHookProcessGroup(cmd)
	return cmd
}

// setHookProcessGroup puts cmd in a process group of its own and makes
// the context's cancellation kill that group. cmd must come from
// exec.CommandContext and not yet be started.
func setHookProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		// Called by os/exec on its own goroutine: a panic here is PID 1's.
		defer crashguard.Guard("service.hook cancel")
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
}

// hookKillGrace is how long a command run for a service has to end after it
// was killed. A process stuck in the kernel, on a disk that does not answer
// say, does not, and the service hung in STARTING or STOPPING with it: it is
// left behind then. Nothing of it runs any more but the one call it is in.
// Atomic, as hookRun, so that a test can change it while a hook of an
// earlier one still runs.
var hookKillGrace atomicDuration

func init() { hookKillGrace.Store(process.KilledChildGrace) }

// hookRun stands in for process.RunAdhoc in a test.
var hookRun atomic.Pointer[func(*exec.Cmd) error]

func runHookAdhoc(cmd *exec.Cmd) error {
	if run := hookRun.Load(); run != nil {
		return (*run)(cmd)
	}
	return process.RunAdhoc(cmd)
}

// runHook runs cmd, which is killed when ctx ends, and does not wait for
// one that does not end then (process.ErrUnkillable). What cmd writes to is
// then still in use.
func runHook(ctx context.Context, cmd *exec.Cmd) error {
	return new(leftBehind).run(ctx, hookKillGrace.Load(), func() error { return runHookAdhoc(cmd) })
}

// leftBehind keeps account of a command that is run again and again. While
// a run of it is left behind there must be no other: they would pile up, one
// for each interval.
type leftBehind struct {
	ended chan struct{} // closed when the run left behind ends
}

// errLeftBehind is a run's error while an earlier one is left behind.
var errLeftBehind = errors.New("an earlier run was killed and does not end (stuck in the kernel?)")

// stuck reports whether a run left behind has not ended yet.
func (l *leftBehind) stuck() bool {
	if l.ended != nil {
		select {
		case <-l.ended:
			l.ended = nil
		default:
			return true
		}
	}
	return false
}

// run is process.UntilKilled for one run, wait; errLeftBehind, without it,
// where stuck.
func (l *leftBehind) run(ctx context.Context, grace time.Duration, wait func() error) error {
	if l.stuck() {
		return errLeftBehind
	}
	ended := make(chan struct{})
	err := process.UntilKilled(ctx, grace, func() error {
		defer close(ended)
		return wait()
	})
	if errors.Is(err, process.ErrUnkillable) {
		l.ended = ended
	}
	return err
}
