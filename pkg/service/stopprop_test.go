package service

import (
	"strconv"
	"testing"
	"time"
)

// stopPropRig: x names y in propagates-stop-to, z names x in
// stop-propagated-from; all three run, started on their own.
func stopPropRig(t *testing.T, xcmd string, cfg func(x *ProcessService)) (set *ServiceSet, x, y, z *ProcessService) {
	t.Helper()
	set, _ = newTestSet()
	x = NewProcessService(set, "x")
	x.SetCommand([]string{"/bin/sh", "-c", xcmd})
	x.autoRestart = RestartNever
	if cfg != nil {
		cfg(x)
	}
	set.AddService(x)
	y, z = sleeper(set, "y"), sleeper(set, "z")
	x.SetStopPropagation([]string{"y"}, nil)
	z.SetStopPropagation(nil, []string{"x"})
	t.Cleanup(func() {
		for _, s := range []Service{x, y, z} {
			set.StopService(s)
		}
	})
	for _, s := range []Service{y, z, x} {
		set.StartService(s)
		if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
			t.Fatalf("%s %v, want STARTED", s.Name(), got)
		}
	}
	return
}

func wantStopped(t *testing.T, why string, svcs ...Service) {
	t.Helper()
	for _, s := range svcs {
		if got := waitState(t, s, StateStopped, 3*time.Second); got != StateStopped {
			t.Errorf("%s: %s %v, want STOPPED", why, s.Name(), got)
		}
	}
}

func wantStillUp(t *testing.T, why string, svcs ...Service) {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	for _, s := range svcs {
		if got := s.State(); got != StateStarted {
			t.Errorf("%s: %s %v, want left STARTED", why, s.Name(), got)
		}
	}
}

func TestPropagatesStopOnAStopAskedFor(t *testing.T) {
	set, x, y, z := stopPropRig(t, "exec sleep 60", nil)
	set.StopService(x)
	wantStopped(t, "x stopped", x, y, z)
}

// One way only: stopping y or z leaves x running.
func TestPropagatesStopIsOneWay(t *testing.T) {
	set, x, y, z := stopPropRig(t, "exec sleep 60", nil)
	set.StopService(y)
	set.StopService(z)
	wantStopped(t, "y and z stopped", y, z)
	wantStillUp(t, "y and z stopped", x)
}

// systemd stops them retroactively when the unit leaves "active" with
// no job: a crash.
func TestPropagatesStopOnACrash(t *testing.T) {
	_, x, y, z := stopPropRig(t, "sleep 0.3; exit 1", nil)
	wantStopped(t, "x crashed", x, y, z)
}

// An automatic restart after a crash: systemd stops them when the unit
// leaves "active" with no job, and the restart does not bring them back.
func TestPropagatesStopOnAnAutomaticRestart(t *testing.T) {
	_, _, y, z := stopPropRig(t, "sleep 0.3; exit 1", func(x *ProcessService) {
		x.autoRestart = RestartAlways
		x.SetRestartDelay(50 * time.Millisecond)
		x.SetRestartLimits(time.Minute, 100)
	})
	wantStopped(t, "x restarted", y, z)
	time.Sleep(200 * time.Millisecond)
	for _, s := range []Service{y, z} {
		if got := s.State(); got != StateStopped {
			t.Errorf("%s came back with x's restart: %v", s.Name(), got)
		}
	}
}

// restart-mode = direct never passes through "inactive".
func TestPropagatesStopNotOnADirectRestart(t *testing.T) {
	_, _, y, z := stopPropRig(t, "sleep 0.3; exit 1", func(x *ProcessService) {
		x.autoRestart = RestartAlways
		x.SetRestartMode(RestartModeDirect)
		x.SetRestartDelay(50 * time.Millisecond)
		x.SetRestartLimits(time.Minute, 100)
	})
	time.Sleep(700 * time.Millisecond) // two restarts at least
	wantStillUp(t, "x restarted with restart-mode = direct", y, z)
}

