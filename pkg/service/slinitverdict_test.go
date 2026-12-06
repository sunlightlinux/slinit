package service

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// A run slinit itself judged failed — its watchdog expired, its health
// check failed, runtime-max-sec ran out, the managed-oom monitor killed
// it, a stop overran its timeout — stays failed whatever the process's
// reaction to the signal slinit sent, even when success-exit-status
// lists that reaction. systemd sets the result (SERVICE_FAILURE_WATCHDOG,
// _TIMEOUT, _OOM_KILL) before the process exits, and a clean exit never
// overwrites a result already set. A signal the operator sends is not a
// verdict: the list applies to it as to any other exit.
func TestSlinitVerdictBeatsListedExit(t *testing.T) {
	type act func(t *testing.T, set *ServiceSet, svc *ProcessService)
	for _, c := range []struct {
		name  string
		setup func(svc *ProcessService)
		act   act
		want  SystemAction
	}{
		{"watchdog", func(svc *ProcessService) { svc.Record().SetWatchdogSignal(syscall.SIGTERM) },
			func(t *testing.T, set *ServiceSet, svc *ProcessService) {
				set.queueMu.Lock()
				svc.watchdogActLocked()
				set.queueMu.Unlock()
			}, ActionPoweroff},
		{"health-check", nil,
			func(t *testing.T, set *ServiceSet, svc *ProcessService) {
				svc.fireHealthCheckStop(svc.PID())
			}, ActionPoweroff},
		{"runtime-max", func(svc *ProcessService) { svc.Record().SetRuntimeMax(300 * time.Millisecond) },
			func(t *testing.T, set *ServiceSet, svc *ProcessService) {}, ActionPoweroff},
		{"managed-oom", nil,
			func(t *testing.T, set *ServiceSet, svc *ProcessService) {
				// A stand-in cgroup: the monitor's fallback reads
				// cgroup.procs and SIGKILLs what it lists.
				dir := t.TempDir()
				procs := filepath.Join(dir, "cgroup.procs")
				if err := os.WriteFile(procs, []byte(strconv.Itoa(svc.PID())+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				m := &set.managedOOM
				m.manual = true
				e := &oomEntry{rec: svc.Record(), name: svc.Name(), cgPath: dir}
				m.register(set, e)
				defer m.unregister(svc.Record())
				if !m.kill(set, e, time.Now(), "test") {
					t.Fatal("the monitor did not act")
				}
			}, ActionPoweroff},
		{"operator-signal", nil,
			func(t *testing.T, set *ServiceSet, svc *ProcessService) {
				_ = syscall.Kill(svc.PID(), syscall.SIGTERM)
			}, ActionReboot},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, _ := newTestSet()
			got := make(chan SystemAction, 2)
			set.OnSystemAction = func(a SystemAction, _ string, _ int) { got <- a }
			svc := NewProcessService(set, "verdict-"+c.name)
			// The process's reaction to every signal slinit may send is
			// listed: TERM → 143, KILL by signal.
			svc.SetCommand([]string{"/bin/sh", "-c", "trap 'exit 143' TERM; while :; do sleep 0.05; done"})
			svc.Record().SetFailureAction(ActionPoweroff)
			svc.Record().SetSuccessAction(ActionReboot)
			svc.Record().SetSuccessExitStatus([]int{143}, []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL})
			if c.setup != nil {
				c.setup(svc)
			}
			set.AddService(svc)
			set.StartService(svc)
			mustReachState(t, svc, StateStarted)
			time.Sleep(100 * time.Millisecond) // the trap is set
			c.act(t, set, svc)
			select {
			case a := <-got:
				if a != c.want {
					t.Errorf("action %v, want %v", a, c.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("no action fired; state %v", svc.State())
			}
			mustReachState(t, svc, StateStopped)
			if failed := svc.Record().IsFailed(); failed != (c.want == ActionPoweroff) {
				t.Errorf("IsFailed = %v after %s", failed, c.name)
			}
		})
	}
}

// The verdict belongs to one run: the next start begins clean, so a
// listed exit of that run is a success again.
func TestSlinitVerdictClearedAtStart(t *testing.T) {
	set, _ := newTestSet()
	got := make(chan SystemAction, 4)
	set.OnSystemAction = func(a SystemAction, _ string, _ int) { got <- a }
	svc := NewProcessService(set, "verdict-clear")
	svc.SetCommand([]string{"/bin/sh", "-c", "trap 'exit 143' TERM; while :; do sleep 0.05; done"})
	svc.Record().SetFailureAction(ActionPoweroff)
	svc.Record().SetSuccessAction(ActionReboot)
	svc.Record().SetSuccessExitStatus([]int{143}, nil)
	set.AddService(svc)
	for i, want := range []SystemAction{ActionPoweroff, ActionReboot} {
		set.StartService(svc)
		mustReachState(t, svc, StateStarted)
		time.Sleep(100 * time.Millisecond)
		if i == 0 {
			svc.fireHealthCheckStop(svc.PID())
		} else {
			_ = syscall.Kill(svc.PID(), syscall.SIGTERM)
		}
		select {
		case a := <-got:
			if a != want {
				t.Errorf("run %d: action %v, want %v", i+1, a, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d: no action fired", i+1)
		}
		mustReachState(t, svc, StateStopped)
	}
}
