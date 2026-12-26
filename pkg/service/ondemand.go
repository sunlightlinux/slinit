package service

import (
	"context"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// socket-activation = on-demand, systemd-style.
//
// Starting the service opens its listening sockets and marks it STARTED
// without launching anything: the socket already accepts, so dependents
// can proceed, and a client that connects early simply waits in the
// backlog. The first connection (or datagram) launches the process, which
// inherits the sockets via LISTEN_FDS and accepts the pending connection
// itself. When the process exits the service stays STARTED and goes back
// to listening, so the next client launches it again. Only an explicit
// stop (or a dependency-driven one) closes the sockets.
//
// The watcher never accepts: it polls the sockets for readability. An
// Accept() would take the first connection out of the backlog, and the
// service would never see that client.

// demandPipe2 and demandPoll are unix.Pipe2 and pollParked. For tests.
var (
	demandPipe2 = unix.Pipe2
	demandPoll  = pollParked
)

// demandRetryDelay is how long a service that could not watch its sockets
// waits before it tries again.
var demandRetryDelay = time.Second

// armOnDemand starts watching the service's sockets for the first client.
// Caller must hold queueMu. Any previous watcher is disarmed first.
func (s *ProcessService) armOnDemand() error {
	s.disarmOnDemand()

	var fds []int
	closeAll := func() {
		for _, fd := range fds {
			unix.Close(fd)
		}
	}
	socks := append([]*os.File{s.socketFD}, s.socketFDs...)
	for _, f := range socks {
		if f == nil {
			continue
		}
		// The watcher owns duplicates, so closeSocket can close the
		// originals at any time without pulling an fd out from under
		// a poll in progress.
		fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			closeAll()
			return err
		}
		fds = append(fds, fd)
	}

	var wake [2]int
	if err := demandPipe2(wake[:], unix.O_CLOEXEC); err != nil {
		closeAll()
		return err
	}
	s.demandWake = os.NewFile(uintptr(wake[1]), "on-demand-wake")
	s.demandGen++
	gen := s.demandGen

	poll := demandPoll
	crashguard.Go("service.armOnDemand/watchOnDemand", func() { s.watchOnDemand(poll, fds, wake[0], gen) })
	return nil
}

// disarmOnDemand stops the watcher, if any. It does not wait for the
// goroutine: the goroutine may be blocked on queueMu, which the caller
// holds. Bumping the generation makes any activation it still attempts
// a no-op.
func (s *ProcessService) disarmOnDemand() {
	s.demandGen++
	if s.demandWake != nil {
		s.demandWake.Close() // EOF on the read end wakes the poll
		s.demandWake = nil
	}
}

func (s *ProcessService) watchOnDemand(poll func([]unix.PollFd) error, fds []int, wakeFD int, gen uint64) {
	defer func() {
		for _, fd := range fds {
			unix.Close(fd)
		}
		unix.Close(wakeFD)
	}()

	pfds := make([]unix.PollFd, 0, len(fds)+1)
	for _, fd := range fds {
		pfds = append(pfds, unix.PollFd{Fd: int32(fd), Events: unix.POLLIN | unix.POLLRDHUP})
	}
	pfds = append(pfds, unix.PollFd{Fd: int32(wakeFD), Events: unix.POLLIN})

	hangup := false
	for {
		if err := poll(pfds); err != nil {
			s.services.queueMu.Lock()
			defer s.services.queueMu.Unlock()
			if s.demandGen == gen {
				s.disarmOnDemand()
				s.demandDeafLocked(err)
			}
			return
		}
		if pfds[len(pfds)-1].Revents != 0 {
			return // disarmed
		}
		active := false
		for _, p := range pfds[:len(pfds)-1] {
			if p.Revents&(unix.POLLIN|unix.POLLERR|unix.POLLHUP) != 0 {
				active = true
			}
			hangup = hangup || socketShutDown(p)
		}
		if active {
			break
		}
	}

	s.services.queueMu.Lock()
	defer s.services.queueMu.Unlock()
	if s.demandGen != gen {
		return
	}
	s.demandWake.Close()
	s.demandWake = nil
	s.demandDeaf = false
	if hangup && s.onDemandListening() {
		// systemd fails the socket too. The stop closes it, and an
		// automatic restart opens it again (reopenDeadSockets), for which
		// the watcher's copies have to be gone.
		for _, fd := range fds {
			unix.Close(fd)
		}
		fds = nil
		s.services.logger.Error("Service '%s': a listening socket was shut down (by the service's own process, with shutdown(2)?), stopping", s.serviceName)
		s.handleTerminationLocked(ReasonFailed)
	} else {
		s.activateOnDemandLocked()
	}
	s.services.processQueuesLocked()
}

