package service

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The service on-failure or on-success starts is told in $MONITOR_* which
// service ended and how, as systemd tells the OnFailure= and OnSuccess=
// units; one started by hand afterwards is told nothing.
func TestMonitorEnvOfHandlers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(watched *ProcessService)
		want  []string
	}{
		{"exit code", func(w *ProcessService) { w.SetCommand([]string{"/bin/sh", "-c", "exit 7"}) },
			[]string{"SERVICE_RESULT=exit-code", "EXIT_CODE=exited", "EXIT_STATUS=7"}},
		{"signal", func(w *ProcessService) { w.SetCommand([]string{"/bin/sh", "-c", "kill -KILL $$"}) },
			[]string{"SERVICE_RESULT=signal", "EXIT_CODE=killed", "EXIT_STATUS=KILL"}},
		{"success", func(w *ProcessService) { w.SetCommand([]string{"/bin/true"}) },
			[]string{"SERVICE_RESULT=success", "EXIT_CODE=exited", "EXIT_STATUS=0"}},
		{"no process", func(w *ProcessService) {
			w.SetCommand([]string{"/bin/true"})
			w.Record().SetRequiredPaths([]string{"/nonexistent/required"}, nil)
		}, []string{"SERVICE_RESULT=resources"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			out := filepath.Join(t.TempDir(), "env")
			watched := NewProcessService(set, "watched")
			tc.setup(watched)
			watched.Record().SetOnFailure([]string{"handler"})
			watched.Record().SetOnSuccess([]string{"handler"})
			handler := NewScriptedService(set, "handler")
			handler.SetStartCommand([]string{"/bin/sh", "-c", "env > " + out + ".tmp; mv " + out + ".tmp " + out})
			set.AddService(watched)
			set.AddService(handler)

			monitorVars := func() (vars []string) {
				t.Helper()
				waitUntil(t, "the handler to run", func() bool { _, err := os.Stat(out); return err == nil })
				b, err := os.ReadFile(out)
				if err != nil {
					t.Fatal(err)
				}
				for _, l := range strings.Split(string(b), "\n") {
					if v, ok := strings.CutPrefix(l, "MONITOR_"); ok {
						vars = append(vars, v)
					}
				}
				slices.Sort(vars)
				return vars
			}
			set.StartService(watched)
			got := monitorVars()
			set.queueMu.Lock()
			want := append(slices.Clone(tc.want), "INVOCATION_ID="+watched.Record().invocationID, "UNIT=watched.service")
			set.queueMu.Unlock()
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("MONITOR_ variables of the handler:\n%q\nwant\n%q", got, want)
			}

			mustState(t, handler, StateStarted, 5*time.Second)
			set.StopService(handler)
			mustReachState(t, handler, StateStopped)
			if err := os.Remove(out); err != nil {
				t.Fatal(err)
			}
			set.StartService(handler)
			if got := monitorVars(); len(got) != 0 {
				t.Errorf("started by hand, the handler still has %q", got)
			}
		})
	}
}

// A start that a dependency failed had no process: its handler is not told
// how the run before it ended.
func TestMonitorEnvOfADependencyFailure(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "p")
	svc.exitStatus = ExitStatus{HasStatus: true, WaitStatus: syscall.WaitStatus(7 << 8)}
	svc.stopReason = ReasonDepFailed
	svc.broughtUp = false
	set.queueMu.Lock()
	env := monitorEnvOf(svc, true)
	set.queueMu.Unlock()
	if strings.Contains(strings.Join(env, " "), "EXIT_CODE") {
		t.Errorf("a start that failed on a dependency is told with the last run's exit: %q", env)
	}
}

