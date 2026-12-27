package service

import "testing"

// stop-when-unneeded = never, which a mount or swap unit has: what pulled
// the service in lets go of it, and it stays up.
func TestNeverUnneeded(t *testing.T) {
	type rig struct {
		set       *ServiceSet
		app, base *testSvc
	}
	check := func(t *testing.T, r rig, want ServiceState, active int) {
		t.Helper()
		if r.base.State() != want {
			t.Fatalf("the service is %v, want %v", r.base.State(), want)
		}
		if n := r.set.CountActiveServices(); n != active {
			t.Errorf("%d services counted active, want %d", n, active)
		}
	}
	for name, run := range map[string]func(t *testing.T, r rig){
		"stop": func(t *testing.T, r rig) {
			r.set.StopService(r.app)
			check(t, r, StateStarted, 1)
			r.set.StartService(r.app) // again, and again let go
			r.set.StopService(r.app)
			check(t, r, StateStarted, 1)
			r.set.StopService(r.base)
			check(t, r, StateStopped, 0)
		},
		"crash": func(t *testing.T, r rig) {
			r.app.endProcess(ExitStatus{})
			check(t, r, StateStarted, 1)
		},
		"dependency removed": func(t *testing.T, r rig) {
			r.set.RemoveDependency(r.app, r.base, r.app.dependsOn[0].DepType)
			check(t, r, StateStarted, 2)
		},
		"stop of the service, its dependent with it": func(t *testing.T, r rig) {
			r.set.ForceStopService(r.base)
			left := 0
			if !r.app.dependsOn[0].IsHard() {
				left = 1 // the dependent goes on without it
			}
			check(t, r, StateStopped, left)
		},
		"its own end": func(t *testing.T, r rig) {
			r.set.StopService(r.app)
			r.base.endProcess(ExitStatus{})
			check(t, r, StateStopped, 0)
		},
		"shutdown": func(t *testing.T, r rig) {
			r.set.StopAllServices(ShutdownPoweroff)
			check(t, r, StateStopped, 0)
		},
		"shutdown after the release": func(t *testing.T, r rig) {
			r.set.StopService(r.app)
			r.set.StopAllServices(ShutdownPoweroff)
			check(t, r, StateStopped, 0)
		},
	} {
		for depName, dep := range map[string]DependencyType{"depends-on": DepRegular, "waits-for": DepWaitsFor} {
			t.Run(name+"/"+depName, func(t *testing.T) {
				set, _ := newTestSet()
				sv := addTestSvcs(t, set, "app", "base")
				r := rig{set: set, app: sv[0], base: sv[1]}
				r.base.SetNeverUnneeded(true)
				r.app.AddDep(r.base, dep)
				set.StartService(r.app)
				check(t, r, StateStarted, 2)
				run(t, r)
			})
		}
	}
}

// One let go while it starts goes on starting, as systemd's start job does;
// one whose start has not begun does not begin.
func TestNeverUnneededWhileStarting(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "app", "base")
	app, base := sv[0], sv[1]
	base.SetNeverUnneeded(true)
	base.autoStart, app.interruptible = false, true
	app.AddDep(base, DepRegular)
	set.StartService(app)
	set.StopService(app)
	if base.State() != StateStarting {
		t.Fatalf("%v, want STARTING", base.State())
	}
	set.queueMu.Lock()
	base.Started()
	set.processQueuesLocked()
	set.queueMu.Unlock()
	if base.State() != StateStarted || app.State() != StateStopped {
		t.Errorf("%v and its dependent %v, want STARTED and STOPPED", base.State(), app.State())
	}
}

// A stop asked of the service itself while it starts stands, also when its
// dependent lets go after that.
func TestNeverUnneededStoppedWhileStarting(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "app", "base")
	app, base := sv[0], sv[1]
	base.SetNeverUnneeded(true)
	base.autoStart, app.interruptible = false, true
	app.AddDep(base, DepRegular)
	set.StartService(app)
	set.ForceStopService(base)
	set.StopService(app)
	set.queueMu.Lock()
	if base.State() == StateStarting {
		base.Started()
	}
	set.processQueuesLocked()
	set.queueMu.Unlock()
	if base.State() != StateStopped || set.CountActiveServices() != 0 {
		t.Errorf("%v with %d active, want STOPPED and none", base.State(), set.CountActiveServices())
	}
}

// Nor one that was asked to stop while a start pin holds it up: once its
// dependent has let go, the unpin stops it.
func TestNeverUnneededStoppedWhilePinned(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "app", "base")
	app, base := sv[0], sv[1]
	base.SetNeverUnneeded(true)
	app.AddDep(base, DepWaitsFor)
	set.StartService(app)
	set.PinStartService(base)
	set.queueMu.Lock()
	set.stopForAnother(base, "test") // conflicts, part-of
	set.processQueuesLocked()
	set.queueMu.Unlock()
	set.StopService(app)
	if base.State() != StateStarted || base.TargetState() != StateStopped || base.IsMarkedActive() || base.RequiredBy() != 0 {
		t.Errorf("pinned: %v, wants %v, explicit %v, held by %d", base.State(), base.TargetState(), base.IsMarkedActive(), base.RequiredBy())
	}
	set.UnpinService(base)
	if base.State() != StateStopped {
		t.Errorf("after the unpin: %v", base.State())
	}
}
