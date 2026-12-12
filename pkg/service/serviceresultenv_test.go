package service

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// systemd passes ExecStop= and ExecStopPost= the service's result and
// how its main process ended: $SERVICE_RESULT, $EXIT_CODE and
// $EXIT_STATUS (systemd.exec(5); service_set_env in service.c, for
// EXEC_SETENV_RESULT). slinit's stop-command and finish-command are
// those two, and got none of them.

func TestServiceResultEnvValues(t *testing.T) {
	exited := func(code int) *process.ChildExit {
		return &process.ChildExit{PID: 1, Status: syscall.WaitStatus(code << 8)}
	}
	killed := func(sig syscall.Signal, core bool) *process.ChildExit {
		ws := syscall.WaitStatus(sig)
		if core {
			ws |= 0x80
		}
		return &process.ChildExit{PID: 1, Status: ws}
	}
	listed := SuccessExitStatus{Codes: []int{7}, Signals: []syscall.Signal{syscall.SIGUSR2}}
	for _, tc := range []struct {
		name    string
		verdict string
		failed  bool
		exit    *process.ChildExit
		want    []string
	}{
		{"exit 0", "", false, exited(0), []string{"SERVICE_RESULT=success", "EXIT_CODE=exited", "EXIT_STATUS=0"}},
		{"exit 3", "", false, exited(3), []string{"SERVICE_RESULT=exit-code", "EXIT_CODE=exited", "EXIT_STATUS=3"}},
		{"listed code", "", false, exited(7), []string{"SERVICE_RESULT=success", "EXIT_CODE=exited", "EXIT_STATUS=7"}},
		// systemd's clean signals for a daemon: HUP, INT, TERM, PIPE.
		{"TERM", "", false, killed(syscall.SIGTERM, false), []string{"SERVICE_RESULT=success", "EXIT_CODE=killed", "EXIT_STATUS=TERM"}},
		{"PIPE", "", false, killed(syscall.SIGPIPE, false), []string{"SERVICE_RESULT=success", "EXIT_CODE=killed", "EXIT_STATUS=PIPE"}},
		{"USR1", "", false, killed(syscall.SIGUSR1, false), []string{"SERVICE_RESULT=signal", "EXIT_CODE=killed", "EXIT_STATUS=USR1"}},
		{"listed signal", "", false, killed(syscall.SIGUSR2, false), []string{"SERVICE_RESULT=success", "EXIT_CODE=killed", "EXIT_STATUS=USR2"}},
		{"core", "", false, killed(syscall.SIGSEGV, true), []string{"SERVICE_RESULT=core-dump", "EXIT_CODE=dumped", "EXIT_STATUS=SEGV"}},
		{"realtime", "", false, killed(syscall.Signal(36), false), []string{"SERVICE_RESULT=signal", "EXIT_CODE=killed", "EXIT_STATUS=RTMIN+2"}},
		// slinit's own verdict comes first, as systemd keeps the first
		// failure as the result.
		{"watchdog", "watchdog", true, killed(syscall.SIGABRT, false), []string{"SERVICE_RESULT=watchdog", "EXIT_CODE=killed", "EXIT_STATUS=ABRT"}},
		{"timeout", "timeout", true, killed(syscall.SIGTERM, false), []string{"SERVICE_RESULT=timeout", "EXIT_CODE=killed", "EXIT_STATUS=TERM"}},
		{"oom", "oom-kill", true, killed(syscall.SIGKILL, false), []string{"SERVICE_RESULT=oom-kill", "EXIT_CODE=killed", "EXIT_STATUS=KILL"}},
		{"health check", "health-check", true, killed(syscall.SIGTERM, false), []string{"SERVICE_RESULT=health-check", "EXIT_CODE=killed", "EXIT_STATUS=TERM"}},
		// Failed by slinit with no word kept: never success, however
		// the process ended, and never protocol, which in systemd is a
		// service that did not take the steps its Type= requires.
		{"failed, clean signal", "", true, killed(syscall.SIGTERM, false), []string{"SERVICE_RESULT=signal", "EXIT_CODE=killed", "EXIT_STATUS=TERM"}},
		{"failed, exit 0", "", true, exited(0), []string{"SERVICE_RESULT=exit-code", "EXIT_CODE=exited", "EXIT_STATUS=0"}},
		// The main process is still running (stop-command), or its end
		// has no status: no EXIT_CODE or EXIT_STATUS, as in systemd.
		{"running", "", false, nil, []string{"SERVICE_RESULT=success"}},
		{"running, watchdog", "watchdog", true, nil, []string{"SERVICE_RESULT=watchdog"}},
		{"vanished", "", false, &process.ChildExit{PID: 1, Vanished: true}, []string{"SERVICE_RESULT=success"}},
	} {
		if got := serviceResultEnv(tc.verdict, tc.failed, tc.exit, listed, FailOnProcessError); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// failure-conditions: none makes every end success (a converted
	// ExecStart=-), but not slinit's own verdict; process-stops makes
	// none success.
	for _, tc := range []struct {
		name    string
		primary FailurePrimary
		verdict string
		exit    *process.ChildExit
		want    string
	}{
		{"none, exit 3", FailNever, "", exited(3), "SERVICE_RESULT=success"},
		{"none, core", FailNever, "", killed(syscall.SIGSEGV, true), "SERVICE_RESULT=success"},
		{"none, watchdog", FailNever, "watchdog", killed(syscall.SIGABRT, false), "SERVICE_RESULT=watchdog"},
		{"none, running", FailNever, "", nil, "SERVICE_RESULT=success"},
		{"process-stops, exit 0", FailOnProcessStop, "", exited(0), "SERVICE_RESULT=exit-code"},
		{"process-stops, TERM", FailOnProcessStop, "", killed(syscall.SIGTERM, false), "SERVICE_RESULT=signal"},
		{"process-stops, running", FailOnProcessStop, "", nil, "SERVICE_RESULT=success"},
	} {
		if got := serviceResultEnv(tc.verdict, tc.verdict != "", tc.exit, listed, tc.primary); got[0] != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got[0], tc.want)
		}
	}
}

