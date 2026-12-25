package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gaveUp waits until s is STOPPED with no restart to come.
func gaveUp(t *testing.T, set *ServiceSet, s Service) {
	t.Helper()
	waitUntil(t, s.Name()+" to be left stopped", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		r := s.Record()
		return r.state.Load() == StateStopped && r.desired.Load() == StateStopped && !r.restartPending
	})
}

// counted is a process service that adds a line to a file at each run and
// then runs script, with no restart-limit-count in the way.
func counted(t *testing.T, set *ServiceSet, name, script string) (*ProcessService, string) {
	t.Helper()
	runs := filepath.Join(t.TempDir(), "runs")
	s := NewProcessService(set, name)
	s.SetCommand([]string{"/bin/sh", "-c", "echo x >> " + runs + "; " + script})
	s.SetAutoRestart(RestartAlways)
	s.SetRestartDelay(time.Millisecond)
	s.SetRestartLimits(10*time.Second, 0)
	set.AddService(s)
	return s, runs
}

// systemd's TEST-07-PID1.restart-max-consecutive, max-consecutive-cap: two
// restarts, then the service stays failed with the result of its last run.
func TestRestartMaxConsecutive(t *testing.T) {
	set, _ := newTestSet()
	s, runs := counted(t, set, "cap", "exit 7")
	s.SetRestartMaxConsecutive(2)
	s.SetOnFailure([]string{"rescue"})
	s.SetStartLimitAction(ActionReboot)
	acted := make(chan SystemAction, 1)
	set.OnSystemAction = func(a SystemAction, _ string, _ int) { acted <- a }
	rescue := NewInternalService(set, "rescue")
	set.AddService(rescue)
	app := addTestSvcs(t, set, "app")[0]
	app.Record().AddDep(s, DepRegular)
	app.SetAutoRestart(RestartAlways)

	set.StartService(app)
	gaveUp(t, set, s)
	gaveUp(t, set, app)
	if n := linesIn(runs); n != 3 {
		t.Errorf("%d runs, want 3", n)
	}
	if !s.IsFailed() || !s.GetExitStatus().Exited() || s.GetExitStatus().ExitCode() != 7 {
		t.Errorf("failed %v, exit %+v; want failed with status 7", s.IsFailed(), s.GetExitStatus())
	}
	if n := s.ConsecutiveRestarts(); n != 2 {
		t.Errorf("NConsecutiveRestarts %d, want 2", n)
	}
	reached(t, rescue, StateStarted)
	wantState(t, rescue, StateStarted)
	select {
	case a := <-acted:
		t.Errorf("start-limit-action %v ran: this is no rate limit", a)
	default:
	}
	if n := set.CountActiveServices(); n != 1 {
		t.Errorf("%d services active, want 1 (rescue)", n)
	}

	// An explicit start has the whole count again.
	set.StartService(s)
	gaveUp(t, set, s)
	if n := linesIn(runs); n != 6 {
		t.Errorf("%d runs after a second start, want 6", n)
	}
}

// 0: never restarted, a status that forces a restart or not.
func TestRestartMaxConsecutiveZero(t *testing.T) {
	set, _ := newTestSet()
	s, runs := counted(t, set, "forced", "exit 3")
	s.SetAutoRestart(RestartNever)
	s.SetRestartForceExitCodes([]int{3})
	s.SetRestartMaxConsecutive(0)
	set.StartService(s)
	gaveUp(t, set, s)
	if n := linesIn(runs); n != 1 || !s.IsFailed() {
		t.Errorf("%d runs, failed %v; want 1 and failed", n, s.IsFailed())
	}
}

// The service keeps the result of its last run: one that ended well has
// not failed.
func TestRestartMaxConsecutiveCleanEnd(t *testing.T) {
	set, _ := newTestSet()
	s, runs := counted(t, set, "clean", "exit 0")
	s.SetRestartMaxConsecutive(1)
	set.StartService(s)
	gaveUp(t, set, s)
	if n := linesIn(runs); n != 2 || s.IsFailed() {
		t.Errorf("%d runs, failed %v; want 2 and not failed", n, s.IsFailed())
	}
}

