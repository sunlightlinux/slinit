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

// waitExited waits until svc stays started without its process.
func waitExited(t *testing.T, set *ServiceSet, svc Service) {
	t.Helper()
	waitUntil(t, "the service to be left without a process", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		switch s := svc.(type) {
		case *ProcessService:
			return s.exited != nil
		case *BGProcessService:
			return s.exited
		}
		return false
	})
	if st := svc.State(); st != StateStarted {
		t.Fatalf("state = %v, want STARTED", st)
	}
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	if svc.Record().runtimeMaxTimer != nil {
		t.Error("runtime-max-sec still runs for a service without a process")
	}
}

// exitedKinds are the two types that remain-after-exit is for.
var exitedKinds = []string{"process", "bgprocess"}

// newExited is a service of that type which stays started once its command,
// which writes "run" to log, has ended. Its reload-command writes "reload"
// and the $MAINPID it finds, its stop-command "stop" and the $TRIGGER_PATH.
func newExited(set *ServiceSet, kind, log string) Service {
	sh := func(script string) []string { return []string{"/bin/sh", "-c", script + " >> " + log} }
	run, reload, stop := sh("echo run"), sh("echo reload$MAINPID"), sh("echo stop$TRIGGER_PATH")
	var svc Service
	if kind == "process" {
		p := NewProcessService(set, "s")
		p.SetCommand(run)
		p.SetReloadCommand(reload)
		p.SetStopCommand(stop)
		svc = p
	} else {
		b := NewBGProcessService(set, "s")
		b.SetCommand(run)
		b.SetReloadCommand(reload)
		b.SetStopCommand(stop)
		svc = b
	}
	svc.Record().SetRemainAfterExit(true)
	set.AddService(svc)
	return svc
}

