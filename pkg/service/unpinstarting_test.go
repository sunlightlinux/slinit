package service

import (
	"fmt"
	"testing"
)

// A stop asked of a start-pinned service is put off until the pin goes.
// Unpin carried it out only for a STARTED service, so a service pinned
// while STARTING and unpinned before it started kept a stop nobody would
// ever make: the shutdown's own unpin was enough, and the shutdown then
// sat out its emergency timeout.

func assertAllStopped(t *testing.T, set *ServiceSet, svcs ...Service) {
	t.Helper()
	for _, s := range svcs {
		if s.State() != StateStopped {
			t.Errorf("%s still %v at the end (requiredBy %d)", s.Name(), s.State(), s.Record().RequiredBy())
		}
	}
	if n := set.CountActiveServices(); n != 0 {
		t.Errorf("%d services still counted active", n)
	}
}

// (a) `slinitctl --no-wait --pin start trig` for a triggered service
// that is still waiting for its trigger, then a shutdown.
func TestUnpinStartingTriggeredStopsAtShutdown(t *testing.T) {
	set, _ := newTestSet()
	trig := NewTriggeredService(set, "trig")
	set.AddService(trig)

	set.StartServiceUnlessShuttingDown(trig, true)
	if trig.State() != StateStarting {
		t.Fatalf("trig=%v, want STARTING", trig.State())
	}

	set.StopAllServices(ShutdownPoweroff)
	assertAllStopped(t, set, trig)
}

// The same without a shutdown: `start --pin trig`, `stop trig` (put off
// by the pin), `unpin trig`.
func TestUnpinStartingCarriesOutDeferredStop(t *testing.T) {
	set, _ := newTestSet()
	trig := NewTriggeredService(set, "trig")
	set.AddService(trig)

	set.StartServiceUnlessShuttingDown(trig, true)
	set.StopService(trig)
	if trig.State() != StateStarting {
		t.Fatalf("trig=%v after a stop of the pinned service, want STARTING", trig.State())
	}
	set.UnpinService(trig)
	assertAllStopped(t, set, trig)
}

// (b) s1 depends-on s0 (s0 slow to start), s2 waits-for s1. start s2,
// release s2, start --pin s1, shutdown, then s0 completes its start.
func TestUnpinStartingWithSlowDependencyStopsAtShutdown(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "s0", "s1", "s2")
	s0, s1, s2 := svcs[0], svcs[1], svcs[2]
	s0.autoStart = false
	if err := set.AddDependency(s1, s0, DepRegular); err != nil {
		t.Fatal(err)
	}
	if err := set.AddDependency(s2, s1, DepWaitsFor); err != nil {
		t.Fatal(err)
	}

	set.StartServiceUnlessShuttingDown(s2, false)
	set.ReleaseService(s2)
	set.StartServiceUnlessShuttingDown(s1, true)
	set.StopAllServices(ShutdownPoweroff)
	set.WithGraphLock(func() {
		if s0.State() == StateStarting && s0.upReqd {
			s0.Started()
			set.processQueuesLocked()
		}
	})
	assertAllStopped(t, set, s0, s1, s2)
}

// (c) A start-pinned dependent that is STARTING but still waiting for
// another dependency counts as stopped to its hard dependencies, which
// may then stop underneath it while it still holds them. Here the pin
// does not keep d up: it is taken from d (dropDeptPin).
// d stops with in still holding it, so it stays counted active.
func cPinnedStartingSetup(t *testing.T) (*ServiceSet, []*testSvc) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "d", "slow", "in", "top")
	d, slow, in, top := sv[0], sv[1], sv[2], sv[3]
	slow.autoStart = false
	for _, e := range []struct {
		from, to *testSvc
		typ      DependencyType
	}{{slow, d, DepWaitsFor}, {in, slow, DepWaitsFor}, {top, in, DepRegular}} {
		if err := set.AddDependency(e.from, e.to, e.typ); err != nil {
			t.Fatal(err)
		}
	}
	set.StartServiceUnlessShuttingDown(top, true)
	if err := set.AddDependency(in, d, DepRegular); err != nil {
		t.Fatal(err)
	}
	dropDeptPin(set, d)
	if in.State() != StateStarting || !in.IsStartPinned() {
		t.Fatalf("in=%v pinned=%v, want STARTING and pinned", in.State(), in.IsStartPinned())
	}
	return set, sv
}

