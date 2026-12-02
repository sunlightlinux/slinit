package service

import (
	"testing"
	"time"
)

// The restart flag of a stop (dinitctl restart, `slinitctl --no-wait
// restart`) sends the start while the stop still waits for the hard
// dependents to go. The start took that stop back, so the service kept
// its old process and was never restarted, while the dependents went
// down. TestScenarioClientRestartStopsHardDependentForGood is the
// state-machine case; this is the same with processes: the service
// must come back with a new pid.
func TestRestartFlagWithSlowHardDependentRestartsProcess(t *testing.T) {
	set, _ := newTestSet()
	dep := NewProcessService(set, "dep")
	dep.SetCommand([]string{"/bin/sleep", "3600"})
	app := NewProcessService(set, "app")
	// Takes a moment to stop, so dep's stop waits for it.
	app.SetCommand([]string{"/bin/sh", "-c",
		`trap 'sleep 0.3; exit 0' TERM; sleep 3600 & wait $!; sleep 0.3`})
	set.AddService(dep)
	set.AddService(app)
	if err := set.AddDependency(app, dep, DepRegular); err != nil {
		t.Fatal(err)
	}
	set.StartService(app)
	set.StartService(dep)
	mustReachState(t, app, StateStarted)
	mustReachState(t, dep, StateStarted)
	// Give app's shell time to install its trap.
	time.Sleep(200 * time.Millisecond)
	oldPID := dep.PID()

	// handleStopService with the restart flag.
	set.MarkRestartingService(dep)
	set.StopService(dep)
	set.StartServiceUnlessShuttingDown(dep, false)

	mustReachState(t, app, StateStopped)
	mustReachState(t, dep, StateStarted)
	deadline := time.Now().Add(5 * time.Second)
	for dep.PID() == oldPID && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if pid := dep.PID(); pid == oldPID || pid <= 0 {
		t.Errorf("dep pid %d after the restart, was %d: not restarted", pid, oldPID)
	}

	set.StopService(dep)
	mustReachState(t, dep, StateStopped)
}

// A restart's mark that arrives after the stop has already finished (the
// control server checks the state without queueMu) is dropped: nothing
// would clear it if the start never came.
func TestMarkRestartingStoppedServiceIsDropped(t *testing.T) {
	set, _ := newTestSet()
	s := NewInternalService(set, "s")
	set.AddService(s)
	set.MarkRestartingService(s)
	set.queueMu.Lock()
	marked := s.Record().restarting
	set.queueMu.Unlock()
	if marked {
		t.Error("a STOPPED service was marked restarting")
	}
	set.StartService(s)
	set.MarkRestartingService(s)
	set.queueMu.Lock()
	marked = s.Record().restarting
	set.queueMu.Unlock()
	if !marked {
		t.Error("a STARTED service was not marked")
	}
}
