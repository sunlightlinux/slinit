package service

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func sleeper(set *ServiceSet, name string) *ProcessService {
	s := NewProcessService(set, name)
	s.SetCommand([]string{"/bin/sleep", "60"})
	s.autoRestart = RestartNever
	set.AddService(s)
	return s
}

// Starting a stops what it names in conflicts and what names it; a
// third service is left alone.
func TestConflictsBothWays(t *testing.T) {
	set, _ := newTestSet()
	a, x, other := sleeper(set, "a"), sleeper(set, "x"), sleeper(set, "other")
	a.SetConflicts([]string{"x"})
	defer func() {
		for _, s := range []Service{a, x, other} {
			set.StopService(s)
		}
	}()
	set.StartService(x)
	set.StartService(other)
	mustState(t, x, StateStarted, 3*time.Second)
	set.StartService(a)
	if got := waitState(t, x, StateStopped, 3*time.Second); got != StateStopped {
		t.Fatalf("x is %v after a, which conflicts with it, started", got)
	}
	if got := waitState(t, a, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("a %v", got)
	}
	// The other way: x names nothing, a names x.
	set.StartService(x)
	if got := waitState(t, a, StateStopped, 3*time.Second); got != StateStopped {
		t.Fatalf("a is %v after x started: conflicts is symmetric", got)
	}
	if st := other.State(); st != StateStarted {
		t.Errorf("an unrelated service is %v", st)
	}
}

// on-failure starts its services when the service ends failed with no
// restart to come, and not on a clean exit or a stop that was asked for.
func TestOnFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cmd     string
		stop    bool
		restart bool
		want    bool
	}{
		{name: "exit 1", cmd: "exit 1", want: true},
		{name: "exit 0", cmd: "exit 0", want: false},
		{name: "stopped on request", cmd: "exec sleep 60", stop: true, want: false},
		// restart = on-failure: the failure restarts it until the limit
		// runs out, and only then is it failed.
		{name: "restart limit", cmd: "echo x >> $RUNS; exit 1", restart: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			h := sleeper(set, "handler")
			s := NewProcessService(set, "s")
			runs := t.TempDir() + "/runs"
			s.SetCommand([]string{"/bin/sh", "-c", strings.ReplaceAll(tc.cmd, "$RUNS", runs)})
			s.autoRestart = RestartNever
			if tc.restart {
				s.autoRestart = RestartOnFailure
				s.SetRestartDelay(10 * time.Millisecond)
				s.SetRestartLimits(10*time.Second, 2)
			}
			s.SetOnFailure([]string{"handler"})
			set.AddService(s)
			defer set.StopService(h)
			set.StartService(s)
			if tc.stop {
				mustState(t, s, StateStarted, 3*time.Second)
				set.StopService(s)
			}
			mustState(t, s, StateStopped, 5*time.Second)
			if tc.want {
				if got := waitState(t, h, StateStarted, 3*time.Second); got != StateStarted {
					t.Fatalf("handler %v, want STARTED", got)
				}
				if tc.restart {
					b, _ := os.ReadFile(runs)
					if n := strings.Count(string(b), "\n"); n != 3 {
						t.Errorf("handler started after %d runs, want 3: only once the restarts ran out", n)
					}
				}
			} else {
				time.Sleep(200 * time.Millisecond)
				if st := h.State(); st != StateStopped {
					t.Errorf("handler %v, want left STOPPED", st)
				}
			}
		})
	}
}

// A handler whose start fails at once, naming its own failed service
// or a pair naming each other: the starts come after the queues drain
// and are limited, so StartService returns and the loop ends.
func TestOnFailureSynchronousLoopEnds(t *testing.T) {
	set, _ := newTestSet()
	mk := func(name string, onFail ...string) *ProcessService {
		s := NewProcessService(set, name)
		s.SetCommand([]string{"/bin/true"})
		s.autoRestart = RestartNever
		s.SetRequiredPaths([]string{"/nonexistent-onfailure-test"}, nil)
		s.SetOnFailure(onFail)
		set.AddService(s)
		return s
	}
	self := mk("self", "self")
	a := mk("a", "b")
	mk("b", "a")
	done := make(chan struct{})
	go func() {
		set.StartService(self)
		set.StartService(a)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("StartService did not return: an on-failure loop inside the queue drain")
	}
}

