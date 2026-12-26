package service

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// The commands of the service's sockets (socket-pre-start-command,
// socket-post-start-command, socket-post-stop-command): a systemd socket
// unit's ExecStartPre=, ExecStartPost= and ExecStopPost=. They belong to the
// sockets and not to the service, as there: they run once each time the
// sockets are opened or closed, not at a restart that keeps them open, and as
// slinit itself, without the service's run-as, working-dir and environment.
//
// The one before the sockets are opened is a state hook: the start waits for
// it, and fails with it. The other two run beside the service, like a
// post-start-command, and a failure is only logged. A stop ends the
// post-start one. No two of them run at a time, and a start waits for what
// the last stop left running, or a post-stop command that removes the socket's
// file could take the new one.

// socketHookTimeout bounds each command, as TimeoutSec= does in systemd,
// whose default it is. Atomic for the tests: one sets it while a command of
// an earlier test's service may still be starting.
var socketHookTimeout atomic.Int64

func init() { socketHookTimeout.Store(int64(90 * time.Second)) }

// socketHook is a run of a socket-post-start-command or
// socket-post-stop-command.
type socketHook struct {
	cancel context.CancelFunc
	done   chan struct{} // closed when it has ended
	label  string
	told   bool // an unload was refused for it, and that was logged; under queueMu
}

// ended reports whether h, which may be nil, is over.
func (h *socketHook) ended() bool {
	if h == nil {
		return true
	}
	select {
	case <-h.done:
		return true
	default:
		return false
	}
}

// socketPreStartDueLocked reports whether something has to run, or to end,
// before the sockets can be opened. Caller holds queueMu.
func (s *ProcessService) socketPreStartDueLocked() bool {
	return s.socketFD == nil && len(s.listenPaths()) > 0 &&
		(len(s.socketOpts.PreStart) > 0 || !s.socketHook.Load().ended())
}

// startSocketPreLocked runs the socket-pre-start-command off the lock, the
// service STARTING meanwhile, and goes on with the start; a stop ends it.
// Caller holds queueMu.
func (s *ProcessService) startSocketPreLocked() {
	argv, last := s.socketOpts.PreStart, s.socketHook.Load()
	s.startStateHookLocked(hookSocketPre,
		func(ctx context.Context) func() error {
			return func() error {
				if last != nil {
					select {
					case <-last.done:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return s.runSocketHook(ctx, argv, "socket-pre-start-command")
			}
		},
		func(err error, cancelled bool) {
			switch s.state.Load() {
			case StateStarting:
				if err == nil && !cancelled && s.bringUpNamesLocked() {
					return
				}
				if err != nil {
					s.noteStartError(err)
					s.services.logger.Error("Service '%s': socket-pre-start-command failed: %v", s.serviceName, err)
				}
				s.discardStartEnv()
				s.state.Store(StateStopping)
				s.failedToStart(false, true)
			case StateStopping:
				// A stop came meanwhile, and waited for this.
				s.discardStartEnv()
				s.services.AddTransitionQueue(s)
			default:
				s.discardStartEnv()
			}
		})
}

// launchSocketHookLocked runs argv, if there is one, once the run before it
// has ended; one still running is killed if end is set. Caller holds queueMu.
func (s *ProcessService) launchSocketHookLocked(argv []string, label string, end bool) {
	last := s.socketHook.Load()
	if end && last != nil {
		last.cancel()
	}
	if len(argv) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &socketHook{cancel: cancel, done: make(chan struct{}), label: label}
	s.socketHook.Store(h)
	// KillActiveServices stores finalKill, then cancels the run it loads.
	if s.services.finalKill.Load() {
		s.services.logger.Info("Service '%s': %s not run: processes are being killed", s.serviceName, label)
		cancel()
	}
	crashguard.Go("service.launchSocketHookLocked", func() {
		defer close(h.done)
		defer cancel()
		if last != nil {
			<-last.done
		}
		err := s.runSocketHook(ctx, argv, label)
		switch {
		case err == nil:
		case ctx.Err() != nil:
			s.services.logger.Info("Service '%s': %s ended early: %v", s.serviceName, label, err)
		default:
			s.services.logger.Error("Service '%s': %s failed: %v", s.serviceName, label, err)
		}
	})
}

// socketHookHoldsLocked reports whether a command that runs beside the service
// keeps it from being unloaded, and logs that once for each run: a client asks
// again. Caller holds queueMu.
func (s *ProcessService) socketHookHoldsLocked() bool {
	h := s.socketHook.Load()
	if h.ended() {
		return false
	}
	if !h.told {
		h.told = true
		s.services.notice("Service '%s': not unloaded: its %s still runs", s.serviceName, h.label)
	}
	return true
}

// cancelSocketHook ends a socket command that runs beside the service. Safe
// without queueMu.
func (s *ProcessService) cancelSocketHook() {
	if h := s.socketHook.Load(); h != nil {
		h.cancel()
	}
}

// runSocketHook runs one command of the sockets, for socketHookTimeout at
// most. It is called without queueMu.
func (s *ProcessService) runSocketHook(parent context.Context, argv []string, label string) error {
	if len(argv) == 0 || parent.Err() != nil {
		return parent.Err()
	}
	timeout := time.Duration(socketHookTimeout.Load())
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := newHookCmd(ctx, argv)
	cmd.Env = s.socketHookEnv()
	s.services.logger.Info("Service '%s': running %s", s.serviceName, label)
	err := runHook(ctx, s.leftHook(label, argv...), cmd)
	if err != nil && ctx.Err() == context.DeadlineExceeded {
		// Not annotateHookTimeout, which names hook-timeout: that is not for these.
		return fmt.Errorf("timed out after %v: %w", timeout, err)
	}
	return err
}

// socketHookEnv is slinit's own environment with setenv-global's: nothing of
// the service.
func (s *ProcessService) socketHookEnv() []string {
	return process.InheritedEnv(s.services.GlobalEnv(), nil)
}
