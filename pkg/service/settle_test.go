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
