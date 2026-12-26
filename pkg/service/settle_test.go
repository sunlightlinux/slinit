package service

import "testing"

// Sequences TestServicesSettleAfterRandomOps and TestShutdownAfterRandomOps
// found, each of which left a service STARTING, STOPPING or up for good.

// b, whose start cannot be interrupted, loses the link that wanted it and
// gets it back before it is up: it is wanted again, and stays.
func TestAddDepWantsAServiceThatWasToStop(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "a", "b")
	a, b := svcs[0], svcs[1]
	b.autoStart = false
	a.Record().AddDep(b, DepWaitsFor)
	set.StartService(a)
	set.RemoveDependency(a, b, DepWaitsFor)
	wantState(t, a, StateStarted)
	wantState(t, b, StateStarting)
	if b.TargetState() != StateStopped {
		t.Fatalf("b is wanted %v, nothing wants it", b.TargetState())
	}
	if err := set.AddDependency(a, b, DepWaitsFor); err != nil {
		t.Fatal(err)
	}
	startedNow(set, b)
	wantState(t, b, StateStarted)
	set.StopAllServices(ShutdownHalt)
	wantState(t, b, StateStopped)
	if n := set.CountActiveServices(); n != 0 {
		t.Errorf("%d services active after the shutdown", n)
	}
}

// A start asked for by a holder that lets go before it runs is off.
func TestReleaseCallsOffTheStartItsRequireQueued(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "s")[0]
	set.WithGraphLock(func() {
		s.Record().Require()
		s.Record().Release(true)
		set.processQueuesLocked()
	})
	wantState(t, s, StateStopped)
	if n := set.CountActiveServices(); n != 0 {
		t.Errorf("%d services active, nothing wants one", n)
	}
}

// s, up still, is starting again with its dependency when that fails; app,
// whose start could not be interrupted, came up by then, and waits for s to
// start again. Neither is left up.
func TestFailedDependencyOfAServiceThatIsUpStopsItsDependents(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "dep", "s", "app", "other")
	dep, s, app, other := svcs[0], svcs[1], svcs[2], svcs[3]
	s.Record().AddDep(dep, DepRegular)
	app.Record().AddDep(s, DepRegular)
	other.Record().AddDep(dep, DepRegular)
	app.autoStart, other.autoStop = false, false
	set.StartService(other)
	set.StartService(app)
	restart := func(v *testSvc) { // as two requests
		set.MarkRestartingService(v)
		set.StopService(v)
		set.StartService(v)
	}
	restart(dep) // waits for other
	restart(app) // and s comes back for it
	wantState(t, dep, StateStopping)
	wantState(t, s, StateStarting)
	startedNow(set, app)
	wantState(t, app, StateStarting)
	dep.autoStart = false
	stoppedNow(set, other)
	wantState(t, dep, StateStarting)
	set.WithGraphLock(func() {
		dep.stopReason = ReasonFailed
		dep.failedToStart(false, true)
		set.processQueuesLocked()
	})
	for _, v := range svcs {
		wantState(t, v, StateStopped)
	}
	if n := set.CountActiveServices(); n != 0 {
		t.Errorf("%d services active, want 0", n)
	}
}

// restart-mode = direct keeps the dependents up through an automatic
// restart. One that comes from another service restarts them: the stop
// waited for them, and nothing told them.
func TestDirectServiceRestartedWithAnotherRestartsItsDependents(t *testing.T) {
	for _, tc := range []struct {
		name string
		link func(s, x *testSvc)
	}{
		{"part-of", func(s, x *testSvc) { s.Record().SetPartOf([]string{x.Name()}) }},
		{"dependency", func(s, x *testSvc) { s.Record().AddDep(x, DepRegular) }},
		{"prepared-by", func(s, x *testSvc) { x.Record().AddDep(s, DepPreparedBy) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			svcs := addTestSvcs(t, set, "x", "s", "app")
			x, s, app := svcs[0], svcs[1], svcs[2]
			s.Record().SetRestartMode(RestartModeDirect)
			tc.link(s, x)
			app.Record().AddDep(s, DepRegular)
			set.StartService(x)
			set.StartService(app)
			set.RestartService(x)
			for _, v := range svcs {
				wantState(t, v, StateStarted)
				if v.upCount != 2 {
					t.Errorf("%s started %d times, want 2", v.Name(), v.upCount)
				}
			}
		})
	}
}