// dropDeptPin takes from s the pin it has through a dependent. add-dep did
// not pass that pin on once, and what follows has to end well without it.
func dropDeptPin(set *ServiceSet, s *testSvc) {
	set.WithGraphLock(func() { s.deptPinnedStarted = false })
}

func completeStart(set *ServiceSet, s *testSvc) {
	set.WithGraphLock(func() {
		if s.upReqd && s.State() == StateStarting {
			s.Started()
			s.upReqd = false
			set.processQueuesLocked()
		}
	})
}

// d is released by in only after it has stopped.
func TestPinnedStartingDependentReleasesStoppedDependency(t *testing.T) {
	set, sv := cPinnedStartingSetup(t)
	d, slow := sv[0], sv[1]
	set.StopService(d)
	if d.State() != StateStopped || d.Record().RequiredBy() == 0 {
		t.Fatalf("d=%v requiredBy=%d, want STOPPED and still required", d.State(), d.Record().RequiredBy())
	}
	set.StopAllServices(ShutdownPoweroff)
	completeStart(set, slow)
	assertAllStopped(t, set, sv[0], sv[1], sv[2], sv[3])
}

// d, stopped under in, is started again before the shutdown (the restart
// a `slinitctl restart d` makes).
func TestPinnedStartingDependentRestartedDependency(t *testing.T) {
	set, sv := cPinnedStartingSetup(t)
	d, slow := sv[0], sv[1]
	set.MarkRestartingService(d)
	set.StopService(d)
	set.StartService(d)
	set.StopAllServices(ShutdownPoweroff)
	completeStart(set, slow)
	assertAllStopped(t, set, sv[0], sv[1], sv[2], sv[3])
}

// A service pinned only through a pinned dependent (dependency pin) is
// in the same position: top depends-on trig, a triggered service still
// waiting for its trigger. `start --pin top`, `stop --force trig` (put
// off: trig is pinned through top), `unpin top`: losing that pin while
// STARTING did not carry out the forced stop, and both stayed STARTING.
func TestDependencyUnpinStartingStopsService(t *testing.T) {
	set, _ := newTestSet()
	trig := NewTriggeredService(set, "trig")
	set.AddService(trig)
	top := newTestSvc(t, set, "top")
	set.AddService(top)
	if err := set.AddDependency(top, trig, DepRegular); err != nil {
		t.Fatal(err)
	}

	set.StartServiceUnlessShuttingDown(top, true)
	if trig.State() != StateStarting || !trig.IsStartPinned() {
		t.Fatalf("trig=%v pinned=%v, want STARTING and pinned through top", trig.State(), trig.IsStartPinned())
	}
	set.ForceStopService(trig)
	if trig.State() != StateStarting {
		t.Fatalf("trig=%v after a forced stop put off by the pin, want STARTING", trig.State())
	}
	set.UnpinService(top)
	assertAllStopped(t, set, top, trig)
}

// A service pinned while STOPPING, by a `start --pin` that cannot
// interrupt the stop, can stop with the pin up when a forced stop of
// its dependency reaches it: the release of its activation is put off
// by the pin, and Unpin, finding it STOPPED, left it counted active.
func TestUnpinStoppedServiceLeavesActiveCount(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "dep", "svc")
	dep, svc := sv[0], sv[1]
	svc.autoStop = false
	set.StartServiceUnlessShuttingDown(dep, false)
	set.StartServiceUnlessShuttingDown(svc, false)
	set.StopService(svc)
	set.StartServiceUnlessShuttingDown(svc, true)
	if svc.State() != StateStopping || !svc.IsStartPinned() {
		t.Fatalf("svc=%v pinned=%v, want STOPPING and pinned", svc.State(), svc.IsStartPinned())
	}
	if err := set.AddDependency(svc, dep, DepRegular); err != nil {
		t.Fatal(err)
	}
	dropDeptPin(set, dep)
	set.ForceStopService(dep)
	set.WithGraphLock(func() {
		svc.Stopped()
		set.processQueuesLocked()
	})
	set.StopAllServices(ShutdownPoweroff)
	assertAllStopped(t, set, dep, svc)
}

