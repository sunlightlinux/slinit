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

	set.StartPathActivated(job, "/srv/in")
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
		{"by another path", true, func(set *ServiceSet, s, _ Service) { set.StartPathActivated(s, "/y") }, pathTriggerEnv("j", "/y")},
		{"by on-failure", true, func(set *ServiceSet, s, _ Service) {
			set.WithGraphLock(func() { s.Record().startWith(byOther) })
		}, byOther},
		{"by a dependent, once stopped", true, func(set *ServiceSet, s, holder Service) {
			set.WithGraphLock(func() { s.Record().Stopped(); set.processQueuesLocked() })
			set.StartService(holder)
		}, nil},
		{"by hand, then by a path", true, func(set *ServiceSet, s, _ Service) {
			set.StartService(s)
			set.StartPathActivated(s, "/y")
		}, pathTriggerEnv("j", "/y")},
		{"by a path, then by hand", true, func(set *ServiceSet, s, _ Service) {
			set.StartPathActivated(s, "/y")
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
			set.StartPathActivated(s, "/x")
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
