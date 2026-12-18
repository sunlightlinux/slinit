package service

import (
	"testing"
	"time"
)

// Starting and stopping N services looked at every loaded service at each
// start and stop for one that names it in part-of or conflicts: N^2, with
// the scheduling lock held, whether or not any service declares one.
func TestRelationsCostLinear(t *testing.T) {
	ratio := costRatio(1000, func(n int) time.Duration {
		set, boot, base, leaves := sharedBaseSet(n, true)
		begin := time.Now()
		startStopShared(t, set, boot, base, leaves)
		return time.Since(begin)
	})
	if ratio > 9 {
		t.Errorf("4 times the services cost %.1f times the start and stop, want about 4", ratio)
	}
}

// The relations follow the service that declares them through the set:
// declared before or after it is added, taken back, unloaded, and added
// again as it is.
func TestRelationNamersFollowTheSet(t *testing.T) {
	set, _ := newTestSet()
	x := NewInternalService(set, "x")
	set.AddService(x)
	m := NewInternalService(set, "m")
	m.SetPartOf([]string{"x"}) // before it is in the set
	check := func(when string, want ...Service) {
		t.Helper()
		got := set.partOfMembers(x)
		if len(got) != len(want) || len(want) == 1 && got[0] != want[0] {
			t.Errorf("%s: members of x %v, want %v", when, got, want)
		}
	}
	check("m not loaded")
	set.AddService(m)
	check("m loaded", m)
	set.RemoveService(m)
	check("m unloaded")
	set.AddService(m)
	check("m back", m)
	m2 := NewInternalService(set, "m")
	m2.SetPartOf([]string{"x"})
	if !set.ReplaceService(m, m2) {
		t.Fatal("m not replaced")
	}
	check("m replaced", m2)
	m3 := NewInternalService(set, "m")
	if !set.ReplaceService(m2, m3) {
		t.Fatal("m not replaced")
	}
	check("m replaced by one that is part of nothing")
	m3.SetPartOf([]string{"x"})
	check("m part of x again", m3)
	m3.SetPartOf(nil)
	check("m part of nothing")
	late := NewInternalService(set, "late")
	set.AddService(late)
	late.SetPartOf([]string{"x"}) // after it is in the set
	check("late part of x", late)
}

// A conflict reaches the other side whichever declares it, by an alias
// too, and a name that is a service's own is not an alias.
func TestConflictsBothSidesAndAlias(t *testing.T) {
	for _, c := range []struct {
		name    string
		declare func(set *ServiceSet, a, b, other Service)
		stops   bool
	}{
		{"the one starting", func(_ *ServiceSet, a, _, _ Service) { a.Record().SetConflicts([]string{"b"}) }, true},
		{"the one running", func(_ *ServiceSet, _, b, _ Service) { b.Record().SetConflicts([]string{"a"}) }, true},
		{"both", func(_ *ServiceSet, a, b, _ Service) {
			a.Record().SetConflicts([]string{"b", "b"})
			b.Record().SetConflicts([]string{"a"})
		}, true},
		{"by alias", func(set *ServiceSet, a, b, _ Service) {
			set.RegisterAlias("b-alias", b)
			a.Record().SetConflicts([]string{"b-alias"})
		}, true},
		{"an alias that is another service's name", func(set *ServiceSet, a, b, _ Service) {
			set.RegisterAlias("other", b)
			a.Record().SetConflicts([]string{"other"})
		}, false},
		{"itself", func(_ *ServiceSet, a, _, _ Service) { a.Record().SetConflicts([]string{"a"}) }, false},
		{"one not loaded", func(_ *ServiceSet, a, _, _ Service) { a.Record().SetConflicts([]string{"nobody"}) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, _ := newTestSet()
			a, b, other := NewInternalService(set, "a"), NewInternalService(set, "b"), NewInternalService(set, "other")
			for _, s := range []Service{a, b, other} {
				set.AddService(s)
			}
			c.declare(set, a, b, other)
			set.StartService(b)
			set.StartService(a)
			if a.State() != StateStarted {
				t.Errorf("a %v, want it started", a.State())
			}
			if got := b.State() == StateStopped; got != c.stops {
				t.Errorf("b %v after a's start, want stopped: %v", b.State(), c.stops)
			}
		})
	}
}
