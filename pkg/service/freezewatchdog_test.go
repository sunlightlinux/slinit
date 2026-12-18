package service

import (
	"testing"
	"time"
)

// A frozen service cannot feed its watchdog. The watchdog waits for the
// thaw, and then gives it the whole timeout.
func TestWatchdogWaitsForAFrozenService(t *testing.T) {
	const timeout = time.Second
	set, _ := newTestSet()
	svc := NewProcessService(set, "wd-frozen")
	svc.SetCommand([]string{"/bin/sh", "-c", "echo ready >&3; exec sleep 60"})
	svc.SetReadyNotification(3, "")
	svc.SetWatchdogTimeout(timeout)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	t.Cleanup(func() { killIfAlive(svc.PID()) })
	dir := t.TempDir()
	set.queueMu.Lock()
	svc.Record().SetCgroupPath(dir)
	set.queueMu.Unlock()
	if err := svc.Record().Freeze(); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		kick := svc.watchdogKick.Load()
		waitUntil(t, "a watchdog timeout to pass", func() bool {
			return svc.watchdogKick.Load() != kick || svc.State() != StateStarted
		})
		if st := svc.State(); st != StateStarted {
			t.Fatalf("state = %v: the watchdog ended a frozen service", st)
		}
	}

	svc.watchdogKick.Store(monoNow() - int64(timeout/2)) // half of it gone already
	thawed := time.Now()
	if err := svc.Record().Thaw(); err != nil {
		t.Fatal(err)
	}
	if monoTime(svc.watchdogKick.Load()).Before(thawed) {
		t.Error("the thaw did not restart the watchdog timeout")
	}
	waitUntil(t, "the watchdog to act on the thawed service", func() bool { return svc.State() != StateStarted })
	if d := time.Since(thawed); d < timeout {
		t.Errorf("the watchdog acted %v after the thaw, want %v", d, timeout)
	}
}
