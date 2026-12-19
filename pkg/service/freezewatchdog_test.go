package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A frozen or paused service cannot feed its watchdog. The watchdog waits
// for the thaw, and then gives it the whole timeout.
func TestWatchdogWaitsForAFrozenService(t *testing.T) {
	frozen := func(t *testing.T, _ *ServiceSet, svc *ProcessService) (hold, release func() error) {
		svc.Record().SetCgroupPath(t.TempDir())
		svc.Record().runCgroup.Store(nil)
		svc.Record().enterCgroup()
		return svc.Record().Freeze, svc.Record().Thaw
	}
	paused := func(_ *testing.T, set *ServiceSet, svc *ProcessService) (hold, release func() error) {
		did := func(f func(*ProcessService) bool) func() error {
			return func() error {
				if !f(svc) {
					return errors.New("refused")
				}
				return nil
			}
		}
		return did(set.PauseService), did(set.ContinueService)
	}
	t.Run("frozen", func(t *testing.T) { testWatchdogWaits(t, frozen) })
	t.Run("paused", func(t *testing.T) { testWatchdogWaits(t, paused) })
}

func testWatchdogWaits(t *testing.T, by func(*testing.T, *ServiceSet, *ProcessService) (hold, release func() error)) {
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
	set.queueMu.Lock()
	hold, release := by(t, set, svc)
	set.queueMu.Unlock()
	if err := hold(); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		kick := svc.watchdogKick.Load()
		waitUntil(t, "a watchdog timeout to pass", func() bool {
			return svc.watchdogKick.Load() != kick || svc.State() != StateStarted
		})
		if st := svc.State(); st != StateStarted {
			t.Fatalf("state = %v: the watchdog ended it meanwhile", st)
		}
	}

	svc.watchdogKick.Store(monoNow() - int64(timeout/2)) // half of it gone already
	thawed := time.Now()
	if err := release(); err != nil {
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

// Nor can it answer a health check: no check runs meanwhile, and one that
// was under way when it was frozen does not count.
func TestHealthCheckWaitsForAFrozenService(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "hc-frozen")
	dir := t.TempDir()
	ran, hold := filepath.Join(dir, "ran"), filepath.Join(dir, "hold")
	hc := NewHealthChecker(svc, []string{"/bin/sh", "-c",
		"echo >> " + ran + "; while [ -e " + hold + " ]; do sleep 0.01; done; exit 1"},
		20*time.Second, 0, 1, nil, set.logger, func() { t.Error("ended for the failed checks") })
	runs := func() int { b, _ := os.ReadFile(ran); return len(b) }

	svc.Record().frozen.Store(true)
	if !hc.checkOnce(context.Background()) || runs() != 0 {
		t.Errorf("%d checks ran on a frozen service", runs())
	}

	svc.Record().frozen.Store(false)
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool)
	go func() { done <- hc.checkOnce(context.Background()) }()
	hcWait(t, "the check to run", fileExists(ran))
	svc.Record().frozen.Store(true)
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	if !<-done || hc.ConsecutiveFailures() != 0 {
		t.Errorf("a check cut across by the freeze counted: %d failures", hc.ConsecutiveFailures())
	}
}

// A frozen service can be killed. The run that follows is not frozen, also
// when it does not wait for the dependents to stop, and so without the
// thaw a stop begins with.
func TestANewRunIsNotHeldStill(t *testing.T) {
	set, _ := newTestSet()
	dir, depDir := t.TempDir(), t.TempDir()
	svc := NewProcessService(set, "p")
	svc.SetCommand(trappingMain(t, dir))
	svc.Record().SetAutoRestart(RestartAlways)
	dep := NewProcessService(set, "dep")
	dep.SetCommand(trappingMain(t, depDir, "TERM:")) // slow to stop
	dep.Record().AddDep(svc, DepRegular)
	pid := startStopTest(t, set, svc, dir)
	startStopTest(t, set, dep, depDir)
	cg := t.TempDir()
	runsIn(svc.Record(), cg)
	if err := svc.Record().Freeze(); err != nil {
		t.Fatal(err)
	}
	killIfAlive(pid)
	waitUntil(t, "the next run", func() bool {
		p := svc.PID()
		return p > 0 && p != pid && svc.State() == StateStarted
	})
	if svc.Record().heldStill() {
		t.Error("the new run counts as frozen: no watchdog and no health check acts on it")
	}
}