// A pinned service whose dependency failed to start again is stopped at the
// unpin. The dependency had been told to restart while this service, whose
// start cannot be interrupted, was starting; it ran on without it.
func TestUnpinStopsAfterDependencyFailedToRestart(t *testing.T) {
	set, _ := newTestSet()
	app := newTestSvc(t, set, "app")
	app.autoStart = false
	set.AddService(app)
	db := &settleSvc{}
	db.ServiceRecord = *NewServiceRecord(db, set, "db", TypeProcess)
	set.AddService(db)
	if err := set.AddDependency(app, db, DepRegular); err != nil {
		t.Fatal(err)
	}
	set.StartService(app)
	wantState(t, app, StateStarting)
	set.MarkRestartingService(db)
	set.StopService(db)
	set.StartService(db)
	set.StartServiceUnlessShuttingDown(app, true)
	set.WithGraphLock(func() { app.Started(); set.processQueuesLocked() })
	wantState(t, app, StateStarted)
	if st := db.State(); st != StateStopping {
		t.Fatalf("db is %v, want STOPPING", st)
	}
	db.failNext = true
	set.WithGraphLock(func() { db.end(1); set.processQueuesLocked() })
	wantState(t, app, StateStarted)
	if st := db.State(); st != StateStopped {
		t.Fatalf("db is %v, want STOPPED", st)
	}

	set.UnpinService(app)
	wantState(t, app, StateStopped)
	wantActive(t, set, 0)
}

// A restart that a start pin refuses is not made up for at the unpin. The
// restart of a prepared-by dependency with its dependent was, as a forced
// stop: it took down the dependent, which had just been started.
func TestUnpinDoesNotStopAfterARefusedRestart(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "app", "prep")
	app, prep := svcs[0], svcs[1]
	app.autoStop = false
	if err := set.AddDependency(app, prep, DepPreparedBy); err != nil {
		t.Fatal(err)
	}
	set.StartService(app)
	if _, ok := set.RestartService(app); !ok {
		t.Fatal("not restarted")
	}
	wantState(t, app, StateStopping)
	set.StartServiceUnlessShuttingDown(app, true)
	stoppedNow(set, app)
	app.autoStop = true
	wantState(t, app, StateStarted)
	set.UnpinService(app)
	wantState(t, app, StateStarted)
	wantState(t, prep, StateStarted)
	wantCounts(t, app, 2, 1)
	set.StopAllServices(ShutdownPoweroff)
	wantActive(t, set, 0)
}

// A start asked for after a forced stop, which a start that cannot be
// interrupted has put off, is a start of another run. It was lost.
func TestStartAfterADeferredForcedStop(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "job", "app")
	job, app := svcs[0], svcs[1]
	job.autoStart = false
	if err := set.AddDependency(app, job, DepRegular); err != nil {
		t.Fatal(err)
	}
	set.StartService(job)
	set.StartService(app)
	set.ForceStopService(job)
	wantState(t, job, StateStarting)
	set.StartService(job)
	job.autoStart = true
	set.WithGraphLock(func() { job.Started(); set.processQueuesLocked() })
	wantState(t, job, StateStarted)
	wantCounts(t, job, 2, 1)
	wantState(t, app, StateStopped) // the forced stop was its too

	// The stop asked for last holds.
	set.StopService(job)
	job.autoStart = false
	set.StartService(job)
	set.ForceStopService(job)
	set.StartService(job)
	set.StopService(job)
	set.WithGraphLock(func() { job.Started(); set.processQueuesLocked() })
	wantState(t, job, StateStopped)
	wantActive(t, set, 0)
}

// A dependency restarted while the start of a dependent cannot be interrupted
// restarts the dependent once that is up, as it does any other. It was
// stopped for good, unless it has a restart setting of its own.
func TestDependencyRestartDuringAStart(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "db", "mid", "app")
	db, mid, app := svcs[0], svcs[1], svcs[2]
	app.autoStart = false
	for _, d := range [][2]*testSvc{{mid, db}, {app, mid}} {
		if err := set.AddDependency(d[0], d[1], DepRegular); err != nil {
			t.Fatal(err)
		}
	}
	started := func() {
		t.Helper()
		wantState(t, app, StateStarting)
		app.autoStart = true
		set.WithGraphLock(func() { app.Started(); set.processQueuesLocked() })
	}
	set.StartService(app)
	if _, ok := set.RestartService(db); !ok {
		t.Fatal("not restarted")
	}
	started()
	for _, s := range svcs {
		wantState(t, s, StateStarted)
		wantCounts(t, s, 2, 1)
	}

	// A stop for good that comes after it holds.
	set.StopService(app)
	app.autoStart = false
	set.StartService(app)
	set.RestartService(db)
	set.StopService(app)
	started()
	wantState(t, app, StateStopped)
	set.StopAllServices(ShutdownPoweroff)
	wantActive(t, set, 0)
}

