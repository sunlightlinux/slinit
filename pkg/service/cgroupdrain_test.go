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

// drainFixture is a started service with exit-type = cgroup whose main
// process has exited while one other process, worker, is in its cgroup: a
// directory with files standing in for the kernel's. emptied makes the
// cgroup read as empty once the worker is gone.
func drainFixture(t *testing.T, setup func(*ProcessService)) (set *ServiceSet, svc *ProcessService, worker *exec.Cmd, workerDone chan syscall.WaitStatus, empty func()) {
	t.Helper()
	worker = exec.Command("sleep", "60")
	set, svc, main, workerDone, empty := cgroupWithWorker(t, worker, setup)
	killIfAlive(main)
	waitUntil(t, "the exit of the main process to be seen", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return svc.pid == 0 && svc.state.Load() == StateStarted
	})
	return set, svc, worker, workerDone, empty
}

// cgroupWithWorker is drainFixture before the main process, main, exits.
func cgroupWithWorker(t *testing.T, worker *exec.Cmd, setup func(*ProcessService)) (set *ServiceSet, svc *ProcessService, main int, workerDone chan syscall.WaitStatus, empty func()) {
	t.Helper()
	set, _ = newTestSet()
	dir := t.TempDir()
	cg := filepath.Join(dir, "cg")
	if err := os.Mkdir(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, v string) {
		tmp := filepath.Join(dir, name+".tmp")
		if err := os.WriteFile(tmp, []byte(v), 0o644); err != nil {
			t.Error(err)
			return
		}
		if err := os.Rename(tmp, filepath.Join(cg, name)); err != nil {
			t.Error(err)
		}
	}
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	workerDone = make(chan syscall.WaitStatus, 1)
	go func() {
		_ = worker.Wait()
		workerDone <- worker.ProcessState.Sys().(syscall.WaitStatus)
	}()
	t.Cleanup(func() { _ = worker.Process.Kill() })
	write("cgroup.events", "populated 1\nfrozen 0\n")
	write("cgroup.procs", strconv.Itoa(worker.Process.Pid)+"\n")

	svc = NewProcessService(set, "p")
	svc.SetCommand(trappingMain(t, dir))
	svc.SetExitType(ExitTypeCgroup)
	if setup != nil {
		setup(svc)
	}
	main = startStopTest(t, set, svc, dir)
	runsIn(svc.Record(), cg)
	return set, svc, main, workerDone, func() { write("cgroup.events", "populated 0\nfrozen 0\n") }
}

// exit-type = cgroup keeps a service up on the processes its main one left
// in the cgroup. Its stop ends them, and waits for them.
func TestStopOfADrainingServiceSignalsItsCgroup(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*ProcessService)
		want  syscall.Signal
	}{
		{"default", nil, syscall.SIGTERM},
		{"term-signal", func(s *ProcessService) { s.SetTermSignal(syscall.SIGUSR1) }, syscall.SIGUSR1},
		{"mixed", func(s *ProcessService) { s.Record().SetKillMode(KillModeMixed) }, syscall.SIGKILL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, svc, _, done, empty := drainFixture(t, tc.setup)
			set.StopService(svc)
			select {
			case ws := <-done:
				if ws.Signal() != tc.want {
					t.Errorf("the process left in the cgroup ended with %v, want %v", ws.Signal(), tc.want)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("the stop (state %v) did not signal the process left in the cgroup", svc.State())
			}
			if st := svc.State(); st != StateStopping {
				t.Errorf("state = %v before the cgroup is empty, want STOPPING", st)
			}
			empty()
			if got := waitState(t, svc, StateStopped, 5*time.Second); got != StateStopped {
				t.Errorf("state = %v with the cgroup empty, want STOPPED", got)
			}
		})
	}
}

