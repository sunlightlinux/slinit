package service

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// triggerVars waits for a run's environment in out, and takes the names
// and, but for the times, the values of its TRIGGER_ variables.
func triggerVars(t *testing.T, out string) (vars []string) {
	t.Helper()
	waitUntil(t, "the job to run", fileExists(out))
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(out)
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "TRIGGER_"); ok {
			if name, us, ok := strings.Cut(v, "_USEC="); ok && len(us) > 6 {
				v = name
			}
			vars = append(vars, v)
		}
	}
	slices.Sort(vars)
	return vars
}

// A job a timer or a watched path runs is told so in $TRIGGER_*, each run
// of what started it, and one run by hand is told nothing.
func TestTriggerEnv(t *testing.T) {
	set, _ := newTestSet()
	out := filepath.Join(t.TempDir(), "env")
	job := NewScriptedService(set, "job")
	job.SetStartCommand([]string{"/bin/sh", "-c", "env > " + out + ".tmp; mv " + out + ".tmp " + out})
	if err := job.Record().SetStartOnCalendar("daily"); err != nil {
		t.Fatal(err)
	}
	set.AddService(job)
	timer := []string{"TIMER_MONOTONIC", "TIMER_REALTIME", "UNIT=job.timer"}
	check := func(how string, want []string) {
		t.Helper()
		if got := triggerVars(t, out); !slices.Equal(got, want) {
			t.Errorf("%s: TRIGGER_ variables %q, want %q", how, got, want)
		}
		mustReachState(t, job, StateStarted)
	}
	stop := func() {
		set.StopService(job)
		mustReachState(t, job, StateStopped)
	}

	set.StartOnPath(job, "/srv/in", func() {})
	check("started by a path", []string{"PATH=/srv/in", "UNIT=job.path"})
	if !set.calendarFire(job) {
		t.Fatal("the timer did not run the job again")
	}
	check("run again by the timer", timer)
	if _, ok := set.RestartService(job); !ok {
		t.Fatal("not restarted")
	}
	check("restarted by hand", nil)
	stop()
	set.calendarFire(job)
	check("started by the timer", timer)
	stop()
	set.StartActivated(job)
	check("started by a mount", nil)
	stop()
	set.StartService(job)
	check("started by hand", nil)
	stop()
}

// A start that comes while the service is still stopping is for the run
// after: that one finds what it was started for, or nothing, and what ends
// the old one still finds the old. A restart of slinit's own is the same
// start again.
func TestTriggerEnvOfAStartWhileStopping(t *testing.T) {
	byPath, byOther := pathTriggerEnv("j", "/x"), []string{"MONITOR_UNIT=other.service"}
	for _, tc := range []struct {
		name  string
		final bool // stopped for good before the start
		start func(set *ServiceSet, s, holder Service)
		want  []string
	}{
		{"by hand", true, func(set *ServiceSet, s, _ Service) { set.StartService(s) }, nil},
		{"once, by hand", true, func(set *ServiceSet, s, _ Service) { set.StartOnceService(s) }, nil},
		{"by a mount", true, func(set *ServiceSet, s, _ Service) { set.StartActivated(s) }, nil},
		{"by a dependent", true, func(set *ServiceSet, _, holder Service) { set.StartService(holder) }, nil},
		{"by another path", true, func(set *ServiceSet, s, _ Service) { set.StartOnPath(s, "/y", func() {}) }, pathTriggerEnv("j", "/y")},
		{"by on-failure", true, func(set *ServiceSet, s, _ Service) {
			set.WithGraphLock(func() { s.Record().startWith(byOther) })
		}, byOther},
		{"by a dependent, once stopped", true, func(set *ServiceSet, s, holder Service) {
			set.WithGraphLock(func() { s.Record().Stopped(); set.processQueuesLocked() })
			set.StartService(holder)
		}, nil},
		{"by hand, then by a path", true, func(set *ServiceSet, s, _ Service) {
			set.StartService(s)
			set.StartOnPath(s, "/y", func() {})
		}, pathTriggerEnv("j", "/y")},
		{"by a path, then by hand", true, func(set *ServiceSet, s, _ Service) {
			set.StartOnPath(s, "/y", func() {})
			set.StartService(s)
		}, nil},
		{"by itself", false, func(*ServiceSet, Service, Service) {}, byPath},
		{"restarted by hand", false, func(set *ServiceSet, s, _ Service) { set.StartService(s) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			svcs := addTestSvcs(t, set, "j", "holder")
			s, holder := svcs[0], svcs[1]
			holder.Record().AddDep(s, DepRegular)
			env := func() []string {
				if m := s.monitorEnv.Load(); m != nil {
					return *m
				}
				return nil
			}
			set.StartOnPath(s, "/x", func() {})
			s.autoStop = false
			if tc.final {
				set.StopService(s)
			} else {
				set.WithGraphLock(func() { s.Record().Restart(); set.processQueuesLocked() })
			}
			if st := s.State(); st != StateStopping {
				t.Fatalf("state %v, want STOPPING", st)
			}
			tc.start(set, s, holder)
			if s.State() == StateStopping {
				if got := env(); !slices.Equal(got, byPath) {
					t.Errorf("while the old run ends: %q, want its own %q", got, byPath)
				}
				set.WithGraphLock(func() { s.Stopped(); set.processQueuesLocked() })
			}
			if st := s.State(); st != StateStarted {
				t.Fatalf("state %v, want STARTED", st)
			}
			if got := env(); !slices.Equal(got, tc.want) {
				t.Errorf("the new run has %q, want %q", got, tc.want)
			}
		})
	}
}

