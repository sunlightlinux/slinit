package service

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/nss"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// dinit 5433c9e (test_interrupted_stop): a start that takes back a stop
// still waiting for a dependent finds the service up. Its start is not
// done a second time.

// stopHeldByDependent starts s with a hard dependent, asks both to stop,
// and returns with s STOPPING and waiting for the dependent, which has not
// stopped. release lets the dependent go.
func stopHeldByDependent(t *testing.T, set *ServiceSet, s Service) (release func()) {
	t.Helper()
	app := addTestSvcs(t, set, s.Name()+"-app")[0]
	app.Record().AddDep(s, DepRegular)
	set.StartService(s)
	set.StartService(app)
	if st := waitForState(t, s, StateStarted, 10*time.Second); st != StateStarted {
		t.Fatalf("%s: state %v, want STARTED", s.Name(), st)
	}
	if st := waitForState(t, app, StateStarted, 10*time.Second); st != StateStarted {
		t.Fatalf("%s: state %v, want STARTED", app.Name(), st)
	}
	app.autoStop = false
	set.StopService(s)
	wantState(t, s, StateStopping)
	wantState(t, app, StateStopping)
	return func() { stoppedNow(set, app) }
}

func linesIn(path string) int {
	b, _ := os.ReadFile(path)
	return strings.Count(string(b), "\n")
}

func TestInterruptedStopKeepsScriptedRun(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	ups, downs := filepath.Join(dir, "up"), filepath.Join(dir, "down")
	s := NewScriptedService(set, "mount")
	s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + ups})
	s.SetStopCommand([]string{"/bin/sh", "-c", "echo x >> " + downs})
	set.AddService(s)

	release := stopHeldByDependent(t, set, s)
	ev := listen(s)
	set.StartService(s)
	if st := waitForState(t, s, StateStarted, 10*time.Second); st != StateStarted {
		t.Fatalf("state %v, want STARTED", st)
	}
	if n := linesIn(ups); n != 1 {
		t.Errorf("start command ran %d times, want 1: the stop was taken back before it did anything", n)
	}
	if c, st := ev.count(EventStopCancelled), ev.count(EventStarted); c != 1 || st != 1 {
		t.Errorf("StopCancelled events = %d, Started = %d; want one of each", c, st)
	}
	release()
	wantState(t, s, StateStarted)

	// The stop that follows undoes it, once.
	set.StopService(s)
	if st := waitForState(t, s, StateStopped, 10*time.Second); st != StateStopped {
		t.Fatalf("state %v, want STOPPED", st)
	}
	if n := linesIn(downs); n != 1 {
		t.Errorf("stop command ran %d times, want 1", n)
	}
	// And a new start is a new run.
	set.StartService(s)
	if st := waitForState(t, s, StateStarted, 10*time.Second); st != StateStarted {
		t.Fatalf("state %v, want STARTED", st)
	}
	if n := linesIn(ups); n != 2 {
		t.Errorf("start command ran %d times, want 2", n)
	}
	set.StopService(s)
	reached(t, s, StateStopped)
}

func TestInterruptedStopKeepsBGProcessDaemon(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	pidFile, launches := filepath.Join(dir, "d.pid"), filepath.Join(dir, "launches")
	s := NewBGProcessService(set, "daemon")
	s.SetCommand([]string{"/bin/sh", "-c",
		"echo x >> " + launches + "; sleep 60 >/dev/null 2>&1 & echo $! > " + pidFile})
	s.SetPIDFile(pidFile)
	set.AddService(s)

	release := stopHeldByDependent(t, set, s)
	pid := s.PID()
	t.Cleanup(func() { killIfAlive(pid) })
	set.StartService(s)
	if st := waitForState(t, s, StateStarted, 10*time.Second); st != StateStarted {
		t.Fatalf("state %v, want STARTED", st)
	}
	t.Cleanup(func() { killIfAlive(s.PID()) })
	if n := linesIn(launches); n != 1 {
		t.Errorf("launcher ran %d times, want 1: the first daemon still runs", n)
	}
	if s.PID() != pid {
		t.Errorf("PID %d, want the daemon that was there, %d", s.PID(), pid)
	}
	release()
	// It is still supervised: a stop ends it.
	set.StopService(s)
	if st := waitForState(t, s, StateStopped, 10*time.Second); st != StateStopped {
		t.Fatalf("state %v, want STOPPED", st)
	}
	if processAlive(pid) {
		t.Errorf("the daemon %d outlived the stop", pid)
	}
}