// A dependency restarted, or gone by itself, while a dependent is on the stop
// half of its own restart does not call off the start to come. It did,
// unless the dependent has a restart setting.
func TestDependencyRestartDuringARestart(t *testing.T) {
	for _, held := range []bool{false, true} {
		for _, how := range []string{"restart", "stop, start"} {
			for _, dep := range []string{"restart", "crash"} {
				t.Run(fmt.Sprintf("held %v/%s/%s", held, how, dep), func(t *testing.T) {
					set, _ := newTestSet()
					svcs := addTestSvcs(t, set, "db", "app", "boot")
					db, app, boot := svcs[0], svcs[1], svcs[2]
					db.SetAutoRestart(RestartAlways)
					app.autoStop = false
					if err := set.AddDependency(app, db, DepRegular); err != nil {
						t.Fatal(err)
					}
					if err := set.AddDependency(boot, app, DepWaitsFor); err != nil {
						t.Fatal(err)
					}
					set.StartService(db)
					if held {
						set.StartService(boot)
					} else {
						set.StartService(app)
					}
					if how == "restart" {
						set.RestartService(app)
					} else {
						set.StopService(app)
						set.StartService(app)
					}
					wantState(t, app, StateStopping)
					if dep == "restart" {
						set.RestartService(db)
					} else {
						crashSvc(set, db)
					}
					stoppedNow(set, app)
					wantState(t, db, StateStarted)
					wantState(t, app, StateStarted)
					wantCounts(t, app, 2, 1)
					wantCounts(t, db, 2, 1)
					app.autoStop = true
					set.StopAllServices(ShutdownPoweroff)
					wantActive(t, set, 0)
				})
			}
		}
	}
}

// Nor does a release of a dependency that is on its way down.
func TestReleaseOfAStoppingDependency(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "db", "app")
	db, app := svcs[0], svcs[1]
	app.autoStop = false
	if err := set.AddDependency(app, db, DepRegular); err != nil {
		t.Fatal(err)
	}
	set.StartService(app)
	set.StopService(app)
	set.StartService(app)
	wantState(t, db, StateStopping)
	set.ReleaseService(db)
	stoppedNow(set, app)
	wantState(t, app, StateStarted)
	wantState(t, db, StateStarted)
	app.autoStop = true
	set.StopAllServices(ShutdownPoweroff)
	wantActive(t, set, 0)
}

// A pinned service let go of by all, and wanted again since, stays up at the
// unpin. It stopped, and with it the one that requires it.
func TestUnpinOfAServiceWantedAgain(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "db", "app")
	db, app := svcs[0], svcs[1]
	if err := set.AddDependency(app, db, DepRegular); err != nil {
		t.Fatal(err)
	}
	set.StartService(app)
	set.PinStartService(db)
	set.StopService(app)
	wantState(t, db, StateStarted)
	set.StartService(app)
	set.UnpinService(db)
	wantState(t, db, StateStarted)
	wantState(t, app, StateStarted)
	wantCounts(t, db, 1, 0)
	set.StopService(app)
	wantState(t, db, StateStopped)
	wantActive(t, set, 0)
}

// A start that took back its put-off stop can come up with a dependency still
// waiting for its own. The service is then restarted after that dependency. It
// was up without it, for good where only an operator starts what that waits for.
func TestStartedWhileItsDependencyWaits(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		t.Run(fmt.Sprint("pinned ", pinned), func(t *testing.T) {
			set, _ := newTestSet()
			svcs := addTestSvcs(t, set, "gate", "db", "app")
			gate, db, app := svcs[0], svcs[1], svcs[2]
			gate.SetManualStart(true)
			app.autoStart = false
			for _, d := range [][2]*testSvc{{db, gate}, {app, db}} {
				if err := set.AddDependency(d[0], d[1], DepRegular); err != nil {
					t.Fatal(err)
				}
			}
			set.StartService(gate)
			set.StartService(app)
			set.StopService(gate)
			wantState(t, app, StateStarting)
			set.StartServiceUnlessShuttingDown(app, pinned)
			wantState(t, gate, StateStopped)
			wantState(t, db, StateStarting)
			app.autoStart = true
			startedNow(set, app)
			if pinned {
				wantState(t, app, StateStarted)
				set.UnpinService(app)
			}
			wantState(t, app, StateStarting)
			wantCounts(t, app, 1, 1)

			set.StartService(gate)
			for _, s := range svcs {
				wantState(t, s, StateStarted)
			}
			wantCounts(t, app, 2, 1)
			set.StopAllServices(ShutdownPoweroff)
			wantActive(t, set, 0)
		})
	}
}

