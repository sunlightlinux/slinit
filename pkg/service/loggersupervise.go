package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// A logger command used to be started once and forgotten: the parent
// closed the pipe's read end right after the fork and reaped the child
// only so it would not zombie. When the logger then exited — crashed,
// was killed, or simply returned — the pipe had no reader left and the
// SERVICE died of SIGPIPE on its next write. Measured against a logger
// that exits after one second: "process killed by signal broken pipe",
// and with restart = yes, four kills and four restarts in eight
// seconds. A log consumer taking down the thing it logs for is the
// wrong failure direction, and nothing in the daemon noticed.
//
// So slinit keeps the read end open for as long as the service lives
// and hands that same descriptor to each logger it starts. Two things
// follow from holding it rather than relaying through slinit:
//
//   - the service can never see EPIPE, because a reader always exists;
//   - a restarted logger inherits whatever is still in the pipe, so the
//     lines written while it was down are delivered rather than lost.
//
// The cost is that a pipe nobody drains eventually fills and the
// service blocks writing to it. So after restartLimit consecutive
// failures the supervisor drains the pipe itself, which keeps the
// service running — logs are being dropped at that point, and it says
// so once, loudly — and tries the logger again every loggerRetryInterval:
// a fork refused for a few seconds (EAGAIN, ENOMEM) used to cost the
// service its log until its next restart.
const (
	// Consecutive failures before the supervisor drains the pipe and
	// tries only every loggerRetryInterval. A logger that cannot be
	// started in five attempts is most likely misconfigured.
	loggerRestartLimit = 5
)

// loggerRestartDelay is the pause before a logger that exited is started
// again: immortal's. Long enough that one failing on every exec cannot
// spin, short enough that the 64 KiB pipe buffer absorbs a busy service's
// output meanwhile. Both are variables for tests.
var loggerRestartDelay = time.Second

// loggerRetryInterval is how long the supervisor discards the output
// between two attempts once the limit was reached.
var loggerRetryInterval = 30 * time.Second

// loggerSupervisor keeps one logger command running for a service.
type loggerSupervisor struct {
	label   string // "output-logger" / "error-logger", for messages
	svcName string
	argv    []string
	readEnd *os.File // pipe read end, handed to every logger we start
	logger  ServiceLogger

	// running reports whether the service still has a process writing
	// to the pipe. When the SERVICE exits, the parent has already
	// closed the write end, so the pipe reaches EOF and the logger
	// exits of its own accord — correctly. Without this check that
	// looked identical to a crash: every normal stop logged an error
	// and queued a pointless restart, in the window before
	// stopLoggerCommands got around to calling Stop.
	running func() bool

	mu      sync.Mutex
	cmd     *exec.Cmd
	stopped bool
	retired bool // see retire: no more restarts, Stop follows

	done chan struct{}
}

// startLoggerSupervisor creates the pipe, starts the logger command on
// it and returns the write end for the service to use as stdout/stderr.
// The read end stays with the supervisor.
func startLoggerSupervisor(argv []string, svcName, label string, logger ServiceLogger,
	running func() bool) (*os.File, *loggerSupervisor, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	ls := &loggerSupervisor{
		label:   label,
		svcName: svcName,
		argv:    argv,
		readEnd: r,
		logger:  logger,
		running: running,
		done:    make(chan struct{}),
	}
	cmd, err := ls.spawn()
	if err != nil {
		r.Close()
		w.Close()
		return nil, nil, err
	}
	ls.cmd = cmd
	crashguard.Go1("service.startLoggerSupervisor/supervise", ls.supervise, cmd)
	return w, ls, nil
}