// What ignores the stop signal is killed after the stop-timeout.
func TestStopOfADrainingServiceEscalates(t *testing.T) {
	set, svc, worker, done, empty := drainFixture(t, func(s *ProcessService) {
		s.SetStopTimeout(100 * time.Millisecond)
		s.SetTermSignal(syscall.SIGCONT) // nothing to a sleep
	})
	set.StopService(svc)
	select {
	case ws := <-done:
		if ws.Signal() != syscall.SIGKILL {
			t.Errorf("ended with %v, want SIGKILL", ws.Signal())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("process %d outlived the stop-timeout (state %v)", worker.Process.Pid, svc.State())
	}
	empty()
	mustReachState(t, svc, StateStopped)
}

// A kill-mode that spares the cgroup leaves nothing to wait for, and the
// wait for the old run's processes is over with it: their end, later, is
// not the end of a run started since.
func TestDrainOfAnEarlierRunDoesNotStopTheNextOne(t *testing.T) {
	set, svc, _, _, empty := drainFixture(t, func(s *ProcessService) {
		s.Record().SetKillMode(KillModeProcess)
	})
	set.queueMu.Lock()
	svc.Record().SetCgroupPath("")
	set.queueMu.Unlock()
	old := svc.drain
	stopWithin(t, set, svc, 5*time.Second)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	pid := svc.PID()
	if pid <= 0 {
		t.Fatal("no process in the second run")
	}
	empty()
	if !svc.drainStep(old) { // the look its goroutine takes
		t.Error("the first run's wait goes on")
	}
	if svc.State() != StateStarted || svc.PID() != pid {
		t.Errorf("state %v, pid %d: the second run (pid %d) was stopped by the first one's exit",
			svc.State(), svc.PID(), pid)
	}
}

// So is what the main process leaves behind when it ends on the stop: it
// gets the stop signal, once, and then the final kill.
func TestStopEscalatesForWhatTheMainProcessLeft(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode KillMode
		term bool // it gets SIGTERM first
	}{
		{"default", KillModeDefault, true},
		{"control-group", KillModeControlGroup, true},
		{"mixed", KillModeMixed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ready, got := filepath.Join(dir, "ready"), filepath.Join(dir, "got")
			worker := exec.Command("/bin/sh", "-c", "trap 'echo >> "+got+"' TERM; echo > "+ready+"; while :; do sleep 0.05; done")
			set, svc, _, done, empty := cgroupWithWorker(t, worker, func(s *ProcessService) {
				s.SetStopTimeout(500 * time.Millisecond)
				s.Record().SetKillMode(tc.mode)
			})
			waitUntil(t, "the worker's trap", fileExists(ready))
			set.StopService(svc)
			select {
			case ws := <-done:
				if ws.Signal() != syscall.SIGKILL {
					t.Errorf("ended with %v, want SIGKILL", ws.Signal())
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("it outlived the stop-timeout (state %v)", svc.State())
			}
			want := 0
			if tc.term {
				want = 1
			}
			if b, _ := os.ReadFile(got); len(b) != want {
				t.Errorf("%d stop signals, want %d", len(b), want)
			}
			empty()
			mustReachState(t, svc, StateStopped)
		})
	}
}