// A start that calls the stop off, while that waits for a dependent, goes
// on with the run there is; only a path or a timer, which ask for a run of
// the job, have a scripted one run again, for the one who asks now.
func TestTriggerEnvOfAStopCalledOff(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(set *ServiceSet, s, holder Service)
		want  []string // nil: not run again
	}{
		{"by hand", func(set *ServiceSet, s, _ Service) { set.StartService(s) }, nil},
		{"by another path", func(set *ServiceSet, s, _ Service) { set.StartOnPath(s, "/y", func() {}) }, []string{"PATH=/y", "UNIT=job.path"}},
		{"by a timer", func(set *ServiceSet, s, _ Service) {
			set.timerFire(s, "test", func(*ServiceRecord) bool { return true })
		}, []string{"TIMER_MONOTONIC", "TIMER_REALTIME", "UNIT=job.timer"}},
		{"by a dependent", func(set *ServiceSet, _, holder Service) { set.StartService(holder) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			out := filepath.Join(t.TempDir(), "env")
			job := NewScriptedService(set, "job")
			job.SetStartCommand([]string{"/bin/sh", "-c", "env > " + out + ".tmp; mv " + out + ".tmp " + out})
			set.AddService(job)
			svcs := addTestSvcs(t, set, "holder", "other")
			holder, other := svcs[0], svcs[1]
			holder.Record().AddDep(job, DepRegular)
			other.Record().AddDep(job, DepRegular)
			holder.autoStop = false
			set.StartOnPath(job, "/x", func() {})
			if got := triggerVars(t, out); len(got) != 2 {
				t.Fatalf("started by a path: %q", got)
			}
			mustReachState(t, job, StateStarted)
			set.StartService(holder)
			set.StopService(job)
			if job.State() != StateStopping {
				t.Fatal("setup:", job.State())
			}
			tc.start(set, job, other)
			set.WithGraphLock(func() { holder.Stopped(); set.processQueuesLocked() })
			if tc.want == nil {
				mustReachState(t, job, StateStarted)
				if _, err := os.Stat(out); err == nil {
					t.Error("the job was run again")
				}
				if job.monitorEnv.Load() == nil {
					t.Error("the run that goes on forgot what started it")
				}
				return
			}
			if got := triggerVars(t, out); !slices.Equal(got, tc.want) {
				t.Errorf("TRIGGER_ variables %q, want %q", got, tc.want)
			}
			mustReachState(t, job, StateStarted)
		})
	}
	t.Run("with its process", func(t *testing.T) {
		set, _ := newTestSet()
		s := NewProcessService(set, "daemon")
		s.SetCommand([]string{"/bin/sleep", "300"})
		set.AddService(s)
		holder := addTestSvcs(t, set, "holder")[0]
		holder.Record().AddDep(s, DepRegular)
		holder.autoStop = false
		set.StartOnPath(s, "/x", func() {})
		mustReachState(t, s, StateStarted)
		pid := s.PID()
		set.StartService(holder)
		set.StopService(s)
		set.StartService(s)
		mustReachState(t, s, StateStarted)
		if s.PID() != pid || s.monitorEnv.Load() == nil {
			t.Errorf("pid %d -> %d, told %v", pid, s.PID(), s.monitorEnv.Load())
		}
		set.WithGraphLock(func() { holder.Stopped(); set.processQueuesLocked() })
		set.StopService(s)
		mustReachState(t, s, StateStopped)
	})
}

