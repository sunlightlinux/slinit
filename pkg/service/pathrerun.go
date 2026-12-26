package service

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/posixglob"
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

// StartOnPath acts on a path activation of svc, for path: it starts the
// service, checks the conditions of a skipped one again, runs a finished
// job again, or, past the limit, does so later. Once a shutdown has begun
// it does nothing and returns false (see StartActivated). All under one
// hold of queueMu, so that no pin or stop comes between the decision and
// the start.
//
// When nothing was started nor will be, no event has the paths watched
// again (PathRearmOn), so it calls watchNext to have them watched for the
// next change, on a goroutine of its own: that does file I/O.
func (ss *ServiceSet) StartOnPath(svc Service, path string, watchNext func()) bool {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	if ss.IsShuttingDown() {
		return false
	}
	r := svc.Record()
	if ss.activationRefusedLocked(svc, "path activation ("+path+")") {
		crashguard.Go("service.StartOnPath/watchNext", watchNext)
		return true
	}
	st := r.state.Load()
	skipped := st == StateStarted && r.startSkipped
	if skipped || (r.runsJobAgain() && (st == StateStarted || st == StateStopped)) {
		now := time.Now()
		if wait := r.pathRerunWait(now); wait > 0 {
			ss.holdPathRunLocked(svc, path, wait, watchNext)
			return true
		}
		r.notePathRerun(now)
	}
	ss.runPathJobLocked(svc, path)
	return true
}

// holdPathRunLocked runs svc for path once wait is over. The watch stays
// fired meanwhile, so there is one wait at a time. A start or stop of the
// service in between takes its place: its own end has the paths watched
// again. Caller holds queueMu.
func (ss *ServiceSet) holdPathRunLocked(svc Service, path string, wait time.Duration, watchNext func()) {
	ss.logger.Info("Service '%s': path activation (%s): %d runs in %v, the next one waits %v",
		svc.Name(), path, pathRerunBurst, pathRerunInterval, wait.Round(time.Millisecond))
	name, gen, st := svc.Name(), svc.Record().startGen.Load(), svc.State()
	crashguard.AfterFunc("service.holdPathRunLocked timer", wait, func() {
		ss.queueMu.Lock()
		defer ss.queueMu.Unlock()
		// By name: a reload that changed the type has another record in
		// its place, with the start count (CarryState) and the watch of
		// the old one, which is as fired as before.
		svc := ss.FindService(name, false)
		if svc == nil || ss.IsShuttingDown() {
			return
		}
		r := svc.Record()
		if r.startGen.Load() != gen || r.state.Load() != st || !r.startsOnPath(path) {
			return
		}
		// A pin or a dependent may have come during the wait.
		if ss.activationRefusedLocked(svc, "path activation ("+path+")") {
			crashguard.Go("service.holdPathRunLocked/watchNext", watchNext)
			return
		}
		r.notePathRerun(time.Now())
		ss.runPathJobLocked(svc, path)
	})
}

// startsOnPath: path, as the watch has it, is still one of the service's. A
// reload that changed the paths has made new watches for them.
func (sr *ServiceRecord) startsOnPath(path string) bool {
	return slices.ContainsFunc(sr.startOnPaths, func(s StartOnPathSpec) bool {
		if s.Trigger == pathTriggerGlob {
			return slices.ContainsFunc(posixglob.ExpandBraces(filepath.Clean(s.Path)), func(p string) bool {
				ok, err := filepath.Match(posixglob.Pattern(filepath.Clean(p)), path)
				return ok && err == nil
			})
		}
		return filepath.Clean(s.Path) == path
	})
}

// activationRefusedLocked reports, and logs, that svc is not to be started
// or run again as things are, for what: "path activation (PATH)", "mount
// activation (PATH)". Caller holds queueMu.
func (ss *ServiceSet) activationRefusedLocked(svc Service, what string) bool {
	r := svc.Record()
	if r.pinnedStopped {
		ss.logger.Info("Service '%s': %s; pinned stopped, so not started", svc.Name(), what)
		return true
	}
	if r.state.Load() != StateStarted || (!r.startSkipped && !r.runsJobAgain()) {
		return false
	}
	if r.IsStartPinned() {
		ss.logger.Info("Service '%s': %s; pinned started, so not run again", svc.Name(), what)
		return true
	}
	if dept := r.hardDependentUp(); dept != "" {
		// As for a timer (timerFire): the stop would wait for that
		// service, or take it down for good.
		ss.logger.Info("Service '%s': %s; '%s' depends on it and is up, so it is not run again",
			svc.Name(), what, dept)
		return true
	}
	return false
}

// StartOnMount acts on a mount activation of svc, for mp, its
// start-on-mount value: it starts the service, or checks the conditions of
// a skipped one again, as systemd does for a unit the mount unit wants,
// which is inactive then. Once a shutdown has begun it does nothing and
// returns false (see StartActivated).
//
// A scripted service whose command has run is left STARTED: it may be the
// kind that stays up (RemainAfterExit=yes), and one that mounts something
// itself would run itself again.
//
// No limit of its own: what changes the mount table is not the check, and
// mountwatch reads the table 5 times a second at most.
func (ss *ServiceSet) StartOnMount(svc Service, mp string) bool {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	if ss.IsShuttingDown() {
		return false
	}
	if ss.activationRefusedLocked(svc, "mount activation ("+mp+")") {
		return true
	}
	if r := svc.Record(); r.state.Load() == StateStarted && r.startSkipped {
		ss.logger.Info("Service '%s': mount activation (%s); checking its conditions again", svc.Name(), mp)
		r.rerunJob = true
		r.tellNext(nil)
		r.Restart()
	} else {
		ss.logger.Info("Service '%s': mount activation fired (%s)", svc.Name(), mp)
		svc.Start()
	}
	ss.processQueuesLocked()
	return true
}

