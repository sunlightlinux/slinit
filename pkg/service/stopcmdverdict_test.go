package service

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A stop-command its own stop-timeout killed failed, even with SIGKILL
// listed in success-exit-status. The main process is gone first, so the
// command's own timer is the one that fires.
func TestStopCommandOwnTimeoutNotClean(t *testing.T) {
	set, logger := newTestSet()
	dir := t.TempDir()
	pidf := filepath.Join(dir, "pid")
	svc := NewProcessService(set, "stopcmd-own-timeout")
	svc.SetCommand([]string{"/bin/sh", "-c", "echo $$ > " + pidf + "; exec sleep 300"})
	svc.SetStopCommand([]string{"/bin/sh", "-c", "kill -KILL $(cat " + pidf + "); exec sleep 30"})
	svc.SetStopTimeout(300 * time.Millisecond)
	svc.Record().SetSuccessExitStatus(nil, []syscall.Signal{syscall.SIGKILL})
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	waitFile(t, pidf)
	go set.StopService(svc)
	mustReachState(t, svc, StateStopped)
	time.Sleep(100 * time.Millisecond)
	if !logger.hasError("stop-command failed") {
		t.Errorf("a stop-command killed at stop-timeout was not logged as failed; errors %q", logger.errors)
	}
}

// The stop-timeout escalation (handleTimerExpired) kills a running
// stop-command too; that exit is no success either, SIGKILL listed or
// not. The test drives the expiry itself so the command's own timer,
// set far off, cannot be the one that fires.
func TestStopCommandEscalationKillNotClean(t *testing.T) {
	set, logger := newTestSet()
	svc := NewProcessService(set, "stopcmd-escalation")
	svc.SetCommand([]string{"/bin/sh", "-c", "exec sleep 300"})
	svc.SetStopCommand([]string{"/bin/sh", "-c", "exec sleep 30"})
	svc.SetStopTimeout(20 * time.Second)
	svc.Record().SetSuccessExitStatus(nil, []syscall.Signal{syscall.SIGKILL})
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	go set.StopService(svc)

	var timer *time.Timer
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		set.queueMu.Lock()
		if svc.stopPID > 0 && svc.timerPurpose == timerStopTimeout {
			timer = svc.processTimer
		}
		set.queueMu.Unlock()
		if timer != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if timer == nil {
		t.Fatal("the stop-command never ran under an armed stop-timeout")
	}
	svc.handleTimerExpired(timer)
	mustReachState(t, svc, StateStopped)
	time.Sleep(100 * time.Millisecond)
	if !logger.hasError("stop-command failed") {
		t.Errorf("a stop-command the escalation killed was not logged as failed; errors %q", logger.errors)
	}
}

// finish-command: a listed exit is no failure; a run its hook timeout
// killed is one, SIGKILL listed or not.
func TestFinishCommandSuccessExitStatus(t *testing.T) {
	for _, c := range []struct {
		name     string
		script   string
		wantFail bool
	}{
		{"listed-exit", "exit 3", false},
		{"unlisted-exit", "exit 4", true},
		{"timed-out", "sleep 30", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, logger := newTestSet()
			marker := filepath.Join(t.TempDir(), "ran")
			svc := NewProcessService(set, "finish-"+c.name)
			svc.SetCommand([]string{"/bin/sh", "-c", "sleep 0.05"})
			svc.SetFinishCommand([]string{"/bin/sh", "-c", "touch " + marker + "; " + c.script})
			svc.SetHookTimeout(300 * time.Millisecond)
			svc.Record().SetSuccessExitStatus([]int{3}, []syscall.Signal{syscall.SIGKILL})
			set.AddService(svc)
			set.StartService(svc)
			waitFile(t, marker)
			mustReachState(t, svc, StateStopped)
			time.Sleep(600 * time.Millisecond)
			if got := logger.hasError("finish-command failed"); got != c.wantFail {
				t.Errorf("finish-command failure logged = %v, want %v; errors %q", got, c.wantFail, logger.errors)
			}
		})
	}
}
