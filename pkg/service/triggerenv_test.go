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