// A start that fails before the service started never left "inactive"
// (and in systemd a start job owns it): nothing is stopped.
func TestPropagatesStopNotForAFailedStart(t *testing.T) {
	set, _ := newTestSet()
	x := NewProcessService(set, "x")
	x.SetCommand([]string{"/nonexistent/x"})
	x.autoRestart = RestartNever
	set.AddService(x)
	y := sleeper(set, "y")
	x.SetStopPropagation([]string{"y"}, nil)
	defer set.StopService(y)
	set.StartService(y)
	mustState(t, y, StateStarted, 3*time.Second)
	set.StartService(x)
	mustState(t, x, StateStopped, 3*time.Second)
	wantStillUp(t, "x failed to start", y)
}

// A loop of propagates-stop-to stops each service once and ends.
func TestPropagatesStopLoop(t *testing.T) {
	set, _ := newTestSet()
	a, b := sleeper(set, "a"), sleeper(set, "b")
	a.SetStopPropagation([]string{"b"}, nil)
	b.SetStopPropagation([]string{"a"}, nil)
	set.StartService(a)
	set.StartService(b)
	mustState(t, a, StateStarted, 3*time.Second)
	mustState(t, b, StateStarted, 3*time.Second)
	set.StopService(a)
	wantStopped(t, "a stopped", a, b)
}

func TestPropagatesStopShow(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "web")
	svc.SetStopPropagation([]string{"a", "b"}, []string{"c"})
	_, kv := showKV(t, svc)
	wantKV(t, kv, map[string]string{"PropagatesStopTo": "a b", "StopPropagatedFrom": "c"})
}

// A stop asked for reaches them even before x started (systemd's stop
// job propagates whatever the unit's state): here x still waits for a
// dependency that never comes up.
func TestPropagatesStopOnAStopOfAStartingService(t *testing.T) {
	set, _ := newTestSet()
	d := newTestSvc(t, set, "dep")
	d.autoStart = false // STARTING for good
	d.interruptible = true
	set.AddService(d)
	x, y := sleeper(set, "x"), sleeper(set, "y")
	x.SetStopPropagation([]string{"y"}, nil)
	if err := set.AddDependency(x, d, DepRegular); err != nil {
		t.Fatal(err)
	}
	defer set.StopService(d)
	set.StartService(y)
	mustState(t, y, StateStarted, 3*time.Second)
	set.StartService(x)
	time.Sleep(100 * time.Millisecond)
	if st := x.State(); st != StateStarting {
		t.Fatalf("x %v, want STARTING", st)
	}
	set.StopService(x)
	wantStopped(t, "x stopped while starting", y)
}

// A timer's run of a finished job again is a start in systemd, with no
// stop to propagate.
func TestPropagatesStopNotOnATimerRerun(t *testing.T) {
	set, _ := newTestSet()
	job := NewScriptedService(set, "job")
	job.SetStartCommand([]string{"/bin/true"})
	set.AddService(job)
	if err := job.Record().SetStartOnCalendar("*-*-* 03:00:00"); err != nil {
		t.Fatal(err)
	}
	y := sleeper(set, "y")
	job.SetStopPropagation([]string{"y"}, nil)
	defer set.StopService(y)
	defer set.StopService(job)
	set.StartService(y)
	set.StartService(job)
	mustState(t, y, StateStarted, 3*time.Second)
	mustState(t, job, StateStarted, 3*time.Second)
	if !set.calendarFire(job) {
		t.Fatal("calendarFire ran nothing")
	}
	mustState(t, job, StateStarted, 3*time.Second)
	wantStillUp(t, "the timer ran job again", y)
}

// A stop x gets from its dependency is not one asked of x: systemd
// propagates only from the anchor job, so y stays up.
func TestPropagatesStopNotForADependencysStop(t *testing.T) {
	set, _ := newTestSet()
	d, x, y := sleeper(set, "d"), sleeper(set, "x"), sleeper(set, "y")
	x.SetStopPropagation([]string{"y"}, nil)
	if err := set.AddDependency(x, d, DepRegular); err != nil {
		t.Fatal(err)
	}
	defer set.StopService(y)
	set.StartService(y)
	set.StartService(x)
	mustState(t, x, StateStarted, 3*time.Second)
	mustState(t, y, StateStarted, 3*time.Second)
	set.StopService(d)
	wantStopped(t, "d stopped", d, x)
	wantStillUp(t, "x stopped for its dependency", y)
}

