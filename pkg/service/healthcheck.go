package service

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// HealthChecker runs periodic health checks on a STARTED service.
// Unlike ready-check-command (which polls only during startup), the health
// checker runs continuously while the service is STARTED.
//
// On failure:
//   - The unhealthy callback command is executed (if configured).
//   - After maxFailures consecutive failures, the service is restarted
//     (by signaling the parent to stop, letting auto-restart handle it).
type HealthChecker struct {
	command      []string      // health check command (exit 0 = healthy)
	interval     time.Duration // time between checks
	delay        time.Duration // initial delay before first check
	maxFailures  int           // consecutive failures before restart (0 = never restart)
	unhealthyCmd []string      // command to run on each failure

	svc    Service
	logger ServiceLogger
	onFail func() // called when maxFailures reached (triggers service restart)

	mu       sync.Mutex
	failures int // consecutive failure count
	// notRun counts the checks in a row that could not be run, and
	// notRunLogged is when that was last logged. Only the loop uses them.
	notRun       int
	notRunLogged time.Time
	// left and unhealthyLeft are a check and an unhealthy-command that did
	// not end when they were killed. Likewise. As many checks may be left so
	// as runs of a hook: with one, a service whose check hangs for good was
	// never found unhealthy where that takes two failures.
	left, unhealthyLeft leftBehind
	// cancel ends the loop and kills a check under way; doneCh is
	// closed once the loop has exited. Both are nil while none runs.
	cancel context.CancelFunc
	doneCh chan struct{}
	// atLimit: the loop has given its verdict and is about to end;
	// stopping: Stop has told it to. startAgain is a Start made meanwhile:
	// the loop starts its successor as it exits.
	atLimit, stopping, startAgain bool
	// judged is the process that the last verdict is about.
	judged int
}

// healthNotRunReport is how often a health check that still cannot be run is
// logged again. A test changes it.
var healthNotRunReport = 10 * time.Minute

// runHealthCheck runs one check. A variable so a test can have it fail as
// it does when slinit has no descriptor left.
var runHealthCheck = process.RunAdhoc

// NewHealthChecker creates a new health checker.
func NewHealthChecker(svc Service, cmd []string, interval, delay time.Duration,
	maxFailures int, unhealthyCmd []string, logger ServiceLogger, onFail func()) *HealthChecker {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if maxFailures < 0 {
		maxFailures = 0
	}
	return &HealthChecker{
		command:      cmd,
		interval:     interval,
		delay:        delay,
		maxFailures:  maxFailures,
		unhealthyCmd: unhealthyCmd,
		svc:          svc,
		logger:       logger,
		onFail:       onFail,
		left:         leftBehind{limit: maxHooksLeft},
	}
}

// Start launches the periodic health check goroutine.
func (hc *HealthChecker) Start() {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if hc.cancel != nil {
		hc.startAgain = hc.atLimit || hc.stopping
		return
	}
	hc.startLocked()
}

// startLocked starts the loop. Caller holds mu; none runs.
func (hc *HealthChecker) startLocked() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	hc.cancel = cancel
	hc.doneCh = done
	hc.failures = 0
	crashguard.Go2("service.Start/loop", hc.loop, ctx, done)
}

// running reports whether the checker's loop is running, or will be
// again once it has ended.
func (hc *HealthChecker) running() bool {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	return hc.cancel != nil && (!hc.stopping || hc.startAgain)
}

// Stop ends the health check loop: a check under way is killed, and the loop
// gives no verdict any more. It does not wait for the loop. BringDown calls
// Stop with queueMu held, and a command that is stuck in the kernel keeps
// the loop for hookKillGrace. A Start before the loop has ended follows it.
func (hc *HealthChecker) Stop() {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	hc.startAgain = false
	if hc.cancel != nil {
		hc.stopping = true
		hc.cancel()
	}
}

// ConsecutiveFailures returns the current consecutive failure count.
func (hc *HealthChecker) ConsecutiveFailures() int {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	return hc.failures
}