// onDemandListening reports whether the service is STARTED and waiting
// for a client, with no process. Caller must hold queueMu.
func (s *ProcessService) onDemandListening() bool {
	return s.demandStart && s.state.Load() == StateStarted
}

// socketShutDown reports, from a poll that asked for POLLRDHUP, that a
// listener had shutdown(2) called on it. That reaches every descriptor of
// the socket: it takes no client any more and polls readable for good, so
// a process was launched on it over and over for nobody. A Unix socket
// shut down for reading alone reports POLLRDHUP without POLLHUP. A FIFO or
// a special file is no socket, and what a hangup of one means is its own.
func socketShutDown(p unix.PollFd) bool {
	if p.Revents&(unix.POLLHUP|unix.POLLRDHUP) == 0 {
		return false
	}
	_, err := unix.GetsockoptInt(int(p.Fd), unix.SOL_SOCKET, unix.SO_TYPE)
	return err == nil
}

// The trigger limit: at most onDemandTriggerBurst launches within
// onDemandTriggerInterval, systemd's TriggerLimitBurst= and
// TriggerLimitIntervalSec= defaults for a socket with Accept=no. A
// client the process never accepted stays in the backlog, so the
// socket is readable again the moment the watcher re-arms: a process
// that fails before it accepts was relaunched in a tight loop by PID 1
// (about 1300 forks a second from a single connect). Like systemd, the
// service is failed when the limit is hit.
//
// Unlike systemd, hitting the limit right after a launch whose process
// exited 0 does not fail the service: the next launch waits until the
// oldest launch leaves the window. A service that serves one client per
// launch and exits must survive a burst of clients (slinit has no
// TriggerLimitBurst= to raise the limit for it), and a process that
// exits 0 without accepting is held to 20 launches every 2 seconds
// rather than relaunched as fast as PID 1 can fork. A failed launch
// (exec failure, non-zero exit, signal, failed pre-start) at the limit
// fails the service, as in systemd.
const (
	onDemandTriggerBurst    = 20
	onDemandTriggerInterval = 2 * time.Second
)

// allowOnDemandTrigger records a launch at now and reports whether it
// is within the trigger limit. Caller must hold queueMu.
func (s *ProcessService) allowOnDemandTrigger(now time.Time) bool {
	if len(s.demandTriggers) == onDemandTriggerBurst {
		if now.Sub(s.demandTriggers[0]) < onDemandTriggerInterval {
			return false
		}
		s.demandTriggers = s.demandTriggers[1:]
	}
	s.demandTriggers = append(s.demandTriggers, now)
	return true
}

// undrainedListener is the first of the service's netlink: and special:
// listeners, "" when it has none. Only a process reads what they hold,
// so one that exits without reading leaves them readable.
func (s *ProcessService) undrainedListener() string {
	paths := s.socketPaths
	if len(paths) == 0 && s.socketPath != "" {
		paths = []string{s.socketPath}
	}
	for _, p := range paths {
		if _, _, special := specialListen(p); special || strings.HasPrefix(p, "netlink:") {
			return p
		}
	}
	return ""
}

