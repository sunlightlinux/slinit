package service

import (
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// --- ParseSystemAction / AsShutdownType ---

func TestParseSystemAction(t *testing.T) {
	cases := []struct {
		in   string
		want SystemAction
		ok   bool
	}{
		{"", ActionNone, true},
		{"none", ActionNone, true},
		{"reboot", ActionReboot, true},
		{"poweroff", ActionPoweroff, true},
		{"halt", ActionHalt, true},
		{"exit", ActionExit, true},
		{"soft-reboot", ActionSoftReboot, true},
		{"kexec", ActionKexec, true},
		// systemd's -force forms are the converter's to map, as
		// reboot-force always was: none is a native value.
		{"reboot-force", ActionNone, false},
		{"soft-reboot-force", ActionNone, false},
		{"kexec-force", ActionNone, false},
		{"REBOOT", ActionNone, false}, // case sensitive
		{"bogus", ActionNone, false},
	}
	for _, c := range cases {
		got, err := ParseSystemAction(c.in)
		if (err == nil) != c.ok {
			t.Errorf("%q: ok=%v want %v err=%v", c.in, err == nil, c.ok, err)
			continue
		}
		if c.ok && got != c.want {
			t.Errorf("%q: got %v want %v", c.in, got, c.want)
		}
	}
}

func TestAsShutdownType(t *testing.T) {
	cases := []struct {
		in   SystemAction
		want ShutdownType
	}{
		{ActionNone, ShutdownNone},
		{ActionExit, ShutdownNone},
		{ActionReboot, ShutdownReboot},
		{ActionPoweroff, ShutdownPoweroff},
		{ActionHalt, ShutdownHalt},
		// What `slinitctl shutdown softreboot` and `slinitctl shutdown
		// kexec` ask the daemon for.
		{ActionSoftReboot, ShutdownSoftReboot},
		{ActionKexec, ShutdownKexec},
	}
	for _, c := range cases {
		if got := c.in.AsShutdownType(); got != c.want {
			t.Errorf("%v: got %v want %v", c.in, got, c.want)
		}
		// The value show prints is the one the parser takes.
		if back, err := ParseSystemAction(c.in.String()); err != nil || back != c.in {
			t.Errorf("%v: String %q parses as %v %v", c.in, c.in.String(), back, err)
		}
	}
}

// success-action = soft-reboot / kexec reach the daemon's action hook
// as those actions when the service ends on its own with status 0, the
// same seam reboot and poweroff go through; nothing is shut down here.
func TestOnSystemActionSoftRebootAndKexec(t *testing.T) {
	for _, act := range []SystemAction{ActionSoftReboot, ActionKexec} {
		set, _ := newTestSet()
		calls := make(chan SystemAction, 1)
		set.OnSystemAction = func(a SystemAction, _ string, _ int) { calls <- a }
		svc := NewProcessService(set, "svc")
		svc.SetCommand([]string{"/bin/true"})
		set.AddService(svc)
		svc.Record().SetSuccessAction(act)
		set.StartService(svc)
		select {
		case got := <-calls:
			if got != act || got.AsShutdownType() == ShutdownNone {
				t.Errorf("success-action %v fired %v (shutdown %v)", act, got, got.AsShutdownType())
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("success-action %v never fired", act)
		}
	}
}

// --- chooseStoppedAction logic ---

func TestChooseStoppedActionSkipsDuringRestart(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "svc")
	set.AddService(svc)
	svc.Record().SetFailureAction(ActionReboot)
	svc.Record().SetSuccessAction(ActionPoweroff)

	if got, _ := svc.Record().chooseStoppedAction(true); got != ActionNone {
		t.Errorf("willRestart=true should yield ActionNone, got %v", got)
	}
}

func TestChooseStoppedActionFailureOnStartFailed(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "svc")
	set.AddService(svc)
	svc.Record().SetFailureAction(ActionReboot)

	svc.Record().startFailed = true
	if got, _ := svc.Record().chooseStoppedAction(false); got != ActionReboot {
		t.Errorf("startFailed should yield failure action, got %v", got)
	}
}

func TestChooseStoppedActionFailureOnReasonFailed(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "svc")
	set.AddService(svc)
	svc.Record().SetFailureAction(ActionReboot)

	svc.Record().stopReason = ReasonFailed
	if got, _ := svc.Record().chooseStoppedAction(false); got != ActionReboot {
		t.Errorf("ReasonFailed should yield failure action, got %v", got)
	}
}

func TestChooseStoppedActionNoneOnOperatorStop(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "svc")
	set.AddService(svc)
	svc.Record().SetFailureAction(ActionReboot)
	svc.Record().SetSuccessAction(ActionPoweroff)

	// ReasonNormal = operator-issued stop; neither action should fire.
	svc.Record().stopReason = ReasonNormal
	if got, _ := svc.Record().chooseStoppedAction(false); got != ActionNone {
		t.Errorf("operator stop should yield ActionNone, got %v", got)
	}
}

