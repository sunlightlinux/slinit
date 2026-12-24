package service

import (
	"os"
	"strings"
	"testing"
	"time"
)

// A pid file that never comes holds the stop for the stop-timeout, not for
// a start-timeout that is longer.
// (The case of main with the launcher still running under a dependent that
// is up needs afa21579, which is not on the 4.0 line.)
func TestStopDuringBGRecoveryIsBoundedByTheStopTimeout(t *testing.T) {
	for _, tc := range []struct {
		name     string
		launcher bool // still running when the stop comes
		waits    bool // the stop waits for the dependent
	}{
		{"launcher gone", false, false},
		{"launcher gone, dependent up", false, true},
		{"launcher running", true, false},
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
				wantState(t, s, StateStopping)
				stoppedNow(set, app)
			}
			reached(t, s, StateStopped)
		})
	}
}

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