// A trigger service is up until it stops, whatever its trigger does then.
func TestInterruptedStopKeepsTriggered(t *testing.T) {
	set, _ := newTestSet()
	s := NewTriggeredService(set, "trig")
	set.AddService(s)
	s.SetTrigger(true)
	release := stopHeldByDependent(t, set, s)
	s.SetTrigger(false)
	set.StartService(s)
	wantState(t, s, StateStarted)
	release()
	set.StopService(s)
	wantState(t, s, StateStopped)
}

// One whose condition was false ran nothing: a start is a start, and the
// condition is looked at again.
func TestInterruptedStopOfSkippedStartLooksAgain(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	ups, cond := filepath.Join(dir, "up"), filepath.Join(dir, "cond")
	s := NewScriptedService(set, "skipped")
	s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + ups})
	s.Record().SetPredicates([]Predicate{{Kind: PredPathExists, Param: cond}})
	set.AddService(s)
	release := stopHeldByDependent(t, set, s)
	if !s.WasStartSkipped() {
		t.Fatal("the start was not skipped")
	}
	if err := os.WriteFile(cond, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	set.StartService(s)
	if st := waitForState(t, s, StateStarted, 10*time.Second); st != StateStarted {
		t.Fatalf("state %v, want STARTED", st)
	}
	if n := linesIn(ups); n != 1 {
		t.Errorf("start command ran %d times, want 1", n)
	}
	release()
	set.StopService(s)
	mustState(t, s, StateStopped, 10*time.Second)
}

// confirm-spawn asks before something is spawned: not for a run that goes
// on, which a "no" cannot refuse. The service was declared STOPPED and its
// process ran on.
func TestInterruptedStopAsksNoConfirmation(t *testing.T) {
	for _, typ := range []string{"process", "bgprocess", "scripted"} {
		t.Run(typ, func(t *testing.T) {
			set, _ := newTestSet()
			var s Service
			switch typ {
			case "process":
				ps := NewProcessService(set, "s")
				ps.SetCommand([]string{"/bin/sleep", "60"})
				s = ps
			case "bgprocess":
				bg := NewBGProcessService(set, "s")
				pidFile := filepath.Join(t.TempDir(), "d.pid")
				bg.SetCommand([]string{"/bin/sh", "-c", "sleep 60 >/dev/null 2>&1 & echo $! > " + pidFile})
				bg.SetPIDFile(pidFile)
				s = bg
			case "scripted":
				sc := NewScriptedService(set, "s")
				sc.SetStartCommand([]string{"/bin/true"})
				s = sc
			}
			set.AddService(s)
			release := stopHeldByDependent(t, set, s)
			pid := s.PID()
			t.Cleanup(func() { killIfAlive(pid) })
			asked := 0
			set.WithGraphLock(func() {
				set.OnConfirmSpawn = func(string) bool { asked++; return false }
			})
			set.StartService(s)
			wantState(t, s, StateStarted)
			if s.PID() != pid {
				t.Errorf("PID %d, want %d", s.PID(), pid)
			}
			release()
			set.StopService(s)
			if st := waitForState(t, s, StateStopped, 10*time.Second); st != StateStopped {
				t.Fatalf("state %v, want STOPPED", st)
			}
			if pid > 0 && processAlive(pid) {
				t.Errorf("STOPPED with its process %d still running", pid)
			}
			if asked != 0 {
				t.Errorf("asked %d times with nothing to spawn", asked)
			}
			// A new run is asked for.
			set.StartService(s)
			if st := waitForState(t, s, StateStopped, 10*time.Second); st != StateStopped || asked != 1 {
				t.Errorf("a new start: state %v, asked %d times", st, asked)
			}
		})
	}
}

