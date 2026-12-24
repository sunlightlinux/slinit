package service

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// backUp returns with dep <- s <- a STARTING again, each waiting for the
// one before: they were up, a stop of all of them waited for top, and a
// start of a took it back. dep comes up when the test says.
func backUp(t *testing.T) (set *ServiceSet, dep, s, a, top *testSvc) {
	t.Helper()
	set, _ = newTestSet()
	svcs := addTestSvcs(t, set, "dep", "s", "a", "top")
	dep, s, a, top = svcs[0], svcs[1], svcs[2], svcs[3]
	s.Record().AddDep(dep, DepRegular)
	a.Record().AddDep(s, DepRegular)
	top.Record().AddDep(a, DepRegular)
	set.StartService(top)
	for _, v := range svcs {
		wantState(t, v, StateStarted)
		v.autoStop = false
	}
	set.StopService(top)
	dep.autoStart = false
	set.StartService(a)
	for _, v := range []*testSvc{dep, s, a} {
		wantState(t, v, StateStarting)
	}
	return
}

// A stop of a service whose dependent is up and STARTING, a stop of its
// own having been taken back, waits for that dependent.
func TestStopWaitsForADependentThatIsUpAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(set *ServiceSet, dep, s *testSvc)
		back bool // they come up again
	}{
		{"stop s", func(set *ServiceSet, _, s *testSvc) { set.StopService(s) }, false},
		{"stop dep", func(set *ServiceSet, dep, _ *testSvc) { set.StopService(dep) }, false},
		{"force stop dep", func(set *ServiceSet, dep, _ *testSvc) { set.ForceStopService(dep) }, false},
		{"shutdown", func(set *ServiceSet, _, _ *testSvc) { set.StopAllServices(ShutdownHalt) }, false},
		{"restart s", func(set *ServiceSet, _, s *testSvc) { set.RestartService(s) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, dep, s, a, top := backUp(t)
			tc.stop(set, dep, s)
			stoppedNow(set, top)
			wantState(t, a, StateStopping)
			wantState(t, s, StateStopping)
			if !a.downReqd {
				t.Error("a was not brought down")
			}
			if s.downReqd {
				t.Error("s was brought down with a still up")
			}
			stoppedNow(set, a)
			if !s.downReqd {
				t.Fatal("s was not brought down once a had stopped")
			}
			stoppedNow(set, s)
			if tc.back {
				if dep.State() == StateStarting {
					startedNow(set, dep)
				}
				wantState(t, s, StateStarted)
				wantState(t, a, StateStarted)
				return
			}
			if dep.State() == StateStarting {
				startedNow(set, dep) // its start cannot be interrupted
			}
			if dep.State() == StateStopping {
				stoppedNow(set, dep)
			}
			for _, v := range []*testSvc{dep, s, a, top} {
				wantState(t, v, StateStopped)
			}
			if n := set.CountActiveServices(); n != 0 {
				t.Errorf("%d services counted active, want 0", n)
			}
		})
	}
}

// One whose start goes on is not waited for: it waits for the restart of
// its dependency, which cannot be taken back.
func TestRestartDoesNotWaitForADependentThatWaitsForIt(t *testing.T) {
	set, dep, s, a, _ := backUp(t)
	set.RestartService(s)
	wantState(t, s, StateStopping)
	wantState(t, a, StateStopping)
	set.StartService(a) // takes its stop back: top is still up
	wantState(t, a, StateStarting)
	if !s.downReqd {
		t.Fatal("s and a wait for each other")
	}
	stoppedNow(set, s)
	startedNow(set, dep)
	wantState(t, s, StateStarted)
	wantState(t, a, StateStarted)
}

// reached fails the test unless s gets to st.
func reached(t *testing.T, s Service, st ServiceState) {
	t.Helper()
	if got := waitState(t, s, st, 10*time.Second); got != st {
		t.Fatalf("%s stuck in %v, want %v", s.Name(), got, st)
	}
}

