package service

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// With kill-all-on-stop a launcher that succeeds leaves its daemon alive in
// the service's cgroup; where there is none to supervise, what it left there
// goes with the failed start.
func TestLauncherKillAllOnStop(t *testing.T) {
	for _, found := range []bool{true, false} {
		t.Run("pid file "+strconv.FormatBool(found), func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			cg, pidFile := filepath.Join(dir, "cg"), filepath.Join(dir, "pid")
			gate, left := filepath.Join(dir, "gate"), filepath.Join(dir, "left")
			if err := os.Mkdir(cg, 0o755); err != nil {
				t.Fatal(err)
			}
			write := func(path, v string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(v), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(cg, "cgroup.events"), "populated 1\n")
			// Not found: a pid file that is there and names no process.
			script := "setsid sleep 60 & echo $! > " + cg + "/cgroup.procs; "
			if found {
				script += "echo $! > " + pidFile
			} else {
				script += "echo nothing > " + pidFile
			}
			svc := NewBGProcessService(set, "b")
			svc.SetCommand([]string{"/bin/sh", "-c", script + "; echo $! > " + left +
				"; until [ -e " + gate + " ]; do sleep 0.02; done"})
			svc.SetPIDFile(pidFile)
			svc.Flags.KillAllOnStop = true
			set.AddService(svc)
			set.StartService(svc)
			pid := waitPIDFile(t, left)
			t.Cleanup(func() { killIfAlive(pid) })
			runsIn(svc.Record(), cg)
			write(gate, "")

			gone := func() bool { return !processRuns(pid) }
			if found {
				mustReachState(t, svc, StateStarted)
				if gone() || svc.PID() != pid {
					t.Errorf("pid %d, alive %v; want the daemon, %d", svc.PID(), !gone(), pid)
				}
				set.StopService(svc)
			}
			waitUntil(t, "the end of what the launcher left", gone)
			write(filepath.Join(cg, "cgroup.events"), "populated 0\n")
			if got := waitState(t, svc, StateStopped, 10*time.Second); got != StateStopped {
				t.Errorf("state = %v, want STOPPED", got)
			}
			if svc.Record().DidStartFail() == found {
				t.Errorf("start failed = %v", !found)
			}
		})
	}
}

// processRuns reports whether pid is there and no zombie.
func processRuns(pid int) bool {
	return syscall.Kill(pid, 0) == nil && !procIsZombie(pid)
}
