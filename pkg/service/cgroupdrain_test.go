package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
	set.queueMu.Lock()
	svc.Record().SetCgroupPath(cg)
	set.queueMu.Unlock()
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