// The dependency of a service whose stop was taken back fails to come up
// again: the service, still up, is brought down, not only declared so.
func TestInterruptedStopThenDependencyFailureStopsTheProcess(t *testing.T) {
	set, _ := newTestSet()
	dep := addTestSvcs(t, set, "dep")[0]
	s := NewProcessService(set, "proc")
	s.SetCommand([]string{"/bin/sleep", "60"})
	s.Record().AddDep(dep, DepRegular)
	set.AddService(s)
	release := stopHeldByDependent(t, set, s)
	pid := s.PID()
	t.Cleanup(func() { killIfAlive(pid) })
	// What a dependency with a process that is gone does: start it again.
	dep.autoStart = false
	set.StartService(s)
	wantState(t, dep, StateStarting)
	wantState(t, s, StateStarting)
	set.WithGraphLock(func() {
		dep.failedToStart(false, false)
		dep.downReqd = true
		dep.Stopped()
		set.processQueuesLocked()
	})
	release()
	if st := waitForState(t, s, StateStopped, 10*time.Second); st != StateStopped {
		t.Fatalf("state %v, want STOPPED", st)
	}
	if processAlive(pid) {
		t.Errorf("STOPPED with its process %d still running", pid)
	}
	if !s.DidStartFail() {
		t.Error("the start is not marked failed")
	}
	if n := set.CountActiveServices(); n != 0 {
		t.Errorf("%d services counted active, want 0", n)
	}
}

// smoothBG is a bgprocess with smooth recovery whose second launch, the
// recovery's, runs until go exists, and whose pid file comes after the
// launcher has ended if late. A line in launches for each launcher, the
// pid of each daemon in pids.
func smoothBG(t *testing.T, set *ServiceSet, late bool) (s *BGProcessService, launches, pids, goOn string) {
	dir := t.TempDir()
	launches, pids, goOn = filepath.Join(dir, "launches"), filepath.Join(dir, "pids"), filepath.Join(dir, "go")
	pidFile := filepath.Join(dir, "d.pid")
	hold := "until [ -e " + goOn + " ]; do sleep 0.02; done"
	script := "rm -f " + pidFile + "; echo x >> " + launches + "; n=$(wc -l < " + launches + "); "
	if late {
		script += "( [ $n = 2 ] && " + hold + "; sleep 60 & echo $! >> " + pids + "; echo $! > " + pidFile + " ) >/dev/null 2>&1 &"
	} else {
		script += "[ $n = 2 ] && " + hold + "; sleep 60 >/dev/null 2>&1 & echo $! >> " + pids + "; echo $! > " + pidFile
	}
	s = NewBGProcessService(set, "daemon")
	s.SetCommand([]string{"/bin/sh", "-c", script})
	s.SetPIDFile(pidFile)
	s.SetSmoothRecovery(true)
	s.SetAutoRestart(RestartAlways)
	s.SetRestartDelay(time.Millisecond)
	set.AddService(s)
	return s, launches, pids, goOn
}

// A stop during a smooth recovery, taken back before the recovery has a
// daemon: no second launcher beside the first, whose daemon nobody would
// supervise.
func TestInterruptedStopDuringBGRecovery(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "launcher", true: "pid file"}[late], func(t *testing.T) {
			set, _ := newTestSet()
			s, launches, pids, goOn := smoothBG(t, set, late)
			app := addTestSvcs(t, set, "app")[0]
			app.Record().AddDep(s, DepRegular)
			set.StartService(s)
			set.StartService(app)
			reached(t, s, StateStarted)
			wantState(t, app, StateStarted)
			t.Cleanup(func() {
				os.WriteFile(goOn, nil, 0o644)
				b, _ := os.ReadFile(pids)
				for _, p := range strings.Fields(string(b)) {
					if pid, err := strconv.Atoi(p); err == nil {
						killIfAlive(pid)
					}
				}
			})
			app.autoStop = false
			killIfAlive(s.PID())
			waitUntil(t, "the recovery", func() bool {
				set.queueMu.Lock()
				defer set.queueMu.Unlock()
				return linesIn(launches) == 2 && (late && s.recoveryPoll || !late && s.launcherPID > 0)
			})
			set.StopService(s)
			wantState(t, s, StateStopping)
			set.StartService(s)
			if err := os.WriteFile(goOn, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			stoppedNow(set, app)
			waitUntil(t, "the service up with a daemon", func() bool {
				set.queueMu.Lock()
				defer set.queueMu.Unlock()
				return s.state.Load() == StateStarted && s.daemonPID > 0
			})
			set.StopService(s)
			reached(t, s, StateStopped)
			b, _ := os.ReadFile(pids)
			for _, p := range strings.Fields(string(b)) {
				if pid, _ := strconv.Atoi(p); processAlive(pid) {
					t.Errorf("daemon %d of %q outlived the stop", pid, b)
				}
			}
		})
	}
}

