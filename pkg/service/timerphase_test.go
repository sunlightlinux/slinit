package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The start-timeout of a smooth recovery is armed while the service is
// STARTED. A stop that comes before the new process is ready is a stop: the
// timer, going off in it, sent the process SIGINT under the dependents or
// the pre-stop-hook, and settled the stop as a start that had timed out. The
// second half of a restart was dropped with it.

// recovering returns a service whose smooth recovery has launched a process
// that will not be ready, with its start-timeout armed. The log has a line
// for each launch and for each SIGINT and SIGTERM that a process gets; it
// ends on SIGTERM only.
func recovering(t *testing.T, set *ServiceSet, conf func(*ProcessService)) (svc *ProcessService, log string) {
	t.Helper()
	log = filepath.Join(t.TempDir(), "log")
	svc = NewProcessService(set, "web")
	svc.SetCommand([]string{"/bin/sh", "-c",
		"trap 'echo INT >> " + log + "' INT; trap 'echo TERM >> " + log + "; exit 0' TERM; " +
			"echo up >> " + log + "; [ $(grep -c up " + log + ") = 2 ] || echo ready >&3; " +
			"while :; do sleep 0.02; done"})
	svc.SetReadyNotification(3, "")
	svc.SetSmoothRecovery(true)
	svc.SetRestartDelay(0)
	svc.SetStartTimeout(time.Hour)
	svc.SetStopTimeout(time.Hour)
	conf(svc)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	t.Cleanup(func() {
		set.StopService(svc)
		mustReachState(t, svc, StateStopped)
	})
	first := lockedPID(set, svc)
	killIfAlive(first)
	if waitForNewPID(set, svc, first, 20*time.Second) == 0 {
		t.Fatalf("no recovery: %v", svc.State())
	}
	waitUntil(t, "the second launch", func() bool { return linesIn(log) >= 2 })
	return svc, log
}

// startTimerGoesOff has the start-timeout, if it is still armed, go off now.
func startTimerGoesOff(t *testing.T, set *ServiceSet, svc *ProcessService) {
	t.Helper()
	set.WithGraphLock(func() {
		if svc.timerPurpose == timerStartTimeout {
			svc.armTimer(0, timerStartTimeout)
		}
	})
	waitUntil(t, "the start-timeout to pass", func() (gone bool) {
		set.WithGraphLock(func() { gone = svc.timerPurpose != timerStartTimeout })
		return gone
	})
}

func TestStartTimeoutDoesNotGoOffInAStop(t *testing.T) {
	for _, phase := range []string{"dependents", "pre-stop-hook", "control-command"} {
		for _, restart := range []bool{false, true} {
			name := phase
			if restart {
				name += "/restart"
			}
			t.Run(name, func(t *testing.T) {
				set, _ := newTestSet()
				dir := t.TempDir()
				begun, goOn := filepath.Join(dir, "begun"), filepath.Join(dir, "go")
				hook := []string{"/bin/sh", "-c", ": > " + begun + "; until [ -e " + goOn + " ]; do sleep 0.02; done"}
				var release func()
				svc, log := recovering(t, set, func(s *ProcessService) {
					s.SetHookTimeout(time.Hour)
					switch phase {
					case "pre-stop-hook":
						s.SetPreStopHook(hook)
					case "control-command":
						hook[2] += "; kill -TERM $0"
						s.SetControlCommands(map[string][]string{"TERM": hook})
					}
				})
				if phase == "dependents" {
					app := addTestSvcs(t, set, "app")[0]
					app.Record().AddDep(svc, DepRegular)
					set.StartService(app)
					mustReachState(t, app, StateStarted)
					app.autoStop = false
					release = func() { stoppedNow(set, app); app.autoStop = true }
				} else {
					release = func() { os.WriteFile(goOn, nil, 0o600) }
				}
				if restart {
					if _, ok := set.RestartService(svc); !ok {
						t.Fatal("no restart")
					}
				} else {
					set.StopService(svc)
				}
				wantState(t, svc, StateStopping)
				if phase != "dependents" {
					waitUntil(t, "the hook to run", func() bool { _, err := os.Stat(begun); return err == nil })
				}
				startTimerGoesOff(t, set, svc)
				release()
				want := "up up TERM"
				if restart {
					want += " up"
					// Not only up: a stop of a start under way sends SIGINT,
					// which this process does not end on.
					mustReachState(t, svc, StateStarted)
				} else {
					mustReachState(t, svc, StateStopped)
				}
				b, _ := os.ReadFile(log)
				if got := strings.Join(strings.Fields(string(b)), " "); got != want {
					t.Errorf("%q, want %q", got, want)
				}
				if svc.Record().DidStartFail() {
					t.Error("the stop is taken for a failed start")
				}
			})
		}
	}
}

