package service

import (
	"slices"
	"time"
)

// on-failure (systemd's OnFailure=): when a service ends failed, with
// no restart to come (its restart policy declined or its restart limit
// ran out), the services it names are started, as systemd starts the
// OnFailure= units when a unit enters the failed state. "Failed" is the
// reading failure-action uses (stoppedAs), except that a start failed
// by a dependency's failure counts only with failure-conditions =
// dependency, as systemd runs no OnFailure= for a dependency job.
//
// The starts are queued, not made from Stopped: a handler whose start
// fails at once (a missing required path, a false assert) would come
// back through Stopped inside the same drain of the queues, and a
// handler naming the failed service, or two naming each other, never
// left it, with queueMu held. processQueuesLocked starts them after the
// drain, and each handler may be started this way at most
// onFailureBurst times in onFailureInterval, systemd's default start
// limit, so a pair that keeps failing ends instead of respawning
// without limit. A service naming itself is skipped.

const (
	onFailureBurst    = 5
	onFailureInterval = 10 * time.Second
)

type onFailureStart struct {
	from string
	name string
	why  string   // "" for on-failure, "on-success", "upholds" (upholds.go)
	env  []string // what the service started is told of from's end (monitorEnvOf)
}

// queueOnFailure queues svc's on-failure starts. Caller holds queueMu.
func (ss *ServiceSet) queueOnFailure(svc Service) {
	env := monitorEnvOf(svc, true)
	for _, name := range svc.Record().onFailure {
		if name == svc.Name() {
			ss.logger.Error("Service '%s': on-failure names the service itself; skipped", svc.Name())
			continue
		}
		ss.onFailureQueue = append(ss.onFailureQueue, onFailureStart{from: svc.Name(), name: name, env: env})
	}
}

// queueOnSuccess queues svc's on-success starts (systemd's OnSuccess=),
// through the same queue and start limit as on-failure. Caller holds
// queueMu.
func (ss *ServiceSet) queueOnSuccess(svc Service) {
	env := monitorEnvOf(svc, false)
	for _, name := range svc.Record().onSuccess {
		if name == svc.Name() {
			ss.logger.Error("Service '%s': on-success names the service itself; skipped", svc.Name())
			continue
		}
		ss.onFailureQueue = append(ss.onFailureQueue, onFailureStart{from: svc.Name(), name: name, why: "on-success", env: env})
	}
}

// startQueuedOnFailure starts what queueOnFailure queued and reports
// whether it started anything, so the queues are drained again. Caller
// holds queueMu.
func (ss *ServiceSet) startQueuedOnFailure() bool {
	if len(ss.onFailureQueue) == 0 {
		return false
	}
	q := ss.onFailureQueue
	ss.onFailureQueue = nil
	if ss.IsShuttingDown() {
		// A start now would not be in the shutdown's set, and the
		// shutdown would wait it out.
		return false
	}
	now := time.Now()
	for _, st := range q {
		h, err := ss.LoadService(st.name)
		if err != nil {
			ss.logger.Error("Service '%s': on-failure: cannot load '%s': %v", st.from, st.name, err)
			continue
		}
		r := h.Record()
		if r.markedDown {
			// The operator's down marker: only an explicit start lifts
			// it, and this one is automatic.
			ss.logger.Info("Service '%s': '%s' is marked down; not started", st.from, st.name)
			continue
		}
		r.onFailureStarts = slices.DeleteFunc(r.onFailureStarts, func(t time.Time) bool {
			return now.Sub(t) >= onFailureInterval
		})
		what := "on-failure"
		if st.why != "" {
			what = st.why
		}
		if st.why == "upholds" && (h.State() != StateStopped || h.Record().pinnedStopped ||
			h.Record().restartPending || !ss.upheldByActive(st.name)) {
			// upholds: up again by now, pinned down, coming back by its
			// own restart-delay, or no upholder up any more (systemd's
			// unit_is_upheld_by_active, checked at dispatch).
			continue
		}
		if len(r.onFailureStarts) >= onFailureBurst {
			ss.logger.Error("Service '%s': %s: '%s' started %d times in %v already; not again",
				st.from, what, st.name, onFailureBurst, onFailureInterval)
			continue
		}
		r.onFailureStarts = append(r.onFailureStarts, now)
		switch st.why {
		case "upholds":
			ss.logger.Info("Service '%s': starting '%s', which it upholds", st.from, st.name)
		case "on-success":
			ss.logger.Info("Service '%s': stopped; starting '%s' (on-success)", st.from, st.name)
		default:
			ss.logger.Info("Service '%s': failed; starting '%s' (on-failure)", st.from, st.name)
		}
		// The run this asks for is told of st.from: also the one that
		// follows a stop under way, or a wait for restart-delay. One that
		// is up already goes on with the environment it has.
		was, had := h.State(), r.monitorEnv.Load()
		fresh := st.env != nil && (was == StateStopped || was == StateStopping)
		if fresh {
			r.monitorEnv.Store(&st.env)
		}
		h.Start()
		if fresh && (h.TargetState() != StateStarted || (was == StateStopping && h.State() != StateStopping)) {
			r.monitorEnv.Store(had) // refused, or the stop called off
		}
	}
	return true
}