// resultFinish runs a process service whose command is script and
// whose finish-command records the three variables, and returns what
// it recorded once the service has stopped.
func resultFinish(t *testing.T, script string, setup func(s *ProcessService), act func(set *ServiceSet, s *ProcessService)) string {
	t.Helper()
	set, _ := newTestSet()
	out := filepath.Join(t.TempDir(), "result")
	s := NewProcessService(set, "result-env")
	s.SetCommand([]string{"/bin/sh", "-c", script})
	s.SetFinishCommand([]string{"/bin/sh", "-c", `echo "$SERVICE_RESULT ${EXIT_CODE-unset} ${EXIT_STATUS-unset}" > ` + out})
	if setup != nil {
		setup(s)
	}
	set.AddService(s)
	set.StartService(s)
	if act != nil {
		mustReachState(t, s, StateStarted)
		act(set, s)
	}
	mustReachState(t, s, StateStopped)
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(out); err == nil && strings.HasSuffix(string(b), "\n") {
			return strings.TrimSpace(string(b))
		}
	}
	t.Fatal("the finish-command wrote nothing")
	return ""
}

func TestFinishCommandGetsServiceResult(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		setup        func(s *ProcessService)
		act          func(set *ServiceSet, s *ProcessService)
		want         []string
	}{
		{"exit 0", "sleep 0.2; exit 0", nil, nil, []string{"success exited 0"}},
		{"exit 3", "sleep 0.2; exit 3", nil, nil, []string{"exit-code exited 3"}},
		{"signal", "sleep 0.2; kill -USR1 $$", nil, nil, []string{"signal killed USR1"}},
		{"stopped", "exec sleep 30", nil, func(set *ServiceSet, s *ProcessService) { set.StopService(s) },
			[]string{"success killed TERM"}},
		{"watchdog", "exec sleep 30", nil, func(set *ServiceSet, s *ProcessService) {
			set.queueMu.Lock()
			s.watchdogActLocked()
			set.queueMu.Unlock()
		}, []string{"watchdog killed ABRT", "watchdog dumped ABRT"}},
		// ExecStart=-/bin/x converts to failure-conditions = none: its
		// failure is ignored, and systemd's result is success
		// (service_sigchld_event, EXEC_COMMAND_IGNORE_FAILURE).
		{"failure-conditions none, exit 3", "sleep 0.2; exit 3", func(s *ProcessService) {
			s.Record().SetFailureConditions(FailureConditions{Primary: FailNever})
		}, nil, []string{"success exited 3"}},
		{"failure-conditions none, signal", "sleep 0.2; kill -USR1 $$", func(s *ProcessService) {
			s.Record().SetFailureConditions(FailureConditions{Primary: FailNever})
		}, nil, []string{"success killed USR1"}},
		// process-stops makes every end a failure, exit 0 too: never
		// success, as slinit fails the run.
		{"failure-conditions process-stops, exit 0", "sleep 0.2; exit 0", func(s *ProcessService) {
			s.Record().SetFailureConditions(FailureConditions{Primary: FailOnProcessStop})
		}, nil, []string{"exit-code exited 0"}},
		// A health check has no systemd counterpart: its own word.
		{"health check", "exec sleep 30", nil, func(set *ServiceSet, s *ProcessService) {
			set.queueMu.Lock()
			pid := s.pid
			set.queueMu.Unlock()
			s.fireHealthCheckStop(pid)
		}, []string{"health-check killed TERM"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resultFinish(t, tc.script, tc.setup, tc.act); !slices.Contains(tc.want, got) {
				t.Errorf("finish-command saw %q, want one of %q", got, tc.want)
			}
		})
	}
}