// x requires m, which is part of x. A restart of x restarts m, and that
// restarts x, which was still on its way up, once: not m again, and so on.
func TestPartOfARequiredServiceRestartsOnce(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "x", "m")
	x, m := svcs[0], svcs[1]
	x.Record().AddDep(m, DepRegular)
	m.Record().SetPartOf([]string{"x"})
	x.Record().SetAutoRestart(RestartAlways)
	x.delayRestart = true
	set.StartService(x)
	x.downReqd = true // it ends by itself
	x.endProcess(ExitStatus{})
	n := 0
	for ; x.restartArmed; n++ {
		if n == 10 {
			t.Fatalf("x and m restart each other for ever: x %v, m started %d times", x.State(), m.upCount)
		}
		x.fireRestartDelay()
	}
	wantState(t, x, StateStarted)
	wantState(t, m, StateStarted)
	if m.upCount != 2 {
		t.Errorf("m started %d times, want 2", m.upCount)
	}
}

// The same round a prepared-by: x restarts m, which is part of it, that
// restarts app, part of m and prepared-by x, and that x.
func TestPartOfAndPreparedByRestartOnce(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "x", "m", "app")
	x, m, app := svcs[0], svcs[1], svcs[2]
	m.Record().SetPartOf([]string{"x"})
	app.Record().SetPartOf([]string{"m"})
	app.Record().AddDep(x, DepPreparedBy)
	set.StartService(m)
	set.StartService(app)
	m.autoStop = false
	set.RestartService(x)
	n := 0
	for ; m.State() == StateStopping; n++ {
		if n == 10 {
			t.Fatalf("they restart each other for ever: x started %d times, m %d, app %d", x.upCount, m.upCount, app.upCount)
		}
		stoppedNow(set, m)
	}
	if n == 0 {
		t.Fatal("m was not restarted")
	}
	for _, v := range svcs {
		wantState(t, v, StateStarted)
	}
}

// ... and round a dependency that takes x down with it.
func TestPartOfAndPreparedByOfADependencyRestartOnce(t *testing.T) {
	for _, mode := range []RestartMode{RestartModeNormal, RestartModeDirect} {
		t.Run(mode.String(), func(t *testing.T) { partOfRoundADependency(t, mode) })
	}
}

func partOfRoundADependency(t *testing.T, mode RestartMode) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "dep", "x", "m")
	dep, x, m := svcs[0], svcs[1], svcs[2]
	dep.Record().SetRestartMode(mode)
	x.Record().AddDep(dep, DepRegular)
	x.Record().SetAutoRestart(RestartAlways)
	x.delayRestart = true
	m.Record().AddDep(dep, DepPreparedBy)
	m.Record().SetPartOf([]string{"x"})
	set.StartService(x)
	set.StartService(m)
	x.downReqd = true // it ends by itself
	x.endProcess(ExitStatus{})
	n := 0
	for ; x.restartArmed; n++ {
		if n == 10 {
			t.Fatalf("they restart each other for ever: dep started %d times, x %d, m %d", dep.upCount, x.upCount, m.upCount)
		}
		x.fireRestartDelay()
	}
	if n == 0 {
		t.Fatal("x was not restarted")
	}
	for _, v := range svcs {
		wantState(t, v, StateStarted)
	}
}

// stoppingDep is a dependency of app that is on its way down, and has been
// asked to come back by a start of app, which waits for it. It is part of
// all.
func stoppingDep(t *testing.T, pinned string) (set *ServiceSet, all, dep, app *testSvc) {
	t.Helper()
	set, _ = newTestSet()
	svcs := addTestSvcs(t, set, "all", "dep", "app")
	all, dep, app = svcs[0], svcs[1], svcs[2]
	dep.Record().SetPartOf([]string{"all"})
	app.Record().AddDep(dep, DepRegular)
	dep.autoStop = false
	set.StartService(all)
	set.StartService(app)
	set.StopService(dep)
	wantState(t, dep, StateStopping)
	wantState(t, app, StateStopped)
	set.StartServiceUnlessShuttingDown(app, pinned == "app")
	if pinned == "dep" {
		set.StartServiceUnlessShuttingDown(dep, true)
	}
	wantState(t, app, StateStarting)
	return
}