// --- integration: OnSystemAction callback fires through Stopped() ---

func TestOnSystemActionFiresOnFailure(t *testing.T) {
	set, _ := newTestSet()

	type call struct {
		action SystemAction
		arg    string
	}
	calls := make(chan call, 1)
	set.OnSystemAction = func(a SystemAction, arg string, _ int) {
		calls <- call{a, arg}
	}

	svc := NewInternalService(set, "svc")
	set.AddService(svc)
	svc.Record().SetFailureAction(ActionPoweroff)
	svc.Record().SetRebootArgument("kexec-config")

	rec := svc.Record()
	rec.startFailed = true
	rec.stopReason = ReasonFailed
	rec.desired.Store(StateStopped)
	rec.state.Store(StateStarting)
	rec.Stopped()
	set.ProcessQueues()

	select {
	case c := <-calls:
		if c.action != ActionPoweroff {
			t.Errorf("expected ActionPoweroff, got %v", c.action)
		}
		if c.arg != "kexec-config" {
			t.Errorf("expected reboot arg, got %q", c.arg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnSystemAction never fired")
	}
}

// Stopped() runs with queueMu held, and the shutdown the action starts
// takes queueMu to stop every service. Called directly, the callback
// deadlocked the daemon (any action; success-action=exit logged "Shutting down
// slinit (remain)..." and nothing after it, not even on SIGTERM).
func TestOnSystemActionCanStopAllServices(t *testing.T) {
	set, _ := newTestSet()
	done := make(chan struct{})
	set.OnSystemAction = func(SystemAction, string, int) {
		set.StopAllServices(ShutdownRemain)
		close(done)
	}

	svc := NewInternalService(set, "svc")
	set.AddService(svc)
	svc.Record().SetFailureAction(ActionExit)

	rec := svc.Record()
	rec.startFailed = true
	rec.stopReason = ReasonFailed
	rec.desired.Store(StateStopped)
	rec.state.Store(StateStarting)
	// As the child-exit path calls it.
	go func() {
		set.queueMu.Lock()
		rec.Stopped()
		set.queueMu.Unlock()
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("failure-action deadlocked: StopAllServices never returned")
	}
}

func TestOnSystemActionSilentOnOperatorStop(t *testing.T) {
	set, _ := newTestSet()
	var fired atomic.Bool
	set.OnSystemAction = func(SystemAction, string, int) { fired.Store(true) }

	svc := NewInternalService(set, "svc")
	set.AddService(svc)
	svc.Record().SetFailureAction(ActionReboot)
	svc.Record().SetSuccessAction(ActionPoweroff)

	// Drive a normal start/stop cycle.
	set.StartService(svc)
	if svc.State() != StateStarted {
		t.Fatalf("setup: expected STARTED, got %v", svc.State())
	}
	set.StopService(svc)
	if svc.State() != StateStopped {
		t.Fatalf("setup: expected STOPPED, got %v", svc.State())
	}

	time.Sleep(100 * time.Millisecond) // the callback runs on its own goroutine
	if fired.Load() {
		t.Errorf("OnSystemAction must NOT fire on operator-issued stop")
	}
}

// The status an exit action passes on, as systemd's
// unit_*_action_exit_status: the configured one, else the main
// process's exit code, 255 for a signal; with none, -1 on success and
// ExitStatusNoneOnFailure on a failure, which main turns into 255.
func TestActionExitStatus(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "svc")
	set.AddService(svc)
	rec := svc.Record()
	exited := func(code int) ExitStatus {
		return ExitStatus{HasStatus: true, WaitStatus: syscall.WaitStatus(code << 8)}
	}
	for _, c := range []struct {
		name          string
		es            ExitStatus
		fail, success int
		want          [2]int
	}{
		{"no status", ExitStatus{}, -1, -1, [2]int{ExitStatusNoneOnFailure, -1}},
		{"exit 3", exited(3), -1, -1, [2]int{3, 3}},
		{"signal", ExitStatus{HasStatus: true, WaitStatus: syscall.WaitStatus(syscall.SIGKILL)}, -1, -1, [2]int{255, 255}},
		{"configured", exited(3), 9, 0, [2]int{9, 0}},
	} {
		svc.exitStatus = c.es
		rec.SetActionExitStatus(true, c.fail)
		rec.SetActionExitStatus(false, c.success)
		if got := [2]int{rec.actionExitStatus(true), rec.actionExitStatus(false)}; got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// A start that failed on a dependency never ran: the status left
	// from an earlier run is not passed on.
	svc.exitStatus = exited(3)
	rec.SetActionExitStatus(true, -1)
	rec.stopReason = ReasonDepFailed
	if got := rec.actionExitStatus(true); got != ExitStatusNoneOnFailure {
		t.Errorf("dep-failed: %d, want none on failure", got)
	}
}

// The callback gets the status, and tells a failure from a success
// even when both actions are the same.
func TestOnSystemActionPassesExitStatus(t *testing.T) {
	set, _ := newTestSet()
	type call struct {
		a      SystemAction
		status int
	}
	calls := make(chan call, 1)
	set.OnSystemAction = func(a SystemAction, _ string, status int) { calls <- call{a, status} }
	svc := NewInternalService(set, "svc")
	set.AddService(svc)
	rec := svc.Record()
	rec.SetFailureAction(ActionExit)
	rec.SetSuccessAction(ActionExit)
	rec.SetActionExitStatus(true, 42)
	rec.SetActionExitStatus(false, 7)
	rec.startFailed = true
	rec.stopReason = ReasonFailed
	rec.desired.Store(StateStopped)
	rec.state.Store(StateStarting)
	rec.Stopped()
	set.ProcessQueues()
	select {
	case c := <-calls:
		if c.a != ActionExit || c.status != 42 {
			t.Errorf("got %v/%d, want exit/42 (the failure's)", c.a, c.status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnSystemAction never fired")
	}
}

// An action fired before main wires the callback (a boot service that
// failed at once, before the event loop) is kept and run when it is.
func TestSystemActionBeforeTheCallbackIsKept(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "job")
	svc.SetCommand([]string{"/nonexistent/binary"})
	svc.Record().SetFailureAction(ActionExit)
	set.AddService(svc)
	set.StartService(svc)
	if got := waitState(t, svc, StateStopped, 5*time.Second); got != StateStopped {
		t.Fatalf("state %v", got)
	}
	calls := make(chan int, 2)
	set.SetOnSystemAction(func(a SystemAction, _ string, status int) { calls <- status })
	select {
	case st := <-calls:
		if st != ExitStatusNoneOnFailure {
			t.Errorf("status %d, want none on failure (the command never ran)", st)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the action fired before the callback was lost")
	}
}

// A shutdown under way is not to be changed: a service that fails, or whose
// start runs out of time, while everything stops asks for nothing. With
// failure-action = reboot a poweroff, and with poweroff a soft reboot, would
// end otherwise.
func TestNoSystemActionDuringAShutdown(t *testing.T) {
	for _, st := range []ShutdownType{ShutdownPoweroff, ShutdownReboot, ShutdownSoftReboot, ShutdownKexec} {
		set, _ := newTestSet()
		fired := captureActions(set)

		up := NewInternalService(set, "up")
		up.Record().SetFailureAction(ActionReboot)
		up.Record().SetSuccessAction(ActionPoweroff)
		set.AddService(up)
		slow := newTestSvc(t, set, "slow") // in STARTING when the shutdown begins
		slow.autoStart = false
		slow.SetFailureAction(ActionReboot)
		slow.SetJobTimeout(50 * time.Millisecond)
		slow.SetJobTimeoutAction(ActionPoweroff, "")
		set.AddService(slow)
		// Of the others a shutdown takes the wish to be up. Not of what a
		// stops-last service needs, while another one is still stopping.
		held := newTestSvc(t, set, "held")
		held.autoStart = false
		held.SetJobTimeout(50 * time.Millisecond)
		held.SetJobTimeoutAction(ActionReboot, "")
		last := NewInternalService(set, "last")
		last.Record().Flags.StopsLast = true
		last.Record().AddDep(held, DepRegular)
		stopping := newTestSvc(t, set, "stopping")
		stopping.autoStop = false
		for _, s := range []Service{held, last, stopping} {
			set.AddService(s)
		}
		set.StartService(up)
		set.StartService(slow)
		set.StartService(last)
		set.StartService(stopping)

		set.StopAllServices(st)
		if held.State() != StateStarting || held.desired.Load() != StateStarted {
			t.Fatalf("held is %v, wanted %v; it is to be starting still", held.State(), held.desired.Load())
		}
		for _, r := range []struct {
			reason StoppedReason
			failed bool
		}{{ReasonFailed, true}, {ReasonTimedOut, true}, {ReasonTerminated, false}} {
			up.Record().stopReason, up.Record().startFailed = r.reason, r.failed
			if a, _ := up.Record().chooseStoppedAction(false); a != ActionNone {
				t.Errorf("%v: %v of a stopped service fires %v", st, r.reason, a)
			}
		}
		select {
		case f := <-fired:
			t.Errorf("%v: fired %v", st, f.a)
		case <-time.After(150 * time.Millisecond): // well past the job timeout
		}
	}
}