// activateOnDemandLocked launches the process for the first client. The
// steps BringUp defers for an on-demand service run here: pre-start
// command, start-delay, fork/exec, post-start command. A failure goes
// back to listening rather than stopping the service, as it would for
// a process that exited. Caller must hold queueMu.
func (s *ProcessService) activateOnDemandLocked() {
	if !s.onDemandListening() || s.pid > 0 {
		return
	}
	now := time.Now()
	if !s.allowOnDemandTrigger(now) {
		if l := s.undrainedListener(); s.demandLastClean && l != "" {
			// A netlink socket or a special file the process exits
			// without reading stays readable, and holding launches
			// back would only slow a loop that never ends; systemd
			// fails the socket (trigger-limit-hit).
			s.services.logger.Error("Service '%s': socket-listen %s still readable after %d launches in %v whose processes exited without reading it, stopping (trigger limit hit)",
				s.serviceName, l, onDemandTriggerBurst, onDemandTriggerInterval)
			s.handleTerminationLocked(ReasonFailed)
			return
		}
		if s.demandLastClean {
			// Held back, not failed: launch once the oldest launch
			// leaves the window.
			wait := s.demandTriggers[0].Add(onDemandTriggerInterval).Sub(now)
			gen := s.demandGen
			crashguard.AfterFunc("service.activateOnDemandLocked timer", wait, func() {
				s.services.queueMu.Lock()
				defer s.services.queueMu.Unlock()
				if s.demandGen != gen {
					return // stopped or re-armed meanwhile
				}
				s.activateOnDemandLocked()
				s.services.processQueuesLocked()
			})
			return
		}
		s.services.logger.Error("Service '%s': socket activated %d times in %v, stopping (trigger limit hit)",
			s.serviceName, onDemandTriggerBurst, onDemandTriggerInterval)
		s.handleTerminationLocked(ReasonFailed)
		return
	}
	s.demandLastClean = false
	if err := s.runAsUnresolved(); err != nil {
		s.services.logger.Error("Service '%s': not launched: %v", s.serviceName, err)
		s.handleTerminationLocked(ReasonFailed)
		return
	}
	s.services.logger.Info("Service '%s': socket activity, launching process", s.serviceName)

	// The pre-start-command, and the env-generator, run off the lock as
	// for any start (BringUp); the service stays STARTED, listening for
	// nothing, meanwhile.
	if len(s.preStartCommand) > 0 || s.envGenerator != "" {
		argv := s.preStartCommand
		cred := s.hookCredential(s.privHooks.PreStart)
		success := s.SuccessExit()
		sandbox := s.hookSandboxLocked(s.privHooks.PreStart, true)
		gen := s.demandGen
		s.startStateHookLocked(hookPreStart,
			func(ctx context.Context) func() error {
				return func() error {
					s.prepareStartEnvCtx(ctx)
					if len(argv) == 0 || ctx.Err() != nil {
						return ctx.Err()
					}
					return s.runHookCommandCtx(ctx, argv, "pre-start-command", cred, success, sandbox)
				}
			},
			func(err error, cancelled bool) {
				switch {
				case s.state.Load() == StateStopping:
					// Stopped meanwhile; the stop waited for us.
					s.discardStartEnv()
					s.services.AddTransitionQueue(s)
				case cancelled || s.demandGen != gen || !s.onDemandListening() || s.pid > 0:
					s.discardStartEnv()
				case err != nil:
					s.services.logger.Error("Service '%s': pre-start-command failed: %v",
						s.serviceName, err)
					s.discardStartEnv()
					s.rearmOnDemandLocked()
				default:
					s.launchOnDemandLocked()
				}
			})
		return
	}
	s.launchOnDemandLocked()
}

// launchOnDemandLocked is the launch for the first client once the
// pre-start-command has run: start-delay, fork/exec, post-start command.
// Caller must hold queueMu.
func (s *ProcessService) launchOnDemandLocked() {
	launch := func() {
		if err := s.startProcess(); err != nil {
			s.services.logger.Error("Service '%s': failed to start: %v", s.serviceName, err)
			s.rearmOnDemandLocked()
			return
		}
		s.newRunInPlace()
		s.launchPostStartCommand()
	}
	if s.startDelay > 0 {
		s.services.logger.Info("Service '%s': waiting %v before start (start-delay)",
			s.serviceName, s.startDelay)
		gen := s.demandGen
		s.startDelayT = crashguard.AfterFunc("service.launchOnDemandLocked timer", s.startDelay, func() {
			s.services.queueMu.Lock()
			defer s.services.queueMu.Unlock()
			s.startDelayT = nil
			if s.demandGen != gen || !s.onDemandListening() || s.pid > 0 {
				return
			}
			launch()
			s.services.processQueuesLocked()
		})
		return
	}
	launch()
}

// rearmOnDemandLocked puts a STARTED on-demand service back to listening
// after its process is gone. Caller must hold queueMu.
func (s *ProcessService) rearmOnDemandLocked() {
	s.stopHealthChecker()
	s.stopCronRunner()
	if err := s.armOnDemand(); err != nil {
		s.demandDeafLocked(err)
		return
	}
	s.services.logger.Info("Service '%s': listening for the next client", s.serviceName)
}

// demandDeafLocked is for a STARTED on-demand service whose sockets could
// not be watched, for want of a descriptor or memory: it has them watched
// again in a while. Left at that, the service stayed STARTED, its clients
// waiting in the backlog for a process nobody would launch. The reason is
// logged once, until a client is seen again. Caller must hold queueMu.
func (s *ProcessService) demandDeafLocked(err error) {
	if !s.demandDeaf {
		s.demandDeaf = true
		s.services.logger.Error("Service '%s': cannot re-arm socket activation: %v; trying again every %v",
			s.serviceName, err, demandRetryDelay)
	}
	gen := s.demandGen
	crashguard.AfterFunc("service.demandDeafLocked timer", demandRetryDelay, func() {
		s.services.queueMu.Lock()
		defer s.services.queueMu.Unlock()
		if s.demandGen != gen || !s.onDemandListening() || s.pid > 0 {
			return // stopped, or armed meanwhile
		}
		if err := s.armOnDemand(); err != nil {
			s.demandDeafLocked(err)
		}
	})
}
