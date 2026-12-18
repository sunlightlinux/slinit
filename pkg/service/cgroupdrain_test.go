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
	worker = exec.Command("sleep", "60")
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
	main := startStopTest(t, set, svc, dir)
	set.queueMu.Lock()
	svc.Record().SetCgroupPath(cg)
	set.queueMu.Unlock()
	killIfAlive(main)
	waitUntil(t, "the exit of the main process to be seen", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return svc.pid == 0 && svc.state.Load() == StateStarted
	})
	return set, svc, worker, workerDone, func() { write("cgroup.events", "populated 0\nfrozen 0\n") }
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