// A handler asked for while it stops runs once that stop is over, and is
// told of the service that asked for this run, not of the last one.
func TestMonitorEnvOfAHandlerThatWasStopping(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	out := filepath.Join(dir, "env")
	h := NewProcessService(set, "handler")
	h.SetCommand([]string{"/bin/sh", "-c", "trap 'while [ ! -e " + dir + "/go ]; do sleep 0.02; done; exit 0' TERM; env > " + out + ".tmp; mv " + out + ".tmp " + out + "; while :; do sleep 0.02; done"})
	set.AddService(h)
	for _, n := range []string{"a", "b"} {
		w := NewProcessService(set, n)
		w.SetCommand([]string{"/bin/false"})
		w.Record().SetOnFailure([]string{"handler"})
		set.AddService(w)
	}
	unit := func() string {
		waitUntil(t, "the handler to run", fileExists(out))
		b, _ := os.ReadFile(out)
		_ = os.Remove(out)
		for _, l := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(l, "MONITOR_UNIT="); ok {
				return v
			}
		}
		return ""
	}
	set.StartService(set.FindService("a", false))
	if u := unit(); u != "a.service" {
		t.Fatalf("first run told of %q", u)
	}
	mustReachState(t, h, StateStarted)
	set.StopService(h)
	set.StartService(set.FindService("b", false))
	waitUntil(t, "b to ask for the handler", func() bool { return h.TargetState() == StateStarted })
	if st := h.State(); st != StateStopping {
		t.Fatalf("handler %v, want STOPPING", st)
	}
	_ = os.WriteFile(dir+"/go", nil, 0o644)
	if u := unit(); u != "b.service" {
		t.Errorf("the run b's failure asked for is told of %q", u)
	}
	mustReachState(t, h, StateStarted)
	set.StopService(h)
	mustReachState(t, h, StateStopped)
}

// The variables change only with a run: not for a request that is refused,
// finds the handler up, or only calls its stop off.
func TestMonitorEnvFollowsTheRequestThatStartsTheRun(t *testing.T) {
	set, _ := newTestSet()
	h := NewProcessService(set, "handler")
	h.SetCommand([]string{"/bin/sleep", "60"})
	h.SetRestartDelay(time.Hour)
	h.Record().SetAutoRestart(RestartAlways)
	set.AddService(h)
	ask := func(from string, pinned bool) string {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		h.Record().pinnedStopped = pinned
		set.onFailureQueue = append(set.onFailureQueue, onFailureStart{from: from, name: "handler", env: []string{"MONITOR_UNIT=" + from}})
		set.processQueuesLocked()
		h.Record().pinnedStopped = false
		return strings.Join(h.Record().withMonitorEnv(nil), " ")
	}
	if e := ask("a", true); e != "" {
		t.Errorf("refused while stopped: %q", e)
	}
	if e := ask("a", false); e != "MONITOR_UNIT=a" {
		t.Errorf("first: %q", e)
	}
	mustReachState(t, h, StateStarted)
	if e := ask("b", false); e != "MONITOR_UNIT=a" {
		t.Errorf("already up: %q", e)
	}
	killIfAlive(h.PID())
	waitUntil(t, "the restart-delay", func() bool { return set.RestartPending(h) })
	if e := ask("c", false); e != "MONITOR_UNIT=c" {
		t.Errorf("parked: %q", e)
	}
	mustReachState(t, h, StateStarted)
	// A stop still waiting for a dependent, called off by the request
	pid := h.PID()
	set.queueMu.Lock()
	h.Record().desired.Store(StateStopped)
	h.Record().state.Store(StateStopping)
	h.Record().waitingForDeps = true
	set.queueMu.Unlock()
	if e := ask("d", false); e != "MONITOR_UNIT=c" {
		t.Errorf("stop called off: %q", e)
	}
	mustReachState(t, h, StateStarted)
	if h.PID() != pid {
		t.Error("not the same run")
	}
	set.StopService(h)
	mustReachState(t, h, StateStopped)
	if e := strings.Join(h.Record().withMonitorEnv(nil), " "); e != "" {
		t.Errorf("after the stop: %q", e)
	}
}