// max-consecutive-stable: every run is stable, so the count never gets
// there.
func TestRestartMaxConsecutiveStableRuns(t *testing.T) {
	set, _ := newTestSet()
	s, runs := counted(t, set, "stable", "exit 1")
	s.SetRestartMaxConsecutive(1)
	s.SetStability(0, true)
	set.StartService(s)
	waitUntil(t, "a fourth run", func() bool { return linesIn(runs) >= 4 })
	set.StopService(s)
	gaveUp(t, set, s)
}

// A smooth recovery is an automatic restart as well, and its limit stops
// the service with its dependents.
func TestRestartMaxConsecutiveSmoothRecovery(t *testing.T) {
	set, _ := newTestSet()
	s, runs := counted(t, set, "smooth", "exit 1")
	s.SetSmoothRecovery(true)
	s.SetRestartMaxConsecutive(2)
	set.StartService(s)
	gaveUp(t, set, s)
	if n := linesIn(runs); n != 3 || !s.IsFailed() {
		t.Errorf("%d runs, failed %v; want 3 and failed", n, s.IsFailed())
	}
}

func TestRestartMaxConsecutiveBGProcess(t *testing.T) {
	for _, smooth := range []bool{false, true} {
		set, _ := newTestSet()
		dir := t.TempDir()
		runs, pidFile := filepath.Join(dir, "runs"), filepath.Join(dir, "pid")
		s := NewBGProcessService(set, "bg")
		s.SetCommand([]string{"/bin/sh", "-c", "echo x >> " + runs +
			"; sleep 0.3 >/dev/null 2>&1 & echo $! > " + pidFile})
		s.SetPIDFile(pidFile)
		s.SetAutoRestart(RestartAlways)
		s.SetSmoothRecovery(smooth)
		s.SetRestartDelay(time.Millisecond)
		s.SetRestartLimits(10*time.Second, 0)
		s.SetRestartMaxConsecutive(1)
		s.SetStability(time.Hour, true) // the default for it is 0
		set.AddService(s)
		set.StartService(s)
		gaveUp(t, set, s)
		if n := linesIn(runs); n != 2 || !s.IsFailed() {
			t.Errorf("smooth %v: %d runs, failed %v; want 2 and failed", smooth, n, s.IsFailed())
		}
	}
}

// What starts the counts over, without waiting for it: the time the run
// came up is moved back.
func TestStabilityOfARun(t *testing.T) {
	const day = 24 * time.Hour
	proc := func(set *ServiceSet, ready bool) Service {
		s := NewProcessService(set, "s")
		s.SetReadyNotificationSD(ready)
		return s
	}
	simple := func(set *ServiceSet) Service { return proc(set, false) }
	notify := func(set *ServiceSet) Service { return proc(set, true) }
	forking := func(set *ServiceSet) Service { return NewBGProcessService(set, "s") }
	for _, tc := range []struct {
		name   string
		mk     func(*ServiceSet) Service
		sec    time.Duration // stability-sec; -1: not set
		max    int           // restart-max-consecutive; -1: not set
		up     time.Duration
		stable bool
	}{
		{"nothing set", simple, -1, -1, day, false},
		{"nothing set, notify", notify, -1, -1, day, false},
		{"nothing set, forking", forking, -1, -1, day, false},
		{"long enough", simple, time.Hour, -1, 2 * time.Hour, true},
		{"too short", simple, time.Hour, -1, time.Minute, false},
		{"infinity", simple, maxStability, 5, 1000 * day, false},
		{"0", simple, 0, -1, 0, true},
		{"default, too short", simple, -1, 5, 4 * time.Minute, false},
		{"default", simple, -1, 5, 6 * time.Minute, true},
		{"default, notify", notify, -1, 5, 0, true},
		{"default, forking", forking, -1, 5, 0, true},
		{"set, notify", notify, time.Hour, 5, time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			s := tc.mk(set)
			set.AddService(s)
			r := s.Record()
			r.SetStability(max(tc.sec, 0), tc.sec >= 0)
			r.SetRestartMaxConsecutive(tc.max)
			set.WithGraphLock(func() {
				r.backoffRestarts, r.consecutiveRestarts = 3, 3
				r.upSince = time.Now().Add(-tc.up)
				want := 3
				if tc.stable {
					want = 0
				}
				if n := r.ConsecutiveRestarts(); n != want {
					t.Errorf("shown as %d, want %d", n, want)
				}
				if !s.CheckRestart() {
					t.Fatal("restart refused")
				}
				if r.backoffRestarts != want || r.consecutiveRestarts != want+1 {
					t.Errorf("restart-steps at %d, %d consecutive; want %d, %d",
						r.backoffRestarts, r.consecutiveRestarts, want, want+1)
				}
				// The end of the run is taken note of once.
				r.runEnds()
				if r.consecutiveRestarts != want+1 {
					t.Errorf("the same run counted again: %d", r.consecutiveRestarts)
				}
			})
		})
	}
}

