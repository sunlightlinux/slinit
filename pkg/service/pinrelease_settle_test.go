package service

import "testing"

// A release that reaches 0 on a STOPPED service while a start pin is up
// returns early (Release: "if sr.IsStartPinned() { return }"); whoever
// drops the pin later has to settle the service. Unpin did so only for
// a service not parked on a restart delay, and failedToStart and the
// dept-pin recompute in DoPropagation dropped a pin without doing so:
// the service stayed counted active with every record STOPPED, and a
// shutdown waits out its whole timeout.

// Sequence B, on a service parked on its restart delay. Control-reachable:
//
//	db is STOPPING (slow stop), restart-delay set
//	slinitctl start --pin db      cannot interrupt the stop: pinned, desired STARTED
//	slinitctl start app           app (depends-on db) waits for db
//	db's stop completes           restart deferred to the restart-delay timer
//	slinitctl stop db             db is STOPPED: accepted (the STOPPED branch of
//	                              handleStopService does not check the start pin);
//	                              Stop is put off by the pin
//	the restart-delay timer fires desired is STOPPED: abandonPendingRestart; app
//	                              still holds db, so db stays restartPending and
//	                              app is stopped; app's release reaches 0 under
//	                              the pin and returns early
//	shutdown                      Unpin skips a restartPending service: db stays
//	                              counted active, every record STOPPED
func TestPinnedRestartPendingReleasedSettles(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app")
	db, app := sv[0], sv[1]
	db.delayRestart = true
	app.autoStart = false
	app.Record().AddDep(db, DepRegular)

	set.StartService(db)
	db.autoStop = false
	set.ReleaseService(db) // a stop that takes time
	if db.State() != StateStopping {
		t.Fatalf("db %v, want STOPPING", db.State())
	}
	if !set.StartServiceUnlessShuttingDown(db, true) { // slinitctl start --pin db
		t.Fatal("refused")
	}
	set.StartService(app)

	set.queueMu.Lock()
	db.Stopped()
	set.processQueuesLocked()
	set.queueMu.Unlock()
	if !db.restartArmed || db.State() != StateStopped {
		t.Fatalf("db %v armed=%v, want STOPPED on its restart delay", db.State(), db.restartArmed)
	}

	set.StopService(db) // slinitctl stop db: STOPPED branch
	db.fireRestartDelay()

	set.StopAllServices(ShutdownPoweroff)
	for _, s := range sv {
		if s.State() != StateStopped {
			t.Fatalf("%s %v after shutdown", s.Name(), s.State())
		}
	}
	if n := set.CountActiveServices(); n != 0 {
		t.Errorf("every service STOPPED and unpinned, but %d counted active (db restartPending=%v requiredBy=%d): the shutdown waits out its timeout",
			n, db.Record().restartPending, db.Record().requiredBy)
	}
}

// Sequence A of the same bug, through slinitctl stop --force --pin of a
// restart = yes service before ForceStopService set the desired state.
func TestForceStopPinnedRestartingDepUnderDeptPinSettles(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app")
	db, app := sv[0], sv[1]
	db.Record().SetAutoRestart(RestartAlways)
	app.autoStart = false
	app.Record().AddDep(db, DepRegular)

	set.StartService(db)
	db.autoStop = false
	// slinitctl stop --force --pin db, as 4.14 sends it: no Stop(true)
	set.queueMu.Lock()
	db.Record().ForcedStop()
	set.processQueuesLocked()
	db.PinStop()
	set.queueMu.Unlock()
	if db.State() != StateStopping {
		t.Fatalf("db %v, want STOPPING", db.State())
	}
	if !set.StartServiceUnlessShuttingDown(app, true) { // slinitctl start --pin app
		t.Fatal("refused")
	}
	set.queueMu.Lock()
	db.Stopped()
	set.processQueuesLocked()
	set.queueMu.Unlock()

	set.StopAllServices(ShutdownPoweroff)
	if db.State() != StateStopped || app.State() != StateStopped {
		t.Fatalf("db %v app %v", db.State(), app.State())
	}
	if n := set.CountActiveServices(); n != 0 {
		t.Errorf("every service STOPPED and unpinned, but %d counted active (db requiredBy=%d)", n, db.Record().requiredBy)
	}
}