// dep <- s <- a, with their stops taken back, and dep then fails to come
// up: s is not brought down while a, up as well, has not stopped.
func TestInterruptedStopChainFailureKeepsOrder(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "dep", "s", "a", "top")
	dep, s, a, top := svcs[0], svcs[1], svcs[2], svcs[3]
	s.Record().AddDep(dep, DepRegular)
	a.Record().AddDep(s, DepRegular)
	top.Record().AddDep(a, DepRegular)
	set.StartService(top)
	for _, v := range svcs {
		wantState(t, v, StateStarted)
	}
	top.autoStop, a.autoStop = false, false
	set.StopService(top)
	wantState(t, dep, StateStopping)
	wantState(t, a, StateStopping)
	dep.autoStart = false
	set.StartService(a)
	wantState(t, dep, StateStarting)
	wantState(t, s, StateStarting)
	wantState(t, a, StateStarting)
	set.WithGraphLock(func() {
		dep.failedToStart(false, false)
		dep.downReqd = true
		dep.Stopped()
		set.processQueuesLocked()
	})
	stoppedNow(set, top)
	wantState(t, a, StateStopping)
	wantState(t, s, StateStopping) // a is up yet
	stoppedNow(set, a)
	wantState(t, a, StateStopped)
	wantState(t, s, StateStopped)
	if n := set.CountActiveServices(); n != 0 {
		t.Errorf("%d services counted active, want 0", n)
	}
}

// A path that starts a job whose stop waits asks for a new run. If its
// dependency then fails, the run there was is undone all the same.
func TestNewRunAskedThenDependencyFailureRunsStopCommand(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	downs := filepath.Join(dir, "down")
	dep := addTestSvcs(t, set, "dep")[0]
	s := NewScriptedService(set, "job")
	s.SetStartCommand([]string{"/bin/true"})
	s.SetStopCommand([]string{"/bin/sh", "-c", "echo x >> " + downs})
	s.Record().AddDep(dep, DepRegular)
	set.AddService(s)
	release := stopHeldByDependent(t, set, s)
	dep.autoStart = false
	set.StartOnPath(s, "/y", func() {})
	wantState(t, s, StateStarting)
	set.WithGraphLock(func() {
		dep.failedToStart(false, false)
		dep.downReqd = true
		dep.Stopped()
		set.processQueuesLocked()
	})
	release()
	reached(t, s, StateStopped)
	if n := linesIn(downs); n != 1 {
		t.Errorf("stop command ran %d times, want 1", n)
	}
}

// "No" to such a new run: the stop goes on. It waits for the dependents,
// and the run there was is undone.
func TestNewRunRefusedGoesOnWithTheStop(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	ups, downs := filepath.Join(dir, "up"), filepath.Join(dir, "down")
	s := NewScriptedService(set, "job")
	s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + ups})
	s.SetStopCommand([]string{"/bin/sh", "-c", "echo x >> " + downs})
	set.AddService(s)
	release := stopHeldByDependent(t, set, s)
	asked := 0
	set.WithGraphLock(func() {
		set.OnConfirmSpawn = func(string) bool { asked++; return false }
	})
	set.StartOnPath(s, "/y", func() {})
	if asked != 1 {
		t.Errorf("asked %d times, want 1", asked)
	}
	wantState(t, s, StateStopping)
	if n := linesIn(downs); n != 0 {
		t.Error("stop command run before the dependent stopped")
	}
	release()
	waitState(t, s, StateStopped, 10*time.Second)
	if u, d := linesIn(ups), linesIn(downs); u != 1 || d != 1 {
		t.Errorf("start command ran %d times, stop command %d times, want 1 and 1", u, d)
	}
}

