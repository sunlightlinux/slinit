package service

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// success-exit-status: what systemd's SuccessExitStatus= does. A listed
// exit code or signal is a clean exit, everywhere slinit asks; the tests
// below take one site each. Each one fails if that site still asks
// "exit code 0?" by itself.

func TestSuccessExitStatusClean(t *testing.T) {
	none := SuccessExitStatus{}
	list := SuccessExitStatus{Codes: []int{3, 143}, Signals: []syscall.Signal{syscall.SIGUSR1}}
	for _, c := range []struct {
		name       string
		es         ExitStatus
		none, list bool
	}{
		{"exit 0", makeExited(0), true, true},
		{"exit 3", makeExited(3), false, true},
		{"exit 4", makeExited(4), false, false},
		{"SIGUSR1", makeSignaled(syscall.SIGUSR1), false, true},
		{"SIGTERM", makeSignaled(syscall.SIGTERM), false, false},
		{"no status", ExitStatus{}, false, false},
		{"vanished", ExitStatus{Vanished: true}, false, false},
	} {
		if got := none.Clean(c.es); got != c.none {
			t.Errorf("%s, no list: %v, want %v", c.name, got, c.none)
		}
		// Without a list it is the expression every site used before.
		if old := c.es.Exited() && c.es.ExitCode() == 0; none.Clean(c.es) != old {
			t.Errorf("%s: empty lists differ from Exited() && ExitCode() == 0", c.name)
		}
		if got := list.Clean(c.es); got != c.list {
			t.Errorf("%s, listed: %v, want %v", c.name, got, c.list)
		}
	}
	if list.CleanChild(process.ChildExit{Status: syscall.WaitStatus(3 << 8), Vanished: true}) {
		t.Error("a vanished child counted clean")
	}
	if list.CleanChild(process.ChildExit{ExecErr: &process.ExecError{Err: errors.New("x")}}) {
		t.Error("a failed launch counted clean")
	}
	if !list.CleanChild(process.ChildExit{Status: syscall.WaitStatus(3 << 8)}) {
		t.Error("a child exiting 3 not clean with 3 listed")
	}
}

func TestSuccessExitStatusCleanRun(t *testing.T) {
	list := SuccessExitStatus{Codes: []int{3}, Signals: []syscall.Signal{syscall.SIGKILL}}
	run := func(ctx context.Context, script string) error {
		return process.RunAdhoc(exec.CommandContext(ctx, "/bin/sh", "-c", script))
	}
	bg := context.Background()
	if err := run(bg, "exit 3"); !list.CleanRun(bg, err) {
		t.Errorf("exit 3 listed: not clean (%v)", err)
	}
	if err := run(bg, "exit 4"); list.CleanRun(bg, err) {
		t.Error("exit 4 counted clean")
	}
	if err := run(bg, "kill -KILL $$"); !list.CleanRun(bg, err) {
		t.Errorf("SIGKILL listed: not clean (%v)", err)
	}
	// Ended by its context — a timeout — is no clean exit even when the
	// signal that did it is listed.
	ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
	defer cancel()
	if err := run(ctx, "sleep 5"); list.CleanRun(ctx, err) {
		t.Error("a run its context killed counted clean")
	}
	if list.CleanRun(bg, exec.ErrNotFound) {
		t.Error("an error with no status counted clean")
	}
}

// restart = on-failure: a listed exit is no failure, so no restart, and
// is-failed says no.
func TestSuccessExitNoOnFailureRestart(t *testing.T) {
	set, svc, counter := runCountingService(t, "sx-onfailure", "sleep 0.1; exit 3", RestartOnFailure)
	svc.Record().SetSuccessExitStatus([]int{3}, nil)
	set.StartService(svc)
	mustReachState(t, svc, StateStopped)
	time.Sleep(300 * time.Millisecond)
	if n := runCount(t, counter); n != 1 {
		t.Errorf("ran %d times, want 1: a listed exit is no failure", n)
	}
	if svc.Record().IsFailed() {
		t.Error("IsFailed after a listed exit")
	}
}

// restart = on-success restarts after a listed exit as after exit 0, the
// signal list included.
func TestSuccessExitOnSuccessRestart(t *testing.T) {
	for _, c := range []struct {
		name   string
		script string
		codes  []int
		sigs   []syscall.Signal
	}{
		{"code", "sleep 0.05; exit 3", []int{3}, nil},
		{"signal", "sleep 0.05; kill -KILL $$", nil, []syscall.Signal{syscall.SIGKILL}},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, svc, counter := runCountingService(t, "sx-onsuccess-"+c.name, c.script, RestartOnSuccess)
			svc.Record().SetSuccessExitStatus(c.codes, c.sigs)
			set.StartService(svc)
			defer set.StopService(svc)
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) && runCount(t, counter) < 2 {
				time.Sleep(25 * time.Millisecond)
			}
			if n := runCount(t, counter); n < 2 {
				t.Errorf("ran %d time(s), want a restart after a listed exit", n)
			}
		})
	}
}