// A restart asked for during the start and called off by a start pin leaves
// the run what it was, its automatic restarts too. So it does where the pin
// put a stop off as well, until a start took that back.
func TestTriggerEnvOfARestartAPinCalledOff(t *testing.T) {
	for _, stop := range []bool{false, true} {
		set, _ := newTestSet()
		s := addTestSvcs(t, set, "j")[0]
		s.autoStart = false
		s.Record().SetAutoRestart(RestartAlways)
		set.StartOnPath(s, "/x", func() {})
		if _, ok := set.RestartService(s); !ok || s.State() != StateStarting {
			t.Fatal("setup:", s.State())
		}
		set.PinStartService(s)
		if stop {
			set.StopService(s)
		}
		set.WithGraphLock(func() { s.Started(); set.processQueuesLocked() })
		if stop {
			set.StartService(s)
		}
		set.UnpinService(s)
		if s.State() != StateStarted {
			t.Fatal("setup:", s.State())
		}
		gen := s.startGen.Load()
		s.endProcess(ExitStatus{})
		if s.startGen.Load() == gen {
			t.Fatal("not restarted")
		}
		if m := s.monitorEnv.Load(); m == nil || !slices.Equal(*m, pathTriggerEnv("j", "/x")) {
			t.Errorf("stop %v: the automatic restart was not told of the path", stop)
		}
	}
}

// A start pin puts off a stop for good that comes in the restart-delay. A
// dependent that starts the service then asks for another run, which is not
// told of the path; the restart itself, left to come, is.
func TestTriggerEnvOfAPinnedRestartDelay(t *testing.T) {
	for _, stop := range []bool{false, true} {
		set, _ := newTestSet()
		v := addTestSvcs(t, set, "j", "d")
		s, d := v[0], v[1]
		d.Record().AddDep(s, DepRegular)
		s.Record().SetAutoRestart(RestartAlways)
		s.delayRestart = true
		set.StartOnPath(s, "/x", func() {})
		s.endProcess(ExitStatus{})
		if s.State() != StateStopped || !s.restartPending {
			t.Fatal("setup:", s.State())
		}
		set.PinStartService(s)
		want := pathTriggerEnv("j", "/x")
		if stop {
			set.StopService(s)
			want = nil
		}
		set.StartService(d)
		if !stop {
			s.fireRestartDelay()
		}
		if s.State() != StateStarted {
			t.Fatalf("stop %v: not started: %v", stop, s.State())
		}
		var got []string
		if m := s.monitorEnv.Load(); m != nil {
			got = *m
		}
		if !slices.Equal(got, want) {
			t.Errorf("stop %v: told %q, want %q", stop, got, want)
		}
	}
}

// A path that changed during the stop before the restart-delay is noted for
// the next run. A stop for good in the delay takes that back too, by hand or
// by the last service that needed it.
func TestTriggerEnvNotedBeforeAPinnedRestartDelay(t *testing.T) {
	for _, by := range []string{"hand", "dependent"} {
		t.Run(by, func(t *testing.T) { testNotedBeforePinnedDelay(t, by == "hand") })
	}
}

