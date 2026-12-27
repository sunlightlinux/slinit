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

// What else the launcher left ends with the daemon, whichever way that does,
// also where no stop signal reaches it or it ignores the one there is.
func TestDaemonEndKillAllOnStop(t *testing.T) {
	for name, tc := range map[string]struct {
		trap string
		end  func(*testing.T, *ServiceSet, *BGProcessService, int)
	}{
		"stop-command": {"", func(t *testing.T, set *ServiceSet, s *BGProcessService, daemon int) {
			set.WithGraphLock(func() { s.SetStopCommand([]string{"/bin/sh", "-c", "kill " + strconv.Itoa(daemon)}) })
			set.StopService(s)
		}},
		"slow stop-command": {"", func(t *testing.T, set *ServiceSet, s *BGProcessService, daemon int) {
			pid := strconv.Itoa(daemon)
			// It is at work still when the daemon's end is seen.
			gate := filepath.Join(t.TempDir(), "gate")
			set.WithGraphLock(func() {
				s.SetStopCommand([]string{"/bin/sh", "-c", "kill " + pid + "; until [ -e " + gate + " ]; do sleep 0.02; done"})
			})
			set.StopService(s)
			waitUnder(t, set, "the daemon's end", func() bool { return s.daemonGoneDuringStop })
			if err := os.WriteFile(gate, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		"ignores TERM": {`trap "" TERM; `, func(t *testing.T, set *ServiceSet, s *BGProcessService, _ int) {
			set.StopService(s)
		}},
		"daemon dies": {"", func(t *testing.T, _ *ServiceSet, _ *BGProcessService, daemon int) {
			_ = syscall.Kill(daemon, syscall.SIGKILL)
		}},
		"daemon dies, the stop waits": {"", func(t *testing.T, set *ServiceSet, s *BGProcessService, daemon int) {
			app := addTestSvcs(t, set, "app")[0]
			set.WithGraphLock(func() { app.Record().AddDep(s, DepRegular) }) // s runs already
			set.StartService(app)
			mustReachState(t, app, StateStarted)
			app.autoStop = false
			set.StopService(s)
			wantState(t, s, StateStopping)
			_ = syscall.Kill(daemon, syscall.SIGKILL)
			waitUnder(t, set, "the daemon's end", func() bool { return s.daemonPID == 0 })
			stoppedNow(set, app)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			cg, pidFile := filepath.Join(dir, "cg"), filepath.Join(dir, "pid")
			gate, left := filepath.Join(dir, "gate"), filepath.Join(dir, "left")
			if err := os.Mkdir(cg, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cg, "cgroup.events"), []byte("populated 1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			svc := NewBGProcessService(set, "b")
			// The helper's pid is told once its trap is set.
			svc.SetCommand([]string{"/bin/sh", "-c", "setsid sleep 60 & echo $! >> " + cg + "/cgroup.procs; echo $! > " + pidFile +
				"; setsid sh -c '" + tc.trap + "echo $$ >> " + cg + "/cgroup.procs; echo $$ > " + left +
				"; while :; do sleep 0.05; done' & until [ -e " + gate + " ]; do sleep 0.02; done"})
			svc.SetPIDFile(pidFile)
			svc.Flags.KillAllOnStop = true
			set.AddService(svc)
			set.StartService(svc)
			helper := waitPIDFile(t, left)
			t.Cleanup(func() { killIfAlive(helper) })
			daemon := waitPIDFile(t, pidFile)
			t.Cleanup(func() { killIfAlive(daemon) })
			runsIn(svc.Record(), cg)
			if err := os.WriteFile(gate, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			mustReachState(t, svc, StateStarted)
			if !processRuns(helper) {
				t.Fatal("the helper is gone")
			}
			tc.end(t, set, svc, daemon)
			if got := waitState(t, svc, StateStopped, 10*time.Second); got != StateStopped {
				t.Errorf("state = %v, want STOPPED", got)
			}
			waitUntil(t, "the end of the helper", func() bool { return !processRuns(helper) })
		})
	}
}