// What waits for a service that restarts goes on waiting when a dependency of
// that one restarts meanwhile: nothing of it runs yet. Its start was called off.
func TestDependencyRestartKeepsTheWaiting(t *testing.T) {
	for _, how := range []string{"restart", "stop, start", "stop", "restart = yes"} {
		t.Run(how, func(t *testing.T) {
			set, _ := newTestSet()
			svcs := addTestSvcs(t, set, "db", "mid", "app")
			db, mid, app := svcs[0], svcs[1], svcs[2]
			if how == "restart = yes" {
				mid.SetAutoRestart(RestartAlways)
			}
			mid.autoStop = false
			for _, d := range [][2]*testSvc{{mid, db}, {app, mid}} {
				if err := set.AddDependency(d[0], d[1], DepRegular); err != nil {
					t.Fatal(err)
				}
			}
			set.StartService(mid)
			if how == "restart" || how == "restart = yes" {
				set.RestartService(mid)
			} else {
				set.StartService(db) // not to go down with it
				set.StopService(mid)
			}
			if how == "stop, start" {
				set.StartService(mid)
			}
			set.StartService(app)
			wantState(t, app, StateStarting)
			set.RestartService(db)
			stoppedNow(set, mid)
			for _, s := range svcs {
				wantState(t, s, StateStarted)
			}
			wantCounts(t, app, 1, 0)
			mid.autoStop = true
			set.StopAllServices(ShutdownPoweroff)
			wantActive(t, set, 0)
		})
	}
}

// Nor does a start pin that comes after the dependency's restart turn it into
// a stop: the unpin makes the restart that is owed.
func TestUnpinMakesTheRestartPutOff(t *testing.T) {
	for _, up := range []bool{false, true} {
		t.Run(fmt.Sprint("up ", up), func(t *testing.T) {
			set, _ := newTestSet()
			svcs := addTestSvcs(t, set, "db", "app")
			db, app := svcs[0], svcs[1]
			app.autoStart = false
			if err := set.AddDependency(app, db, DepRegular); err != nil {
				t.Fatal(err)
			}
			set.StartService(app)
			set.RestartService(db)
			set.StartServiceUnlessShuttingDown(app, true)
			if !up {
				set.UnpinService(app)
			}
			app.autoStart = true
			startedNow(set, app)
			if up {
				wantState(t, app, StateStarted)
				set.UnpinService(app)
			}
			wantState(t, db, StateStarted)
			wantState(t, app, StateStarted)
			wantCounts(t, app, 2, 1)
			wantCounts(t, db, 2, 1)
			set.StopAllServices(ShutdownPoweroff)
			wantActive(t, set, 0)
		})
	}
}

// A stop for a conflict is another matter. a wants b, conflicts with it, and
// starts c, which requires a, when it ends: the start of b that a asks for on
// its way is given up, and a and c stay up. They must not go round.
func TestConflictEndsAWantedStart(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "a", "b", "c")
	a, b, c := svcs[0], svcs[1], svcs[2]
	for _, s := range svcs {
		s.SetAutoRestart(RestartAlways)
	}
	b.SetAutoRestart(RestartOnSuccess)
	c.delayRestart = true
	a.SetConflicts([]string{"b"})
	a.chainTo, a.Flags.AlwaysChain = "c", true
	if err := set.AddDependency(a, b, DepSoft); err != nil {
		t.Fatal(err)
	}
	if err := set.AddDependency(c, a, DepRegular); err != nil {
		t.Fatal(err)
	}
	set.StartService(a)
	wantState(t, a, StateStarted)
	wantState(t, b, StateStopped)
	wantState(t, c, StateStarted)
	if c.restartArmed {
		t.Error("c waits to start again")
	}
	set.StopAllServices(ShutdownPoweroff)
	wantActive(t, set, 0)
}
