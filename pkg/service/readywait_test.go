package service

import (
	"os"
	"path/filepath"
	"slices"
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
		"echo run >> " + runs + "; until [ -e " + ready + " ]; do sleep 0.05; done"}, "the file", nil)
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
	s.SetReadyWaitCommand([]string{"/bin/sh", "-c", "echo $$ > " + pidFile + "; exec sleep 300"}, "the D-Bus name a.b on the system bus",
		func([]string) bool { return true })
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

// Where the command would wait in vain it is not run: the service is started,
// with a warning. The question gets the service's environment.
func TestReadyWaitCommandInVain(t *testing.T) {
	_, tl := newTestSet()
	log := &warnLogger{testLogger: tl}
	set := NewServiceSet(log)
	s := NewProcessService(set, "vain")
	s.Record().SetEnvVar("WAITED", "yes")
	asked := make(chan []string, 1)
	s.SetReadyWaitCommand([]string{"/bin/sleep", "300"}, "the D-Bus name a.b", func(env []string) bool {
		asked <- env
		return false
	})
	s.SetCommand([]string{"/bin/sleep", "30"})
	set.AddService(s)
	set.StartService(s)
	mustState(t, s, StateStarted, 10*time.Second)
	if env := <-asked; !slices.Contains(env, "WAITED=yes") {
		t.Errorf("asked with %d variables, without the service's", len(env))
	}
	set.StopService(s)
	mustState(t, s, StateStopped, 10*time.Second)
	log.mu.Lock()
	defer log.mu.Unlock()
	if !strings.Contains(strings.Join(log.warns, "\n"), "started without waiting for the D-Bus name a.b") {
		t.Errorf("no warning of it: %q", log.warns)
	}
}

// The command runs outside the service's chroot, so a working-dir that is
// only inside must not keep it from starting.
func TestReadyWaitCommandWorkingDirInChroot(t *testing.T) {
	set, _ := newTestSet()
	s := NewProcessService(set, "jailed")
	s.SetWorkingDir("/nonexistent/only-in-the-chroot")
	out := filepath.Join(t.TempDir(), "dir")
	s.SetReadyWaitCommand([]string{"/bin/sh", "-c", "pwd > " + out}, "the file", nil)
	if !s.runReadyCheckOnce() {
		t.Fatal("the command did not run")
	}
	if b, _ := os.ReadFile(out); string(b) != "/\n" {
		t.Errorf("it ran in %q, want /", b)
	}
}
