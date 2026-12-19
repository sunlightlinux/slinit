package service

import (
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// Path activation of a service that is STARTED with nothing running.
//
// A watch of start-on-path-* fires once and is armed again when the service
// has stopped, as a systemd path unit's is when its service is inactive.
// Two kinds of service stay STARTED in slinit where systemd's unit is
// inactive, and so were never watched again nor started by a later change:
//
//   - one whose start a condition-* skipped. Its conditions are checked
//     again at the next change, as a timer does at each elapse (timerFire);
//   - a scripted service whose command has run. With start-on-path-rerun
//     the job is run again, and the paths are watched again as soon as it
//     has finished. It is a setting, since a scripted service may as well
//     be the kind that stays up (RemainAfterExit=yes), which a path unit
//     does not start again; a .path unit's oneshot gets it when read.

// A job that leaves its condition standing (a start-on-path-exists file it
// does not remove) is due again the moment it ends. systemd's start limit
// then fails the unit, 5 starts in 10 seconds by default, and the path unit
// with it. slinit keeps to the same rate but holds the next run back
// instead, so that a burst of changes does not end the activation.
const (
	pathRerunBurst    = 5
	pathRerunInterval = 10 * time.Second
)

// SetStartOnPathRerun records start-on-path-rerun.
func (sr *ServiceRecord) SetStartOnPathRerun(v bool) { sr.startOnPathRerun = v }

// StartOnPathRerun returns it.
func (sr *ServiceRecord) StartOnPathRerun() bool { return sr.startOnPathRerun }

// runsJobAgain: a scripted service with start-on-path-rerun.
func (sr *ServiceRecord) runsJobAgain() bool {
	_, scripted := sr.self.(*ScriptedService)
	return scripted && sr.startOnPathRerun
}

// PathRearm is what becomes of a service's path watches at an event.
type PathRearm int

const (
	// PathKeep: nothing; another event to come decides.
	PathKeep PathRearm = iota
	// PathWatchAgain: watched again, and fired at once for a condition
	// that holds.
	PathWatchAgain
	// PathWatchNext: watched for the next change; a condition that holds
	// already does not fire.
	PathWatchNext
)

// PathRearmOn says which, for a service event, to a listener: called with
// queueMu held, as listeners are.
func PathRearmOn(svc Service, event ServiceEvent) PathRearm {
	r := svc.Record()
	switch event {
	case EventStopped:
		if r.stoppedToRerun {
			// Between two runs: what the stop and the next run themselves
			// do to the path is not to fire it. EventStarted follows, or
			// EventStopped for a run that failed.
			return PathKeep
		}
		return PathWatchAgain
	case EventStarted:
		switch {
		case r.startSkipped:
			// Not for a condition that still holds: the start would be
			// skipped again, without end.
			return PathWatchNext
		case r.runsJobAgain():
			return PathWatchAgain
		}
	}
	return PathKeep
}

// RerunOnPath acts on a path activation of svc that StartActivated would
// do nothing for, or too often. It returns false when the activation is an
// ordinary start, left to the caller. When nothing was started nor will be,
// no event has the paths watched again (PathRearmOn), so it calls watchNext
// to have them watched for the next change, on a goroutine of its own:
// that does file I/O. path is the one that met its condition.
func (ss *ServiceSet) RerunOnPath(svc Service, path string, watchNext func()) bool {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	if ss.IsShuttingDown() {
		return false // StartActivated refuses it
	}
	r := svc.Record()
	st := r.state.Load()
	skipped := st == StateStarted && r.startSkipped
	if !r.pinnedStopped && !skipped && (!r.runsJobAgain() || (st != StateStarted && st != StateStopped)) {
		return false
	}
	if ss.pathRunRefusedLocked(svc, path) {
		crashguard.Go("service.RerunOnPath/watchNext", watchNext)
		return true
	}
	now := time.Now()
	if wait := r.pathRerunWait(now); wait > 0 {
		ss.logger.Info("Service '%s': path activation (%s): %d runs in %v, the next one waits %v",
			svc.Name(), path, pathRerunBurst, pathRerunInterval, wait.Round(time.Millisecond))
		// The watch stays fired meanwhile, so one wait at a time. A start
		// or stop of the service in between takes its place: its own end
		// has the paths watched again.
		gen := r.startGen.Load()
		crashguard.AfterFunc("service.RerunOnPath timer", wait, func() {
			ss.queueMu.Lock()
			defer ss.queueMu.Unlock()
			if ss.IsShuttingDown() || ss.FindService(svc.Name(), false) != svc ||
				r.startGen.Load() != gen || r.state.Load() != st {
				return
			}
			// A pin or a dependent may have come during the wait.
			if ss.pathRunRefusedLocked(svc, path) {
				crashguard.Go("service.RerunOnPath/watchNext", watchNext)
				return
			}
			r.notePathRerun(time.Now())
			ss.runPathJobLocked(svc, path)
		})
		return true
	}
	r.notePathRerun(now)
	if st == StateStopped {
		return false // an ordinary start, now counted
	}
	ss.runPathJobLocked(svc, path)
	return true
}

// pathRunRefusedLocked reports, and logs, that svc is not to be started or
// run again for path as things are. Caller holds queueMu.
func (ss *ServiceSet) pathRunRefusedLocked(svc Service, path string) bool {
	r := svc.Record()
	if r.pinnedStopped {
		ss.logger.Info("Service '%s': path activation (%s); pinned stopped, so not started", svc.Name(), path)
		return true
	}
	if r.state.Load() != StateStarted {
		return false
	}
	if r.IsStartPinned() {
		ss.logger.Info("Service '%s': path activation (%s); pinned started, so not run again", svc.Name(), path)
		return true
	}
	if r.startSkipped {
		return false
	}
	for _, d := range r.dependents {
		if d.IsHard() && d.From.State() != StateStopped {
			// As for a timer (timerFire): the job's stop would wait for
			// that service, or take it down.
			ss.logger.Info("Service '%s': path activation (%s); '%s' depends on it and is up, so the job is not run again",
				svc.Name(), path, d.From.Name())
			return true
		}
	}
	return false
}

// runPathJobLocked starts svc for path, over again when it is STARTED.
// Caller holds queueMu.
func (ss *ServiceSet) runPathJobLocked(svc Service, path string) {
	r := svc.Record()
	if r.state.Load() == StateStarted {
		if r.startSkipped {
			ss.logger.Info("Service '%s': path activation (%s); checking its conditions again", svc.Name(), path)
		} else {
			ss.logger.Info("Service '%s': path activation (%s); running the job again", svc.Name(), path)
		}
		r.rerunJob = true
		r.Restart()
	} else {
		svc.Start()
	}
	ss.processQueuesLocked()
}

// pathRerunWait is how long the next path activation has to wait to stay
// within the limit. Caller holds queueMu, as for notePathRerun.
func (sr *ServiceRecord) pathRerunWait(now time.Time) time.Duration {
	if len(sr.pathRuns) < pathRerunBurst {
		return 0
	}
	return sr.pathRuns[0].Add(pathRerunInterval).Sub(now)
}

// notePathRerun counts a path activation against the limit.
func (sr *ServiceRecord) notePathRerun(now time.Time) {
	if len(sr.pathRuns) == pathRerunBurst {
		sr.pathRuns = sr.pathRuns[1:]
	}
	sr.pathRuns = append(sr.pathRuns, now)
}
