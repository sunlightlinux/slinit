package service

import "testing"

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