// An operator's start after that "no", with the dependents still stopping,
// takes the stop back: the run there is goes on, with no question and no
// second start command.
func TestStartAfterRefusedNewRunKeepsTheRun(t *testing.T) {
	for _, by := range []string{"path", "timer"} {
		t.Run(by, func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			ups, downs := filepath.Join(dir, "up"), filepath.Join(dir, "down")
			s := NewScriptedService(set, "job")
			s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + ups})
			s.SetStopCommand([]string{"/bin/sh", "-c", "echo x >> " + downs})
			set.AddService(s)
			release := stopHeldByDependent(t, set, s)
			asked, answer := 0, false
			set.WithGraphLock(func() {
				set.OnConfirmSpawn = func(string) bool { asked++; return answer }
			})
			if by == "path" {
				set.StartOnPath(s, "/y", func() {})
			} else {
				set.timerFire(s, "a timer", func(*ServiceRecord) bool { return true })
			}
			wantState(t, s, StateStopping)
			answer = true
			set.StartService(s)
			waitState(t, s, StateStarted, 10*time.Second)
			if asked != 1 {
				t.Errorf("asked %d times, want 1", asked)
			}
			release()
			set.StopService(s)
			waitState(t, s, StateStopped, 10*time.Second)
			if u, d := linesIn(ups), linesIn(downs); u != 1 || d != 1 {
				t.Errorf("start command ran %d times, stop command %d times, want 1 and 1", u, d)
			}
		})
	}
}

// The same for exit-type = cgroup when only its cgroup's processes are left.
func TestInterruptedStopOfADrainingServiceAsksNoConfirmation(t *testing.T) {
	set, svc, worker, done, empty := drainFixture(t, nil)
	release := stopHeldByDependent(t, set, svc)
	set.WithGraphLock(func() { set.OnConfirmSpawn = func(string) bool { return false } })
	set.StartService(svc)
	wantState(t, svc, StateStarted)
	release()
	if !processAlive(worker.Process.Pid) {
		t.Error("the process left in the cgroup is gone")
	}
	set.StopService(svc)
	<-done
	empty()
	mustReachState(t, svc, StateStopped)
}

// A new run that ended before its command ran, for a dependency that failed
// or a stop, is not asked for any more: a plain start after it, with the
// dependents still stopping, keeps the run there is.
func TestStartAfterEndedNewRunKeepsTheRun(t *testing.T) {
	for _, by := range []string{"failed dependency", "stop"} {
		t.Run(by, func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			ups, downs := filepath.Join(dir, "up"), filepath.Join(dir, "down")
			dep := addTestSvcs(t, set, "dep")[0]
			s := NewScriptedService(set, "job")
			s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + ups})
			s.SetStopCommand([]string{"/bin/sh", "-c", "echo x >> " + downs})
			s.Record().AddDep(dep, DepRegular)
			set.AddService(s)
			release := stopHeldByDependent(t, set, s)
			dep.autoStart = false
			set.StartOnPath(s, "/y", func() {})
			wantState(t, s, StateStarting)
			if by == "stop" {
				set.StopService(s)
			}
			set.WithGraphLock(func() {
				if by != "stop" {
					dep.failedToStart(false, false)
				}
				dep.downReqd = true
				dep.Stopped()
				set.processQueuesLocked()
				dep.autoStart = true
			})
			wantState(t, s, StateStopping)
			// The operator brings the dependency up, and then the service.
			set.StartService(dep)
			set.StartService(s)
			if st := waitState(t, s, StateStarted, 10*time.Second); st != StateStarted {
				t.Fatalf("state %v, want STARTED", st)
			}
			release()
			set.StopService(s)
			if st := waitState(t, s, StateStopped, 10*time.Second); st != StateStopped {
				t.Fatalf("state %v, want STOPPED", st)
			}
			if u, d := linesIn(ups), linesIn(downs); u != 1 || d != 1 {
				t.Errorf("start command ran %d times, stop command %d times, want 1 and 1", u, d)
			}
		})
	}
}

// The same for a stop while a name is looked up, which is before the command
// runs too, with a plain start after it and without.
func TestStartAfterNewRunEndedInNameLookup(t *testing.T) {
	for _, again := range []bool{true, false} {
		t.Run(fmt.Sprintf("started again: %t", again), func(t *testing.T) { newRunEndedInNameLookup(t, again) })
	}
}