// A start that failed because a dependency did starts no on-failure
// service, as systemd runs no OnFailure= for a dependency job; with
// failure-conditions counting dependency failures it does.
func TestOnFailureNotForADependencysFailure(t *testing.T) {
	for _, depCond := range []bool{false, true} {
		set, _ := newTestSet()
		h := sleeper(set, "handler")
		f := NewProcessService(set, "f")
		f.SetCommand([]string{"/bin/true"})
		f.SetRequiredPaths([]string{"/nonexistent-onfailure-test"}, nil)
		set.AddService(f)
		s := sleeper(set, "s")
		s.Record().AddDep(f, DepRegular)
		s.SetOnFailure([]string{"handler"})
		if depCond {
			fc, _ := ParseFailureConditions("process-fails dependency-fails")
			s.failureConditions = fc
		}
		set.StartService(s)
		mustState(t, s, StateStopped, 3*time.Second)
		time.Sleep(200 * time.Millisecond)
		want := StateStopped
		if depCond {
			want = StateStarted
		}
		if st := h.State(); st != want {
			t.Errorf("dependency counted %v: handler %v, want %v", depCond, st, want)
		}
		set.StopService(h)
	}
}

// upholds: while u is up, h is started whenever it is found stopped:
// at u's start, and after h stops, even on request; at most 5 times in
// 10 seconds. Once u is down, h stays down.
func TestUpholds(t *testing.T) {
	set, _ := newTestSet()
	h := sleeper(set, "h")
	u := sleeper(set, "u")
	u.SetUpholds([]string{"h"})
	defer func() { set.StopService(u); set.StopService(h) }()
	set.StartService(u)
	if got := waitState(t, h, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("h %v after u started, want STARTED", got)
	}
	set.StopService(h)
	if got := waitState(t, h, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("h %v after it was stopped while u is up, want started again", got)
	}
	set.StopService(u)
	mustState(t, u, StateStopped, 3*time.Second)
	set.StopService(h)
	time.Sleep(200 * time.Millisecond)
	if st := h.State(); st != StateStopped {
		t.Errorf("h %v with u down, want left STOPPED", st)
	}
}

// One that cannot stay up is started at most 5 times in 10 seconds.
func TestUpholdsLimited(t *testing.T) {
	set, _ := newTestSet()
	runs := t.TempDir() + "/runs"
	h := NewProcessService(set, "h")
	h.SetCommand([]string{"/bin/sh", "-c", "echo x >> " + runs + "; exit 1"})
	h.autoRestart = RestartNever
	set.AddService(h)
	u := sleeper(set, "u")
	u.SetUpholds([]string{"h"})
	defer set.StopService(u)
	set.StartService(u)
	time.Sleep(1500 * time.Millisecond)
	b, _ := os.ReadFile(runs)
	if n := strings.Count(string(b), "\n"); n != 5 {
		t.Errorf("h ran %d times, want 5 (the limit)", n)
	}
}

// An upholder that comes up during a shutdown starts nothing: the
// started service would not be in the shutdown's set, and the shutdown
// would wait it out.
func TestUpholdsNotDuringShutdown(t *testing.T) {
	set, _ := newTestSet()
	h := sleeper(set, "h")
	u := NewScriptedService(set, "u")
	u.SetStartCommand([]string{"/bin/sleep", "0.5"})
	u.SetUpholds([]string{"h"})
	set.AddService(u)
	defer set.StopService(h)
	go set.StartService(u)
	time.Sleep(100 * time.Millisecond) // u is starting
	set.StopAllServices(ShutdownPoweroff)
	time.Sleep(1500 * time.Millisecond)
	if st := h.State(); st != StateStopped {
		t.Errorf("h is %v: upholds started it during the shutdown", st)
	}
}

// One waiting out its restart-delay is coming back by itself: upholds
// leaves it alone rather than cut the delay short.
func TestUpholdsLeavesARestartDelayAlone(t *testing.T) {
	set, _ := newTestSet()
	runs := t.TempDir() + "/runs"
	h := NewProcessService(set, "h")
	h.SetCommand([]string{"/bin/sh", "-c", "echo x >> " + runs + "; exec sleep 60"})
	h.autoRestart = RestartAlways
	h.SetRestartDelay(2 * time.Second)
	set.AddService(h)
	u := sleeper(set, "u")
	u.SetUpholds([]string{"h"})
	defer func() { set.StopService(u); set.StopService(h) }()
	set.StartService(h)
	mustState(t, h, StateStarted, 3*time.Second)
	time.Sleep(200 * time.Millisecond)
	syscall.Kill(h.PID(), syscall.SIGKILL)
	time.Sleep(200 * time.Millisecond) // h waits out its delay
	set.StartService(u)
	time.Sleep(700 * time.Millisecond)
	b, _ := os.ReadFile(runs)
	if n := strings.Count(string(b), "\n"); n != 1 {
		t.Errorf("h ran %d times within its restart-delay, want 1", n)
	}
}