// A start that takes the stop back keeps the process, which has a
// start-timeout again: it never got ready, and nothing ended it.
func TestStartTimeoutAfterAStopTakenBack(t *testing.T) {
	set, _ := newTestSet()
	svc, _ := recovering(t, set, func(*ProcessService) {})
	app := addTestSvcs(t, set, "app")[0]
	app.Record().AddDep(svc, DepRegular)
	set.StartService(app)
	mustReachState(t, app, StateStarted)
	app.autoStop = false
	pid := lockedPID(set, svc)
	set.StopService(svc)
	wantState(t, svc, StateStopping)
	startTimerGoesOff(t, set, svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	if now := lockedPID(set, svc); now != pid {
		t.Fatalf("setup: process %d, then %d", pid, now)
	}
	set.WithGraphLock(func() {
		if svc.timerPurpose != timerStartTimeout {
			t.Error("the process that is not ready has no start-timeout")
		}
	})
	stoppedNow(set, app)
	app.autoStop = true
}

// The same with a bgprocess, whose recovery's launcher is still running. A
// start takes no such stop back: it comes after the stop, as in a restart.
func TestBGStartTimeoutDoesNotGoOffInAStop(t *testing.T) {
	for name, again := range map[string]func(*ServiceSet, Service){
		"restart": func(set *ServiceSet, s Service) { set.RestartService(s) },
		"start":   func(set *ServiceSet, s Service) { set.StopService(s); set.StartService(s) },
	} {
		t.Run(name, func(t *testing.T) { bgStartTimeoutInAStop(t, again) })
	}
}

func bgStartTimeoutInAStop(t *testing.T, again func(*ServiceSet, Service)) {
	set, _ := newTestSet()
	s, launches, pids, goOn := smoothBG(t, set, false)
	s.SetStartTimeout(time.Hour)
	app := addTestSvcs(t, set, "app")[0]
	app.Record().AddDep(s, DepRegular)
	set.StartService(app)
	mustReachState(t, app, StateStarted)
	t.Cleanup(func() {
		set.StopService(s)
		mustReachState(t, s, StateStopped)
	})
	killIfAlive(waitForDaemonPID(t, pids, 0, 10*time.Second))
	waitUntil(t, "the recovery's launcher", func() bool { return linesIn(launches) == 2 })
	app.autoStop = false
	again(set, s)
	wantState(t, s, StateStopping)
	set.WithGraphLock(func() {
		if s.timerPurpose == bgTimerStartTimeout {
			s.armTimer(0, bgTimerStartTimeout)
		}
	})
	waitUntil(t, "the start-timeout to pass", func() (gone bool) {
		set.WithGraphLock(func() { gone = s.timerPurpose != bgTimerStartTimeout })
		return gone
	})
	if s.Record().DidStartFail() {
		t.Error("the stop is taken for a failed start")
	}
	os.WriteFile(goOn, nil, 0o600)
	stoppedNow(set, app)
	app.autoStop = true
	waitUntil(t, "the restart", func() bool { return linesIn(launches) == 3 || s.State() == StateStopped })
	mustReachState(t, s, StateStarted)
}

// A watchdog that expires in a stop that waits for the dependents does not
// start the service again; with the stop taken back it does its work.
func TestWatchdogInAStopThatWaits(t *testing.T) {
	for _, back := range []bool{false, true} {
		t.Run(map[bool]string{false: "stop", true: "taken back"}[back], func(t *testing.T) {
			set, _ := newTestSet()
			log := filepath.Join(t.TempDir(), "log")
			svc := NewProcessService(set, "web")
			svc.SetCommand([]string{"/bin/sh", "-c", "echo up >> " + log + "; echo ready >&3; exec sleep 600"})
			svc.SetReadyNotification(3, "")
			svc.SetWatchdogTimeout(time.Hour)
			svc.SetAutoRestart(RestartAlways)
			svc.SetRestartDelay(0)
			svc.SetStopTimeout(10 * time.Second)
			set.AddService(svc)
			release := stopHeldByDependent(t, set, svc)
			t.Cleanup(func() {
				set.StopService(svc)
				mustReachState(t, svc, StateStopped)
			})
			pid := lockedPID(set, svc)
			var stop chan struct{}
			set.WithGraphLock(func() { stop = svc.watchdogStop })
			if stop == nil {
				t.Fatal("setup: no watchdog")
			}
			svc.fireWatchdogStop(stop)
			if back {
				set.StartService(svc)
			}
			release()
			if !back {
				mustReachState(t, svc, StateStopped)
				if n := linesIn(log); n != 1 {
					t.Errorf("%d launches of a service that was stopped", n)
				}
				return
			}
			waitUntil(t, "a new process in place of the one that hangs", func() bool {
				p := lockedPID(set, svc)
				return p > 0 && p != pid && svc.State() == StateStarted
			})
		})
	}
}

// The process of an on-demand service overruns start-timeout, is told to go,
// and says it is ready instead. The timer of the final kill was the one that
// its readiness cancelled: it stayed for as long as it liked.
func TestOnDemandReadyAfterItsStartTimeoutStillGoes(t *testing.T) {
	set, _ := newTestSet()
	sock := filepath.Join(t.TempDir(), "s")
	svc := newOnDemand(t, set, "late", sock, []string{"/bin/sh", "-c",
		`trap 'eval "echo ready >&$NOTIFY_FD"' INT; while :; do sleep 0.02; done`})
	svc.SetReadyNotification(-1, "NOTIFY_FD")
	svc.SetStartTimeout(500 * time.Millisecond)
	svc.SetStopTimeout(500 * time.Millisecond)
	pid := launchOnDemandFor(t, set, svc, sock)
	waitOnDemandProcessGone(t, svc, pid, sock, "ready only after its start-timeout")
	stopAndWait(t, set, svc)
}
