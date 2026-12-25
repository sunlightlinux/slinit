package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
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
// then still in use. left is the hook's (leftHook): with too many such runs
// there, cmd is not run, and the error is errLeftBehind.
func runHook(ctx context.Context, left *leftBehind, cmd *exec.Cmd) error {
	return left.run(ctx, hookKillGrace.Load(), func() error { return runHookAdhoc(cmd) })
}

// leftBehind keeps account of a command that is run again and again. While
// limit runs of it are left behind (one, for 0) there must be no other: they
// would pile up, one for each interval.
type leftBehind struct {
	limit int

	mu   sync.Mutex
	runs []chan struct{} // those left behind; each is closed when its run ends
}

// maxHooksLeft is how many runs of one hook, or of a health check, may be left
// behind. Not one, as of a cron-command: the start or stop that a hook is for
// fails without it, and what held the last run may be over while that still
// does not end.
const maxHooksLeft = 8

// leftHook is the account of one of the service's hooks, with the command
// that is set for it: another one, after a reload, is not held by its runs. A
// service that is started again and again runs its hooks as often as that.
func (sr *ServiceRecord) leftHook(name string, command ...string) *leftBehind {
	key := name + "\x00" + strings.Join(command, "\x00")
	l, _ := sr.hooksLeft.LoadOrStore(key, &leftBehind{limit: maxHooksLeft})
	return l.(*leftBehind)
}

// hooksOfKey is the context key of withHooksOf.
type hooksOfKey struct{}

// withHooksOf has the exec-conditions evaluated with the context counted as
// hooks of sr (leftHook).
func withHooksOf(ctx context.Context, sr *ServiceRecord) context.Context {
	return context.WithValue(ctx, hooksOfKey{}, sr)
}

// leftHookOf is leftHook of the service that withHooksOf put into ctx.
func leftHookOf(ctx context.Context, name, command string) *leftBehind {
	if sr, ok := ctx.Value(hooksOfKey{}).(*ServiceRecord); ok {
		return sr.leftHook(name, command)
	}
	return new(leftBehind)
}

// errLeftBehind is the error of a run that must not be for those left behind.
var errLeftBehind = errors.New("an earlier run was killed and does not end (stuck in the kernel?)")

// stuck reports whether as many runs left behind as there may be have not
// ended yet.
func (l *leftBehind) stuck() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.runs = slices.DeleteFunc(l.runs, func(ended chan struct{}) bool {
		select {
		case <-ended:
			return true
		default:
			return false
		}
	})
	return len(l.runs) >= max(l.limit, 1)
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
		l.mu.Lock()
		l.runs = append(l.runs, ended)
		l.mu.Unlock()
	}
	return err
}