// The shutdown's last kill does not leave it to the stop-timeout.
func TestFinalKillEndsADrainingService(t *testing.T) {
	set, svc, _, done, empty := drainFixture(t, func(s *ProcessService) {
		s.SetStopTimeout(time.Hour)
		s.SetTermSignal(syscall.SIGCONT) // nothing to a sleep
	})
	set.StopAllServices(ShutdownPoweroff)
	mustReachState(t, svc, StateStopping)
	set.KillActiveServices()
	select {
	case ws := <-done:
		if ws.Signal() != syscall.SIGKILL {
			t.Errorf("ended with %v, want SIGKILL", ws.Signal())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the process left in the cgroup was not killed (state %v)", svc.State())
	}
	empty()
	mustReachState(t, svc, StateStopped)
}

// A stop-command that ends the main process and then cleans up is in the
// cgroup too. It is let finish; what is left after it gets the signal.
func TestStopCommandFinishesBeforeTheDrainSignals(t *testing.T) {
	dir := t.TempDir()
	file := func(name string) string { return filepath.Join(dir, name) }
	set, svc, main, done, empty := cgroupWithWorker(t, exec.Command("sleep", "60"), func(s *ProcessService) {
		s.SetStopCommand([]string{"/bin/sh", "-c", "cd " + dir + "; echo $$ > pid.tmp; mv pid.tmp pid\n" +
			"while [ ! -e go ]; do sleep 0.02; done; kill -KILL $(cat main)\n" +
			"while [ ! -e finish ]; do sleep 0.02; done; echo > cleaned"})
	})
	if err := os.WriteFile(file("main"), []byte(strconv.Itoa(main)), 0o644); err != nil {
		t.Fatal(err)
	}
	set.StopService(svc)
	waitUntil(t, "the stop-command", fileExists(file("pid")))
	pid, err := os.ReadFile(file("pid"))
	if err != nil {
		t.Fatal(err)
	}
	procs, err := os.OpenFile(filepath.Join(svc.OwnCgroupPath(), "cgroup.procs"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = procs.Write(pid)
	if cerr := procs.Close(); err != nil || cerr != nil {
		t.Fatal(err, cerr)
	}
	if err := os.WriteFile(file("go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var d *cgroupDrain
	waitUntil(t, "the wait for the cgroup", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		d = svc.drain
		return d != nil
	})
	svc.drainStep(d) // one look while the stop-command runs
	select {
	case ws := <-done:
		t.Errorf("the cgroup got %v while the stop-command was running", ws.Signal())
	default:
	}
	if err := os.WriteFile(file("finish"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the end of the stop-command", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return svc.stopPID == 0
	})
	if !fileExists(file("cleaned"))() {
		t.Error("the stop-command was killed before it had cleaned up")
	}
	select {
	case ws := <-done:
		if ws.Signal() != syscall.SIGTERM {
			t.Errorf("the process left in the cgroup ended with %v, want SIGTERM", ws.Signal())
		}
	case <-time.After(10 * time.Second):
		t.Error("the process left in the cgroup was not signalled after the stop-command")
	}
	empty()
	mustReachState(t, svc, StateStopped)
}

// The finish-command (systemd's ExecStopPost=) follows the service, not
// its main process: it waits for the cgroup to empty, and is run too by a
// stop that leaves the processes there alone.
func TestFinishCommandWaitsForTheDrain(t *testing.T) {
	for _, spared := range []bool{false, true} {
		t.Run("spared="+strconv.FormatBool(spared), func(t *testing.T) {
			ran := filepath.Join(t.TempDir(), "ran")
			set, svc, worker, _, empty := drainFixture(t, func(s *ProcessService) {
				s.SetFinishCommand([]string{"/bin/sh", "-c", "echo >> " + ran})
				if spared {
					s.Record().SetKillMode(KillModeProcess)
				}
			})
			waitUntil(t, "the exit of the main process to be acted on", func() bool {
				set.queueMu.Lock()
				defer set.queueMu.Unlock()
				return svc.drain != nil
			})
			if fileExists(ran)() {
				t.Error("the finish-command ran before the cgroup was empty")
			}
			if spared {
				set.StopService(svc)
			} else {
				_ = worker.Process.Kill()
				empty()
			}
			mustReachState(t, svc, StateStopped)
			if b, _ := os.ReadFile(ran); string(b) != "\n" {
				t.Errorf("the finish-command left %q, want one line for one run", b)
			}
		})
	}
}

// While the service is up it lasts as long as the processes in its cgroup:
// the limit on the wait is for a stop. The service ended after 30 s, and
// the processes ran on, beside those of the next run with restart = yes.
func TestDrainHasNoLimitWhileTheServiceIsUp(t *testing.T) {
	set, svc, worker, _, empty := drainFixture(t, nil)
	look := func() (held bool, left time.Duration) {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		if svc.drain == nil {
			return false, 0
		}
		return true, time.Until(svc.drain.deadline)
	}
	waitUntil(t, "the wait for the cgroup", func() bool { held, _ := look(); return held })
	set.queueMu.Lock()
	svc.drain.deadline = time.Now().Add(-time.Second) // 30 s have gone by
	set.queueMu.Unlock()
	waitUntil(t, "another look at the cgroup", func() bool { held, left := look(); return !held || left > 0 })
	if held, _ := look(); !held || svc.State() != StateStarted {
		t.Errorf("state %v: the service ended with a process of it still there", svc.State())
	}
	_ = worker.Process.Kill()
	empty()
	mustReachState(t, svc, StateStopped)
}

// Once a stop is under way the wait has its limit: what cannot be killed
// must not hold the stop, and with it a shutdown, for good.
func TestStopOfADrainingServiceHasALimit(t *testing.T) {
	set, svc, _, _, _ := drainFixture(t, func(s *ProcessService) {
		s.SetStopTimeout(0)
		s.SetTermSignal(syscall.SIGCONT) // nothing to a sleep
	})
	waitUntil(t, "the wait for the cgroup", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return svc.drain != nil
	})
	set.StopService(svc)
	set.queueMu.Lock()
	if svc.drain == nil || !svc.drain.stopping {
		t.Error("the stop did not signal the cgroup")
	} else {
		svc.drain.deadline = time.Now().Add(-time.Second) // 30 s have gone by
	}
	set.queueMu.Unlock()
	if got := waitState(t, svc, StateStopped, 5*time.Second); got != StateStopped {
		t.Errorf("state = %v past the limit, want STOPPED", got)
	}
}

// A main process that ends during the pre-stop-hook leaves the rest of the
// service to the stop: that gets the stop signal, or nothing would end it.
func TestPreStopHookThatEndsTheMainProcessLeavesTheDrainToTheStop(t *testing.T) {
	for _, spared := range []bool{false, true} {
		t.Run("spared="+strconv.FormatBool(spared), func(t *testing.T) {
			dir := t.TempDir()
			file := func(name string) string { return filepath.Join(dir, name) }
			set, svc, main, done, empty := cgroupWithWorker(t, exec.Command("sleep", "60"), func(s *ProcessService) {
				s.SetPreStopHook([]string{"/bin/sh", "-c", "cd " + dir +
					"; kill -KILL $(cat main); while [ ! -e go ]; do sleep 0.02; done"})
				if spared {
					s.Record().SetKillMode(KillModeProcess)
				}
			})
			if err := os.WriteFile(file("main"), []byte(strconv.Itoa(main)), 0o644); err != nil {
				t.Fatal(err)
			}
			set.StopService(svc)
			waitUntil(t, "the exit during the hook", func() bool {
				set.queueMu.Lock()
				defer set.queueMu.Unlock()
				return svc.pendingExit != nil
			})
			if err := os.WriteFile(file("go"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if !spared {
				select {
				case ws := <-done:
					if ws.Signal() != syscall.SIGTERM {
						t.Errorf("the process left in the cgroup ended with %v, want SIGTERM", ws.Signal())
					}
				case <-time.After(5 * time.Second):
					t.Errorf("the stop (state %v) did not signal the process left in the cgroup", svc.State())
				}
				empty()
			}
			mustReachState(t, svc, StateStopped)
		})
	}
}

// A reload may give a service that is up another cgroup for its next start.
// The processes of this run are still in the old one.
func TestStopOfADrainingServiceAfterAReloadChangedItsCgroup(t *testing.T) {
	set, svc, _, done, empty := drainFixture(t, nil)
	waitUntil(t, "the wait for the cgroup", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		if svc.drain == nil {
			return false
		}
		svc.Record().SetCgroupPath(t.TempDir())
		return true
	})
	set.StopService(svc)
	select {
	case ws := <-done:
		if ws.Signal() != syscall.SIGTERM {
			t.Errorf("ended with %v, want SIGTERM", ws.Signal())
		}
	case <-time.After(5 * time.Second):
		t.Errorf("the stop (state %v) did not signal the process left in the cgroup", svc.State())
	}
	empty()
	mustReachState(t, svc, StateStopped)
}

// A health check goes on after the main process, and its verdict is on the
// processes that are the service now.
func TestHealthCheckStopsADrainingService(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad")
	set, svc, _, done, empty := drainFixture(t, func(s *ProcessService) {
		s.SetHealthCheck([]string{"/bin/sh", "-c", "[ ! -e " + bad + " ]"}, 200*time.Millisecond, 0, 2, nil)
	})
	waitUntil(t, "the wait for the cgroup", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return svc.drain != nil
	})
	if err := os.WriteFile(bad, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case ws := <-done:
		if ws.Signal() != syscall.SIGTERM {
			t.Errorf("ended with %v, want SIGTERM", ws.Signal())
		}
	case <-time.After(10 * time.Second):
		t.Errorf("state %v: the unhealthy service goes on, unchecked", svc.State())
	}
	empty()
	mustReachState(t, svc, StateStopped)
}

// The reload-command of a service that goes on without its main process
// runs, and is given no $MAINPID.
func TestReloadCommandOfADrainingService(t *testing.T) {
	set, svc, _, _, empty := drainFixture(t, func(s *ProcessService) {
		s.SetReloadCommand([]string{"/bin/true"})
	})
	waitUntil(t, "the wait for the cgroup", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return svc.drain != nil
	})
	set.queueMu.Lock()
	spec, ok := svc.reloadSpec(false)
	set.queueMu.Unlock()
	if !ok || !spec.running {
		t.Errorf("reloadSpec: command %v, running %v; want both", ok, spec.running)
	}
	for _, kv := range spec.params.Env {
		if strings.HasPrefix(kv, "MAINPID=") {
			t.Errorf("given %s, with no main process", kv)
		}
	}
	set.StopService(svc)
	empty()
	mustReachState(t, svc, StateStopped)
}

// A health check that reaches its limit while the stop waits for the
// dependents has nothing to stop, and ends. A start that takes the stop
// back keeps the process, which is to be checked as before.
func TestHealthCheckGoesOnAfterAStopTakenBack(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad")
	set, _ := newTestSet()
	svc := NewProcessService(set, "p")
	svc.SetCommand(trappingMain(t, dir))
	svc.SetHealthCheck([]string{"/bin/sh", "-c", "[ ! -e " + bad + " ]"}, 50*time.Millisecond, 0, 1, nil)
	startStopTest(t, set, svc, dir)
	// It stops only once the file is there.
	release, depDir := filepath.Join(dir, "release"), t.TempDir()
	dependent := NewProcessService(set, "dependent")
	dependent.SetCommand(trappingMain(t, depDir, "TERM:while [ ! -e "+release+" ]; do sleep 0.02; done; exit 0"))
	set.AddService(dependent)
	if err := set.AddDependency(dependent, svc, DepRegular); err != nil {
		t.Fatal(err)
	}
	set.StartService(dependent)
	mustReachState(t, dependent, StateStarted)
	waitPIDFile(t, filepath.Join(depDir, "main.pid")) // its trap is set
	letGo := func() {
		if err := os.WriteFile(release, nil, 0o644); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() {
		letGo()
		set.StopService(dependent)
		mustState(t, dependent, StateStopped, 5*time.Second)
	})

	set.StopService(svc) // which waits for the dependent
	if err := os.WriteFile(bad, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the health check to reach its limit", func() bool { return !svc.healthChecker.running() })
	if st := svc.State(); st != StateStopping {
		t.Fatalf("setup: %v, want STOPPING", st)
	}
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	letGo()
	// Still unhealthy: it is stopped for it now.
	if got := waitState(t, svc, StateStopped, 5*time.Second); got != StateStopped {
		t.Errorf("state %v: the unhealthy service goes on, unchecked", got)
	}
}

// With signal-process-only a reload-signal has nobody to go to once the main
// process has ended. The reload-command before it was the reload, and the
// reload-post-command follows it.
func TestReloadOfADrainingServiceWithNobodyToSignal(t *testing.T) {
	post := filepath.Join(t.TempDir(), "post")
	set, svc, _, _, empty := drainFixture(t, func(s *ProcessService) {
		s.SetReloadCommand([]string{"/bin/true"})
		s.SetReloadPostCommand([]string{"/bin/sh", "-c", "echo > " + post})
		s.Record().SetReloadSignal(syscall.SIGHUP)
		s.Flags.SignalProcessOnly = true
	})
	waitUntil(t, "the wait for the cgroup", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return svc.drain != nil
	})
	out, err := set.ReloadSignal(svc)
	if out != ReloadDone || err != nil {
		t.Errorf("outcome %v, %v; want done", out, err)
	}
	if _, err := os.Stat(post); err != nil {
		t.Errorf("reload-post-command: %v", err)
	}
	set.StopService(svc)
	empty()
	mustReachState(t, svc, StateStopped)
}

// A start that takes back a stop still waiting for a dependent keeps such a
// service's run, and does not start its milestones for another.
func TestStopOfADrainingServiceTakenBack(t *testing.T) {
	worker := exec.Command("sleep", "60")
	var stone *ProcessService
	set, svc, main, _, empty := cgroupWithWorker(t, worker, func(s *ProcessService) {
		stone = NewProcessService(s.services, "stone")
		stone.SetCommand([]string{"/bin/sleep", "60"})
		s.services.AddService(stone)
		s.AddDep(stone, DepMilestone)
	})
	if err := syscall.Kill(main, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUnder(t, set, "the wait for the cgroup", func() bool { return svc.drain != nil })
	stopWithin(t, set, stone, 5*time.Second)
	release := stopHeldByDependent(t, set, svc)
	set.StartService(svc)
	if st := svc.State(); st != StateStarted {
		t.Errorf("state = %v, want STARTED", st)
	}
	if st := stone.State(); st != StateStopped {
		t.Errorf("the milestone is %v, want STOPPED as before", st)
	}
	release()
	empty()
	stopWithin(t, set, stone, 5*time.Second)
}
