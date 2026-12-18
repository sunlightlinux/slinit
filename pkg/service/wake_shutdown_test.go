package service

import "testing"

// A wake that comes once a shutdown has begun starts nothing. What it
// started came down again with the dependent it was attached to, but a
// stops-last service is a dependent that waits for everything else to
// stop first: each then waited for the other, and the shutdown for its
// timeout.
func TestWakeDuringShutdownDoesNotBlockStopsLast(t *testing.T) {
	set, _ := newTestSet()
	db, log := NewInternalService(set, "db"), NewInternalService(set, "log")
	app := &slowStopService{}
	app.ServiceRecord = *NewServiceRecord(app, set, "app", TypeInternal)
	for _, s := range []Service{db, log, app} {
		set.AddService(s)
	}
	log.Record().Flags.StopsLast = true
	log.Record().AddDep(db, DepWaitsFor)
	set.StartService(log)
	set.StartService(app)
	set.ForceStopService(db)
	wantState(t, db, StateStopped)
	wantState(t, log, StateStarted)

	set.StopAllServices(ShutdownPoweroff)
	wantState(t, app, StateStopping)
	wantState(t, log, StateStarted) // until app is down
	if set.WakeService(db) {
		t.Errorf("a wake during the shutdown reported a start")
	}
	set.WithGraphLock(func() { app.Stopped(); set.processQueuesLocked() })
	wantState(t, db, StateStopped)
	wantState(t, log, StateStopped)
	wantActive(t, set, 0)
}