func (hc *HealthChecker) loop(ctx context.Context, done chan struct{}) {
	defer func() {
		// Reset, so the next Start (after a restart of the service)
		// runs again. Here rather than in Stop: a loop that ended at
		// its failure threshold had no Stop to do it, and every later
		// Start found it still marked running.
		// Under mu with the successor's start, so that a Stop either
		// calls that off or stops it.
		hc.mu.Lock()
		defer hc.mu.Unlock()
		if hc.doneCh == done {
			hc.cancel()
			hc.cancel = nil
			hc.doneCh = nil
		}
		close(done)
		again := hc.startAgain
		hc.atLimit, hc.stopping, hc.startAgain = false, false, false
		if again {
			hc.startLocked()
		}
	}()

	// Initial delay
	if hc.delay > 0 {
		select {
		case <-time.After(hc.delay):
		case <-ctx.Done():
			return
		}
	}

	// First check
	if !hc.checkOnce(ctx) {
		return
	}

	ticker := time.NewTicker(hc.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if !hc.checkOnce(ctx) {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

// commandNotRun reports whether err, of a command slinit was to run, says
// that it was not run for want of something that can be had a little
// later. EAGAIN is fork(2)'s, at a limit on processes (pids.max,
// RLIMIT_NPROC, kernel.pid_max).
func commandNotRun(err error) bool {
	return process.IsShortage(err) || errors.Is(err, syscall.EAGAIN)
}

// checkOnce runs the health check command once.
// Returns false if the loop should exit (stop requested or max failures reached).
func (hc *HealthChecker) checkOnce(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}

	// Frozen or paused, it does not answer. The count of failures stays
	// as it is until a check can tell again.
	if hc.svc.Record().heldStill() {
		return true
	}

	checkCtx, cancel := context.WithTimeout(ctx, hc.interval)
	defer cancel()

	cmd := exec.CommandContext(checkCtx, hc.command[0], hc.command[1:]...)
	// The service's run-as, working directory and environment; it ran as root.
	err := prepareHookCmdFor(checkCtx, hc.svc, cmd)
	if checkCtx.Err() != nil && err != nil {
		if ctx.Err() != nil {
			return false // stopped
		}
		return true // the lock was held for the whole interval: try again next tick
	}
	noUser := err != nil
	if !noUser {
		run := runHealthCheck // read here: the run may outlive the check
		err = hc.left.run(checkCtx, hookKillGrace.Load(), func() error { return run(cmd) })
	}
	if ctx.Err() != nil {
		return false // stopped: the check was cut short, not failed
	}
	if noUser || commandNotRun(err) || errors.Is(err, errLeftBehind) {
		// Not run, for want of its user, a descriptor, memory or a pid, or
		// for an earlier one, which may be of the last run and has counted:
		// that says nothing about the service. Counted as failures, a few
		// such ticks stopped a healthy service, whose new start then
		// failed for the same reason and left it down.
		// It also means that nobody watches the service, and the cause
		// may last (even be the service): say so, without a line per
		// interval.
		hc.notRun++
		if hc.notRun == 1 || time.Since(hc.notRunLogged) >= healthNotRunReport {
			hc.notRunLogged = time.Now()
			hc.logger.Error("Service '%s': health check could not be run, the service is not being checked (%d in a row): %v",
				hc.svc.Name(), hc.notRun, err)
		}
		return true
	}
	if hc.notRun > 0 {
		hc.logger.Info("Service '%s': health check runs again after %d that could not be", hc.svc.Name(), hc.notRun)
		hc.notRun = 0
	}

	if err == nil {
		// Healthy — reset failure counter
		hc.mu.Lock()
		if hc.failures > 0 {
			hc.logger.Info("Service '%s': health check passed (recovered after %d failures)",
				hc.svc.Name(), hc.failures)
		}
		hc.failures = 0
		hc.mu.Unlock()
		return true
	}

	if hc.svc.Record().heldStill() {
		return true // since the check began
	}

	// Unhealthy
	hc.mu.Lock()
	hc.failures++
	failures := hc.failures
	hc.mu.Unlock()

	hc.logger.Info("Service '%s': health check failed (%d/%s): %v",
		hc.svc.Name(), failures, hc.maxFailuresStr(), err)

	// Run unhealthy callback (best-effort, don't block long)
	hc.runUnhealthyCmd(ctx)

	// The process first: with no Stop until after that, it is the one that
	// was checked, not one of a later start.
	hc.judged = hc.svc.PID()
	if ctx.Err() != nil {
		return false
	}

	// Check if we've reached max failures
	if hc.maxFailures > 0 && failures >= hc.maxFailures {
		hc.logger.Error("Service '%s': health check failed %d consecutive times",
			hc.svc.Name(), failures)
		hc.mu.Lock()
		hc.atLimit = true
		hc.mu.Unlock()
		if hc.onFail != nil {
			hc.onFail()
		}
		return false // stop checking — the service is stopped, and restarted per its policy
	}

	return true
}

func (hc *HealthChecker) maxFailuresStr() string {
	if hc.maxFailures <= 0 {
		return "∞"
	}
	return fmt.Sprintf("%d", hc.maxFailures)
}

// runUnhealthyCmd executes the unhealthy callback command.
func (hc *HealthChecker) runUnhealthyCmd(ctx context.Context) {
	if len(hc.unhealthyCmd) == 0 {
		return
	}
	if hc.unhealthyLeft.stuck() {
		hc.logger.Error("Service '%s': unhealthy-command not run: %v", hc.svc.Name(), errLeftBehind)
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, hc.unhealthyCmd[0], hc.unhealthyCmd[1:]...)
	if err := prepareHookCmdFor(ctx, hc.svc, cmd); err != nil { // run-as, working-dir, environment
		if ctx.Err() == nil {
			hc.logger.Error("Service '%s': unhealthy-command not run: %v", hc.svc.Name(), err)
		}
		return
	}
	if err := hc.unhealthyLeft.run(ctx, hookKillGrace.Load(), func() error { return runHookAdhoc(cmd) }); err != nil {
		hc.logger.Info("Service '%s': unhealthy-command failed: %v", hc.svc.Name(), err)
	}
}