func wordsIn(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

// The process's clean end leaves the service started, restart = yes or
// not; the stop runs the stop-command and then the finish-command, and the
// next start runs the command again.
func TestRemainAfterExit(t *testing.T) {
	for _, restart := range []AutoRestartMode{RestartNever, RestartAlways} {
		t.Run(restart.String(), func(t *testing.T) {
			set, _ := newTestSet()
			log := filepath.Join(t.TempDir(), "log")
			svc := NewProcessService(set, "p")
			svc.SetCommand([]string{"/bin/sh", "-c", "echo run >> " + log})
			svc.SetStopCommand([]string{"/bin/sh", "-c", "echo stop-$EXIT_CODE-$EXIT_STATUS >> " + log})
			svc.SetFinishCommand([]string{"/bin/sh", "-c", "echo finish >> " + log})
			svc.SetAutoRestart(restart)
			svc.Record().SetRuntimeMax(time.Hour)
			svc.SetRemainAfterExit(true)
			set.AddService(svc)

			want := ""
			for range 2 {
				set.StartService(svc)
				waitExited(t, set, svc)
				if got := wordsIn(t, log); got != strings.TrimSpace(want+"run") {
					t.Fatalf("ran %q before the stop, want %q", got, strings.TrimSpace(want+"run"))
				}
				stopWithin(t, set, svc, 5*time.Second)
				want += "run stop-exited-0 finish "
				if got := wordsIn(t, log); got != strings.TrimSpace(want) {
					t.Fatalf("ran %q after the stop, want %q", got, strings.TrimSpace(want))
				}
			}
		})
	}
}

// A process that fails is not kept: the service ends as it does without
// the setting.
func TestRemainAfterExitFailure(t *testing.T) {
	set, _ := newTestSet()
	gate := filepath.Join(t.TempDir(), "gate")
	svc := NewProcessService(set, "p")
	svc.SetCommand([]string{"/bin/sh", "-c", "until [ -e " + gate + " ]; do sleep 0.02; done; exit 3"})
	svc.SetRemainAfterExit(true)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	mustReachState(t, svc, StateStopped)
	if st := svc.GetExitStatus(); st.WaitStatus.ExitStatus() != 3 {
		t.Errorf("exit status = %+v, want 3", st)
	}
}

// What the process leaves in the service's cgroup outlives it, and the stop
// ends it.
func TestRemainAfterExitStopEndsTheCgroup(t *testing.T) {
	worker := exec.Command("sleep", "60")
	set, svc, main, done, empty := cgroupWithWorker(t, worker, func(s *ProcessService) {
		s.SetCommand(trappingMain(t, filepath.Dir(s.command[1]), "TERM:exit 0"))
		s.SetExitType(ExitTypeMain)
		s.SetRemainAfterExit(true)
		s.Flags.KillAllOnStop = true
	})
	if err := syscall.Kill(main, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitExited(t, set, svc)
	select {
	case ws := <-done:
		t.Fatalf("the process left in the cgroup ended with %v before the stop", ws)
	default:
	}
	set.StopService(svc)
	select {
	case ws := <-done:
		if ws.Signal() != syscall.SIGTERM {
			t.Errorf("it ended with %v, want SIGTERM", ws.Signal())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stop did not signal the process left in the cgroup")
	}
	if st := svc.State(); st != StateStopping {
		t.Errorf("state = %v before the cgroup is empty, want STOPPING", st)
	}
	empty()
	mustReachState(t, svc, StateStopped)
}

// rc-local.service: a launcher with no daemon to follow. Refused without
// the setting, as before.
func TestRemainAfterExitForkingWithoutDaemon(t *testing.T) {
	set, _ := newTestSet()
	log := filepath.Join(t.TempDir(), "log")
	svc := NewBGProcessService(set, "b")
	svc.SetCommand([]string{"/bin/sh", "-c", "echo run >> " + log})
	svc.SetStopCommand([]string{"/bin/sh", "-c", "echo stop >> " + log})
	svc.SetFinishCommand([]string{"/bin/sh", "-c", "echo finish >> " + log})
	svc.SetRemainAfterExit(true)
	set.AddService(svc)
	set.StartService(svc)
	waitExited(t, set, svc)
	stopWithin(t, set, svc, 5*time.Second)
	waitUntil(t, "the finish-command", func() bool { return wordsIn(t, log) == "run stop finish" })

	// A launcher that fails fails the start.
	bad := NewBGProcessService(set, "bad")
	bad.SetCommand([]string{"/bin/false"})
	bad.SetRemainAfterExit(true)
	set.AddService(bad)
	set.StartService(bad)
	waitUntil(t, "the failed start", func() bool { return bad.State() == StateStopped && bad.Record().DidStartFail() })
}

// The daemon's end leaves the service started, unless it is to be
// restarted: slinit cannot tell a failed end from a clean one.
func TestRemainAfterExitForkingDaemonEnds(t *testing.T) {
	set, _ := newTestSet()
	pidFile := filepath.Join(t.TempDir(), "pid")
	svc := NewBGProcessService(set, "b")
	svc.SetCommand(bgTestDaemonScript(pidFile, 60))
	svc.SetPIDFile(pidFile)
	svc.SetRemainAfterExit(true)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	killIfAlive(svc.PID())
	waitExited(t, set, svc)
	stopWithin(t, set, svc, 5*time.Second)
}

// The stop of a bgprocess service ends what is left in its cgroup, by
// force after the stop-timeout.
func TestRemainAfterExitForkingStopEndsTheCgroup(t *testing.T) {
	for _, tc := range []struct {
		name string
		term syscall.Signal
		want syscall.Signal
	}{{"stop signal", 0, syscall.SIGTERM}, {"stop-timeout", syscall.SIGCONT, syscall.SIGKILL}} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			cg := filepath.Join(t.TempDir(), "cg")
			if err := os.Mkdir(cg, 0o755); err != nil {
				t.Fatal(err)
			}
			worker := exec.Command("sleep", "60")
			if err := worker.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = worker.Process.Kill() })
			for name, v := range map[string]string{"cgroup.events": "populated 1\n",
				"cgroup.procs": strconv.Itoa(worker.Process.Pid) + "\n"} {
				if err := os.WriteFile(filepath.Join(cg, name), []byte(v), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			svc := NewBGProcessService(set, "b")
			svc.SetCommand([]string{"/bin/true"})
			svc.SetRemainAfterExit(true)
			svc.SetTermSignal(tc.term)
			svc.SetStopTimeout(300 * time.Millisecond)
			set.AddService(svc)
			set.StartService(svc)
			waitExited(t, set, svc)
			runsIn(svc.Record(), cg)

			set.StopService(svc)
			_ = worker.Wait()
			if ws := worker.ProcessState.Sys().(syscall.WaitStatus); ws.Signal() != tc.want {
				t.Errorf("ended with %v, want %v", ws.Signal(), tc.want)
			}
			if st := svc.State(); st != StateStopping {
				t.Errorf("state = %v before the cgroup is empty, want STOPPING", st)
			}
			if err := os.WriteFile(filepath.Join(cg, "cgroup.events"), []byte("populated 0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			mustReachState(t, svc, StateStopped)
		})
	}
}

// A start that takes back a stop still waiting for a dependent keeps the run
// whose process has ended: nothing is spawned, so confirm-spawn asks nothing;
// the milestones are not started again; and the run is still told what
// started it.
func TestRemainAfterExitStopTakenBack(t *testing.T) {
	for _, kind := range exitedKinds {
		t.Run(kind, func(t *testing.T) {
			set, _ := newTestSet()
			log := filepath.Join(t.TempDir(), "log")
			svc := newExited(set, kind, log)
			stone := addTestSvcs(t, set, "stone")[0]
			svc.Record().AddDep(stone, DepMilestone)
			set.StartOnPath(svc, "/x", func() {})
			waitExited(t, set, svc)
			set.StopService(stone)
			mustReachState(t, stone, StateStopped)

			release := stopHeldByDependent(t, set, svc)
			asked := 0
			set.WithGraphLock(func() {
				set.OnConfirmSpawn = func(name string) bool {
					if name == "s" {
						asked++
					}
					return name != "s"
				}
			})
			set.StartService(svc)
			if st := svc.State(); st != StateStarted || asked != 0 {
				t.Errorf("state = %v, asked %d times; want STARTED, not asked", st, asked)
			}
			if st := stone.State(); st != StateStopped {
				t.Errorf("the milestone is %v, want STOPPED as before", st)
			}
			release()
			stopWithin(t, set, svc, 5*time.Second)
			if got := wordsIn(t, log); got != "run stop/x" {
				t.Errorf("ran %q, want %q", got, "run stop/x")
			}
		})
	}
}

// The reload-command runs while the service is up without its process, with
// no $MAINPID, as systemd's ExecReload= does in "active (exited)". It is the
// reload, though a reload-signal has nobody to go to.
func TestRemainAfterExitReload(t *testing.T) {
	for _, kind := range exitedKinds {
		t.Run(kind, func(t *testing.T) {
			set, _ := newTestSet()
			log := filepath.Join(t.TempDir(), "log")
			svc := newExited(set, kind, log)
			set.StartService(svc)
			waitExited(t, set, svc)
			if out, err := set.ReloadSignal(svc); out != ReloadDone || err != nil {
				t.Errorf("reload = %v, %v; want it done", out, err)
			}
			set.WithGraphLock(func() { svc.Record().SetReloadSignal(syscall.SIGHUP) })
			if out, err := set.ReloadSignal(svc); out != ReloadDone || err != nil {
				t.Errorf("reload with a signal = %v, %v; want it done", out, err)
			}
			if got := wordsIn(t, log); got != "run reload reload" {
				t.Errorf("ran %q, want %q", got, "run reload reload")
			}
			stopWithin(t, set, svc, 5*time.Second)
			if out, _ := set.ReloadSignal(svc); out != ReloadNoPID {
				t.Errorf("reload once stopped = %v, want none", out)
			}
		})
	}
}

// A stop that comes while the end of the process is being handled, after it
// was found that the service is to stay started, ends what the process left
// as any stop does: also what ignores the stop signal.
func TestRemainAfterExitStopAsTheProcessEnds(t *testing.T) {
	worker := exec.Command("/bin/sh", "-c", "trap '' TERM; echo; while :; do sleep 0.05; done")
	ready, err := worker.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	watchdog := make(chan struct{})
	set, svc, main, done, empty := cgroupWithWorker(t, worker, func(s *ProcessService) {
		s.SetCommand(trappingMain(t, filepath.Dir(s.command[1]), "TERM:exit 0"))
		s.SetExitType(ExitTypeMain)
		s.SetRemainAfterExit(true)
		s.Flags.KillAllOnStop = true
		s.inittabID, s.inittabLine = "t1", "tty1"
		s.services.OnUtmpClear = func(string, string) {}
	})
	if _, err := ready.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	set.WithGraphLock(func() { svc.watchdogStop = watchdog })

	// handleChildExit closes watchdogStop in its first turn under the lock;
	// between that and the second it queues the utmp record.
	set.utmpQ.mu.Lock()
	_ = syscall.Kill(main, syscall.SIGTERM)
	<-watchdog
	set.StopService(svc)
	st := svc.State()
	set.utmpQ.mu.Unlock()
	if st != StateStopping {
		t.Fatalf("state = %v within the stop, want STOPPING", st)
	}
	select {
	case ws := <-done:
		if ws.Signal() != syscall.SIGKILL {
			t.Errorf("the process left in the cgroup ended with %v, want SIGKILL", ws)
		}
	case <-time.After(10 * time.Second):
		t.Errorf("the service is %v, and the process left in its cgroup is alive", svc.State())
	}
	empty()
	mustReachState(t, svc, StateStopped)
}

// waitGone waits for the end of the process of a service that remains, also
// while its stop waits.
func waitGone(t *testing.T, set *ServiceSet, svc Service) {
	t.Helper()
	waitUnder(t, set, "the end of the process", svc.Record().hasExited)
}

// newExitedAfter is newExited with a process that ends once gate is there.
func newExitedAfter(set *ServiceSet, kind, log, gate string) Service {
	svc := newExited(set, kind, log)
	work := "until [ -e " + gate + " ]; do sleep 0.02; done"
	switch s := svc.(type) {
	case *ProcessService:
		s.SetCommand([]string{"/bin/sh", "-c", "echo run >> " + log + "; " + work})
	case *BGProcessService:
		s.SetCommand([]string{"/bin/sh", "-c", "echo run >> " + log + "; (" + work + ") & echo $! > " + gate + ".pid"})
		s.SetPIDFile(gate + ".pid")
	}
	return svc
}

// A process that ends while the stop of its service still waits for a
// dependent leaves the stop its stop-command to run, as systemd does in
// "active (exited)"; and a start that takes the stop back finds the run it
// had.
func TestRemainAfterExitWhileTheStopWaits(t *testing.T) {
	for _, kind := range exitedKinds {
		for _, back := range []bool{false, true} {
			t.Run(kind+map[bool]string{true: ", taken back"}[back], func(t *testing.T) {
				set, _ := newTestSet()
				dir := t.TempDir()
				log, gate := filepath.Join(dir, "log"), filepath.Join(dir, "gate")
				svc := newExitedAfter(set, kind, log, gate)
				release := stopHeldByDependent(t, set, svc)
				if err := os.WriteFile(gate, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				waitGone(t, set, svc)
				wantState(t, svc, StateStopping)
				if back {
					set.StartService(svc)
					wantState(t, svc, StateStarted)
				}
				release()
				stopWithin(t, set, svc, 10*time.Second)
				if got := wordsIn(t, log); got != "run stop" {
					t.Errorf("ran %q, want %q", got, "run stop")
				}
			})
		}
	}
}

// What such a process left in the cgroup lives until the dependent is down,
// and gets the stop signal then.
func TestRemainAfterExitWhileTheStopWaitsCgroup(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(strconv.FormatBool(all), func(t *testing.T) {
			worker := exec.Command("sleep", "60")
			set, svc, main, done, empty := cgroupWithWorker(t, worker, func(s *ProcessService) {
				s.SetCommand(trappingMain(t, filepath.Dir(s.command[1]), "TERM:exit 0"))
				s.SetExitType(ExitTypeMain)
				s.SetRemainAfterExit(true)
				s.Flags.KillAllOnStop = all
			})
			release := stopHeldByDependent(t, set, svc)
			_ = syscall.Kill(main, syscall.SIGTERM)
			waitGone(t, set, svc)
			release()
			select {
			case ws := <-done:
				if ws.Signal() != syscall.SIGTERM {
					t.Errorf("it ended with %v, want SIGTERM", ws.Signal())
				}
			case <-time.After(10 * time.Second):
				t.Errorf("it is alive, the service %v", svc.State())
			}
			empty()
			mustReachState(t, svc, StateStopped)
		})
	}
}

// A timer or a watched path that finds the service on its way down, its
// process gone, gets its run, once the stop has ended.
func TestRemainAfterExitNewRunWhileStopping(t *testing.T) {
	spec, err := ParseCalendar("daily")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range exitedKinds {
		for name, tc := range map[string]struct {
			fire func(*ServiceSet, Service) bool
			want string
		}{
			"timer": {(*ServiceSet).calendarFire, "run stop run stop"},
			"path": {func(set *ServiceSet, svc Service) bool {
				set.StartOnPath(svc, "/y", func() {})
				return true
			}, "run stop run stop/y"},
		} {
			t.Run(kind+", "+name, func(t *testing.T) {
				set, _ := newTestSet()
				log := filepath.Join(t.TempDir(), "log")
				svc := newExited(set, kind, log)
				set.WithGraphLock(func() { svc.Record().startOnCalendar = spec })
				set.StartService(svc)
				waitExited(t, set, svc)
				release := stopHeldByDependent(t, set, svc)
				if !tc.fire(set, svc) {
					t.Fatal("not taken")
				}
				release()
				waitUntil(t, "the new run", func() bool { return wordsIn(t, log) == "run stop run" })
				waitExited(t, set, svc)
				stopWithin(t, set, svc, 5*time.Second)
				if got := wordsIn(t, log); got != tc.want {
					t.Errorf("ran %q, want %q", got, tc.want)
				}
			})
		}
	}
}

// With reload-notify nobody is left to report the end of the reload: that of
// the command is it, and the reload-post-command follows.
func TestRemainAfterExitReloadNotify(t *testing.T) {
	for _, kind := range exitedKinds {
		t.Run(kind, func(t *testing.T) {
			set, _ := newTestSet()
			log := filepath.Join(t.TempDir(), "log")
			svc := newExited(set, kind, log)
			svc.(interface{ SetReloadPostCommand([]string) }).SetReloadPostCommand([]string{"/bin/sh", "-c", "echo post >> " + log})
			svc.Record().SetReloadNotify(true)
			set.StartService(svc)
			waitExited(t, set, svc)
			if out, err := set.ReloadSignal(svc); out != ReloadDone || err != nil {
				t.Errorf("reload = %v, %v; want it done", out, err)
			}
			if st := svc.Record().ReloadState(); st != "done" {
				t.Errorf("ReloadState = %q, want done", st)
			}
			if got := wordsIn(t, log); got != "run reload post" {
				t.Errorf("ran %q, want %q", got, "run reload post")
			}
			stopWithin(t, set, svc, 5*time.Second)
		})
	}
}

// `slinitctl signal` reaches what the process left in the cgroup, but not
// for the main process alone, nor does a reload-signal.
func TestRemainAfterExitSignal(t *testing.T) {
	for _, kind := range exitedKinds {
		t.Run(kind, func(t *testing.T) {
			set, _ := newTestSet()
			cg := filepath.Join(t.TempDir(), "cg")
			if err := os.Mkdir(cg, 0o755); err != nil {
				t.Fatal(err)
			}
			worker := exec.Command("sleep", "60")
			if err := worker.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = worker.Process.Kill() })
			put := func(name, v string) {
				if err := os.WriteFile(filepath.Join(cg, name), []byte(v), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			put("cgroup.events", "populated 1\n")
			put("cgroup.procs", strconv.Itoa(worker.Process.Pid)+"\n")
			svc := newExited(set, kind, filepath.Join(t.TempDir(), "log"))
			set.StartService(svc)
			waitExited(t, set, svc)
			runsIn(svc.Record(), cg)

			set.WithGraphLock(func() { svc.Record().SetReloadSignal(syscall.SIGKILL) })
			if out, err := set.ReloadSignal(svc); out != ReloadDone || err != nil {
				t.Errorf("reload = %v, %v; want it done", out, err)
			}
			svc.(interface{ SetReloadCommand([]string) }).SetReloadCommand(nil)
			if out, err := set.ReloadSignal(svc); out != ReloadNoPID {
				t.Errorf("reload by the signal alone = %v, %v; want no process found", out, err)
			}
			if has, _ := set.SignalServiceMain(svc, syscall.SIGKILL); has {
				t.Error("a main process was found")
			}
			if has, err := set.SignalService(svc, syscall.SIGUSR1); !has || err != nil {
				t.Errorf("signal = %v, %v; want it sent", has, err)
				_ = worker.Process.Kill()
			}
			_ = worker.Wait()
			if ws := worker.ProcessState.Sys().(syscall.WaitStatus); ws.Signal() != syscall.SIGUSR1 {
				t.Errorf("ended with %v, want SIGUSR1", ws.Signal())
			}
			put("cgroup.events", "populated 0\n")
			if has, _ := set.SignalService(svc, syscall.SIGUSR1); has {
				t.Error("a process was found in an empty cgroup")
			}
			stopWithin(t, set, svc, 5*time.Second)
		})
	}
}

// The end of the process is past when a dependency takes the service down:
// restart = on-success and restart-force-exit-status do not act on it.
func TestRemainAfterExitDependencyDies(t *testing.T) {
	for name, setup := range map[string]func(*ProcessService){
		"on-success": func(s *ProcessService) { s.SetAutoRestart(RestartOnSuccess) },
		"forced":     func(s *ProcessService) { s.SetRestartForceExitCodes([]int{0}) },
	} {
		t.Run(name, func(t *testing.T) {
			set, _ := newTestSet()
			log := filepath.Join(t.TempDir(), "log")
			svc := newExited(set, "process", log).(*ProcessService)
			setup(svc)
			dep := NewProcessService(set, "dep")
			dep.SetCommand([]string{"/bin/sleep", "60"})
			set.AddService(dep)
			svc.AddDep(dep, DepRegular)
			set.StartService(svc)
			waitExited(t, set, svc)
			_ = syscall.Kill(dep.PID(), syscall.SIGKILL)
			waitUnder(t, set, "the stop", func() bool { return !svc.hasExited() && svc.State() != StateStopping })
			set.WithGraphLock(func() {
				if svc.State() != StateStopped || svc.restartPending || svc.desired.Load() != StateStopped {
					t.Errorf("state %v, restart pending %v, desired %v; want it left STOPPED",
						svc.State(), svc.restartPending, svc.desired.Load())
				}
			})
			set.StopService(svc)
			set.StopService(dep)
			mustReachState(t, svc, StateStopped)
			mustReachState(t, dep, StateStopped)
		})
	}
}

// The same with a start that has taken the stop back and waits for its turn:
// it finds the run it had.
func TestRemainAfterExitWhileTheStartWaits(t *testing.T) {
	for _, kind := range exitedKinds {
		for name, hold := range map[string]func(*testing.T, *ServiceSet, Service) (release func()){
			"start slot": func(t *testing.T, set *ServiceSet, _ Service) func() {
				set.SetStartLimiter(1, time.Hour)
				slow := addTestSvcs(t, set, "slow")[0]
				slow.autoStart = false
				set.StartService(slow)
				wantState(t, slow, StateStarting)
				return func() { startedNow(set, slow) }
			},
			"console": func(_ *testing.T, set *ServiceSet, svc Service) func() {
				set.WithGraphLock(func() {
					svc.Record().Flags.StartsOnConsole = true
					set.consoleHeld = true
				})
				return func() {
					set.WithGraphLock(func() {
						set.consoleHeld = false
						set.PullConsoleQueue()
						set.processQueuesLocked()
					})
				}
			},
		} {
			for _, tc := range []struct {
				name string
				code int
				stop bool // instead of the start's turn
				want string
			}{
				{"", 0, false, "run stop"},
				{", stopped", 0, true, "run stop"},
				{", failed", 3, false, "run run"},
				{", failed, stopped", 3, true, "run"},
			} {
				if tc.code != 0 && kind == "bgprocess" {
					continue // how a daemon ends is not known
				}
				t.Run(kind+", "+name+tc.name, func(t *testing.T) {
					set, _ := newTestSet()
					dir := t.TempDir()
					log, gate := filepath.Join(dir, "log"), filepath.Join(dir, "gate")
					svc := newExitedAfter(set, kind, log, gate)
					if p, ok := svc.(*ProcessService); ok {
						p.command[2] += "; exit " + strconv.Itoa(tc.code)
					}
					noProcess := func() bool { return svc.PID() <= 0 }
					release := stopHeldByDependent(t, set, svc)
					grant := hold(t, set, svc)
					set.StartService(svc)
					wantState(t, svc, StateStarting)
					if err := os.WriteFile(gate, nil, 0o644); err != nil {
						t.Fatal(err)
					}
					waitUnder(t, set, "the end of the process", noProcess)
					wantState(t, svc, StateStarting)
					switch {
					case tc.stop:
						set.StopService(svc)
						defer grant()
					case tc.code != 0:
						grant()
						waitUntil(t, "the second run", func() bool { return linesIn(log) == 2 })
						waitUnder(t, set, "its end", noProcess)
					default:
						grant()
						mustReachState(t, svc, StateStarted)
					}
					release()
					stopWithin(t, set, svc, 10*time.Second)
					if got := wordsIn(t, log); got != tc.want {
						t.Errorf("ran %q, want %q", got, tc.want)
					}
				})
			}
		}
	}
}

// Where the end of a process is that of a run which stays up: not of a start
// that never came up, nor one a stop has asked for.
func TestUpLocked(t *testing.T) {
	set, _ := newTestSet()
	sr := newExited(set, "process", "/dev/null").Record()
	for _, tc := range []struct {
		state                           ServiceState
		deps, slot, console, up, issued bool
		want                            bool
	}{
		{state: StateStarted, up: true, want: true},
		{state: StateStopping, deps: true, up: true, want: true},
		{state: StateStopping, deps: true, want: false},
		{state: StateStopping, deps: true, up: true, issued: true, want: false},
		{state: StateStopping, up: true, want: false},
		{state: StateStarting, deps: true, up: true, want: true},
		{state: StateStarting, slot: true, up: true, want: true},
		{state: StateStarting, console: true, up: true, want: true},
		{state: StateStarting, slot: true, want: false},
		{state: StateStarting, deps: true, up: true, issued: true, want: false},
		{state: StateStarting, up: true, want: false},
	} {
		set.WithGraphLock(func() {
			sr.state.Store(tc.state)
			sr.waitingForDeps, sr.waitingForStartSlot, sr.waitingForConsole, sr.runUp = tc.deps, tc.slot, tc.console, tc.up
			if got := sr.upLocked(tc.issued); got != tc.want {
				t.Errorf("%+v: got %v", tc, got)
			}
			sr.state.Store(StateStopped)
			sr.waitingForDeps, sr.waitingForStartSlot, sr.waitingForConsole, sr.runUp = false, false, false, false
		})
	}
}

// A process that ends cleanly on its reload-signal can report no end of the
// reload: its own is it.
func TestRemainAfterExitReloadNotifyExits(t *testing.T) {
	for _, kind := range exitedKinds {
		t.Run(kind, func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			log := filepath.Join(dir, "log")
			svc := newExited(set, kind, log)
			main := trappingMain(t, dir, "HUP:exit 0")
			switch s := svc.(type) {
			case *ProcessService:
				s.SetCommand(main)
			case *BGProcessService:
				s.SetCommand([]string{"/bin/sh", "-c", "setsid " + strings.Join(main, " ") + " &"})
				s.SetPIDFile(filepath.Join(dir, "main.pid"))
			}
			svc.(interface{ SetReloadCommand([]string) }).SetReloadCommand(nil)
			svc.(interface{ SetReloadPostCommand([]string) }).SetReloadPostCommand([]string{"/bin/sh", "-c", "echo post >> " + log})
			svc.Record().SetReloadNotify(true)
			svc.Record().SetReloadSignal(syscall.SIGHUP)
			set.StartService(svc)
			pid := waitPIDFile(t, filepath.Join(dir, "main.pid"))
			t.Cleanup(func() { killIfAlive(pid) })
			mustReachState(t, svc, StateStarted)
			if out, err := set.ReloadSignal(svc); out != ReloadDone || err != nil {
				t.Fatalf("reload = %v, %v; want it done", out, err)
			}
			waitExited(t, set, svc)
			if st := svc.Record().ReloadState(); st != "done" {
				t.Errorf("ReloadState = %q, want done", st)
			}
			waitUntil(t, "the reload-post-command", func() bool { return wordsIn(t, log) == "post" })
			stopWithin(t, set, svc, 5*time.Second)
		})
	}
}

// A reload-command that ends the process: its end and that of the process both
// end the reload, and one of them runs the reload-post-command. Which comes
// first is chance, so this is done a number of times.
func TestRemainAfterExitReloadCommandEndsProcess(t *testing.T) {
	for _, kind := range exitedKinds {
		t.Run(kind, func(t *testing.T) {
			type run struct {
				set *ServiceSet
				svc Service
				log string
			}
			var runs []run
			for i := 0; i < 60; i++ {
				set, _ := newTestSet()
				dir := t.TempDir()
				r := run{set, newExitedAfter(set, kind, filepath.Join(dir, "log"), filepath.Join(dir, "gate")), filepath.Join(dir, "log")}
				r.svc.(interface{ SetReloadCommand([]string) }).SetReloadCommand([]string{"/bin/sh", "-c", "kill $MAINPID"})
				r.svc.(interface{ SetReloadPostCommand([]string) }).SetReloadPostCommand([]string{"/bin/sh", "-c", "echo post >> " + r.log})
				r.svc.Record().SetReloadNotify(true)
				r.svc.Record().SetSuccessExitStatus(nil, []syscall.Signal{syscall.SIGTERM})
				set.StartService(r.svc)
				mustReachState(t, r.svc, StateStarted)
				if out, err := set.ReloadSignal(r.svc); out != ReloadDone || err != nil {
					t.Fatalf("reload = %v, %v; want it done", out, err)
				}
				runs = append(runs, r)
			}
			twice := 0
			for _, r := range runs {
				waitExited(t, r.set, r.svc)
				waitUntil(t, "the reload-post-command", func() bool { return strings.Contains(wordsIn(t, r.log), "post") })
				if st := r.svc.Record().ReloadState(); st != "done" {
					t.Errorf("ReloadState = %q, want done", st)
				}
			}
			for _, r := range runs {
				stopWithin(t, r.set, r.svc, 5*time.Second)
				if strings.Count(wordsIn(t, r.log), "post") != 1 {
					twice++
				}
			}
			if twice > 0 {
				t.Errorf("the reload-post-command ran twice in %d of %d reloads", twice, len(runs))
			}
		})
	}
}
