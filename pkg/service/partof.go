package service

// part-of (systemd's PartOf=): a service names others whose stop or
// restart reaches it, without depending on them. A stop asked of one of
// them stops it; a restart of one, automatic or asked for, restarts it
// if it is running. It does not start with them, and a crash that
// leaves them stopped leaves it running, as in systemd, where the stop
// and restart jobs propagate and a unit's own death does not.
//
// The link is kept by name on the service that declares it and looked
// up when one of the named services stops, so it needs neither service
// loaded first, survives either being reloaded or unloaded, and adds
// nothing to the dependency graph (no start, no order, no edge a client
// sees).

// namesLocked returns what list names svc by, "" when it does not: the
// first entry that is its own name, or an alias the set resolves to it (a
// systemd alias symlink the loader followed, a provides), as a by-name
// relation to dbus.service means dbus-broker when that is what dbus loads. A name that is a loaded
// service's own is that service, as FindService resolves it: an alias
// of the same name (a provides) does not match too. Caller holds mu
// (read).
func (ss *ServiceSet) namesLocked(list []string, svc Service) string {
	name := svc.Name()
	for _, n := range list {
		if n == name {
			return n
		}
		if _, real := ss.records[n]; real {
			continue
		}
		if a, ok := ss.aliases[n]; ok && a == svc {
			return n
		}
	}
	return ""
}

// partOfMembers returns the loaded services that name svc in part-of.
// Called under queueMu; takes mu for the records, as
// releaseStopsLastLocked does.
func (ss *ServiceSet) partOfMembers(svc Service) []Service {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	var out []Service
	ss.eachNamerLocked(relPartOf, svc, func(s Service) bool {
		out = append(out, s)
		return true
	})
	return out
}

// propagatePartOfStop stops the services part of svc, as stopDependents
// stops a dependent whose dependency is going away: the stop goes on to
// what depends on them, as systemd's stop job does.
func (ss *ServiceSet) propagatePartOfStop(svc Service) {
	for _, m := range ss.partOfMembers(svc) {
		ss.stopForAnother(m, "it is part of '"+svc.Name()+"'")
	}
}

// stopForAnother stops m because of another service (part-of,
// conflicts), as `slinitctl stop` would: its explicit activation goes
// and what depends on it stops too. One already stopped or on its way
// down is left alone, which also ends a loop; the result says whether m
// was stopped. Caller holds queueMu.
func (ss *ServiceSet) stopForAnother(m Service, why string) bool {
	r := m.Record()
	if r.desired.Load() == StateStopped {
		return false
	}
	if r.state.Load() == StateStopped && !r.restartPending {
		return false
	}
	ss.logger.Info("Service '%s': stopping, as %s", m.Name(), why)
	r.stopNotRestart()
	r.wantStopped()
	r.dropDelayedNote()
	if r.startExplicit {
		r.startExplicit = false
		r.Release(true)
	}
	r.setStopReason(ReasonNormal)
	r.propStop = true
	ss.AddPropQueue(m)
	return true
}

// propagatePartOfRestart restarts the running services part of svc,
// as systemd turns the restart into a try-restart of each: one that is
// not STARTED is left alone. A restart this one took part in carries
// its wave on, so a part-of loop restarts each service once.
// wave says svc's own restart came from one.
func (ss *ServiceSet) propagatePartOfRestart(svc Service, wave bool) {
	src := svc.Record()
	gen := src.partOfGen
	if !wave {
		ss.partOfGen++
		gen = ss.partOfGen
		src.partOfGen = gen
	}
	for _, m := range ss.partOfMembers(svc) {
		r := m.Record()
		if r.partOfGen >= gen || r.state.Load() != StateStarted {
			continue // of this wave already, or of a later one
		}
		if r.IsStartPinned() {
			continue // its next restart is another
		}
		ss.logger.Info("Service '%s': restarting, as it is part of '%s'", m.Name(), svc.Name())
		r.partOfGen = gen
		r.inPartOfWave = true
		r.stopReason = ReasonDepRestart
		r.inUserRestart = true
		r.propStop = true
		ss.AddPropQueue(m)
	}
}

// passPartOfWave has a service that this one's restart restarts, not by
// part-of but as its dependent or as what it is prepared-by, take part in
// the wave this restart came from. This service may be part of that one:
// its start would restart this one once more, and so on for ever. Not one
// a pin keeps up: its next restart is another. Caller holds queueMu.
func (sr *ServiceRecord) passPartOfWave(to *ServiceRecord) {
	if sr.inPartOfWave && !to.IsStartPinned() {
		to.partOfGen = max(to.partOfGen, sr.partOfGen)
		to.inPartOfWave = true
	}
}
