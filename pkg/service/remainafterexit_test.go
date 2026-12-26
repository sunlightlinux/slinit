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