func newRunEndedInNameLookup(t *testing.T, again bool) {
	asked, answer := make(chan bool, 9), make(chan bool)
	swapVar(t, &nss.LookupUser, func(string) (*user.User, error) {
		asked <- true
		<-answer
		return nil, user.UnknownUserError("x")
	})
	set, _ := newTestSet()
	dir := t.TempDir()
	ups, downs := filepath.Join(dir, "up"), filepath.Join(dir, "down")
	s := NewScriptedService(set, "job")
	s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + ups})
	s.SetStopCommand([]string{"/bin/sh", "-c", "echo x >> " + downs})
	set.AddService(s)
	release := stopHeldByDependent(t, set, s)
	addPredicate(s, Predicate{Kind: PredUser, Param: "slinit-test-new-run"})
	set.StartOnPath(s, "/y", func() {})
	<-asked
	wantState(t, s, StateStarting)
	set.StopService(s)
	wantState(t, s, StateStopping)
	s.Record().SetPredicates(nil)
	close(answer)
	waitUntil(t, "the end of the look-up", func() (over bool) {
		set.WithGraphLock(func() { over = !stateHookBusy(s) })
		return over
	})
	if again {
		set.StartService(s)
		if st := waitState(t, s, StateStarted, 10*time.Second); st != StateStarted {
			t.Fatalf("state %v, want STARTED", st)
		}
	}
	release()
	set.StopService(s)
	if st := waitState(t, s, StateStopped, 10*time.Second); st != StateStopped {
		t.Fatalf("state %v, want STOPPED", st)
	}
	if u, d := linesIn(ups), linesIn(downs); u != 1 || d != 1 {
		t.Errorf("start command ran %d times, stop command %d times, want 1 and 1", u, d)
	}
}

// A new run that ends before its command ran leaves the one before up, and
// its stop-command to be run once.
func TestNewRunThatNeverBeganLeavesTheRunBefore(t *testing.T) {
	for _, tc := range []struct {
		name    string
		skipped bool // the service is STARTED then, else the stop goes on
		setUp   func(t *testing.T, s *ScriptedService)
	}{
		{"false condition", true, func(t *testing.T, s *ScriptedService) {
			s.Record().SetPredicates([]Predicate{{Kind: PredPathExists, Param: filepath.Join(t.TempDir(), "none")}})
		}},
		{"false assert", false, func(t *testing.T, s *ScriptedService) {
			s.Record().SetPredicates([]Predicate{{Kind: PredPathExists, Param: filepath.Join(t.TempDir(), "none"), IsAssert: true}})
		}},
		{"unknown run-as", false, func(t *testing.T, s *ScriptedService) {
			swapVar(t, &nss.LookupUser, func(string) (*user.User, error) { return nil, user.UnknownUserError("x") })
			s.Record().SetRunAsSpec("slinit-test-new-run", false)
		}},
		{"start command that is not there", false, func(t *testing.T, s *ScriptedService) {
			s.SetStartCommand([]string{filepath.Join(t.TempDir(), "none")})
		}},
		{"start command slinit-runner cannot execute", false, func(t *testing.T, s *ScriptedService) {
			errno, _ := refuseForks(t, true)
			errno.Store(int32(syscall.ENOENT))
		}},
	} {
		for _, again := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, started again: %t", tc.name, again), func(t *testing.T) {
				set, _ := newTestSet()
				dir := t.TempDir()
				ups, downs := filepath.Join(dir, "up"), filepath.Join(dir, "down")
				s := NewScriptedService(set, "job")
				s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + ups})
				s.SetStopCommand([]string{"/bin/sh", "-c", "echo x >> " + downs})
				set.AddService(s)
				release := stopHeldByDependent(t, set, s)
				set.WithGraphLock(func() { tc.setUp(t, s) })
				set.StartOnPath(s, "/y", func() {})
				want := StateStopping
				if tc.skipped {
					want = StateStarted
				}
				reached(t, s, want)
				waitUntil(t, "the end of the look-up", func() (over bool) {
					set.WithGraphLock(func() { over = !stateHookBusy(s) })
					return over
				})
				reached(t, s, want)
				if n := linesIn(downs); n != 0 {
					t.Error("stop command run before the dependent stopped")
				}
				if again {
					set.StartService(s) // it takes the stop back
					reached(t, s, StateStarted)
				}
				release()
				if again || tc.skipped {
					set.StopService(s)
				}
				reached(t, s, StateStopped)
				if u, d := linesIn(ups), linesIn(downs); u != 1 || d != 1 {
					t.Errorf("start command ran %d times, stop command %d times, want 1 and 1", u, d)
				}
			})
		}
	}
}

