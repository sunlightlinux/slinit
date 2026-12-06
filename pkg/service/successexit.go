package service

import (
	"context"
	"slices"
	"syscall"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// SuccessExitStatus is success-exit-status: exit codes and signals that
// count as a clean exit besides exit code 0, as systemd's
// SuccessExitStatus= does (is_clean_exit, src/shared/exit-status.c). The
// zero value lists nothing, and then a clean exit is exit code 0 alone,
// which is what slinit asked everywhere before the directive existed.
//
// It is not normal-exit. That one is upstart's "normal exit": it keeps
// the service from being restarted, under every restart setting, and
// nothing else. A status listed here is a success: on-failure does not
// restart after it, on-success and restart = yes do, failure-action and
// on-failure do not fire on it, success-action and on-success do, a
// scripted start that ends with it has started, and is-failed says no.
type SuccessExitStatus struct {
	Codes   []int
	Signals []syscall.Signal
}

// Clean reports whether es is a clean exit: code 0, or a listed code or
// signal. A status that is neither an exit nor a signal (none collected,
// a vanished daemon) is not.
func (s SuccessExitStatus) Clean(es ExitStatus) bool {
	switch {
	case es.Exited():
		return es.ExitCode() == 0 || slices.Contains(s.Codes, es.ExitCode())
	case es.Signaled():
		return slices.Contains(s.Signals, es.Signal())
	}
	return false
}

// CleanChild is Clean for a reaped child. A launch that failed, or a
// process whose status is unknown, did not exit cleanly.
func (s SuccessExitStatus) CleanChild(exit process.ChildExit) bool {
	if exit.ExecErr != nil || exit.Vanished {
		return false
	}
	return s.Clean(ExitStatus{WaitStatus: exit.Status, HasStatus: true})
}

// CleanRun is Clean for a command run with RunAdhoc: a nil error, or an
// exit status the lists take. An error that carries no status (the
// command could not be started) is no clean exit, and nor is a run whose
// context ended it (hook-timeout, a stop): that is a timeout, not an
// exit, whatever signal ended it, as systemd counts it.
func (s SuccessExitStatus) CleanRun(ctx context.Context, err error) bool {
	if err == nil {
		return true
	}
	if ctx.Err() != nil {
		return false
	}
	ws, ok := process.WaitStatusOf(err)
	return ok && s.Clean(ExitStatus{WaitStatus: ws, HasStatus: true})
}