// spawn starts one instance of the logger reading from readEnd. Caller
// must not hold mu.
func (ls *loggerSupervisor) spawn() (*exec.Cmd, error) {
	cmd := exec.CommandContext(context.Background(), ls.argv[0], ls.argv[1:]...)
	cmd.Stdin = ls.readEnd
	// The logger's own stdout/stderr go nowhere: a logger that writes
	// to its stdout while being the service's stdout is a feedback loop.
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	process.PrepareAdhoc(cmd) // waited for with process.WaitAdhoc
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

// supervise waits for the current logger and restarts it when it exits
// of its own accord. Returns once the supervisor is stopped or the
// service has closed its end of the pipe.
//
// cmd is the logger already running, handed over rather than looked up:
// a Stop that came before this goroutine did (a service whose start
// failed right after its logger's) had cleared ls.cmd, and the logger
// was then never waited for. Its pidfd stayed open for good, one more
// for every such start.
func (ls *loggerSupervisor) supervise(cmd *exec.Cmd) {
	defer close(ls.done)

	failures := 0
	for {
		if cmd != nil {
			// RunAdhoc's sibling problem: PID 1's reaper can collect
			// this child before Wait sees it. WaitAdhoc registers it
			// with the exit router so the real status comes back
			// instead of ECHILD.
			waitErr := process.WaitAdhoc(cmd)
			ls.releaseReaped(cmd)
			ls.forgetReaped(cmd)
			if ls.isStopped() {
				// We killed it on purpose, or it was retired and
				// read to EOF; nothing to report.
				return
			}
			if ls.running != nil && !ls.running() {
				// The service is gone, so the pipe reached EOF and the
				// logger exited because it had nothing left to read.
				// Expected teardown, not a failure.
				return
			}
			ls.logger.Error("Service '%s': %s %s — restarting it; the service "+
				"keeps running because slinit holds the pipe open",
				ls.svcName, ls.label, describeLoggerExit(waitErr))
		}

		if failures < loggerRestartLimit {
			time.Sleep(loggerRestartDelay)
		} else if !ls.drainFor(loggerRetryInterval) {
			return
		}
		if ls.isStopped() {
			return
		}

		next, err := ls.spawn()
		if err == nil {
			if failures >= loggerRestartLimit {
				ls.logger.Info("Service '%s': %s is running again",
					ls.svcName, ls.label)
			}
			if !ls.setCurrent(next) {
				return
			}
			cmd = next
			failures = 0
			continue
		}
		cmd = nil

		failures++
		switch {
		case failures < loggerRestartLimit:
			ls.logger.Error("Service '%s': %s restart failed (%v), attempt %d of %d",
				ls.svcName, ls.label, err, failures, loggerRestartLimit)
		case failures == loggerRestartLimit:
			ls.logger.Error("Service '%s': %s could not be restarted after %d "+
				"attempts (%v) — draining its output and DISCARDING it so the "+
				"service does not block on a full pipe; trying again every %v",
				ls.svcName, ls.label, loggerRestartLimit, err, loggerRetryInterval)
		}
	}
}

// releaseReaped closes the pidfd os keeps for a logger whose wait found
// no status because PID 1's reaper collected it first; without this it
// stayed open until a GC. WaitAdhoc cannot do it: Release sets Pid to
// -1, and Stop kills the group by -cmd.Process.Pid. Under mu, before
// Stop has the cmd, Release and putting the pid back are one step to
// Stop and PID; once Stop has it, the pidfd is left to the collector.
func (ls *loggerSupervisor) releaseReaped(cmd *exec.Cmd) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.stopped || cmd.ProcessState != nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	cmd.Process.Pid = pid
}

// forgetReaped drops a logger that has been waited for, and sweeps what
// is left of its process group now, while the group id can still only
// be its own. Kept in ls.cmd, it was signalled by Stop — kill(-pid,
// SIGKILL) — whenever Stop came: after a restart-delay, when the next
// start retired this supervisor, by which time the pid number may
// belong to an unrelated process group leader, which was killed.
func (ls *loggerSupervisor) forgetReaped(cmd *exec.Cmd) {
	ls.mu.Lock()
	if ls.cmd != cmd || cmd.Process == nil {
		// Stop has it (and signalled it), or it was never current.
		ls.mu.Unlock()
		return
	}
	pid := cmd.Process.Pid
	ls.cmd = nil
	ls.mu.Unlock()
	if pid > 1 {
		// A wrapper's child that inherited the pipe would keep reading
		// it beside the next logger; the leader was just reaped, so
		// the number cannot have been reused unless the group is empty.
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}

// setCurrent records a logger just started. False when Stop came first:
// the logger is then killed, and waited for here.
func (ls *loggerSupervisor) setCurrent(cmd *exec.Cmd) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.stopped {
		// Stop raced us; do not leave an unowned child behind, nor
		// the pidfd only WaitAdhoc releases.
		_ = cmd.Process.Kill()
		crashguard.Go("service.setCurrent/WaitAdhoc", func() { process.WaitAdhoc(cmd) })
		return false
	}
	ls.cmd = cmd
	return true
}

