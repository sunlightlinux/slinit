package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A ready check that waits by itself is run once and may take longer than
// one attempt of a polled check.
func TestReadyWaitCommandIsOneRun(t *testing.T) {
	old := readyCheckAttemptTimeout.Load()
	readyCheckAttemptTimeout.Store(100 * time.Millisecond)
	t.Cleanup(func() { readyCheckAttemptTimeout.Store(old) })
	set, _ := newTestSet()
	s := NewProcessService(set, "waits")
	dir := t.TempDir()
	runs, ready := filepath.Join(dir, "runs"), filepath.Join(dir, "ready")
	s.SetReadyWaitCommand([]string{"/bin/sh", "-c",
		"echo run >> " + runs + "; until [ -e " + ready + " ]; do sleep 0.05; done"}, "the file")
	s.SetStartTimeout(0)
	s.SetCommand([]string{"/bin/sleep", "30"})
	set.AddService(s)
	set.StartService(s)
	time.Sleep(1500 * time.Millisecond)
	if st := s.State(); st != StateStarting {
		t.Errorf("state %v before the wait is over, want STARTING", st)
	}
	if err := os.WriteFile(ready, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := waitState(t, s, StateStarted, 10*time.Second); got != StateStarted {
		t.Errorf("state %v after the wait, want STARTED", got)
	}
	if b, _ := os.ReadFile(runs); strings.Count(string(b), "run") != 1 {
		t.Errorf("the command ran %d times, want once", strings.Count(string(b), "run"))
	}
	set.StopService(s)
	mustState(t, s, StateStopped, 10*time.Second)
}

// The start-timeout fails the start and ends the command.
func TestReadyWaitCommandTimesOut(t *testing.T) {
	set, _ := newTestSet()
	s := NewProcessService(set, "never")
	pidFile := filepath.Join(t.TempDir(), "pid")
	s.SetReadyWaitCommand([]string{"/bin/sh", "-c", "echo $$ > " + pidFile + "; exec sleep 300"}, "the D-Bus name a.b on the system bus")
	s.SetStartTimeout(time.Second)
	s.SetCommand([]string{"/bin/sleep", "30"})
	set.AddService(s)
	set.StartService(s)
	pid := pidFromFile(t, pidFile)
	mustState(t, s, StateStopped, 15*time.Second)
	if !s.Record().DidStartFail() {
		t.Error("the start did not fail")
	}
	if !processGone(pid, 5*time.Second) {
		t.Errorf("the command (pid %d) still runs", pid)
	}
}