// The launcher of a smooth recovery ends while a stop waits for a
// dependent: its daemon runs on until that has stopped.
func TestStopDuringBGRecoveryWaitsForDependents(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "launcher", true: "pid file"}[late], func(t *testing.T) {
			set, _ := newTestSet()
			s, launches, _, goOn := smoothBG(t, set, late)
			app := addTestSvcs(t, set, "app")[0]
			app.Record().AddDep(s, DepRegular)
			set.StartService(s)
			set.StartService(app)
			reached(t, s, StateStarted)
			app.autoStop = false
			killIfAlive(s.PID())
			waitUntil(t, "the recovery", func() bool {
				set.queueMu.Lock()
				defer set.queueMu.Unlock()
				return linesIn(launches) == 2 && (late && s.recoveryPoll || !late && s.launcherPID > 0)
			})
			set.StopService(s)
			if err := os.WriteFile(goOn, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			pid := 0
			if !late {
				waitUntil(t, "the launcher's end", func() bool {
					set.queueMu.Lock()
					defer set.queueMu.Unlock()
					pid = s.daemonPID
					return s.launcherPID == 0
				})
				if pid <= 0 {
					t.Fatal("the daemon was not found")
				}
				t.Cleanup(func() { killIfAlive(pid) })
			}
			set.WithGraphLock(func() {
				if s.state.Load() != StateStopping || s.stopIssued {
					t.Errorf("state %v, told to stop %v; its dependent is up", s.state.Load(), s.stopIssued)
				}
			})
			stoppedNow(set, app)
			reached(t, s, StateStopped)
			if pid > 0 && processAlive(pid) {
				t.Errorf("daemon %d outlived the stop", pid)
			}
		})
	}
}

// ... and one that ends without a daemon does not end the stop under the
// dependent.
func TestFailedBGRecoveryStopWaitsForDependents(t *testing.T) {
	set, _ := newTestSet()
	s, launches, _, goOn := smoothBG(t, set, false)
	s.command[2] += "; [ $n = 1 ]" // the recovery's launcher fails
	app := addTestSvcs(t, set, "app")[0]
	app.Record().AddDep(s, DepRegular)
	set.StartService(s)
	set.StartService(app)
	reached(t, s, StateStarted)
	app.autoStop = false
	killIfAlive(s.PID())
	waitUntil(t, "the recovery", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return linesIn(launches) == 2 && s.launcherPID > 0
	})
	set.StopService(s)
	if err := os.WriteFile(goOn, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the launcher's end", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return s.launcherPID == 0
	})
	wantState(t, s, StateStopping)
	stoppedNow(set, app)
	reached(t, s, StateStopped)
}

// A start that comes once the recovery's daemon is there takes the stop
// back and keeps that daemon.
func TestStopDuringBGRecoveryTakenBackKeepsTheDaemon(t *testing.T) {
	set, _ := newTestSet()
	s, launches, _, goOn := smoothBG(t, set, false)
	app := addTestSvcs(t, set, "app")[0]
	app.Record().AddDep(s, DepRegular)
	set.StartService(s)
	set.StartService(app)
	reached(t, s, StateStarted)
	app.autoStop = false
	killIfAlive(s.PID())
	waitUntil(t, "the recovery", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return linesIn(launches) == 2 && s.launcherPID > 0
	})
	set.StopService(s)
	if err := os.WriteFile(goOn, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	pid := 0
	waitUntil(t, "the recovery's daemon", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		pid = s.daemonPID
		return s.launcherPID == 0 && pid > 0
	})
	t.Cleanup(func() { killIfAlive(pid) })
	set.StartService(s)
	wantState(t, s, StateStarted)
	if s.PID() != pid || linesIn(launches) != 2 {
		t.Errorf("PID %d after %d launches, want %d after 2", s.PID(), linesIn(launches), pid)
	}
	stoppedNow(set, app)
	// It is watched: its end is noticed.
	set.StopService(s)
	reached(t, s, StateStopped)
	if processAlive(pid) {
		t.Errorf("daemon %d outlived the stop", pid)
	}
}

