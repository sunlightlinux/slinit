package service

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A stop that was asked for and overran stop-timeout is not a failed
// service: is-failed says no and neither failure-action nor on-failure
// fires (they would on every operator stop of a slow service, and at
// shutdown). Only the run's result says so: $SERVICE_RESULT is timeout
// for the finish-command. slinit-service(5) said such a run "stays
// failed"; this pins what the code does, which the page now describes.
// Change both together.
func TestRequestedStopOverStopTimeoutIsNotAFailure(t *testing.T) {
	set, _ := newTestSet()
	out := filepath.Join(t.TempDir(), "result")
	svc := NewProcessService(set, "slow-stop")
	svc.SetCommand([]string{"/bin/sh", "-c", `trap "" TERM; while :; do sleep 1; done`})
	svc.SetStopTimeout(200 * time.Millisecond)
	svc.SetFinishCommand([]string{"/bin/sh", "-c", `echo "$SERVICE_RESULT" > ` + out})
	set.AddService(svc)

	set.StartService(svc)
	if got := waitForState(t, svc, StateStarted, 2*time.Second); got != StateStarted {
		t.Fatalf("expected STARTED, got %v", got)
	}
	time.Sleep(100 * time.Millisecond) // let the shell set its trap
	set.StopService(svc)
	if got := waitForState(t, svc, StateStopped, 5*time.Second); got != StateStopped {
		t.Fatalf("expected STOPPED, got %v", got)
	}

	set.queueMu.Lock()
	rec := svc.Record()
	reason, failed, end, isFailure := rec.stopReason, rec.IsFailed(), rec.stoppedAs(), rec.stopIsFailure()
	set.queueMu.Unlock()
	if reason != ReasonNormal {
		t.Fatalf("stop reason %v, want the requested stop's ReasonNormal", reason)
	}
	if failed {
		t.Error("IsFailed() true after a requested stop that overran stop-timeout")
	}
	if end == endFailed {
		t.Error("stoppedAs() = endFailed: failure-action and on-failure would fire on a requested stop")
	}
	if isFailure {
		t.Error("stopIsFailure() true after a requested stop that overran stop-timeout")
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("finish-command did not run: %v", err)
	}
	if got := strings.TrimSpace(string(b)); got != "timeout" {
		t.Errorf("$SERVICE_RESULT = %q for the finish-command, want timeout", got)
	}
}

// The same for a dependent stopped because its hard dependency died: the
// stop is on the dependency's account (ReasonNormal), and overrunning
// stop-timeout does not make the dependent a failed service.
func TestDependencyDeathStopOverStopTimeoutIsNotAFailure(t *testing.T) {
	set, _ := newTestSet()
	dep := NewProcessService(set, "dies")
	dep.SetCommand([]string{"/bin/sleep", "60"})
	set.AddService(dep)
	svc := NewProcessService(set, "slow-dependent")
	svc.SetCommand([]string{"/bin/sh", "-c", `trap "" TERM; while :; do sleep 1; done`})
	svc.SetStopTimeout(200 * time.Millisecond)
	svc.Record().AddDep(dep, DepRegular)
	set.AddService(svc)

	set.StartService(svc)
	if got := waitForState(t, svc, StateStarted, 2*time.Second); got != StateStarted {
		t.Fatalf("expected STARTED, got %v", got)
	}
	time.Sleep(100 * time.Millisecond) // let the shell set its trap
	if err := syscall.Kill(dep.PID(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if got := waitForState(t, svc, StateStopped, 5*time.Second); got != StateStopped {
		t.Fatalf("dependent of a dead dependency: expected STOPPED, got %v", got)
	}
	set.queueMu.Lock()
	rec := svc.Record()
	reason, overran, failed, end := rec.stopReason, rec.failedBySlinitResult, rec.IsFailed(), rec.stoppedAs()
	set.queueMu.Unlock()
	if overran != "timeout" {
		t.Fatalf("the stop did not overrun stop-timeout (verdict %q): the case is not the one meant", overran)
	}
	if reason != ReasonNormal || failed || end == endFailed {
		t.Errorf("reason %v, IsFailed() %v, stoppedAs() %d; want ReasonNormal and no failure", reason, failed, end)
	}
}
