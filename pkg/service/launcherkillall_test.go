package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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

// launchRig is a kill-all-on-stop service each run of which leaves a helper
// and a daemon in its cgroup.
type launchRig struct {
	t   *testing.T
	set *ServiceSet
	svc *BGProcessService
	dir string
}

func (r *launchRig) path(name string) string { return filepath.Join(r.dir, name) }

func (r *launchRig) touch(name string) {
	r.t.Helper()
	if err := os.WriteFile(r.path(name), nil, 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// pids are those the runs so far have noted: "daemons" or "helpers".
func (r *launchRig) pids(name string) (pids []int) {
	b, _ := os.ReadFile(r.path(name))
	for _, w := range strings.Fields(string(b)) {
		if pid, err := strconv.Atoi(w); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

func (r *launchRig) waitRuns(n int) {
	r.t.Helper()
	waitUntil(r.t, "run "+strconv.Itoa(n), func() bool { return len(r.pids("daemons")) == n })
}

func (r *launchRig) waitHelperGone(run int) {
	r.t.Helper()
	pid := r.pids("helpers")[run-1]
	waitUntil(r.t, "the end of the helper of run "+strconv.Itoa(run), func() bool { return !processRuns(pid) })
}

// newLaunchRig has the first run up. writePID is the shell code that writes
// the pid file, with the run in $N and its daemon in $D. While there is a file
// "hold", a launcher waits for "go" before it ends.
func newLaunchRig(t *testing.T, writePID string, setup func(*launchRig)) *launchRig {
	t.Helper()
	set, _ := newTestSet()
	r := &launchRig{t: t, set: set, dir: t.TempDir()}
	if err := os.Mkdir(r.path("cg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.path("cg/cgroup.events"), []byte("populated 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.svc = NewBGProcessService(set, "b")
	r.svc.SetCommand([]string{"/bin/sh", "-c", "cd " + r.dir + "; echo x >> runs; N=$(wc -l < runs); " +
		"setsid sleep 60 & H=$!; setsid sleep 60 & D=$!; echo $H >> cg/cgroup.procs; echo $D >> cg/cgroup.procs; " +
		writePID + "; echo $H >> helpers; echo $D >> daemons; " +
		"[ $N -gt 1 ] || until [ -e first ]; do sleep 0.02; done; [ ! -e hold ] || until [ -e go ]; do sleep 0.02; done"})
	r.svc.SetPIDFile(r.path("pid"))
	r.svc.Flags.KillAllOnStop = true
	r.svc.SetRestartDelay(time.Millisecond)
	setup(r)
	t.Cleanup(func() {
		set.StopService(r.svc)
		waitState(t, r.svc, StateStopped, 10*time.Second)
		for _, pid := range append(r.pids("helpers"), r.pids("daemons")...) {
			killIfAlive(pid)
		}
	})
	set.AddService(r.svc)
	set.StartService(r.svc)
	r.waitRuns(1)
	runsIn(r.svc.Record(), r.path("cg"))
	r.touch("first")
	mustReachState(t, r.svc, StateStarted)
	return r
}

// A smooth recovery whose daemon is dead by the time its pid file is read
// leaves nothing to the next one.
func TestKillAllOnStopRecoveredDaemonDied(t *testing.T) {
	r := newLaunchRig(t, "[ $N != 2 ] || { kill -9 $D; wait $D; }; echo $D > pid",
		func(r *launchRig) { r.svc.SetSmoothRecovery(true) })
	_ = syscall.Kill(r.pids("daemons")[0], syscall.SIGKILL)
	r.waitRuns(3)
	waitUnder(t, r.set, "the third daemon", func() bool { return r.svc.daemonPID == r.pids("daemons")[2] })
	r.waitHelperGone(1)
	r.waitHelperGone(2)
	if !processRuns(r.pids("helpers")[2]) || !processRuns(r.pids("daemons")[2]) {
		t.Error("the third run was hit")
	}
}

// Nor does one whose launcher ends, no daemon to be found, while a stop waits
// for a dependent.
func TestKillAllOnStopLauncherEndsStopWaits(t *testing.T) {
	r := newLaunchRig(t, "if [ $N = 2 ]; then echo junk > pid; else echo $D > pid; fi",
		func(r *launchRig) { r.svc.SetSmoothRecovery(true) })
	app := addTestSvcs(t, r.set, "app")[0]
	r.set.WithGraphLock(func() { app.Record().AddDep(r.svc, DepRegular) })
	r.set.StartService(app)
	mustReachState(t, app, StateStarted)
	app.autoStop = false
	r.touch("hold")
	_ = syscall.Kill(r.pids("daemons")[0], syscall.SIGKILL)
	r.waitRuns(2)
	r.set.StopService(r.svc)
	wantState(t, r.svc, StateStopping)
	r.touch("go")
	r.waitHelperGone(2)
	wantState(t, r.svc, StateStopping)
	stoppedNow(r.set, app)
	mustReachState(t, r.svc, StateStopped)
}

// A stop-command at work in the cgroup when the daemon ends is let finish, as
// is the finish-command after it.
func TestKillAllOnStopSparesHooks(t *testing.T) {
	r := newLaunchRig(t, "echo $D > pid", func(r *launchRig) {
		in := "cd " + r.dir + "; echo $$ >> cg/cgroup.procs; "
		r.svc.SetStopCommand([]string{"/bin/sh", "-c", in + "kill $(cat pid); until [ -e seen ]; do sleep 0.02; done; echo stop >> log"})
		r.svc.SetFinishCommand([]string{"/bin/sh", "-c", in + "echo finish >> log; sleep 0.1; echo finished >> log; #"})
	})
	r.set.StopService(r.svc)
	waitUnder(t, r.set, "the daemon's end", func() bool { return r.svc.daemonGoneDuringStop })
	r.touch("seen")
	mustReachState(t, r.svc, StateStopped)
	if got := wordsIn(t, r.path("log")); got != "stop finish finished" {
		t.Errorf("ran %q, want %q", got, "stop finish finished")
	}
	r.waitHelperGone(1)
}

// A service stopped while it waits for a dependency has launched nothing: who
// runs in the cgroup it names is not its own.
func TestKillAllOnStopNeverLaunched(t *testing.T) {
	for _, kind := range exitedKinds {
		t.Run(kind, func(t *testing.T) {
			set, _ := newTestSet()
			cg := t.TempDir()
			other := exec.Command("sleep", "60")
			if err := other.Start(); err != nil {
				t.Fatal(err)
			}
			for name, v := range map[string]string{
				"cgroup.events": "populated 1\n",
				"cgroup.procs":  strconv.Itoa(other.Process.Pid) + "\n",
			} {
				if err := os.WriteFile(filepath.Join(cg, name), []byte(v), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			svc := newExited(set, kind, filepath.Join(t.TempDir(), "log"))
			svc.Record().SetRemainAfterExit(false)
			if b, ok := svc.(*BGProcessService); ok {
				b.SetPIDFile(filepath.Join(t.TempDir(), "pid"))
			}
			svc.Record().Flags.KillAllOnStop = true
			svc.Record().SetCgroupPath(cg)
			dep := addTestSvcs(t, set, "dep")[0]
			dep.autoStart = false
			svc.Record().AddDep(dep, DepRegular)
			set.StartService(svc)
			wantState(t, svc, StateStarting)
			stopWithin(t, set, svc, 5*time.Second)
			// Only the first signal counts, and a SIGKILL sent by the stop
			// was sent before this one.
			_ = other.Process.Signal(syscall.SIGTERM)
			_ = other.Wait()
			if ws := other.ProcessState.Sys().(syscall.WaitStatus); ws.Signal() != syscall.SIGTERM {
				t.Errorf("the other process ended with %v", ws.Signal())
			}
		})
	}
}
