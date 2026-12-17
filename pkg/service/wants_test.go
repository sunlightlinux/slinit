package service

import (
	"testing"
	"time"
)

// wants: (DepSoft): the target is held like any dependency and released
// with the dependent; the dependent does not wait for it, and neither its
// failure nor its stop changes the dependent.
func TestWantsHoldsAndDoesNotWait(t *testing.T) {
	set := newDepTestSet()
	a, b := NewInternalService(set, "a"), NewScriptedService(set, "b")
	b.SetStartCommand([]string{"/bin/sleep", "60"})
	b.Record().Flags.StartInterruptible = true
	set.AddService(a)
	set.AddService(b)
	a.Record().AddDep(b, DepSoft)

	set.StartService(a)
	if a.State() != StateStarted || b.State() != StateStarting {
		t.Fatalf("a %v, b %v; want a STARTED beside a STARTING b", a.State(), b.State())
	}
	set.StopService(b) // its start is cancelled, which is nothing to a
	if a.State() != StateStarted {
		t.Errorf("a stop of b left a %v", a.State())
	}
	set.StopService(a)
	if got := waitForState(t, b, StateStopped, 5*time.Second); got != StateStopped || a.State() != StateStopped {
		t.Errorf("after the stop: a %v, b %v", a.State(), got)
	}

	c, d := NewInternalService(set, "c"), NewInternalService(set, "d")
	set.AddService(c)
	set.AddService(d)
	c.Record().AddDep(d, DepSoft)
	set.StartService(c)
	if d.State() != StateStarted {
		t.Fatalf("d is %v", d.State())
	}
	set.StopService(c)
	if d.State() != StateStopped {
		t.Errorf("d is %v after c, the only one that wanted it, stopped", d.State())
	}
}

// An ordering edge holds nothing: a service that x is ordered after stops
// with the last one that needs it, x running or not. Started while x ran,
// it counted x as a holder.
func TestOrderingEdgeHoldsNothing(t *testing.T) {
	for _, ordering := range []DependencyType{DepAfter, DepBefore} {
		set := newDepTestSet()
		a, x, user := NewInternalService(set, "a"), NewInternalService(set, "x"), NewInternalService(set, "user")
		for _, s := range []Service{a, x, user} {
			set.AddService(s)
		}
		x.Record().AddDep(a, ordering)
		user.Record().AddDep(a, DepRegular)
		set.StartService(x)
		set.StartService(user)
		if a.State() != StateStarted {
			t.Fatalf("%v: a is %v", ordering, a.State())
		}
		set.StopService(user)
		if a.State() != StateStopped {
			t.Errorf("%v: a is %v with nothing needing it", ordering, a.State())
		}
		if x.State() != StateStarted {
			t.Errorf("%v: x is %v", ordering, x.State())
		}
	}
}
