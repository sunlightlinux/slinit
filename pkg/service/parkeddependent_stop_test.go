package service

import "testing"

// A hard dependent parked on its restart-delay timer (STOPPED, desired
// STARTED, restartPending, still holding its dependency) is skipped by
// the desired-state propagation in stopDependents: that block runs only
// for a dependent not STOPPED, though the comment above it says one
// parked on a restart delay "still has to learn it is not wanted any
// more". So a stop of the dependency leaves the dependent wanting to
// start; the timer fires, the dependent starts again, and waits for good
// for a dependency that is STOPPED, desired STOPPED, and held by it (so
// also still counted active).
//
//	app (depends-on db) restart = yes, restart-delay = N; app crashes:
//	                                  parked on its restart delay
//	slinitctl stop db                 db stops (app is STOPPED: no wait)
//	app's restart delay expires       app STARTING, waiting on db, forever
func TestStopDependencyStopsParkedDependent(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app")
	db, app := sv[0], sv[1]
	app.Record().AddDep(db, DepRegular)
	app.Record().SetAutoRestart(RestartAlways)
	app.delayRestart = true

	set.StartService(app)
	if app.State() != StateStarted || db.State() != StateStarted {
		t.Fatalf("app %v db %v", app.State(), db.State())
	}

	// app's process dies (ProcessService.handleTerminationLocked).
	set.queueMu.Lock()
	app.Record().stopReason = ReasonTerminated
	app.Record().forceStop = true
	app.Record().doStop(false)
	set.processQueuesLocked()
	set.queueMu.Unlock()
	if !app.restartArmed || app.State() != StateStopped {
		t.Fatalf("app %v armed=%v, want parked on its restart delay", app.State(), app.restartArmed)
	}

	set.StopService(db) // slinitctl stop db
	if db.State() != StateStopped {
		t.Fatalf("db %v, want STOPPED", db.State())
	}

	app.fireRestartDelay()

	if app.State() == StateStarting {
		t.Errorf("app STARTING (waitingForDeps=%v) on db %v desired %v requiredBy %d: waits for good; app desired %v",
			app.Record().waitingForDeps, db.State(), db.TargetState(), db.Record().requiredBy, app.TargetState())
	}
	set.StopAllServices(ShutdownPoweroff)
	app.fireRestartDelay()
	if n := set.CountActiveServices(); n != 0 {
		t.Errorf("after shutdown %d counted active (app %v, db %v)", n, app.State(), db.State())
	}
}