// A service the operator marked down is not started by upholds: only an
// explicit start lifts the marker.
func TestUpholdsLeavesAMarkedDownServiceAlone(t *testing.T) {
	set, _ := newTestSet()
	h := sleeper(set, "h")
	h.Record().SetMarkedDown(true)
	u := sleeper(set, "u")
	u.SetUpholds([]string{"h"})
	defer set.StopService(u)
	set.StartService(u)
	time.Sleep(300 * time.Millisecond)
	if st := h.State(); st != StateStopped || !h.Record().IsMarkedDown() {
		t.Errorf("h %v, marked down %v: upholds overrode the down marker", st, h.Record().IsMarkedDown())
	}
}

// conflicts names an alias of the other service (Conflicts=dbus.service,
// dbus loading dbus-broker): it reaches that service, both ways.
func TestConflictsThroughAnAlias(t *testing.T) {
	set, _ := newTestSet()
	a, x := sleeper(set, "a"), sleeper(set, "x")
	set.RegisterAlias("x-alias", x)
	a.SetConflicts([]string{"x-alias"})
	defer func() {
		set.StopService(a)
		set.StopService(x)
	}()
	set.StartService(x)
	mustState(t, x, StateStarted, 3*time.Second)
	set.StartService(a)
	if got := waitState(t, x, StateStopped, 3*time.Second); got != StateStopped {
		t.Fatalf("x is %v after a, which conflicts with its alias, started", got)
	}
	set.StartService(x)
	if got := waitState(t, a, StateStopped, 3*time.Second); got != StateStopped {
		t.Fatalf("a is %v after x started", got)
	}
}

// A service that is stopped for a conflict and started again in the same
// breath, by always-chain or on-success of the one it conflicts with, takes
// that stop back: the start came last. It stayed STOPPING, waiting for a dependent that
// nothing had told to stop.
func TestStartTakesBackConflictStop(t *testing.T) {
	for _, by := range []string{"always-chain", "on-success"} {
		t.Run(by, func(t *testing.T) {
			set, _ := newTestSet()
			svcs := addTestSvcs(t, set, "x", "app", "other")
			x, app, other := svcs[0], svcs[1], svcs[2]
			for _, s := range svcs {
				s.SetAutoRestart(RestartAlways)
			}
			other.SetConflicts([]string{"x"})
			other.autoStop = false
			if err := set.AddDependency(app, x, DepRegular); err != nil {
				t.Fatal(err)
			}
			if by == "always-chain" {
				other.SetChainTo("x")
				other.Flags.AlwaysChain = true
			} else {
				other.SetOnSuccess([]string{"x"})
				app.SetUpholds([]string{"other"})
			}
			set.StartService(other)
			set.StartService(app) // brings x up, which stops other
			wantState(t, x, StateStarted)
			wantState(t, app, StateStarted)
			wantState(t, other, StateStopping)
			if by == "always-chain" {
				set.StartService(other) // once it has stopped
			}
			other.autoStop = true
			stoppedNow(set, other)

			if by == "always-chain" {
				wantState(t, x, StateStarted)
				wantState(t, app, StateStarted)
				wantState(t, other, StateStopped)
				wantCounts(t, app, 1, 0)
			} else if xs, os := x.State(), other.State(); xs != app.State() || xs == os || xs == StateStopping || os == StateStopping {
				// app wants both: one side wins, and all come to rest.
				t.Errorf("x %v, app %v, other %v", xs, app.State(), os)
			}
			set.StopAllServices(ShutdownPoweroff)
			wantActive(t, set, 0)
		})
	}
}

