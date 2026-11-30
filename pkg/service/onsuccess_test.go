package service

import (
	"testing"
	"time"
)

// on-success is systemd's OnSuccess=: the services it names start when
// this one enters "inactive" rather than "failed" — an exit 0, a stop
// asked for — with no restart to come; not after a failure, and not
// while a restart is pending.
func TestOnSuccess(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cmd     string
		stop    bool
		restart bool
		want    bool
	}{
		{name: "exit 0", cmd: "exit 0", want: true},
		{name: "exit 1", cmd: "exit 1", want: false},
		{name: "stopped on request", cmd: "exec sleep 60", stop: true, want: true},
		// restart = always: an exit 0 comes back, it does not go inactive.
		{name: "restarting", cmd: "sleep 0.3; exit 0", restart: true, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			h := sleeper(set, "next")
			s := NewProcessService(set, "s")
			s.SetCommand([]string{"/bin/sh", "-c", tc.cmd})
			s.autoRestart = RestartNever
			if tc.restart {
				s.autoRestart = RestartAlways
				s.SetRestartDelay(10 * time.Millisecond)
				s.SetRestartLimits(time.Minute, 100)
			}
			s.SetOnSuccess([]string{"next"})
			set.AddService(s)
			defer set.StopService(h)
			defer set.StopService(s)
			set.StartService(s)
			if tc.stop {
				waitState(t, s, StateStarted, 3*time.Second)
				set.StopService(s)
			}
			if tc.restart {
				time.Sleep(800 * time.Millisecond) // two runs at least
			} else {
				waitState(t, s, StateStopped, 5*time.Second)
			}
			if tc.want {
				if got := waitState(t, h, StateStarted, 3*time.Second); got != StateStarted {
					t.Fatalf("next %v, want STARTED", got)
				}
				return
			}
			time.Sleep(200 * time.Millisecond)
			if st := h.State(); st != StateStopped {
				t.Errorf("next %v, want left STOPPED", st)
			}
		})
	}
}

func TestOnSuccessShow(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "web")
	svc.SetOnSuccess([]string{"a", "b"})
	_, kv := showKV(t, svc)
	wantKV(t, kv, map[string]string{"OnSuccess": "a b"})
}

// A start stopped while it still waited for a dependency never left
// "inactive" in systemd (only its start job is cancelled): no
// on-success.
func TestOnSuccessNotForACancelledStart(t *testing.T) {
	set, _ := newTestSet()
	h := sleeper(set, "next")
	d := newTestSvc(t, set, "dep")
	d.autoStart = false // STARTING for good
	d.interruptible = true
	set.AddService(d)
	s := sleeper(set, "s")
	s.SetOnSuccess([]string{"next"})
	if err := set.AddDependency(s, d, DepRegular); err != nil {
		t.Fatal(err)
	}
	set.StartService(s)
	time.Sleep(100 * time.Millisecond)
	set.StopService(s)
	set.StopService(d)
	waitState(t, s, StateStopped, 3*time.Second)
	time.Sleep(200 * time.Millisecond)
	if st := h.State(); st != StateStopped {
		t.Errorf("next %v, want left STOPPED", st)
	}
}

// A running service stopped because its dependency failed goes
// inactive, not failed (systemd's Requires= stop), so on-success fires;
// failure-conditions = dependency-fails makes it a failure instead.
func TestOnSuccessForAStopForADependencysFailure(t *testing.T) {
	set, _ := newTestSet()
	h := sleeper(set, "next")
	defer set.StopService(h)
	d := NewProcessService(set, "dep")
	d.SetCommand([]string{"/bin/sh", "-c", "sleep 0.5; exit 1"})
	d.autoRestart = RestartNever
	set.AddService(d)
	s := sleeper(set, "s")
	s.SetOnSuccess([]string{"next"})
	if err := set.AddDependency(s, d, DepRegular); err != nil {
		t.Fatal(err)
	}
	set.StartService(s)
	waitState(t, s, StateStarted, 3*time.Second)
	waitState(t, s, StateStopped, 5*time.Second)
	if got := waitState(t, h, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("next %v, want STARTED", got)
	}
}