// A new run that ends with its command under way: what there is of the two
// runs is undone, after the dependents.
func TestNewRunEndedUnderWayIsUndoneAfterDependents(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stop     bool // else a dependency fails
		notThere bool // slinit-runner could not execute the command
	}{{"failed dependency", false, false}, {"failed dependency, no command", false, true},
		{"stop", true, false}, {"stop, no command", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			real, hold := startMain, make(chan *process.ExecError)
			first := true
			swapVar(t, &startMain, func(p process.ExecParams) (int, <-chan process.ChildExit, error) {
				pid, exits, err := real(p)
				if first || err != nil {
					first = false
					return pid, exits, err
				}
				held := make(chan process.ChildExit, 1)
				go func() {
					exit := <-exits
					exit.ExecErr = <-hold
					held <- exit
				}()
				return pid, held, nil
			})
			set, _ := newTestSet()
			downs, fins := filepath.Join(t.TempDir(), "down"), filepath.Join(t.TempDir(), "fin")
			dep := newFlakyDep(set)
			s := NewScriptedService(set, "job")
			s.SetStartCommand([]string{"/bin/true"})
			s.SetStopCommand([]string{"/bin/sh", "-c", "echo x >> " + downs})
			s.SetFinishCommand([]string{"/bin/sh", "-c", "echo x >> " + fins})
			s.Flags.StartInterruptible = tc.stop
			s.Record().AddDep(dep, DepMilestone)
			set.AddService(s)
			set.StartService(dep)
			release := stopHeldByDependent(t, set, s)
			set.StartOnPath(s, "/y", func() {})
			wantState(t, s, StateStarting)
			if tc.stop {
				set.StopService(s)
			} else {
				dep.dies()
			}
			wantState(t, s, StateStopping)
			var err *process.ExecError
			if tc.notThere {
				err = &process.ExecError{Stage: process.StageDoExec, Err: syscall.ENOENT}
			}
			hold <- err
			waitUntil(t, "the end of the new run", func() (over bool) {
				set.WithGraphLock(func() { over = s.startPID == 0 })
				return over
			})
			wantState(t, s, StateStopping)
			set.WithGraphLock(func() {
				if s.stopPID > 0 {
					t.Error("stop command run before the dependent stopped")
				}
			})
			release()
			reached(t, s, StateStopped)
			if d, f := linesIn(downs), linesIn(fins); d != 1 || f != 1 {
				t.Errorf("stop command ran %d times, finish command %d times, want 1 and 1", d, f)
			}
		})
	}
}

// A start that takes back the stop which killed the command of a new run, the
// dependents still stopping: neither run is whole, so the command runs again.
func TestStartAfterKilledNewRunRunsItAgain(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	ups, downs := filepath.Join(dir, "up"), filepath.Join(dir, "down")
	s := NewScriptedService(set, "job")
	// The second run waits to be killed.
	s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + ups + "; [ $(wc -l < " + ups + ") = 2 ] && exec sleep 60; exit 0"})
	s.SetStopCommand([]string{"/bin/sh", "-c", "echo x >> " + downs})
	s.Flags.StartInterruptible = true
	set.AddService(s)
	release := stopHeldByDependent(t, set, s)
	set.StartOnPath(s, "/y", func() {})
	waitUntil(t, "the new run", func() bool {
		b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", max(s.PID(), 0)))
		return linesIn(ups) == 2 && string(b) == "sleep\n"
	})
	set.StopService(s)
	waitUntil(t, "the end of the command", func() (over bool) {
		set.WithGraphLock(func() { over = s.startPID == 0 })
		return over
	})
	wantState(t, s, StateStopping)
	set.StartService(s)
	reached(t, s, StateStarted)
	if u, d := linesIn(ups), linesIn(downs); u != 3 || d != 0 {
		t.Errorf("start command ran %d times, stop command %d times, want 3 and 0", u, d)
	}
	release()
	wantState(t, s, StateStarted)
	set.StopService(s)
	reached(t, s, StateStopped)
	if d := linesIn(downs); d != 1 {
		t.Errorf("stop command ran %d times, want 1", d)
	}
}
