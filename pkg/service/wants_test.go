package service

import (
	"path/filepath"
	"strings"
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

// b, which a wants and comes before, starts after a start of a that
// fails, in whatever way, or that is stopped, as its own job does in
// systemd. It is then up in its own right: a stop of it ends it, and
// nothing of a's is left on it.
func TestWantedStartsAfterAFailedStart(t *testing.T) {
	sleepy := []string{"/bin/sleep", "60"}
	for _, c := range []struct {
		name  string
		setup func(set *ServiceSet, dir string, a, dep *ScriptedService)
		act   func(set *ServiceSet, a, dep *ScriptedService)
	}{
		{"exit status", func(_ *ServiceSet, _ string, a, _ *ScriptedService) {
			a.SetStartCommand([]string{"/bin/sh", "-c", "sleep 0.1; exit 1"})
		}, nil},
		{"restart = yes", func(_ *ServiceSet, _ string, a, _ *ScriptedService) {
			a.SetStartCommand([]string{"/bin/false"})
			a.SetAutoRestart(RestartAlways)
		}, nil},
		{"not executable", func(_ *ServiceSet, dir string, a, _ *ScriptedService) {
			a.SetStartCommand([]string{dir + "/none"})
		}, nil},
		{"timeout", func(_ *ServiceSet, _ string, a, _ *ScriptedService) {
			a.SetStartCommand(sleepy)
			a.SetStartTimeout(100 * time.Millisecond)
		}, nil},
		{"dependency failed", func(_ *ServiceSet, _ string, _, dep *ScriptedService) {
			dep.SetStartCommand([]string{"/bin/sh", "-c", "sleep 0.1; exit 1"})
		}, nil},
		{"pinned dependency", func(_ *ServiceSet, _ string, _, dep *ScriptedService) { dep.PinStop() }, nil},
		{"finish-command", func(_ *ServiceSet, _ string, a, _ *ScriptedService) {
			a.SetStartCommand([]string{"/bin/false"})
			a.SetFinishCommand([]string{"/bin/sh", "-c", "sleep 0.3"})
		}, nil},
		{"stopped", func(_ *ServiceSet, _ string, a, _ *ScriptedService) {
			a.SetStartCommand(sleepy)
			a.Flags.StartInterruptible = true
		}, func(set *ServiceSet, a, _ *ScriptedService) { set.StopService(a) }},
		{"stopped while it waits", func(_ *ServiceSet, _ string, _, dep *ScriptedService) {
			dep.SetStartCommand(sleepy)
			dep.Flags.StartInterruptible = true
		}, func(set *ServiceSet, a, _ *ScriptedService) { set.StopService(a) }},
		{"its dependency stopped", func(_ *ServiceSet, _ string, a, _ *ScriptedService) {
			a.SetStartCommand(sleepy)
			a.Flags.StartInterruptible = true
		}, func(set *ServiceSet, _, dep *ScriptedService) { set.ForceStopService(dep) }},
	} {
		// held: a target wants a, which is not started by hand.
		for _, held := range []bool{false, true} {
			t.Run(c.name+map[bool]string{true: ", for a target"}[held], func(t *testing.T) {
				dir := t.TempDir()
				set, _ := newTestSet()
				a, b, dep := NewScriptedService(set, "a"), NewScriptedService(set, "b"), NewScriptedService(set, "dep")
				target := NewInternalService(set, "target")
				a.SetStartCommand([]string{"/bin/true"})
				b.SetStartCommand(logTo(dir, "b"))
				dep.SetStartCommand([]string{"/bin/true"})
				c.setup(set, dir, a, dep)
				for _, s := range []Service{a, b, dep, target} {
					set.AddService(s)
				}
				a.AddDep(dep, DepRegular)
				a.AddDep(b, DepSoft)
				b.AddDep(a, DepBefore)
				target.AddDep(a, DepWaitsFor)
				first := Service(a)
				if held {
					first = target
				}
				set.StartService(first)
				if c.act != nil {
					time.Sleep(150 * time.Millisecond)
					if b.State() != StateStarting || len(readLog(dir)) != 0 {
						t.Fatalf("b is %v, ran %q, before a is up", b.State(), readLog(dir))
					}
					c.act(set, a, dep)
				}
				mustReachState(t, b, StateStarted)
				mustReachState(t, a, StateStopped)
				if b.requiredBy != 1 || !b.startExplicit {
					t.Errorf("b: %d holds, explicit %v", b.requiredBy, b.startExplicit)
				}
				time.Sleep(50 * time.Millisecond)
				if b.State() != StateStarted {
					t.Errorf("b did not stay up: %v", b.State())
				}
				set.StopService(b)
				mustReachState(t, b, StateStopped)
				if b.requiredBy != 0 {
					t.Errorf("%d holds left on b", b.requiredBy)
				}
				set.StopService(target)
				set.StopService(dep)
				mustReachState(t, dep, StateStopped)
				mustReachState(t, target, StateStopped)
				if n := set.CountActiveServices(); n != 0 {
					t.Errorf("%d services still counted active", n)
				}
				if got := strings.Join(readLog(dir), " "); got != "b" {
					t.Errorf("ran %q", got)
				}
			})
		}
	}
}

// Where a is let go, not stopped or failed, b goes with it; so it does in
// a shutdown; a restart of a keeps b waiting for the next start, as a's
// dependency still; and one something else holds too stays that one's.
func TestWantedGoesWhereItsWanterIsLetGo(t *testing.T) {
	type rig struct {
		set           *ServiceSet
		a, b          *ScriptedService
		target, other *InternalService
		dir           string
	}
	build := func(t *testing.T) rig {
		r := rig{dir: t.TempDir()}
		r.set, _ = newTestSet()
		r.a, r.b = NewScriptedService(r.set, "a"), NewScriptedService(r.set, "b")
		r.target, r.other = NewInternalService(r.set, "target"), NewInternalService(r.set, "other")
		r.a.SetStartCommand([]string{"/bin/sleep", "60"})
		r.a.Flags.StartInterruptible = true
		r.b.SetStartCommand(logTo(r.dir, "b"))
		for _, s := range []Service{r.a, r.b, r.target, r.other} {
			r.set.AddService(s)
		}
		r.a.AddDep(r.b, DepSoft)
		r.b.AddDep(r.a, DepBefore)
		r.target.AddDep(r.a, DepSoft)
		r.other.AddDep(r.b, DepSoft)
		return r
	}
	none := func(t *testing.T, r rig) {
		t.Helper()
		mustReachState(t, r.a, StateStopped)
		mustReachState(t, r.b, StateStopped)
		time.Sleep(50 * time.Millisecond)
		if n := r.set.CountActiveServices(); n != 0 || len(readLog(r.dir)) != 0 || r.b.State() != StateStopped {
			t.Errorf("%d active, ran %q, b %v", n, readLog(r.dir), r.b.State())
		}
	}
	t.Run("let go", func(t *testing.T) {
		r := build(t)
		r.set.StartService(r.target)
		mustReachState(t, r.b, StateStarting)
		r.set.StopService(r.target)
		none(t, r)
	})
	t.Run("shutdown", func(t *testing.T) {
		r := build(t)
		r.set.StartService(r.a)
		mustReachState(t, r.b, StateStarting)
		r.set.StopAllServices(ShutdownHalt)
		none(t, r)
	})
	t.Run("shutdown after the failure", func(t *testing.T) {
		r := build(t)
		r.b.SetStopCommand(logTo(r.dir, "stop"))
		r.a.SetStartCommand([]string{"/bin/false"})
		r.set.StartService(r.a)
		mustReachState(t, r.b, StateStarted)
		r.set.StopAllServices(ShutdownHalt)
		mustReachState(t, r.b, StateStopped)
		if n := r.set.CountActiveServices(); n != 0 {
			t.Errorf("%d active", n)
		}
	})
	t.Run("restart", func(t *testing.T) {
		r := build(t)
		r.set.StartService(r.a)
		mustReachState(t, r.b, StateStarting)
		r.set.queueMu.Lock()
		r.a.SetStartCommand(logTo(r.dir, "a"))
		r.set.queueMu.Unlock()
		r.set.MarkRestartingService(r.a)
		r.set.StopService(r.a)
		mustReachState(t, r.a, StateStopped)
		r.set.StartService(r.a)
		mustReachState(t, r.b, StateStarted)
		if got := strings.Join(readLog(r.dir), " "); got != "a b" {
			t.Errorf("ran %q", got)
		}
		r.set.StopService(r.a)
		none2 := func() bool { return r.set.CountActiveServices() == 0 }
		for end := time.Now().Add(5 * time.Second); !none2() && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		}
		if !none2() || r.b.State() != StateStopped {
			t.Errorf("b is %v after a's stop", r.b.State())
		}
	})
	t.Run("held by another", func(t *testing.T) {
		r := build(t)
		r.set.StartService(r.a)
		r.set.StartService(r.other)
		r.set.StopService(r.a)
		mustReachState(t, r.b, StateStarted)
		r.set.StopService(r.other)
		mustReachState(t, r.b, StateStopped)
	})
	// b runs beside a, with no order between them: it is let go, as a
	// waits-for: dependency is, when a fails.
	t.Run("already launched", func(t *testing.T) {
		r := build(t)
		r.b.RmDep(r.a, DepBefore)
		r.b.SetStartCommand([]string{"/bin/sleep", "60"})
		r.b.Flags.StartInterruptible = true
		r.a.SetStartCommand([]string{"/bin/sh", "-c", "sleep 0.2; exit 1"})
		r.set.StartService(r.a)
		none(t, r)
	})
	// waits-for: is the older kind, and keeps its rule: what it waits for
	// is released with it.
	t.Run("waits-for", func(t *testing.T) {
		r := build(t)
		r.b.RmDep(r.a, DepBefore)
		r.a.RmDep(r.b, DepSoft)
		r.a.AddDep(r.b, DepWaitsFor)
		slow := NewScriptedService(r.set, "slow")
		slow.SetStartCommand([]string{"/bin/sleep", "60"})
		slow.Flags.StartInterruptible = true
		r.set.AddService(slow)
		r.b.AddDep(slow, DepRegular)
		r.set.StartService(r.a)
		mustReachState(t, r.b, StateStarting)
		r.set.StopService(r.a)
		none(t, r)
	})
	t.Run("started again", func(t *testing.T) {
		r := build(t)
		r.a.SetStartCommand([]string{"/bin/sh", "-c", "[ -e " + filepath.Join(r.dir, "ok") + " ]"})
		r.set.StartService(r.a)
		mustReachState(t, r.b, StateStarted)
		mustReachState(t, r.a, StateStopped)
		r.set.queueMu.Lock()
		r.a.SetStartCommand([]string{"/bin/true"})
		r.set.queueMu.Unlock()
		r.set.StartService(r.a)
		mustReachState(t, r.a, StateStarted)
		r.set.StopService(r.a)
		mustReachState(t, r.a, StateStopped)
		if r.b.State() != StateStarted || r.b.requiredBy != 1 {
			t.Errorf("b is %v with %d holds: it was up in its own right", r.b.State(), r.b.requiredBy)
		}
		r.set.StopService(r.b)
		mustReachState(t, r.b, StateStopped)
	})
}
