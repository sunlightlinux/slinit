package service

import (
	"fmt"
	"math/rand"
	"slices"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/costtest"
)

// Starting and stopping N services looked at every loaded service at each
// start and stop for one that names it in part-of or conflicts: N^2, with
// the scheduling lock held, whether or not any service declares one.
func TestRelationsCostLinear(t *testing.T) {
	ratio := costtest.Ratio(9, 1000, func(n int) time.Duration {
		set, boot, base, leaves := sharedBaseSet(n, true)
		return costtest.Time(func() { startStopShared(t, set, boot, base, leaves) })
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
	set.RemoveService(late)
	set.RemoveService(m3)
	if r := set.relNamers[relPartOf]; len(r.of) != 0 || len(r.in) != 0 {
		t.Errorf("kept for services that are gone: %v, %v", r.of, r.in)
	}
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

// Where every service declares a relation, a start or a stop looks at those
// that name it, not at all that name somebody.
func TestRelationsCostLinearWhereAllDeclareOne(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(rec *ServiceRecord, i int)
	}{
		{"conflicts", func(rec *ServiceRecord, i int) { rec.SetConflicts([]string{fmt.Sprintf("not%d", i)}) }},
		{"part-of", func(rec *ServiceRecord, i int) { rec.SetPartOf([]string{fmt.Sprintf("not%d", i)}) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			ratio := costtest.Ratio(9, 1000, func(n int) time.Duration {
				set, _ := newTestSet()
				all := make([]Service, n)
				for i := range all {
					all[i] = NewInternalService(set, fmt.Sprintf("s%d", i))
					c.set(all[i].Record(), i)
					set.AddService(all[i])
				}
				return costtest.Time(func() {
					for _, s := range all {
						set.StartService(s)
					}
					for _, s := range all {
						set.StopService(s)
					}
				})
			})
			if ratio > 9 {
				t.Errorf("4 times the services cost %.1f times the start and stop, want about 4", ratio)
			}
		})
	}
}

// Who names a service is what a look at every list says, each once,
// whatever has changed between two questions: lists, aliases, services
// coming, going and replaced, and records made for one that are not in the
// set yet, or never come to it.
func TestRelationNamersAgreeWithTheScan(t *testing.T) {
	rnd := rand.New(rand.NewSource(7))
	names := []string{"a", "b", "c", "d", "e", "x", "y", "z"} // the last three only as aliases
	found, none := 0, 0
	for g := range 300 {
		set, _ := newTestSet()
		lists := func(s Service) {
			var l []string
			for range rnd.Intn(4) {
				l = append(l, names[rnd.Intn(len(names))])
			}
			s.Record().SetPartOf(l)
		}
		for step := range 60 {
			name := names[rnd.Intn(5)]
			s := set.FindService(name, false)
			switch op := rnd.Intn(9); {
			case op <= 1:
				nu := NewInternalService(set, name)
				if rnd.Intn(3) == 0 {
					nu.Record().SetProvides(names[rnd.Intn(len(names))])
				}
				lists(nu)
				if r, there := set.records[name]; there && op == 0 {
					set.ReplaceService(r, nu)
				} else {
					set.AddService(nu)
				}
			case op == 2:
				lists(NewInternalService(set, name)) // a reload that fails
			case s == nil:
			case op == 3:
				set.RemoveService(s)
			case op <= 5:
				lists(s)
			default:
				set.RegisterAlias(names[rnd.Intn(len(names))], s)
			}
			for _, svc := range set.ListServices() {
				var want, got []string
				for n, s := range set.records {
					if s != svc && set.namesLocked(s.Record().partOf, svc) != "" {
						want = append(want, n)
					}
				}
				for _, s := range set.partOfMembers(svc) {
					got = append(got, s.Name())
				}
				slices.Sort(want)
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Fatalf("set %d, step %d: %s is named by %v, the scan says %v", g, step, svc.Name(), got, want)
				}
				if len(want) > 0 {
					found++
				} else {
					none++
				}
			}
		}
	}
	if found < 2000 || none < 2000 {
		t.Fatalf("%d named, %d not: the test looks at one answer only", found, none)
	}
}
