package service

import "testing"

// slinitctl stop --force reaches ForceStopService (pkg/control
// handleStopService). dinit's control.cc answers the same request with
// stop(true) then forced_stop(): the stop drops the activation and sets
// the desired state to STOPPED, the force reaches the dependents.
// ForceStopService only does the second half, so a service with
// restart = yes, or one a dependent still holds, is "stopped" by being
// restarted.
func TestForceStopServiceStopsRestartYesService(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "daemon")
	set.AddService(svc)
	svc.Record().SetAutoRestart(RestartAlways)

	set.StartService(svc)
	if svc.State() != StateStarted {
		t.Fatalf("daemon %v", svc.State())
	}
	gen := svc.Record().startGen.Load()

	set.ForceStopService(svc) // slinitctl stop --force daemon

	if st := svc.State(); st != StateStopped {
		t.Errorf("after stop --force: daemon %v (started again %d time(s)), want STOPPED",
			st, svc.Record().startGen.Load()-gen)
	}
	if svc.Record().IsMarkedActive() {
		t.Errorf("after stop --force: daemon still explicitly activated")
	}
}

func TestForceStopServiceStopsHeldDependency(t *testing.T) {
	set, _ := newTestSet()
	db := NewInternalService(set, "db")
	app := NewInternalService(set, "app")
	set.AddService(db)
	set.AddService(app)
	app.Record().AddDep(db, DepRegular)

	set.StartService(db)
	set.StartService(app)
	gen := db.Record().startGen.Load()

	set.ForceStopService(db) // slinitctl stop --force db: db and app go down

	if db.State() != StateStopped || app.State() != StateStopped {
		t.Errorf("after stop --force db: db %v app %v (db started again %d time(s)), want both STOPPED",
			db.State(), app.State(), db.Record().startGen.Load()-gen)
	}
}