// restart-delay-step starts over with restart-limit-interval, as ever, or,
// where stability-sec is given, when the run was stable and only then.
func TestStabilityAndDelayStep(t *testing.T) {
	for _, tc := range []struct {
		set    bool
		up     time.Duration
		resets bool
	}{
		{false, time.Minute, true},
		{true, time.Minute, false},
		{true, 2 * time.Hour, true},
	} {
		set, _ := newTestSet()
		s := NewProcessService(set, "s")
		set.AddService(s)
		s.SetRestartDelay(time.Second)
		s.SetRestartBackoff(time.Second, time.Minute)
		s.SetRestartLimits(10*time.Second, 3)
		s.SetStability(time.Hour, tc.set)
		set.WithGraphLock(func() {
			s.currentRestartDelay = 30 * time.Second
			s.upSince = time.Now().Add(-tc.up)
			s.CheckRestart() // its interval has not begun: a new one
			want := 30 * time.Second
			if tc.resets {
				want = time.Second
			}
			if s.currentRestartDelay != want {
				t.Errorf("stability-sec set %v, up %v: delay %v, want %v", tc.set, tc.up, s.currentRestartDelay, want)
			}
		})
	}
}

// A stop that a start pin refuses is no end of the run, and no restart.
func TestStabilityOfAPinnedRun(t *testing.T) {
	set, _ := newTestSet()
	s := NewProcessService(set, "s")
	s.SetCommand([]string{"/bin/sleep", "60"})
	s.SetAutoRestart(RestartAlways)
	set.AddService(s)
	set.StartService(s)
	reached(t, s, StateStarted)
	set.WithGraphLock(func() {
		s.PinStart()
		up := s.upSince
		for range 3 {
			s.checkRestartOnce() // a watchdog's, a health check's
			s.doStop(true)
		}
		if s.state.Load() != StateStarted || up.IsZero() || !s.upSince.Equal(up) {
			t.Errorf("state %v, up since %v; want STARTED, %v", s.state.Load(), s.upSince, up)
		}
		if s.consecutiveRestarts != 0 || s.restartIntervalCount != 0 {
			t.Errorf("%d restarts counted, %d in the interval; want none", s.consecutiveRestarts, s.restartIntervalCount)
		}
		s.Unpin()
	})
	set.StopService(s)
	gaveUp(t, set, s)
}

func TestShowStability(t *testing.T) {
	set, _ := newTestSet()
	s := NewProcessService(set, "s")
	set.AddService(s)
	show := func() string { return RenderShow(s) }
	if out := show(); !strings.Contains(out, "\nNRestarts=0\nNConsecutiveRestarts=0\n") ||
		strings.Contains(out, "StabilityUSec") || strings.Contains(out, "RestartMaxConsecutive") {
		t.Errorf("nothing set:\n%s", out)
	}
	s.SetRestartMaxConsecutive(4)
	if out := show(); !strings.HasSuffix(out, "NConsecutiveRestarts=0\nStabilityUSec=300000000\nRestartMaxConsecutive=4\n") {
		t.Errorf("the default for the type:\n%s", out)
	}
	s.SetStability(maxStability, true)
	if out := show(); !strings.Contains(out, "\nStabilityUSec=infinity\n") {
		t.Errorf("infinity:\n%s", out)
	}
}

