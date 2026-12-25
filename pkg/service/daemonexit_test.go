package service

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The end of a daemon is told, not found by a timer each daemon has.
func TestDaemonEndNeedsNoPolling(t *testing.T) {
	oldPoll, oldMin := daemonPollInterval.Load(), daemonMinRun.Load()
	daemonPollInterval.Store(time.Hour)
	t.Cleanup(func() { daemonPollInterval.Store(oldPoll); daemonMinRun.Store(oldMin) })
	start := func(min time.Duration) (*ServiceSet, *BGProcessService) {
		daemonMinRun.Store(min)
		set, _ := newTestSet()
		pf := filepath.Join(t.TempDir(), "pid")
		svc := NewBGProcessService(set, "svc")
		svc.SetCommand([]string{"/bin/sh", "-c", "sleep 1000 >/dev/null 2>&1 & echo $! > " + pf})
		svc.SetPIDFile(pf)
		set.AddService(svc)
		set.StartService(svc)
		mustReachState(t, svc, StateStarted)
		return set, svc
	}
	_, died := start(0)
	syscall.Kill(died.PID(), syscall.SIGKILL)
	mustReachState(t, died, StateStopped)

	set, stopped := start(time.Hour) // which holds back no stop
	set.StopService(stopped)
	mustReachState(t, stopped, StateStopped)
}

// A daemon that ends at once is not started again without a pause, as it
// was not while its end was polled for.
func TestDaemonThatEndsAtOnceIsHeldBack(t *testing.T) {
	old := daemonMinRun.Load()
	daemonMinRun.Store(time.Hour)
	t.Cleanup(func() { daemonMinRun.Store(old) })
	set, _ := newTestSet()
	pf := filepath.Join(t.TempDir(), "pid")
	svc := NewBGProcessService(set, "svc")
	svc.SetCommand([]string{"/bin/sh", "-c", "sleep 0.2 >/dev/null 2>&1 & echo $! > " + pf})
	svc.SetPIDFile(pf)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	pid := svc.PID()
	waitUntil(t, "the end of the daemon", func() bool { return syscall.Kill(pid, 0) != nil || procIsZombie(pid) })
	time.Sleep(100 * time.Millisecond) // time for a wrong reaction
	if st := svc.State(); st != StateStarted {
		t.Fatalf("state %v at once", st)
	}
	set.StopService(svc)
	mustReachState(t, svc, StateStopped)

}