// runPathJobLocked starts svc for path, over again when it is STARTED
// with nothing running, and tells the run which path it was ($TRIGGER_PATH).
// Caller holds queueMu.
func (ss *ServiceSet) runPathJobLocked(svc Service, path string) {
	r := svc.Record()
	env := pathTriggerEnv(svc.Name(), path)
	switch {
	case r.state.Load() == StateStarted && r.startSkipped:
		ss.logger.Info("Service '%s': path activation (%s); checking its conditions again", svc.Name(), path)
		r.rerunJob = true
		r.tellNext(env)
		r.Restart()
	case r.state.Load() == StateStarted && r.runsJobAgain():
		ss.logger.Info("Service '%s': path activation (%s); running the job again", svc.Name(), path)
		r.rerunJob = true
		r.tellNext(env)
		r.Restart()
	default:
		if r.state.Load() == StateStopped {
			r.notePathStart(path, time.Now())
		}
		r.runLogger().Info("Service '%s': path activation fired (%s)", svc.Name(), path)
		r.wantNewRun()
		r.startWith(env)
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

// The path starts of a service whose runs are logged, in an interval. A
// service that ends with its condition standing (a start-on-path-exists
// file it does not remove) is started again at once, and pathwatch's
// trigger limit stops only one that takes less than 10 ms: a job of 20 ms
// went round some 45 times a second for good, and wrote 600 MB of log a
// day. It still goes round; the log says so once, and leaves the rest of
// the interval out.
const (
	pathLogBurst    = 60
	pathLogInterval = time.Minute
)

// notePathStart counts a start for path, and says whether the run it
// begins is logged. Caller holds queueMu.
func (sr *ServiceRecord) notePathStart(path string, now time.Time) {
	if now.Sub(sr.pathLogFrom) >= pathLogInterval {
		sr.reportQuietRuns(path)
		sr.pathLogFrom = now
	}
	sr.pathLogCount++
	if sr.pathLogCount == pathLogBurst+1 {
		sr.services.logger.Info("Service '%s': path activation (%s): %d starts in %v; the next ones are not logged for %v",
			sr.serviceName, path, pathLogBurst, now.Sub(sr.pathLogFrom).Round(time.Millisecond),
			pathLogInterval-now.Sub(sr.pathLogFrom).Round(time.Second))
		// The path may start nothing more, and no one else would tell.
		from := sr.pathLogFrom
		crashguard.AfterFunc("service.notePathStart timer", pathLogInterval-now.Sub(from), func() {
			sr.services.queueMu.Lock()
			defer sr.services.queueMu.Unlock()
			if sr.pathLogFrom.Equal(from) {
				sr.reportQuietRuns(path)
			}
		})
	}
	sr.quietRun = sr.pathLogCount > pathLogBurst
	if sr.quietRun {
		sr.quietErrs = nil
	}
}

// reportQuietRuns ends an interval: it says how many runs were left out of
// the log and what went wrong in the last of them, which may be why the
// service is down. Caller holds queueMu.
func (sr *ServiceRecord) reportQuietRuns(path string) {
	n, errs := sr.pathLogCount-pathLogBurst, sr.quietErrs
	sr.pathLogFrom, sr.pathLogCount, sr.quietErrs = time.Time{}, 0, nil
	switch {
	case n <= 0:
	case len(errs) == 0:
		sr.services.logger.Info("Service '%s': path activation (%s): %d more starts were not logged", sr.serviceName, path, n)
	default:
		sr.services.logger.Error("Service '%s': path activation (%s): %d more starts were not logged; of the last one: %s",
			sr.serviceName, path, n, strings.Join(errs, "; "))
	}
}

// runLogger is where a run of the service logs its start, its end and its
// failure. One notePathStart leaves out has its errors kept for
// reportQuietRuns instead, until the interval is over. A run that lasts longer
// is not one of those that fill the log, and how it ends must be told. Caller
// holds queueMu.
func (sr *ServiceRecord) runLogger() ServiceLogger {
	if sr.quietRun && time.Since(sr.pathLogFrom) < pathLogInterval {
		return pathQuietLogger{sr}
	}
	return sr.services.logger
}

// maxQuietErrs bounds what is kept of one run: the last ones, as a run that
// recovers many times says only at its end why it does not any more.
const maxQuietErrs = 8

type pathQuietLogger struct{ sr *ServiceRecord }

func (pathQuietLogger) ServiceStarted(string)       {}
func (pathQuietLogger) ServiceStopped(string)       {}
func (pathQuietLogger) Info(string, ...interface{}) {}

func (l pathQuietLogger) ServiceFailed(_ string, depFailed bool) {
	if depFailed {
		l.Error("a dependency failed to start")
	} else {
		l.Error("failed to start")
	}
}

func (l pathQuietLogger) Error(format string, args ...interface{}) {
	if len(l.sr.quietErrs) == maxQuietErrs {
		l.sr.quietErrs = slices.Delete(l.sr.quietErrs, 0, 1)
	}
	m := strings.TrimPrefix(fmt.Sprintf(format, args...), "Service '"+l.sr.serviceName+"': ")
	l.sr.quietErrs = append(l.sr.quietErrs, m)
}