// A start that is no automatic restart has the whole count again, whoever
// asks for it: here a dependent, which reaches the service with no
// explicit start of it.
func TestRestartMaxConsecutiveNewStartByDependent(t *testing.T) {
	set, _ := newTestSet()
	s, runs := counted(t, set, "dep", "exit 7")
	s.SetRestartMaxConsecutive(2)
	app := addTestSvcs(t, set, "app")[0]
	app.Record().AddDep(s, DepRegular)
	app.SetAutoRestart(RestartAlways) // or it lets go of s, which then stays down
	for want := 3; want <= 6; want += 3 {
		set.StartService(app)
		gaveUp(t, set, s)
		gaveUp(t, set, app)
		if n := linesIn(runs); n != want {
			t.Fatalf("%d runs, want %d", n, want)
		}
		if n := s.ConsecutiveRestarts(); n != 2 {
			t.Errorf("NConsecutiveRestarts %d, want 2 until the next start", n)
		}
	}
}

// One that does not restart by itself comes back with a dependent that
// does. Its limit holds for those restarts too, or the two loop for ever.
func TestRestartMaxConsecutiveOfADependency(t *testing.T) {
	set, _ := newTestSet()
	s, runs := counted(t, set, "dep", "exit 7")
	s.SetAutoRestart(RestartNever)
	s.SetRestartMaxConsecutive(2)
	app := addTestSvcs(t, set, "app")[0]
	app.Record().AddDep(s, DepRegular)
	app.SetAutoRestart(RestartOnFailure)
	app.SetFailureConditions(FailureConditions{Dependency: true})
	set.StartService(app)
	gaveUp(t, set, app)
	gaveUp(t, set, s)
	if n := linesIn(runs); n != 3 {
		t.Errorf("%d runs, want 3", n)
	}
}

// Where being stable decides, restart-limit-interval does not start
// restart-delay-step over, so an explicit start has to.
func TestExplicitStartResetsDelayStep(t *testing.T) {
	for _, set1 := range []bool{false, true} {
		set, _ := newTestSet()
		s := NewProcessService(set, "s")
		s.SetCommand([]string{"/bin/sleep", "60"})
		set.AddService(s)
		s.SetRestartDelay(time.Second)
		s.SetRestartBackoff(time.Second, time.Minute)
		s.SetStability(time.Hour, set1)
		s.currentRestartDelay = 30 * time.Second
		set.StartService(s)
		want := 30 * time.Second
		if set1 {
			want = time.Second
		}
		set.WithGraphLock(func() {
			if s.currentRestartDelay != want {
				t.Errorf("stability-sec set %v: delay %v, want %v", set1, s.currentRestartDelay, want)
			}
		})
		reached(t, s, StateStarted)
		set.StopService(s)
		gaveUp(t, set, s)
	}
}

// A stop while restart-delay runs ends the row of restarts as well.
func TestStopInRestartDelayEndsTheRow(t *testing.T) {
	set, _ := newTestSet()
	s, runs := counted(t, set, "delayed", "exit 1")
	s.SetRestartDelay(time.Hour)
	s.SetRestartMaxConsecutive(2)
	app := addTestSvcs(t, set, "app")[0]
	app.Record().AddDep(s, DepRegular)
	app.SetAutoRestart(RestartAlways)
	for want := 1; want <= 2; want++ {
		set.StartService(app)
		waitUntil(t, "a pending restart", func() bool { return linesIn(runs) == want && set.RestartPending(s) })
		if n := s.ConsecutiveRestarts(); n != 1 {
			t.Errorf("run %d: NConsecutiveRestarts %d, want 1", want, n)
		}
		set.StopService(s)
		gaveUp(t, set, s)
		gaveUp(t, set, app)
	}
}