func testNotedBeforePinnedDelay(t *testing.T, byHand bool) {
	set, _ := newTestSet()
	v := addTestSvcs(t, set, "j", "d")
	s, d := v[0], v[1]
	d.Record().AddDep(s, DepRegular)
	s.Record().SetAutoRestart(RestartAlways)
	s.delayRestart, s.autoStop = true, false
	set.StartOnPath(s, "/x", func() {})
	s.endProcess(ExitStatus{})
	set.PinStartService(s)
	set.StartOnPath(s, "/y", func() {})
	set.WithGraphLock(func() { s.Stopped(); set.processQueuesLocked() })
	if s.State() != StateStopped || !s.restartPending || s.nextEnv == nil {
		t.Fatal("setup:", s.State(), s.restartPending, s.nextEnv)
	}
	if byHand {
		set.StopService(s)
	} else {
		set.WithGraphLock(func() {
			s.startExplicit = false // held by the service that now lets go
			s.Release(true)
			set.processQueuesLocked()
		})
	}
	if s.TargetState() != StateStopped || !s.restartPending {
		t.Fatal("setup:", s.TargetState(), s.restartPending)
	}
	set.StartService(d)
	if s.State() != StateStarted {
		t.Fatal("not started:", s.State())
	}
	if m := s.monitorEnv.Load(); m != nil {
		t.Errorf("told %q, want nothing", *m)
	}
}

// So does the stop of a service this one is part of, where a dependent still
// holds it.
func TestTriggerEnvNotedBeforeAPartOfStop(t *testing.T) {
	set, _ := newTestSet()
	v := addTestSvcs(t, set, "j", "d", "e", "whole")
	s, d, e, whole := v[0], v[1], v[2], v[3]
	d.Record().AddDep(s, DepRegular)
	e.Record().AddDep(s, DepRegular)
	s.Record().SetPartOf([]string{"whole"})
	s.Record().SetAutoRestart(RestartAlways)
	s.delayRestart, s.autoStop = true, false
	set.StartService(whole)
	set.StartOnPath(s, "/x", func() {})
	s.endProcess(ExitStatus{})
	set.StartOnPath(s, "/y", func() {})
	set.StartService(d)
	set.WithGraphLock(func() { s.Stopped(); set.processQueuesLocked() })
	set.PinStartService(s)
	if s.State() != StateStopped || !s.restartPending || s.requiredBy < 2 || s.nextEnv == nil {
		t.Fatal("setup:", s.State(), s.restartPending, s.requiredBy, s.nextEnv)
	}
	set.StopService(whole)
	if s.TargetState() != StateStopped {
		t.Fatal("setup: the stop did not reach it")
	}
	set.StartService(e)
	if s.State() != StateStarted {
		t.Fatal("not started:", s.State())
	}
	if m := s.monitorEnv.Load(); m != nil {
		t.Errorf("told %q, want nothing", *m)
	}
}

// A dependent's start during a stop is for another run, also where a stop
// pin refuses it until the pin is taken off.
func TestTriggerEnvOfAStartAStopPinHolds(t *testing.T) {
	set, _ := newTestSet()
	v := addTestSvcs(t, set, "j", "d")
	s, d := v[0], v[1]
	d.Record().AddDep(s, DepRegular)
	s.autoStop = false
	set.StartOnPath(s, "/x", func() {})
	set.PinStopService(s)
	set.StopService(s)
	set.StartService(d)
	if s.State() != StateStopping {
		t.Fatal("setup:", s.State())
	}
	set.UnpinService(s)
	set.WithGraphLock(func() { s.Stopped(); set.processQueuesLocked() })
	if s.State() != StateStarted {
		t.Fatal("not started again:", s.State())
	}
	if m := s.monitorEnv.Load(); m != nil {
		t.Errorf("told %q, want nothing", *m)
	}
}

// A job run again for a path (start-on-path-rerun) is told of that path, not
// of the one that started it first.
func TestTriggerEnvOfAPathRerun(t *testing.T) {
	set, _ := newTestSet()
	out := filepath.Join(t.TempDir(), "env")
	job := NewScriptedService(set, "job")
	job.SetStartCommand([]string{"/bin/sh", "-c", "env > " + out + ".tmp; mv " + out + ".tmp " + out})
	job.SetStartOnPathRerun(true)
	set.AddService(job)
	for i, path := range []string{"/x", "/y"} {
		set.StartOnPath(job, path, func() {})
		if got, want := triggerVars(t, out), []string{"PATH=" + path, "UNIT=job.path"}; !slices.Equal(got, want) {
			t.Errorf("run %d: TRIGGER_ variables %q, want %q", i+1, got, want)
		}
		waitRun(t, job, uint64(i+1))
	}
	set.StopService(job)
	mustReachState(t, job, StateStopped)
}