// The daemon writes its pid file after the launcher's end, and after the
// dependents': the stop finds it.
func TestStopDuringBGRecoveryFindsALatePIDFile(t *testing.T) {
	set, _ := newTestSet()
	s, launches, pids, goOn := smoothBG(t, set, false)
	write := goOn + ".write"
	const fork = "sleep 60 >/dev/null 2>&1 &"
	if !strings.Contains(s.command[2], fork) {
		t.Fatalf("no %q in %q", fork, s.command[2])
	}
	s.command[2] = strings.Replace(s.command[2], fork, "if [ $n = 2 ]; then ( until [ -e "+write+
		" ] || [ ! -e "+pids+" ]; do sleep 0.02; done; sleep 60 & echo $! >> "+pids+"; echo $! > "+s.pidFile+
		" ) >/dev/null 2>&1 & exit 0; fi; "+fork, 1)
	app := addTestSvcs(t, set, "app")[0]
	app.Record().AddDep(s, DepRegular)
	set.StartService(s)
	set.StartService(app)
	reached(t, s, StateStarted)
	app.autoStop = false
	killIfAlive(s.PID())
	waitUntil(t, "the recovery", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return linesIn(launches) == 2 && s.launcherPID > 0
	})
	set.StopService(s)
	if err := os.WriteFile(goOn, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the launcher's end", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return s.launcherPID == 0
	})
	wantState(t, s, StateStopping)
	stoppedNow(set, app)
	wantState(t, s, StateStopping)
	if err := os.WriteFile(write, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	reached(t, s, StateStopped)
	b, _ := os.ReadFile(pids)
	f := strings.Fields(string(b))
	if len(f) != 2 {
		t.Fatalf("daemons %q, want 2", f)
	}
	pid, _ := strconv.Atoi(f[1])
	t.Cleanup(func() { killIfAlive(pid) })
	if processAlive(pid) {
		t.Errorf("daemon %d outlived the stop", pid)
	}
}

// A pid file that never comes holds the stop for the stop-timeout, not for
// a start-timeout that is longer.
func TestStopDuringBGRecoveryIsBoundedByTheStopTimeout(t *testing.T) {
	for _, tc := range []struct {
		name     string
		launcher bool // still running when the stop comes
		waits    bool // the stop waits for the dependent
	}{
		{"launcher gone", false, false},
		{"launcher gone, dependent up", false, true},
		{"launcher running", true, false},
		{"launcher running, dependent up", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			s, launches, _, goOn := smoothBG(t, set, false)
			// The recovery's launcher ends well and leaves no daemon.
			const n = "n=$(wc -l < "
			i := strings.Index(s.command[2], n)
			if i < 0 {
				t.Fatalf("no %q in %q", n, s.command[2])
			}
			second := "[ $n = 2 ] && { trap 'exit 0' TERM; until [ -e " + goOn + " ]; do sleep 0.02; done; exit 0; }; "
			at := i + strings.Index(s.command[2][i:], "; ") + 2
			s.command[2] = s.command[2][:at] + second + s.command[2][at:]
			s.startTimeout = time.Hour
			s.stopTimeout = 300 * time.Millisecond
			app := addTestSvcs(t, set, "app")[0]
			app.Record().AddDep(s, DepRegular)
			set.StartService(s)
			set.StartService(app)
			reached(t, s, StateStarted)
			app.autoStop = !tc.waits
			letGo := func() {
				if err := os.WriteFile(goOn, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			polling := func() bool {
				set.queueMu.Lock()
				defer set.queueMu.Unlock()
				return linesIn(launches) == 2 && s.launcherPID == 0 && s.recoveryPoll
			}
			killIfAlive(s.PID())
			waitUntil(t, "the recovery", func() bool {
				set.queueMu.Lock()
				defer set.queueMu.Unlock()
				return linesIn(launches) == 2 && s.launcherPID > 0
			})
			if !tc.launcher {
				letGo()
				waitUntil(t, "the launcher's end", polling)
			}
			set.StopService(s)
			if tc.waits {
				if tc.launcher {
					letGo()
					waitUntil(t, "the launcher's end", polling)
				}
				wantState(t, s, StateStopping)
				stoppedNow(set, app)
			}
			reached(t, s, StateStopped)
		})
	}
}
