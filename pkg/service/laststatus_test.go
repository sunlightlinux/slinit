package service

import (
	"os"
	"path/filepath"
	"testing"
)

// A start that fails before it has a process reports nothing of how the run
// before it ended: show gave that run's signal as the Result of a start
// whose socket could not be bound.
func TestFailedStartForgetsTheLastExit(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	svc := NewProcessService(set, "p")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	killIfAlive(svc.PID())
	mustReachState(t, svc, StateStopped)
	if es := svc.GetExitStatus(); !es.Signaled() {
		t.Fatalf("exit status after SIGKILL = %+v", es)
	}

	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	svc.Record().SetSocketPaths([]string{filepath.Join(file, "sock")}) // cannot be bound
	set.StartService(svc)
	waitUntil(t, "the start to fail", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return svc.State() == StateStopped && svc.Record().startFailed
	})
	if es := svc.GetExitStatus(); es.HasStatus {
		t.Errorf("exit status of a start that had no process = %+v, want none", es)
	}
}

// The same for a start that an assertion refuses.
func TestFailedAssertionForgetsTheLastExit(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "p")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	killIfAlive(svc.PID())
	mustReachState(t, svc, StateStopped)
	set.queueMu.Lock()
	svc.Record().predicates = []Predicate{{Kind: PredPathExists, Param: "/nonexistent/slinit-test", IsAssert: true}}
	set.queueMu.Unlock()
	set.StartService(svc)
	waitUntil(t, "the start to fail", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return svc.State() == StateStopped && svc.Record().startFailed
	})
	if es := svc.GetExitStatus(); es.HasStatus {
		t.Errorf("exit status of a start that had no process = %+v, want none", es)
	}
}

// A bgprocess service too.
func TestFailedBGProcessStartForgetsTheLastExit(t *testing.T) {
	set, _ := newTestSet()
	svc := NewBGProcessService(set, "p")
	svc.SetCommand([]string{"/bin/true"})
	svc.SetPIDFile(filepath.Join(t.TempDir(), "pid"))
	svc.exitStatus = ExitStatus{HasStatus: true, WaitStatus: 9} // a run before
	svc.Record().SetPredicates([]Predicate{{Kind: PredPathExists, Param: "/nonexistent/slinit-test", IsAssert: true}})
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStopped)
	if es := svc.GetExitStatus(); es.HasStatus {
		t.Errorf("exit status of a start that had no process = %+v, want none", es)
	}
}
