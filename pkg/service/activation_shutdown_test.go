package service

import "testing"

// Path and mount activation start a service on their own, from a
// goroutine of cmd/slinit. Path activation re-arms when the service
// stops, and fires at once if the path is still there: the shutdown's
// own stop of the service fired it. Started then, after StopAllServices
// had released everything, the service was explicitly active with
// nothing left to stop it, and the shutdown waited for it until the
// emergency timeout, the final kill-all taking its process. Such a start
// is dropped once a shutdown has begun, as auto-restart, upholds, the
// calendar and on-failure already are.
func TestScenarioActivationDuringShutdownStartsNothing(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "watcher")
	db, watcher := sv[0], sv[1]
	watcher.Record().AddDep(db, DepRegular)
	if !set.StartActivated(watcher) {
		t.Fatalf("activation refused before any shutdown")
	}
	wantState(t, watcher, StateStarted)
	wantState(t, db, StateStarted)

	set.StopAllServices(ShutdownPoweroff)
	wantState(t, watcher, StateStopped)
	wantActive(t, set, 0)

	// The re-armed watch fires: the path is still there.
	if set.StartActivated(watcher) {
		t.Errorf("activation during the shutdown reported a start")
	}
	wantState(t, watcher, StateStopped)
	wantState(t, db, StateStopped)
	wantCounts(t, watcher, 1, 1)
	wantCounts(t, db, 1, 1)
	wantActive(t, set, 0)
}

// Today's call, StartService, during a shutdown: what path and mount
// activation did before StartActivated. Kept as the record of the
// consequence: the service comes up and stays active.
func TestScenarioPlainStartDuringShutdownStaysActive(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "watcher")[0]
	set.StopAllServices(ShutdownPoweroff)
	set.StartService(s)
	wantState(t, s, StateStarted)
	wantActive(t, set, 1)
}

// `slinitctl wake` during a shutdown is the operator's and keeps its
// reply. Wake attaches only to a dependent STARTED or STARTING, which the
// shutdown is stopping: the hold it takes is released when that
// dependent stops, so whatever it starts comes down with it and the
// shutdown completes.
func TestScenarioWakeDuringShutdownComesDownWithDependent(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app")
	db, app := sv[0], sv[1]
	app.Record().AddDep(db, DepWaitsFor)
	app.autoStart = false
	set.StartService(app)
	set.WithGraphLock(func() { db.Record().ForcedStop(); set.processQueuesLocked() })
	wantState(t, db, StateStopped)
	wantState(t, app, StateStarting)

	set.StopAllServices(ShutdownPoweroff)
	wantState(t, app, StateStarting) // its start cannot be interrupted
	if !set.WakeService(db) {
		t.Fatalf("wake refused with a STARTING dependent")
	}
	wantState(t, db, StateStarted)
	app.autoStart = true
	startedNow(set, app)
	wantState(t, app, StateStopped)
	wantState(t, db, StateStopped)
	wantActive(t, set, 0)
}