// The run ends with its process: the time its finish-command takes does
// not make it stable.
func TestStabilityEndsBeforeFinishCommand(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in"), filepath.Join(dir, "out")
	s, _ := counted(t, set, "finish", "exit 1")
	s.SetAutoRestart(RestartNever)
	s.SetFinishCommand([]string{"/bin/sh", "-c", "echo x > " + in + "; until [ -e " + out + " ]; do sleep 0.02; done"})
	set.StartService(s)
	waitUntil(t, "the finish-command", func() bool { return linesIn(in) == 1 })
	set.WithGraphLock(func() {
		if s.state.Load() != StateStarted || !s.upSince.IsZero() {
			t.Errorf("state %v, up since %v; want STARTED and none", s.state.Load(), s.upSince)
		}
	})
	if err := os.WriteFile(out, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	gaveUp(t, set, s)
}

// A service that gave up after a clean exit has not failed, but a
// dependent that restarts by itself does not bring it back either.
func TestRestartMaxConsecutiveCleanEndAndDelayedDependent(t *testing.T) {
	set, _ := newTestSet()
	s, runs := counted(t, set, "clean", "exit 0")
	s.SetRestartMaxConsecutive(2)
	app := NewProcessService(set, "app")
	app.SetCommand([]string{"/bin/sleep", "60"})
	app.SetAutoRestart(RestartAlways)
	app.SetRestartDelay(50 * time.Millisecond)
	app.SetRestartLimits(10*time.Second, 0)
	app.Record().AddDep(s, DepRegular)
	set.AddService(app)
	for want := 3; want <= 6; want += 3 {
		set.StartService(app)
		gaveUp(t, set, s)
		gaveUp(t, set, app)
		if n := linesIn(runs); n != want {
			t.Fatalf("%d runs, want %d", n, want)
		}
		if s.IsFailed() || !app.IsFailed() {
			t.Errorf("failed: s %v, app %v; want only app", s.IsFailed(), app.IsFailed())
		}
	}
}

// A start asked for while app waits out its restart-delay is no
// automatic one: it starts what gave up again.
func TestStartInRestartDelayRetriesWhatGaveUp(t *testing.T) {
	set, _ := newTestSet()
	s, runs := counted(t, set, "clean", "exit 0")
	s.SetRestartMaxConsecutive(0)
	app := NewProcessService(set, "app")
	app.SetCommand([]string{"/bin/sleep", "60"})
	app.SetAutoRestart(RestartAlways)
	app.SetRestartDelay(time.Hour)
	app.SetRestartLimits(10*time.Second, 0)
	app.Record().AddDep(s, DepRegular)
	set.AddService(app)
	set.StartService(app)
	waitUntil(t, "app in its restart delay", func() bool { return linesIn(runs) == 1 && set.RestartPending(app) })
	gaveUp(t, set, s)
	set.StartService(app)
	waitUntil(t, "a second run", func() bool { return linesIn(runs) == 2 })
	set.StopService(app)
	gaveUp(t, set, app)
}

// A stop asked for ends the row of restarts, though a start comes before
// it is done; a start during a restart by itself does not.
func TestStartDuringStopStartsTheCountOver(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "s")[0]
	s.autoStop = false
	app := addTestSvcs(t, set, "app")[0]
	app.Record().AddDep(s, DepRegular)
	s.SetAutoRestart(RestartAlways)
	s.SetRestartMaxConsecutive(5)
	for _, tc := range []struct {
		name  string
		stop  func(Service) // nil: it dies
		start Service
		want  int
	}{
		{"stop, start", set.StopService, s, 0},
		{"stop, start of a dependent", set.StopService, app, 0},
		{"forced stop, start", set.ForceStopService, s, 0},
		{"crash, start", nil, s, 4},
	} {
		set.StartService(s)
		wantState(t, s, StateStarted)
		set.WithGraphLock(func() {
			s.consecutiveRestarts = 3
			s.SetStability(time.Hour, true)
			s.recordType = TypeProcess // stable only after stability-sec
		})
		if tc.stop != nil {
			tc.stop(s)
		} else {
			set.WithGraphLock(func() {
				s.stopReason = ReasonTerminated
				s.forceStop = true
				s.doStop(false)
				set.processQueuesLocked()
			})
		}
		wantState(t, s, StateStopping)
		set.StartService(tc.start)
		stoppedNow(set, s)
		wantState(t, s, StateStarted)
		if n := s.ConsecutiveRestarts(); n != tc.want {
			t.Errorf("%s: NConsecutiveRestarts %d, want %d", tc.name, n, tc.want)
		}
	}
}

// The run comes up when the service is STARTED: one look at the clock says
// both.
func TestUpSinceIsStartedTime(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "app")[0]
	set.StartService(s)
	r := s.Record()
	if r.upSince.IsZero() || !r.upSince.Equal(r.startedTime) {
		t.Errorf("up since %v, started at %v", r.upSince, r.startedTime)
	}
}
