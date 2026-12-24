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