// x, which depends on d and comes back with it by its own restart,
// goes down for d's crash, not its own: y stays up.
func TestPropagatesStopNotForADependencysCrash(t *testing.T) {
	set, _ := newTestSet()
	d := NewProcessService(set, "d")
	d.SetCommand([]string{"/bin/sh", "-c", "sleep 0.4; exit 1"})
	d.autoRestart = RestartAlways
	d.SetRestartDelay(50 * time.Millisecond)
	d.SetRestartLimits(time.Minute, 100)
	set.AddService(d)
	x, y := sleeper(set, "x"), sleeper(set, "y")
	x.autoRestart = RestartAlways
	x.SetRestartDelay(50 * time.Millisecond)
	x.SetRestartLimits(time.Minute, 100)
	x.SetStopPropagation([]string{"y"}, nil)
	if err := set.AddDependency(x, d, DepRegular); err != nil {
		t.Fatal(err)
	}
	defer set.StopService(y)
	defer set.StopService(x)
	set.StartService(y)
	set.StartService(x)
	mustState(t, x, StateStarted, 3*time.Second)
	pid := x.PID()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (x.PID() == pid || x.State() != StateStarted) {
		time.Sleep(20 * time.Millisecond)
	}
	if x.PID() == pid {
		t.Fatal("x never went down with d")
	}
	wantStillUp(t, "x restarted with d", x, y)
}

// A restart asked of x stops its targets for good, but one x pulls in
// (here by waits-for) comes back with x's start, as systemd restarts it
// rather than stops it.
func TestPropagatesStopOnARestartAskedFor(t *testing.T) {
	set, _ := newTestSet()
	x, w, y := sleeper(set, "x"), sleeper(set, "w"), sleeper(set, "y")
	x.SetStopPropagation([]string{"w", "y"}, nil)
	if err := set.AddDependency(x, w, DepWaitsFor); err != nil {
		t.Fatal(err)
	}
	defer set.StopService(x)
	defer set.StopService(w)
	set.StartService(y)
	set.StartService(x)
	mustState(t, x, StateStarted, 3*time.Second)
	mustState(t, w, StateStarted, 3*time.Second)
	mustState(t, y, StateStarted, 3*time.Second)
	set.MarkRestartingService(x)
	set.StopService(x)
	wantStopped(t, "x restarted", y)
	set.StartService(x)
	mustState(t, x, StateStarted, 3*time.Second)
	wantStillUp(t, "x restarted", w)
	if st := y.State(); st != StateStopped {
		t.Errorf("y %v after x's restart, want left STOPPED", st)
	}
}

// The chain: a target stopped by propagation passes it on.
func TestPropagatesStopChain(t *testing.T) {
	set, _ := newTestSet()
	a, b, c := sleeper(set, "a"), sleeper(set, "b"), sleeper(set, "c")
	a.SetStopPropagation([]string{"b"}, nil)
	c.SetStopPropagation(nil, []string{"b"})
	for _, s := range []Service{a, b, c} {
		set.StartService(s)
		mustState(t, s, StateStarted, 3*time.Second)
	}
	set.StopService(a)
	wantStopped(t, "a stopped", a, b, c)
}

// A start of y while x is still on its way down is not undone when x
// gets there: the stop asked of x propagated once.
func TestPropagatesStopOnce(t *testing.T) {
	set, _ := newTestSet()
	x := NewProcessService(set, "x")
	x.SetCommand([]string{"/bin/sh", "-c", "trap 'sleep 0.5; exit 0' TERM; sleep 60 & wait $!"})
	x.autoRestart = RestartNever
	set.AddService(x)
	y := sleeper(set, "y")
	x.SetStopPropagation([]string{"y"}, nil)
	defer set.StopService(y)
	set.StartService(y)
	set.StartService(x)
	mustState(t, x, StateStarted, 3*time.Second)
	mustState(t, y, StateStarted, 3*time.Second)
	time.Sleep(200 * time.Millisecond) // the trap is set
	set.StopService(x)
	wantStopped(t, "x asked to stop", y)
	if st := x.State(); st != StateStopping {
		t.Fatalf("x %v, want still STOPPING", st)
	}
	set.StartService(y)
	mustState(t, x, StateStopped, 3*time.Second)
	wantStillUp(t, "y started while x was stopping", y)
}

