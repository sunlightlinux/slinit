package service

import "time"

// stability-sec and restart-max-consecutive: systemd's StabilitySec= and
// RestartMaxConsecutive= (v264).
//
// consecutiveRestarts counts the automatic restarts since the service was
// last stable: up for stability-sec. There is no timer behind it. Whether
// a run was stable is asked when the run ends, or when somebody looks
// (NConsecutiveRestarts in show), from the time it came up: nothing can
// fire after a stop, and a reload that changes stability-sec counts from
// that same time, as systemd does over a daemon-reload.

// defaultStability is what systemd gives a service that cannot say when
// it has finished starting (Type=simple, exec and idle).
const defaultStability = 5 * time.Minute

// SetStability sets stability-sec; set is false when the description has
// none.
func (sr *ServiceRecord) SetStability(d time.Duration, set bool) {
	sr.stability, sr.stabilitySet = d, set
}

// SetRestartMaxConsecutive sets restart-max-consecutive; negative for no
// limit.
func (sr *ServiceRecord) SetRestartMaxConsecutive(n int) {
	sr.restartMaxConsecutive, sr.restartMaxConsecutiveSet = n, n >= 0
}

// stableAfter is how long the service must be up to be stable, and
// whether it ever is. Without stability-sec that is systemd's default for
// the type, but only once restart-max-consecutive asks for the count: with
// neither, the restart backoff starts over when it always did, on an
// explicit start or reset-failed (restart-steps), or with
// restart-limit-interval (restart-delay-step). A service with no process
// is stable once it is up, as a Type=oneshot is.
func (sr *ServiceRecord) stableAfter() (time.Duration, bool) {
	switch {
	case sr.recordType != TypeProcess && sr.recordType != TypeBGProcess:
		return 0, true
	case sr.stabilitySet:
		return sr.stability, sr.stability < maxStability
	case !sr.restartMaxConsecutiveSet:
		return 0, false
	case sr.recordType == TypeBGProcess:
		return 0, true
	}
	if r, ok := sr.self.(interface{ tellsReady() bool }); ok && r.tellsReady() {
		return 0, true
	}
	return defaultStability, true
}

// maxStability: from here on a duration means infinity. The parser gives
// 1<<62-1 for "infinity" and for anything as long (secondsToDuration).
const maxStability = time.Duration(1<<62 - 1)

// stabilityDecides reports that being stable, and not
// restart-limit-interval, starts the restart backoff over.
func (sr *ServiceRecord) stabilityDecides() bool {
	return sr.stabilitySet || sr.restartMaxConsecutiveSet
}

// runIsUp notes that a run of the service has come up: its start is over,
// or a smooth recovery's process runs (is ready). Not for one that was up
// already. Caller holds queueMu.
func (sr *ServiceRecord) runIsUp(now time.Time) {
	if sr.upSince.IsZero() {
		sr.upSince = now
	}
}

// stableNow reports whether the run that is up has been so for long
// enough. Caller holds queueMu.
func (sr *ServiceRecord) stableNow() bool {
	after, ever := sr.stableAfter()
	return ever && !sr.upSince.IsZero() && (after == 0 || time.Since(sr.upSince) >= after)
}

// runEnds takes note of the end of a run, before it counts for anything:
// if it was stable the restarts before it are forgotten. Again for the
// same run, it does nothing. Caller holds queueMu.
func (sr *ServiceRecord) runEnds() {
	if sr.stableNow() {
		if sr.consecutiveRestarts > 0 {
			sr.services.logger.Info("Service '%s': it was stable, up for %v; the consecutive restart count starts over from %d",
				sr.serviceName, time.Since(sr.upSince).Round(time.Millisecond), sr.consecutiveRestarts)
		}
		sr.resetRestartCounts()
	}
	sr.upSince = time.Time{}
}

// resetRestartCounts starts the count of consecutive restarts over, and
// with it restart-steps; restart-delay-step too, where that does not go by
// restart-limit-interval. Caller holds queueMu.
func (sr *ServiceRecord) resetRestartCounts() {
	sr.backoffRestarts = 0
	sr.consecutiveRestarts = 0
	if b, ok := sr.self.(interface{ resetDelayStep() }); ok && sr.stabilityDecides() {
		b.resetDelayStep()
	}
}

// newStart is told of every start from STOPPED. One after a stop that no
// automatic restart was to follow begins a new count, whoever asked for
// it: startWith sees only an explicit start, and a service that a
// dependent brought up after it had reached restart-max-consecutive was
// never restarted again. The count is kept until then, for show, as
// systemd keeps it. With neither directive restart-steps goes on from
// where it was, as ever. Caller holds queueMu.
func (sr *ServiceRecord) newStart() {
	if !sr.restartsOver {
		return
	}
	sr.restartsOver = false
	sr.consecutiveRestarts = 0
	if sr.stabilityDecides() {
		sr.resetRestartCounts()
	}
}

// ConsecutiveRestarts is the number of automatic restarts since the
// service was last stable (systemd's NConsecutiveRestarts).
func (sr *ServiceRecord) ConsecutiveRestarts() int {
	if sr.stableNow() {
		return 0
	}
	return sr.consecutiveRestarts
}

// startAfterStop is told of a start that comes before a stop is done. If
// that stop was asked for, the row of restarts ended with it, as it does
// where the stop is done first (newStart). Not so for the stop of a
// restart, nor at the limit, which Stopped still has to act on. A forced
// stop can be a dying service's own, and a start for a dependent (asked
// false) then that dependent's automatic restart. Caller holds queueMu.
func (sr *ServiceRecord) startAfterStop(asked bool) {
	if sr.state.Load() == StateStopping && sr.desired.Load() == StateStopped &&
		!sr.restartLimitExhausted && (asked || !sr.forceStop) {
		sr.restartsOver = true
		sr.newStart()
	}
}

// atConsecutiveLimit reports that the restarts so far are as many as
// restart-max-consecutive allows. Caller holds queueMu.
func (sr *ServiceRecord) atConsecutiveLimit() bool {
	return sr.restartMaxConsecutiveSet && sr.consecutiveRestarts >= sr.restartMaxConsecutive
}

// consecutiveLimitReached is the first question of CheckRestart: whether
// restart-max-consecutive refuses another automatic restart. The run is
// over (runEnds) for whoever asks. Caller holds queueMu.
func (sr *ServiceRecord) consecutiveLimitReached() bool {
	sr.runEnds()
	denied := sr.atConsecutiveLimit()
	if denied && !sr.consecutiveDenied { // a smooth recovery's stop asks again
		sr.runLogger().Error("Service '%s': not restarting, %d consecutive restarts reached restart-max-consecutive",
			sr.serviceName, sr.consecutiveRestarts)
	}
	sr.consecutiveDenied = denied
	return denied
}