// The stop-command runs while the main process still does: the result
// so far, and no EXIT_CODE or EXIT_STATUS, as systemd gives ExecStop=.
func TestStopCommandGetsServiceResult(t *testing.T) {
	set, _ := newTestSet()
	out := filepath.Join(t.TempDir(), "result")
	s := NewProcessService(set, "result-stop")
	s.SetCommand([]string{"/bin/sleep", "30"})
	s.SetStopCommand([]string{"/bin/sh", "-c", `echo "$SERVICE_RESULT ${EXIT_CODE-unset} ${EXIT_STATUS-unset}" > ` + out})
	set.AddService(s)
	set.StartService(s)
	mustReachState(t, s, StateStarted)
	set.StopService(s)
	mustReachState(t, s, StateStopped)
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("the stop-command wrote nothing: %v", err)
	}
	if got := strings.TrimSpace(string(b)); got != "success unset unset" {
		t.Errorf("stop-command saw %q, want %q", got, "success unset unset")
	}
}

// The result belongs to one run. A smooth recovery and an on-demand
// launch start a new run without a start (newRunInPlace): the verdict
// on the run before, here a managed-oom kill, must not be the next
// run's $SERVICE_RESULT.
func TestServiceResultEndsWithTheRun(t *testing.T) {
	t.Run("smooth recovery", func(t *testing.T) {
		set, _ := newTestSet()
		dir := t.TempDir()
		out := filepath.Join(dir, "result")
		marker := filepath.Join(dir, "second-run")
		svc := NewProcessService(set, "result-recovery")
		svc.SetCommand([]string{"/bin/sh", "-c",
			"if [ -e " + marker + " ]; then sleep 0.2; exit 0; fi; : > " + marker + "; exec sleep 60"})
		svc.SetFinishCommand([]string{"/bin/sh", "-c", `echo "$SERVICE_RESULT ${EXIT_CODE-unset} ${EXIT_STATUS-unset}" >> ` + out})
		svc.Record().SetSmoothRecovery(true)
		svc.SetRestartDelay(10 * time.Millisecond)
		svc.SetRestartLimits(30*time.Second, 1)
		set.AddService(svc)
		set.StartService(svc)
		mustReachState(t, svc, StateStarted)
		first := waitForNewPID(set, svc, 0, 2*time.Second)
		if !waitFor(2*time.Second, func() bool { _, err := os.Stat(marker); return err == nil }) {
			t.Fatal("run 1 never got going")
		}
		cg := t.TempDir()
		if err := os.WriteFile(filepath.Join(cg, "cgroup.procs"), []byte(strconv.Itoa(first)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		m := &set.managedOOM
		m.manual = true
		e := &oomEntry{rec: svc.Record(), name: svc.Name(), cgPath: cg}
		m.register(set, e)
		defer m.unregister(svc.Record())
		if !m.kill(set, e, time.Now(), "test") {
			t.Fatal("the monitor did not act")
		}
		mustReachState(t, svc, StateStopped)
		var lines []string
		waitFor(5*time.Second, func() bool {
			b, _ := os.ReadFile(out)
			lines = strings.Split(strings.TrimSpace(string(b)), "\n")
			return len(lines) >= 2
		})
		if len(lines) < 2 {
			t.Fatalf("finish-command lines %q, want two runs", lines)
		}
		if lines[0] != "oom-kill killed KILL" {
			t.Errorf("run 1: %q, want %q", lines[0], "oom-kill killed KILL")
		}
		if last := lines[len(lines)-1]; last != "success exited 0" {
			t.Errorf("the recovered run that exited 0: %q, want %q", last, "success exited 0")
		}
	})

	t.Run("on-demand", func(t *testing.T) {
		dir := t.TempDir()
		sock := filepath.Join(dir, "od.sock")
		out := filepath.Join(dir, "result")
		set, _ := newTestSet()
		svc := newOnDemand(t, set, "result-od", sock, []string{"/bin/sh", "-c", "sleep 0.2; exit 0"})
		svc.SetFinishCommand([]string{"/bin/sh", "-c", `echo "$SERVICE_RESULT ${EXIT_CODE-unset} ${EXIT_STATUS-unset}" >> ` + out})
		defer stopAndWait(t, set, svc)
		set.StartService(svc)
		mustReachState(t, svc, StateStarted)
		set.queueMu.Lock()
		svc.Record().markFailedBySlinitAs("oom-kill") // left by an earlier launch slinit killed
		set.queueMu.Unlock()
		conn, err := net.DialTimeout("unix", sock, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		var got string
		waitFor(5*time.Second, func() bool {
			b, _ := os.ReadFile(out)
			got = strings.TrimSpace(string(b))
			return got != ""
		})
		if got != "success exited 0" {
			t.Errorf("the launch for the client that exited 0: %q, want %q", got, "success exited 0")
		}
	})
}
