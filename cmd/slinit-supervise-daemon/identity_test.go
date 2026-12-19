package main

import (
	"syscall"
	"testing"
	"time"
)

func identityOf(t *testing.T, pid int) procIdentity {
	t.Helper()
	_, start, _, err := procStat(pid)
	if err != nil {
		t.Fatal(err)
	}
	return procIdentity{pid: pid, start: start}
}

// The daemon is reaped the moment it exits, and its pid can be another
// process's before the schedule's next signal.
func TestRunScheduleDoesNotSignalAReusedPid(t *testing.T) {
	victim, exited := unrelatedProcess(t)
	old := identityOf(t, victim)
	old.start-- // the daemon that had this pid before
	if !runSchedule(old, []Step{{Signal: syscall.SIGKILL, Timeout: time.Second}}) {
		t.Error("a daemon that is gone was not reported as stopped")
	}
	if err := old.signal(syscall.SIGKILL); err != syscall.ESRCH {
		t.Errorf("signal: %v, want ESRCH", err)
	}
	assertNotSignalled(t, "a schedule for the pid's former owner", exited)
}