// A stop asked of a service already stopped still reaches its targets,
// as systemd keeps their stop jobs.
func TestPropagatesStopFromAStoppedService(t *testing.T) {
	set, _ := newTestSet()
	x, y := sleeper(set, "x"), sleeper(set, "y")
	x.SetStopPropagation([]string{"y"}, nil)
	set.StartService(y)
	mustState(t, y, StateStarted, 3*time.Second)
	set.StopService(x)
	wantStopped(t, "x, stopped, asked to stop", y)
}

// A restart asked of x reaches a service depending on it outright the
// way it would without propagates-stop-to: naming it changes nothing.
func TestPropagatesStopSparesAHardDependentOnARestart(t *testing.T) {
	end := map[bool]ServiceState{}
	for _, named := range []bool{false, true} {
		set, _ := newTestSet()
		x, m := sleeper(set, "x"), sleeper(set, "m")
		if named {
			x.SetStopPropagation([]string{"m"}, nil)
		}
		if err := set.AddDependency(m, x, DepRegular); err != nil {
			t.Fatal(err)
		}
		set.StartService(m)
		mustState(t, m, StateStarted, 3*time.Second)
		set.MarkRestartingService(x)
		set.StopService(x)
		mustState(t, x, StateStopped, 3*time.Second)
		set.StartService(x)
		mustState(t, x, StateStarted, 3*time.Second)
		time.Sleep(300 * time.Millisecond)
		end[named] = m.State()
		set.StopService(m)
		set.StopService(x)
	}
	if end[true] != end[false] {
		t.Errorf("m %v after x's restart when x names it, %v when it does not", end[true], end[false])
	}
}

// stop-propagated-from naming an alias of x reaches x's stop.
func TestStopPropagatedFromAnAlias(t *testing.T) {
	set, _ := newTestSet()
	x, z := sleeper(set, "x"), sleeper(set, "z")
	set.RegisterAlias("x-alias", x)
	z.SetStopPropagation(nil, []string{"x-alias"})
	t.Cleanup(func() { set.StopService(x); set.StopService(z) })
	for _, s := range []Service{x, z} {
		set.StartService(s)
		mustState(t, s, StateStarted, 3*time.Second)
	}
	set.StopService(x)
	wantStopped(t, "x stopped, named by its alias", z)
}

// A stop asked every loaded service, with the scheduling lock held, whether
// it names the one stopped in stop-propagated-from: 1000 services that end
// together held the lock for the sum.
func TestStopTargetsCostNotByServices(t *testing.T) {
	cost := func(n int) time.Duration {
		set, _ := newTestSet()
		var svc Service
		for i := range n {
			svc = NewInternalService(set, "s"+strconv.Itoa(i))
			set.AddService(svc)
		}
		follower := NewInternalService(set, "follower")
		follower.SetStopPropagation(nil, []string{svc.Name()})
		set.AddService(follower)
		best := time.Hour
		for range 30 {
			begin := time.Now()
			for range 20 {
				if got := set.stopTargets(svc); len(got) != 1 || got[0] != follower {
					t.Fatalf("a stop reaches %v, want the follower", got)
				}
			}
			best = min(best, time.Since(begin))
		}
		return best
	}
	if few, many := cost(50), cost(5000); many > 10*few {
		t.Errorf("100 times the services cost %.0f times the look, want the same", float64(many)/float64(few))
	}
}

// A reload sets the lists while another service's stop reads them; for -race.
func TestSetStopPropagationWhileStopping(t *testing.T) {
	ss := NewServiceSet(&testLogger{})
	x := NewInternalService(ss, "x")
	ss.AddService(x)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			x.Record().SetStopPropagation([]string{"y"}, []string{"z"})
		}
	}()
	for range 200 {
		ss.stopTargets(x)
	}
	<-done
}