// isStopped reports whether the supervisor must not restart the logger.
func (ls *loggerSupervisor) isStopped() bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.stopped || ls.retired
}

// loggerRetireGrace bounds how long a retired logger may keep reading
// before it is stopped.
const loggerRetireGrace = time.Second

// retire stops the logger of a service instance that has been replaced,
// without waiting for it. The instance is gone, so the logger reaches
// EOF once it has read what the instance wrote last — often the line
// saying why it died. It is given grace to do so and stopped after it,
// or as soon as it exits. Stopping it at once lost those lines; waiting
// for it here would hold queueMu on a logger that may never read.
func (ls *loggerSupervisor) retire(grace time.Duration) {
	ls.mu.Lock()
	ls.retired = true
	ls.mu.Unlock()
	crashguard.Go("service.retire", func() {
		t := time.NewTimer(grace)
		defer t.Stop()
		select {
		case <-ls.done:
		case <-t.C:
		}
		ls.Stop()
	})
}

// drainFor reads and discards whatever the service writes for d, so a
// service whose logger cannot be started keeps running instead of
// blocking on a full pipe. False when there is nothing more to wait for:
// the write end closed (service gone) or the supervisor was stopped.
//
// It polls: the descriptor is in blocking mode since the first logger
// was given it, so neither a deadline nor Close would end a read.
func (ls *loggerSupervisor) drainFor(d time.Duration) bool {
	rc, err := ls.readEnd.SyscallConn()
	if err != nil {
		return false
	}
	buf := make([]byte, 4096)
	for end := time.Now().Add(d); ; {
		left := time.Until(end)
		if left <= 0 {
			return true
		}
		if ls.isStopped() {
			return false
		}
		n := 1
		cerr := rc.Control(func(fd uintptr) {
			fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
			// A second at most, to notice a Stop.
			if r, _ := unix.Poll(fds, int(min(left, time.Second).Milliseconds())+1); r > 0 {
				n, _ = unix.Read(int(fd), buf)
			}
		})
		if cerr != nil || n == 0 {
			return false // closed by Stop, or the service's end is
		}
	}
}

// Stop kills the logger and releases the pipe read end. Idempotent.
func (ls *loggerSupervisor) Stop() {
	ls.mu.Lock()
	if ls.stopped {
		ls.mu.Unlock()
		return
	}
	ls.stopped = true
	cmd := ls.cmd
	ls.cmd = nil
	ls.mu.Unlock()

	if cmd != nil && cmd.Process != nil {
		// The whole group (the logger runs with Setpgid): a wrapper
		// script's child that inherited the pipe would otherwise keep
		// it open, and a write blocked on it would never fail.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Process.Kill()
	}
	if ls.readEnd != nil {
		_ = ls.readEnd.Close()
	}
}

// PID returns the running logger's pid, or -1. For tests and status.
func (ls *loggerSupervisor) PID() int {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.cmd != nil && ls.cmd.Process != nil {
		return ls.cmd.Process.Pid
	}
	return -1
}

// hasRunningProcess reports whether the service still has a process
// that could be writing to its log pipe. Read lockless, like every
// other reader of state: it is written under queueMu and a stale read
// here only costs one restart attempt either way.
func (s *ProcessService) hasRunningProcess() bool {
	st := s.state.Load()
	return st == StateStarted || st == StateStarting
}

// describeLoggerExit renders a logger's exit for the operational log.
// A clean exit is the common case — a logger that reads to EOF and
// returns 0 — and "exited (<nil>)" is a poor way to say so.
func describeLoggerExit(err error) string {
	if err == nil {
		return "exited cleanly"
	}
	if code, ok := process.ExitCodeOf(err); ok {
		return fmt.Sprintf("exited with status %d", code)
	}
	return fmt.Sprintf("exited: %v", err)
}
