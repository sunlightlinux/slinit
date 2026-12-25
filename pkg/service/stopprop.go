package service

import "slices"

// propagates-stop-to / stop-propagated-from (systemd's PropagatesStopTo=
// and StopPropagatedFrom=): a stop of one service stops the others, which
// need not depend on it. systemd propagates in two places, and slinit
// follows both:
//
//   - The stop or restart asked of the service itself (the transaction's
//     anchor job): its targets get a stop, and theirs on from them (the
//     graceful chain). A stop the service gets from another one, a
//     dependency's or part-of's, propagates nothing: systemd handles the
//     PROPAGATE_STOP_GRACEFUL atom only for the anchor and along its own
//     chain. ServiceSet.StopService is the anchor; a restart asked for
//     passes through it too. A target this service depends on comes back
//     with its start, as systemd turns its stop into a restart there.
//   - The service's own end, with no job (unit_notify's retroactive stop,
//     the BoundBy= half of the atom): its process died or was stopped by
//     its watchdog, health check or runtime-max-sec after it had started.
//     Its restart, if one follows, does not bring them back. Not an
//     automatic restart with restart-mode = direct, which never leaves
//     "active" in systemd.
//
// The link is by name in both directions, as part-of's is, so neither
// side need be loaded and it adds nothing to the dependency graph.

// SetStopPropagation sets propagates-stop-to and stop-propagated-from.
func (sr *ServiceRecord) SetStopPropagation(to, from []string) {
	sr.services.mu.Lock() // stopTargets reads it under mu
	sr.stopTo = to
	sr.services.mu.Unlock()
	sr.setRelation(relStopFrom, from)
}

// stopTargets returns the loaded services a stop of svc reaches: those it
// names in propagates-stop-to and those naming it in stop-propagated-from.
// Caller holds queueMu; takes mu, as partOfMembers.
func (ss *ServiceSet) stopTargets(svc Service) []Service {
	src := svc.Record()
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	var out []Service
	add := func(s Service) {
		if s != nil && s != svc && s.Type() != TypePlaceholder && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, n := range src.stopTo {
		if s, ok := ss.records[n]; ok {
			add(s)
		} else if s, ok := ss.aliases[n]; ok {
			add(s)
		}
	}
	ss.eachNamerLocked(relStopFrom, svc, func(s Service) bool {
		add(s)
		return true
	})
	return out
}

// propagateStop stops every service a stop of svc reaches, and on along
// the chain from each it stopped. One already stopped or on its way down
// is left alone (stopForAnother), which also ends a loop. Caller holds
// queueMu.
func (ss *ServiceSet) propagateStop(svc Service) {
	for _, m := range ss.stopTargets(svc) {
		if ss.stopForAnother(m, "'"+svc.Name()+"' propagates its stop to it") {
			ss.propagateStop(m)
		}
	}
}