// A stop of all calls the start of dep off, which app's pin keeps from app:
// app has nothing to wait for once it is unpinned, before or after dep is
// down.
func TestUnpinStopsAStartWhoseDependencyWasStopped(t *testing.T) {
	for _, down := range []bool{true, false} {
		t.Run(map[bool]string{true: "down", false: "going down"}[down], func(t *testing.T) {
			set, all, dep, app := stoppingDep(t, "app")
			set.StopService(all)
			if down {
				stoppedNow(set, dep)
				wantState(t, dep, StateStopped)
			}
			wantState(t, app, StateStarting) // pinned
			set.UnpinService(app)
			wantState(t, app, StateStopped)
			if !down {
				stoppedNow(set, dep)
			}
			wantState(t, dep, StateStopped)
			if n := set.CountActiveServices(); n != 0 {
				t.Errorf("%d services active, want 0", n)
			}
		})
	}
}

// One that is started by hand only is waited for all the same.
func TestUnpinKeepsAStartThatWaitsForAManualService(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "dep", "app")
	dep, app := svcs[0], svcs[1]
	app.Record().AddDep(dep, DepRegular)
	dep.Record().SetManualStart(true)
	set.StartServiceUnlessShuttingDown(app, true)
	wantState(t, app, StateStarting)
	set.UnpinService(app)
	wantState(t, app, StateStarting)
	set.StartService(dep)
	wantState(t, app, StateStarted)
}

// The dependency is the one that is pinned: the pin refuses the stop, but
// dep was on its way down already. app hears when it is.
func TestPinnedDependencyThatStoppedStopsWhoWaitsForIt(t *testing.T) {
	set, all, dep, app := stoppingDep(t, "dep")
	set.StopService(all)
	stoppedNow(set, dep)
	wantState(t, dep, StateStopped)
	wantState(t, app, StateStopped)
	set.UnpinService(dep)
	if n := set.CountActiveServices(); n != 0 {
		t.Errorf("%d services active, want 0", n)
	}
}

// The wave a service was given goes when it comes up without the restart, or
// when a pin kept it up: its own next restart restarts what is part of it.
func TestPartOfWaveDoesNotOutliveItsRestart(t *testing.T) {
	t.Run("stop taken back", func(t *testing.T) {
		set, _ := newTestSet()
		svcs := addTestSvcs(t, set, "x", "s", "app", "q")
		x, s, app, q := svcs[0], svcs[1], svcs[2], svcs[3]
		s.Record().SetPartOf([]string{"x"})
		app.Record().AddDep(s, DepRegular)
		q.Record().SetPartOf([]string{"x", "app"})
		set.StartService(x)
		set.StartService(s)
		set.StartService(q)
		app.autoStart, app.interruptible = false, false
		set.StartService(app)
		wantState(t, app, StateStarting)
		set.RestartService(x)
		set.StartService(s) // takes its stop back, which waits for app
		startedNow(set, app)
		wantState(t, app, StateStarted)
		app.autoStart = true
		n := q.upCount
		set.RestartService(app)
		wantState(t, app, StateStarted)
		if q.upCount != n+1 {
			t.Errorf("a restart of app restarted q %d times, want once", q.upCount-n)
		}
	})
	t.Run("pinned", func(t *testing.T) {
		set, _ := newTestSet()
		svcs := addTestSvcs(t, set, "x", "m", "q")
		x, m, q := svcs[0], svcs[1], svcs[2]
		m.Record().SetPartOf([]string{"x"})
		q.Record().SetPartOf([]string{"x", "m"})
		for _, s := range svcs {
			set.StartService(s)
		}
		set.PinStartService(m)
		set.RestartService(x)
		set.UnpinService(m)
		n, up := q.upCount, m.upCount
		set.RestartService(m)
		if m.upCount != up+1 || q.upCount != n+1 {
			t.Errorf("m restarted %d and q %d times, want once each", m.upCount-up, q.upCount-n)
		}
	})
}

// Two restarts at once on one ring of part-of come to rest.
func TestTwoPartOfWavesOnARingEnd(t *testing.T) {
	set, _ := newTestSet()
	names := []string{"a", "b", "c", "d", "e", "f"}
	svcs := addTestSvcs(t, set, names...)
	for i, s := range svcs {
		s.Record().SetPartOf([]string{names[(i+5)%6]})
	}
	for _, s := range svcs {
		set.StartService(s)
		s.autoStop = false
	}
	set.RestartService(svcs[0])
	set.RestartService(svcs[3])
	for round := 0; ; round++ {
		if round == 50 {
			t.Fatal("the restarts go round for ever")
		}
		var down []*testSvc
		for _, s := range svcs {
			if s.State() == StateStopping {
				down = append(down, s)
			}
		}
		if len(down) == 0 {
			break
		}
		for _, s := range down {
			stoppedNow(set, s)
		}
	}
	for _, s := range svcs {
		wantState(t, s, StateStarted)
	}
}
