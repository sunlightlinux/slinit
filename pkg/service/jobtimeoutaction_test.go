package service

import (
	"testing"
	"time"
)

type firedAction struct {
	a      SystemAction
	arg    string
	status int
}

func captureActions(set *ServiceSet) chan firedAction {
	ch := make(chan firedAction, 4)
	set.SetOnSystemAction(func(a SystemAction, arg string, status int) { ch <- firedAction{a, arg, status} })
	return ch
}

// job-timeout-action is systemd's JobTimeoutAction=: when the start job
// outlives job-timeout-sec the action fires, with its own reboot
// argument and as a failure with no exit status (systemd passes -1 with
// EMERGENCY_ACTION_IS_FAILURE).
func TestJobTimeoutActionFires(t *testing.T) {
	set, _ := newTestSet()
	fired := captureActions(set)
	s := newTestSvc(t, set, "slow")
	s.autoStart = false // never reaches STARTED
	s.interruptible = true
	s.SetJobTimeout(100 * time.Millisecond)
	s.SetJobTimeoutAction(ActionReboot, "fw-update")
	s.SetRebootArgument("not-this-one")
	set.AddService(s)
	set.StartService(s)
	select {
	case f := <-fired:
		if f.a != ActionReboot || f.arg != "fw-update" || f.status != ExitStatusNoneOnFailure {
			t.Errorf("fired %v %q %d, want reboot \"fw-update\" %d", f.a, f.arg, f.status, ExitStatusNoneOnFailure)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("job-timeout-action never fired")
	}
	if got := waitState(t, s, StateStopped, 2*time.Second); got != StateStopped {
		t.Errorf("state %v, want STOPPED: the start still fails", got)
	}
}

// A start that makes it in time, or a timeout with no action set, fires
// nothing.
func TestJobTimeoutActionOnlyOnTimeout(t *testing.T) {
	set, _ := newTestSet()
	fired := captureActions(set)
	quick := newTestSvc(t, set, "quick")
	quick.SetJobTimeout(100 * time.Millisecond)
	quick.SetJobTimeoutAction(ActionPoweroff, "")
	set.AddService(quick)
	slow := newTestSvc(t, set, "slow")
	slow.autoStart = false
	slow.interruptible = true
	slow.SetJobTimeout(100 * time.Millisecond)
	set.AddService(slow)
	set.StartService(quick)
	set.StartService(slow)
	if got := waitState(t, slow, StateStopped, 2*time.Second); got != StateStopped {
		t.Fatalf("slow: %v, want its job timeout to fail it", got)
	}
	select {
	case f := <-fired:
		t.Errorf("fired %v", f.a)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestJobTimeoutActionShow(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "web")
	svc.Record().SetJobTimeoutAction(ActionPoweroff, "x")
	_, kv := showKV(t, svc)
	wantKV(t, kv, map[string]string{"JobTimeoutAction": "poweroff", "JobTimeoutRebootArgument": "x"})
}

// job-timeout-action stands in for failure-action, deterministically:
// the failed start does not also take failure-action (systemd runs no
// FailureAction= for a job timeout). A later start that fails on its
// own takes failure-action again.
func TestJobTimeoutActionReplacesFailureAction(t *testing.T) {
	set, _ := newTestSet()
	fired := captureActions(set)
	s := newTestSvc(t, set, "slow")
	s.autoStart = false
	s.interruptible = true
	s.SetJobTimeout(100 * time.Millisecond)
	s.SetJobTimeoutAction(ActionReboot, "")
	s.SetFailureAction(ActionPoweroff)
	set.AddService(s)
	set.StartService(s)
	if got := waitState(t, s, StateStopped, 2*time.Second); got != StateStopped {
		t.Fatalf("state %v", got)
	}
	var got []SystemAction
	timeout := time.After(500 * time.Millisecond)
collect:
	for {
		select {
		case f := <-fired:
			got = append(got, f.a)
		case <-timeout:
			break collect
		}
	}
	if len(got) != 1 || got[0] != ActionReboot {
		t.Errorf("fired %v, want only reboot", got)
	}
	if !s.jobTimeoutActed {
		t.Fatal("the timeout did not record that it acted")
	}
	set.queueMu.Lock()
	s.initiateStart()
	acted := s.jobTimeoutActed
	set.queueMu.Unlock()
	if acted {
		t.Error("a new start still suppresses failure-action")
	}
}

// A start the operator stopped, that could not be interrupted and so is
// still STARTING when the timer fires, takes no action: the operator no
// longer wants it, as systemd's stop job replaces the start job.
func TestJobTimeoutActionNotAfterAStop(t *testing.T) {
	set, _ := newTestSet()
	fired := captureActions(set)
	s := newTestSvc(t, set, "slow")
	s.autoStart = false // STARTING, and not interruptible
	s.SetJobTimeout(150 * time.Millisecond)
	s.SetJobTimeoutAction(ActionReboot, "")
	set.AddService(s)
	set.StartService(s)
	set.StopService(s)
	select {
	case f := <-fired:
		t.Errorf("fired %v after the stop", f.a)
	case <-time.After(500 * time.Millisecond):
	}
}

// A start pin does not keep a start that has run out of its time: it fails,
// and the pin goes with it, as for any start that fails. The pin of a
// dependent that waits for it is no different. It stayed STARTING for good,
// logged as failed.
func TestJobTimeoutFailsAPinnedStart(t *testing.T) {
	for _, how := range []string{"running", "waiting", "dependent"} {
		t.Run(how, func(t *testing.T) {
			set, _ := newTestSet()
			sv := addTestSvcs(t, set, "slow", "app")
			slow, app := sv[0], sv[1]
			slow.autoStart = false
			slow.interruptible = true
			if err := set.AddDependency(app, slow, DepRegular); err != nil {
				t.Fatal(err)
			}
			timed, pinned := slow, slow
			switch how {
			case "waiting":
				timed, pinned = app, app
			case "dependent":
				pinned = app
			}
			timed.SetJobTimeout(100 * time.Millisecond)
			set.StartServiceUnlessShuttingDown(pinned, true)
			wantState(t, timed, StateStarting)
			if got := waitState(t, timed, StateStopped, 10*time.Second); got != StateStopped {
				t.Fatalf("%v long after its job timeout", got)
			}
			set.WithGraphLock(func() {
				if !timed.IsFailed() || timed.stopReason != ReasonTimedOut {
					t.Errorf("failed %v, reason %v", timed.IsFailed(), timed.stopReason)
				}
				if pinned.IsStartPinned() || slow.IsStartPinned() {
					t.Error("still pinned")
				}
			})
			set.StopService(slow)
			wantState(t, app, StateStopped)
			wantActive(t, set, 0)
		})
	}
}
