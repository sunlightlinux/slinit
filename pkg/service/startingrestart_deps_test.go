package service

import "testing"

// A STARTING service whose start cannot be interrupted (BringUp is under
// way: a process waiting for its readiness notification) is asked to
// stop: it stays STARTING with desired STOPPED, and its release lets go
// of its dependencies. Started again before its start completes, doStart
// returns at once (wasActive, not STOPPING) and nothing takes the
// dependencies back. The start then completes: the service is STARTED
// holding nothing, while its hard dependency, which is waiting for this
// very dependent to stop, stays STOPPING for good.
//
//	slinitctl start app       app (depends-on db) is slow to become ready
//	slinitctl stop db         app's stop is put off until it is up; db
//	                          waits in STOPPING for app
//	slinitctl start app       the operator changes their mind
//	app becomes ready         app STARTED, db STOPPING forever
func TestRestartedStartingServiceRetakesDependencies(t *testing.T) {
	for _, viaRestart := range []bool{false, true} {
		set, _ := newTestSet()
		sv := addTestSvcs(t, set, "db", "app")
		db, app := sv[0], sv[1]
		app.Record().AddDep(db, DepRegular)
		db.autoStop = false
		app.autoStart = false

		set.StartService(app)
		if app.State() != StateStarting || !app.upReqd || db.State() != StateStarted {
			t.Fatalf("app %v (up asked %v), db %v", app.State(), app.upReqd, db.State())
		}

		if viaRestart {
			// slinitctl restart db: the stop half, then the start.
			set.MarkRestartingService(db)
			set.StopService(db)
			set.StartService(db)
		} else {
			set.StopService(db)
		}
		if db.State() != StateStopping {
			t.Fatalf("db %v, want STOPPING (waiting for app)", db.State())
		}

		set.StartService(app) // the operator starts app again

		set.queueMu.Lock()
		app.Started() // app's readiness arrives
		set.processQueuesLocked()
		set.queueMu.Unlock()

		// Let db's stop run to its end, if it was ever let go.
		set.queueMu.Lock()
		if db.State() == StateStopping && db.downReqd {
			db.Stopped()
		}
		set.processQueuesLocked()
		set.queueMu.Unlock()

		if app.State() == StateStarted && db.State() != StateStarted {
			t.Errorf("restart=%v: app STARTED while its hard dependency db is %v (db waitingForDeps=%v, app holds db: %v)",
				viaRestart, db.State(), db.Record().waitingForDeps, app.Record().dependsOn[0].HoldingAcq)
		}
	}
}
