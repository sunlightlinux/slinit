package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// cgroup.procs as a start reads it: the first leftoverListMax pids and
// a count of the rest; a line the bounded read cut short is no pid.
func TestLeftoverPIDs(t *testing.T) {
	var procs strings.Builder
	for pid := 100; pid < 100+leftoverListMax+3; pid++ {
		procs.WriteString(strconv.Itoa(pid) + "\n")
	}
	pids, more := leftoverPIDs([]byte(procs.String()))
	if len(pids) != leftoverListMax || pids[0] != 100 || more != 3 {
		t.Errorf("pids %v, %d more; want %d from 100 and 3 more", pids, more, leftoverListMax)
	}
	if pids, more := leftoverPIDs([]byte("12\n34")); len(pids) != 1 || pids[0] != 12 || more != 0 {
		t.Errorf("a cut-short read: %v, %d more", pids, more)
	}
	if pids, _ := leftoverPIDs(nil); len(pids) != 0 {
		t.Errorf("an empty cgroup: %v", pids)
	}
}

// Only kill-mode = process or mixed, which can leave processes behind on
// purpose, and only for a cgroup of the service's own; nothing is
// killed.
func TestWarnLeftoverProcesses(t *testing.T) {
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() }()

	for _, c := range []struct {
		mode KillMode
		own  bool
		warn bool
	}{
		{KillModeProcess, true, true},
		{KillModeMixed, true, true},
		{KillModeDefault, true, false},
		{KillModeControlGroup, true, false},
		{KillModeProcess, false, false},
	} {
		set, logger := newTestSet()
		svc := NewProcessService(set, "leftover")
		svc.Record().SetKillMode(c.mode)
		if c.own {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"),
				[]byte(strconv.Itoa(sleeper.Process.Pid)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			svc.Record().SetCgroupPath(dir)
		}
		svc.Record().warnLeftoverProcesses()
		if got := logger.hasError("left-over process"); got != c.warn {
			t.Errorf("%v own=%v: warned %v, want %v", c.mode, c.own, got, c.warn)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if !alive(sleeper.Process.Pid) {
		t.Error("the left-over process was killed")
	}
}

// A start asks: the warning comes from BringUp.
func TestStartWarnsLeftover(t *testing.T) {
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() }()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"),
		[]byte(strconv.Itoa(sleeper.Process.Pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	set, logger := newTestSet()
	svc := NewProcessService(set, "leftover-start")
	svc.SetCommand([]string{"/bin/true"})
	svc.Record().SetKillMode(KillModeProcess)
	svc.Record().SetCgroupPath(dir)
	set.AddService(svc)
	set.StartService(svc)
	waitForState(t, svc, StateStopped, 5*time.Second)
	if !logger.hasError("left-over process") {
		t.Errorf("no left-over warning at the start; errors %q", logger.errors)
	}
}