// propagates-stop and always-chain to the same service are a restart of it.
func TestStopPropagatedAndChainedRestarts(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "x", "by")
	x, by := svcs[0], svcs[1]
	by.SetStopPropagation([]string{"x"}, nil)
	by.SetChainTo("x")
	by.Flags.AlwaysChain = true
	set.StartService(x)
	set.StartService(by)
	set.StopService(by)
	wantState(t, x, StateStarted)
	wantCounts(t, x, 2, 1)
}

// So they are of one that another service holds too, whose stop has not begun
// when the start comes. It stayed STOPPING, waiting for a hard dependent that
// nothing had told to stop, or, held by a soft one only, stayed down.
func TestStopPropagatedAndChainedRestartsAHeldService(t *testing.T) {
	for _, dep := range []DependencyType{DepRegular, DepWaitsFor} {
		for _, mode := range []RestartMode{RestartModeNormal, RestartModeDirect} {
			t.Run(fmt.Sprintf("%v/%v", dep, mode), func(t *testing.T) {
				set, _ := newTestSet()
				svcs := addTestSvcs(t, set, "x", "app", "by")
				x, app, by := svcs[0], svcs[1], svcs[2]
				x.SetRestartMode(mode)
				app.autoStop = false
				by.SetStopPropagation([]string{"x"}, nil)
				by.SetChainTo("x")
				by.Flags.AlwaysChain = true
				if err := set.AddDependency(app, x, dep); err != nil {
					t.Fatal(err)
				}
				set.StartService(app)
				set.StartService(by)
				crashSvc(set, by)
				if dep == DepRegular {
					wantState(t, app, StateStopping)
					app.autoStop = true
					stoppedNow(set, app) // restarts with x
					wantCounts(t, app, 2, 1)
				}
				wantState(t, x, StateStarted)
				wantState(t, app, StateStarted)
				wantCounts(t, x, 2, 1)
				app.autoStop = true
				set.StopAllServices(ShutdownPoweroff)
				wantActive(t, set, 0)
			})
		}
	}
}

// The same for one still starting: the start was lost where the service has
// no restart of its own and nothing that requires it.
func TestStopPropagatedAndChainedRestartsAStartingService(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "x", "app", "by", "slow")
	x, app, by, slow := svcs[0], svcs[1], svcs[2], svcs[3]
	slow.autoStart = false
	by.SetStopPropagation([]string{"x"}, nil)
	by.SetChainTo("x")
	by.Flags.AlwaysChain = true
	for _, d := range []struct {
		from, to *testSvc
		typ      DependencyType
	}{{app, x, DepWaitsFor}, {x, slow, DepRegular}} {
		if err := set.AddDependency(d.from, d.to, d.typ); err != nil {
			t.Fatal(err)
		}
	}
	set.StartService(by)
	set.StartService(slow)
	set.StartService(app)
	wantState(t, x, StateStarting)
	crashSvc(set, by)
	set.WithGraphLock(func() { slow.Started(); set.processQueuesLocked() })
	wantState(t, x, StateStarted)
	wantState(t, app, StateStarted)
	set.StopAllServices(ShutdownPoweroff)
	wantActive(t, set, 0)
}

// A service that comes back from its restart delay stops what it conflicts
// with. Where that stops a dependency of it too (part-of), the restart was
// called off half-way, and the service stayed STARTING for good.
func TestConflictStopsADependencyOfARestart(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "old", "helper")
	old, helper := svcs[0], svcs[1]
	x := &settleSvc{cfg: settleCfg{delay: true, slowDown: true}}
	x.ServiceRecord = *NewServiceRecord(x, set, "x", TypeProcess)
	set.AddService(x)
	x.SetConflicts([]string{"old"})
	helper.SetPartOf([]string{"old"})
	if err := set.AddDependency(x, helper, DepRegular); err != nil {
		t.Fatal(err)
	}
	set.StartService(helper)
	set.StartService(x)
	set.StartService(old) // stops x
	set.StartService(x)   // to start again once it is down
	set.WithGraphLock(func() { x.end(0); set.processQueuesLocked() })
	if !x.delayed {
		t.Fatal("x has no restart delay")
	}
	wantState(t, old, StateStarted)
	set.WithGraphLock(func() { x.step() }) // the delay runs out
	wantState(t, old, StateStopped)
	wantState(t, helper, StateStarted)
	if st := x.State(); st != StateStarted {
		t.Errorf("x is %v, want STARTED", st)
	}
	x.cfg.slowDown = false
	set.StopAllServices(ShutdownPoweroff)
	wantActive(t, set, 0)
}