// failure-action does not fire on a listed exit; success-action does.
func TestSuccessExitPicksSuccessAction(t *testing.T) {
	set, _ := newTestSet()
	got := make(chan SystemAction, 2)
	set.OnSystemAction = func(a SystemAction, _ string, _ int) { got <- a }
	svc := NewProcessService(set, "sx-action")
	svc.SetCommand([]string{"/bin/sh", "-c", "sleep 0.05; exit 3"})
	svc.Record().SetFailureAction(ActionPoweroff)
	svc.Record().SetSuccessAction(ActionReboot)
	svc.Record().SetSuccessExitStatus([]int{3}, nil)
	set.AddService(svc)
	set.StartService(svc)
	select {
	case a := <-got:
		if a != ActionReboot {
			t.Errorf("action %v, want the success-action (reboot)", a)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no action fired")
	}
}

// chain-to follows a listed exit, as it follows exit 0.
func TestSuccessExitChains(t *testing.T) {
	set, _ := newTestSet()
	next := NewInternalService(set, "sx-next")
	set.AddService(next)
	svc := NewProcessService(set, "sx-chain")
	svc.SetCommand([]string{"/bin/sh", "-c", "sleep 0.05; exit 3"})
	svc.Record().SetChainTo("sx-next")
	svc.Record().SetSuccessExitStatus([]int{3}, nil)
	set.AddService(svc)
	set.StartService(svc)
	if got := waitForState(t, next, StateStarted, 5*time.Second); got != StateStarted {
		t.Errorf("chain-to target %v after a listed exit, want STARTED", got)
	}
}

// A scripted start whose command ends with a listed status has started.
func TestSuccessExitScriptedStart(t *testing.T) {
	set, _ := newTestSet()
	s := NewScriptedService(set, "sx-oneshot")
	s.SetStartCommand([]string{"/bin/sh", "-c", "exit 3"})
	s.Record().SetSuccessExitStatus([]int{3}, nil)
	set.AddService(s)
	set.StartService(s)
	defer set.StopService(s)
	if got := waitForState(t, s, StateStarted, 5*time.Second); got != StateStarted {
		t.Fatalf("scripted start exiting 3 (listed): %v, want STARTED", got)
	}
	if s.Record().DidStartFail() {
		t.Error("start reported failed")
	}
}

// pre-start-command is a control command in systemd's terms
// (ExecStartPre=): the list applies to it too.
func TestSuccessExitPreStart(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "sx-prestart")
	svc.SetCommand([]string{"/bin/sleep", "30"})
	svc.SetPreStartCommand([]string{"/bin/sh", "-c", "exit 3"})
	svc.Record().SetSuccessExitStatus([]int{3}, nil)
	set.AddService(svc)
	set.StartService(svc)
	defer func() {
		set.StopService(svc)
		waitForState(t, svc, StateStopped, 5*time.Second)
	}()
	if got := waitForState(t, svc, StateStarted, 5*time.Second); got != StateStarted {
		t.Fatalf("pre-start-command exiting 3 (listed): %v, want STARTED", got)
	}
}

// A bgprocess launcher (Type=forking's ExecStart=) exiting with a listed
// status has started its daemon.
func TestSuccessExitBGLauncher(t *testing.T) {
	set, _ := newTestSet()
	pidFile := filepath.Join(t.TempDir(), "daemon.pid")
	svc := NewBGProcessService(set, "sx-bg")
	svc.SetCommand([]string{"/bin/sh", "-c", "sleep 300 & echo $! > " + pidFile + "; exit 3"})
	svc.SetPIDFile(pidFile)
	svc.Record().SetSuccessExitStatus([]int{3}, nil)
	set.AddService(svc)
	set.StartService(svc)
	defer stopBGTestService(t, set, svc, pidFile)
	if got := waitForState(t, svc, StateStarted, 5*time.Second); got != StateStarted {
		t.Fatalf("launcher exiting 3 (listed): %v, want STARTED", got)
	}
}

// reload-command (ExecReload=) is a control command too.
func TestSuccessExitReloadCommand(t *testing.T) {
	set, _ := newTestSet()
	s := NewScriptedService(set, "sx-reload")
	s.SetStartCommand([]string{"/bin/true"})
	s.SetReloadCommand([]string{"/bin/sh", "-c", "exit 3"})
	s.Record().SetSuccessExitStatus([]int{3}, nil)
	set.AddService(s)
	set.StartService(s)
	defer set.StopService(s)
	waitState(t, s, StateStarted, 3*time.Second)
	if has, err := set.RunReloadCommand(s); !has || err != nil {
		t.Errorf("reload-command exiting 3 (listed): has %v err %v, want success", has, err)
	}
}

// Without the directive nothing changes: exit 3 is a failure.
func TestSuccessExitUnsetKeepsFailure(t *testing.T) {
	set, _ := newTestSet()
	s := NewScriptedService(set, "sx-unset")
	s.SetStartCommand([]string{"/bin/sh", "-c", "exit 3"})
	set.AddService(s)
	set.StartService(s)
	if got := waitForState(t, s, StateStopped, 5*time.Second); got != StateStopped {
		t.Fatalf("scripted start exiting 3: %v, want STOPPED", got)
	}
	if !s.Record().DidStartFail() || !s.Record().IsFailed() {
		t.Error("exit 3 without success-exit-status is no longer a failure")
	}
}

// show prints the list beside NormalExitCodes and RestartForceExitCodes,
// in their format, and only when set.
func TestShowSuccessExitStatus(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "sx-show")
	_, kv := showKV(t, svc)
	wantAbsent(t, kv, "SuccessExitCodes", "SuccessExitSignals")
	svc.Record().SetSuccessExitStatus([]int{3, 143}, []syscall.Signal{syscall.SIGTERM, syscall.SIGUSR1})
	_, kv = showKV(t, svc)
	wantKV(t, kv, map[string]string{
		"SuccessExitCodes":   "3 143",
		"SuccessExitSignals": "SIGTERM SIGUSR1",
	})
}
