package service

import "testing"

// A dependency stopping for a restart waits for its hard dependents to
// be "fundamentally stopped" (STOPPED, or STARTING waiting for deps), and
// is re-checked only when one calls dependentStopped. A dependent whose
// stop is cancelled by a start (doStart's CanInterruptStop branch) goes
// from STOPPING straight to STARTING-waiting-for-deps without Stopped, so
// nobody re-checks the dependency: it stays STOPPING, and the dependent
// waits for it. dinit relies on such a dependency being interruptible
// too ("they too can be instantly returned to STARTING state"); slinit's
// CanInterruptStop refuses the stop half of a restart, so it is not.
//
//	app -> mid -> db (depends-on), app's stop is slow
//	slinitctl restart db      db, mid, app go down; db waits for mid,
//	                          mid for app
//	slinitctl restart app     app (still STOPPING) restarts: requires mid,
//	                          which takes back its stop, requires db
//	                          (restarting: cannot be interrupted)
//	app's stop ends           db STOPPING for good, mid and app waiting
func TestOverlappingRestartsDoNotWedge(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "mid", "app")
	db, mid, app := sv[0], sv[1], sv[2]
	mid.Record().AddDep(db, DepRegular)
	app.Record().AddDep(mid, DepRegular)

	set.StartService(app)
	app.autoStop = false

	restart := func(s *testSvc) { // handleStopService with the restart flag
		set.MarkRestartingService(s)
		set.StopService(s)
		set.StartService(s)
	}
	restart(db)
	if db.State() != StateStopping || app.State() != StateStopping {
		t.Fatalf("db %v app %v", db.State(), app.State())
	}
	restart(app)

	set.queueMu.Lock()
	app.Stopped() // app's slow stop ends
	set.processQueuesLocked()
	set.queueMu.Unlock()

	for _, s := range sv {
		if s.State() != StateStarted {
			t.Errorf("%s %v (waitingForDeps %v), want every service restarted and STARTED",
				s.Name(), s.State(), s.Record().waitingForDeps)
		}
	}
}
