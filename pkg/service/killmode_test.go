package service

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// kill-mode, measured on real processes against systemd's
// unit_kill_context (src/core/unit.c): process signals the main process
// alone, at the stop signal and at the final kill, and leaves the rest
// of its group running; mixed sends the stop signal to the main process
// alone. Without kill-mode nothing changes: the main process and its
// process group, as always.

// childPID waits for the pid a test command writes to path.
func childPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no pid in %s", path)
	return 0
}

// alive reports whether pid still runs, a zombie counting as gone. The
// test's children are reparented to init (or a subreaper), not to us.
func alive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	return i < 0 || i+2 >= len(s) || s[i+2] != 'Z'
}

// aliveAfter samples pid for d and reports whether it was still running
// at the end.
func aliveAfter(pid int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !alive(pid) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return alive(pid)
}

func TestKillModeDefaultIsNotProcess(t *testing.T) {
	if got, _ := ParseKillMode(""); got != KillModeDefault {
		t.Errorf(`ParseKillMode("") = %v, want the default`, got)
	}
	if got, _ := ParseKillMode("process"); got != KillModeProcess || got == KillModeDefault {
		t.Errorf(`ParseKillMode("process") = %d, want KillModeProcess, not the default`, got)
	}
	// slinitctl show prints what it always printed for a service
	// without kill-mode.
	if KillModeDefault.String() != "process" {
		t.Errorf("default renders %q, want process (show unchanged)", KillModeDefault.String())
	}
}

// The stop signal reaches the main process only, and nothing sweeps its
// group after it exits: the child it left keeps running, as under
// systemd's KillMode=process. Without kill-mode the group goes.
func TestKillModeProcessLeavesGroup(t *testing.T) {
	for _, c := range []struct {
		name      string
		mode      KillMode
		wantAlive bool
	}{
		{"process", KillModeProcess, true},
		{"default", KillModeDefault, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, _ := newTestSet()
			pf := filepath.Join(t.TempDir(), "child")
			svc := NewProcessService(set, "km-"+c.name)
			svc.SetCommand([]string{"/bin/sh", "-c", "sleep 300 & echo $! > " + pf + "; wait"})
			svc.Record().SetKillMode(c.mode)
			set.AddService(svc)
			set.StartService(svc)
			mustReachState(t, svc, StateStarted)
			child := childPID(t, pf)
			defer syscall.Kill(child, syscall.SIGKILL)

			set.StopService(svc)
			mustReachState(t, svc, StateStopped)
			if got := aliveAfter(child, 300*time.Millisecond); got != c.wantAlive {
				t.Errorf("child alive after the stop = %v, want %v", got, c.wantAlive)
			}
		})
	}
}

// The final kill of kill-mode = process reaches the main process alone,
// as systemd's does (KILL_KILL signals main and control pids only).
func TestKillModeProcessFinalKillMainOnly(t *testing.T) {
	set, _ := newTestSet()
	pf := filepath.Join(t.TempDir(), "child")
	svc := NewProcessService(set, "km-final")
	svc.SetCommand([]string{"/bin/sh", "-c",
		"trap '' TERM; sleep 300 & echo $! > " + pf + "; while :; do sleep 0.05; done"})
	svc.SetStopTimeout(200 * time.Millisecond)
	svc.Record().SetKillMode(KillModeProcess)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	child := childPID(t, pf)
	defer syscall.Kill(child, syscall.SIGKILL)

	set.StopService(svc)
	mustReachState(t, svc, StateStopped)
	if !aliveAfter(child, 300*time.Millisecond) {
		t.Error("the final kill reached the main process's group")
	}
}

// kill-mode = mixed: the stop signal goes to the main process alone. A
// child that would note a TERM does not get one.
func TestKillModeMixedStopSignalMainOnly(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "child-got-term")
	set, _ := newTestSet()
	svc := NewProcessService(set, "km-mixed")
	svc.SetCommand([]string{"/bin/sh", "-c",
		"sh -c 'trap \"touch " + marker + "; exit 0\" TERM; while :; do sleep 0.05; done' & " +
			"echo $! > " + filepath.Join(dir, "child") + "; " +
			"trap 'sleep 0.5; exit 0' TERM; while :; do sleep 0.05; done"})
	svc.Record().SetKillMode(KillModeMixed)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	child := childPID(t, filepath.Join(dir, "child"))
	defer syscall.Kill(child, syscall.SIGKILL)

	set.StopService(svc)
	mustReachState(t, svc, StateStopped)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the child got the stop signal: mixed sent it to the group")
	}
}

// The cgroup gets a signal short of the final kill only where every
// signal reaches it: kill-all-on-stop and kill-mode = control-group.
// mixed reaches it with the final kill alone, as unit_kill_context
// touches the cgroup for KILL_KILL only — so stop-failure-mode = abort's
// SIGABRT goes to the main process, not to every worker.
func TestKillsToGroupShortOfFinal(t *testing.T) {
	set, _ := newTestSet()
	for _, c := range []struct {
		mode         KillMode
		killAll      bool
		final, short bool
	}{
		{KillModeDefault, false, false, false},
		{KillModeProcess, false, false, false},
		{KillModeNone, false, false, false},
		{KillModeMixed, false, true, false},
		{KillModeControlGroup, false, true, true},
		{KillModeDefault, true, true, true},
		{KillModeMixed, true, true, true},
	} {
		svc := NewProcessService(set, "ktg")
		svc.Record().SetKillMode(c.mode)
		svc.Flags.KillAllOnStop = c.killAll
		if got := svc.cgroupGetsSignal(true); got != c.final {
			t.Errorf("%v kill-all=%v: final kill reaches the cgroup = %v, want %v", c.mode, c.killAll, got, c.final)
		}
		if got := svc.cgroupGetsSignal(false); got != c.short {
			t.Errorf("%v kill-all=%v: a signal short of the final kill reaches the cgroup = %v, want %v", c.mode, c.killAll, got, c.short)
		}
	}
}
