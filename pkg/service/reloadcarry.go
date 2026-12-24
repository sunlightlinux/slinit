package service

// A reload that changes the type of a stopped service puts a new record
// in the place of the old one. What the description does not set has to
// come along, as an update in place keeps it: the holds dependents have
// on it, the operator's pins and down marker, the variables set with
// setenv, and when it last ran.

// CarryState takes over from the record a type-change reload replaces
// what is the service's and not its description's. Called once the edges
// of both are final: the dependents are this record's, the dependencies
// its own, from has none. The old record must be STOPPED with no restart
// pending (IsRestartPending). Caller holds queueMu.
func (sr *ServiceRecord) CarryState(from *ServiceRecord) {
	// A dependent may hold a STOPPED service (manual = yes, a pin): the
	// edge says so, and its release takes this count down again.
	sr.requiredBy, from.requiredBy = from.requiredBy, 0
	sr.startExplicit, from.startExplicit = from.startExplicit, false
	sr.countedActive, from.countedActive = from.countedActive, false
	sr.desired.Store(from.desired.Load())

	sr.pinnedStopped = from.pinnedStopped
	sr.markedDown = from.markedDown
	sr.pinnedStarted = from.pinnedStarted
	sr.deptPinnedStarted = from.deptPinnedStarted
	if sr.IsStartPinned() {
		for _, dep := range sr.dependsOn {
			if toRec := dep.To.Record(); dep.carriesPin() && !toRec.deptPinnedStarted {
				toRec.propPinDpt = true
				sr.services.AddPropQueue(dep.To)
			}
		}
	}

	sr.startRequestTime = from.startRequestTime
	sr.startedTime = from.startedTime
	sr.stoppedTime = from.stoppedTime
	sr.startFailed = from.startFailed
	sr.stopReason = from.stopReason
	sr.onFailureStarts = from.onFailureStarts
	sr.startGen.Store(from.startGen.Load())
	sr.restarts.Store(from.restarts.Load())
	sr.consecutiveRestarts = from.consecutiveRestarts
	sr.restartsOver = from.restartsOver
	sr.gaveUp = from.gaveUp

	from.envMu.Lock()
	defer from.envMu.Unlock()
	for k, v := range from.extraEnv {
		if loaded, ok := from.loadEnv[k]; ok && loaded == v {
			continue // the old description's (load-options)
		}
		sr.SetEnvVar(k, v)
	}
}

// IsRestartPending reports a service STOPPED only until its restart-delay
// is over. Caller holds queueMu (ServiceSet.RestartPending takes it).
func (sr *ServiceRecord) IsRestartPending() bool { return sr.restartPending }

// Hold adds a hold to a service without starting it; Unhold lets it go,
// which stops the service if it was the last. A reload keeps the target of
// an edge it takes away up with it until it is sure of the change. Caller
// holds queueMu.
func (sr *ServiceRecord) Hold() { sr.requiredBy++ }

// Unhold undoes Hold.
func (sr *ServiceRecord) Unhold() { sr.Release(true) }
