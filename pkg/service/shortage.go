package service

import (
	"errors"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// An automatic restart that a shortage failed.
//
// A start that fails is not tried again (as in dinit): what it failed for, a
// missing program or a bad setting, is there the next time too. A fork
// refused for want of processes, memory or descriptors is another matter: it
// says nothing of the service, and passes. A service with restart = yes that
// ended at such a moment was lost for good.
//
// So an automatic restart that fails for that is a run that ended at once:
// the restart limits count it, and the next one comes after restart-delay.
// Not a start somebody asked for: they hear that it failed.

// startMain starts the main process, launcher or start command. A variable
// so a test can have the fork refused.
var startMain = process.StartProcess

// shortageRetryDelay is the shortest wait before the next try.
var shortageRetryDelay = time.Second

// noteStartError keeps why the start under way fails, for failedToStart.
// Caller holds queueMu.
func (sr *ServiceRecord) noteStartError(err error) { sr.startError = err }

// shortageOf says what err reports slinit or the system to be out of, "" if
// that is not what it reports.
func shortageOf(err error) string {
	switch {
	case !commandNotRun(err):
		return ""
	case errors.Is(err, syscall.EAGAIN):
		return "processes" // fork's, at pids.max, RLIMIT_NPROC, pid_max
	case errors.Is(err, syscall.EMFILE), errors.Is(err, syscall.ENFILE):
		return "file descriptors"
	}
	return "memory"
}

// retryAfterShortage is for a start that has failed with no process left. If
// it is an automatic restart that a shortage failed, it ends as a run does
// that restarts, and true is returned. What waits for the service goes on
// waiting. Caller holds queueMu.
func (sr *ServiceRecord) retryAfterShortage() bool {
	what := shortageOf(sr.startError)
	if what == "" || !sr.autoStart || sr.desired.Load() != StateStarted ||
		sr.pinnedStopped || sr.services.IsShuttingDown() {
		return false
	}
	if m := sr.autoRestartThisRun(); m != RestartAlways && m != RestartOnFailure {
		return false
	}
	if !sr.self.CheckRestart() {
		sr.restartLimitExhausted = true // for Stopped, which says so
		return false
	}
	sr.services.logger.Error("Service '%s': the automatic restart failed as slinit or the system is out of %s for now",
		sr.serviceName, what)
	sr.dropStartSlot()
	sr.stopReason = ReasonExecFailed
	sr.state.Store(StateStopping)
	sr.shortageRetry = true
	sr.Stopped()
	return true
}

// scheduleShortageRetry arms the next try: after restart-delay, with its
// steps, but not at once. Caller holds queueMu.
func (sr *ServiceRecord) scheduleShortageRetry() {
	delay := shortageRetryDelay
	if d, ok := sr.self.(interface{ nextRestartDelay() time.Duration }); ok {
		delay = max(delay, d.nextRestartDelay())
	}
	sr.services.logger.Info("Service '%s': next try in %v", sr.serviceName, delay)
	var t *time.Timer
	t = crashguard.AfterFunc("service.scheduleShortageRetry timer", delay, func() {
		sr.services.queueMu.Lock()
		defer sr.services.queueMu.Unlock()
		if sr.shortageTimer != t {
			return
		}
		sr.shortageTimer = nil
		if sr.state.Load() == StateStopped {
			sr.delayedRestartLocked()
		}
	})
	sr.shortageTimer = t
}

// cancelRestartTimer disarms what is to bring a service with restartPending
// back. Caller holds queueMu.
func (sr *ServiceRecord) cancelRestartTimer() {
	sr.self.CancelPendingRestart()
	if sr.shortageTimer != nil {
		sr.shortageTimer.Stop()
		sr.shortageTimer = nil
	}
}

// delayedRestartLocked is for the timer of a restart, on a STOPPED service:
// it makes the restart, or gives it up if a stop or a stop pin came
// meanwhile. Stopped skipped the inactive transition for the restart to come;
// giving up settles it, or the service stayed counted active for good. Caller
// holds queueMu.
func (sr *ServiceRecord) delayedRestartLocked() {
	if sr.desired.Load() != StateStarted || sr.pinnedStopped {
		sr.abandonPendingRestart()
	} else {
		sr.self.CancelPendingRestart()
		sr.initiateStart()
	}
	sr.services.processQueuesLocked()
}
