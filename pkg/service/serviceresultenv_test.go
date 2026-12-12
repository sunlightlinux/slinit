package service

import (
	"os"
	"path/filepath"
	"slices"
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
		// Failed by slinit for a reason systemd has no word for (a
		// health check): never success, however the process ended.
		{"failed, clean signal", "", true, killed(syscall.SIGTERM, false), []string{"SERVICE_RESULT=signal", "EXIT_CODE=killed", "EXIT_STATUS=TERM"}},
		{"failed, exit 0", "", true, exited(0), []string{"SERVICE_RESULT=protocol", "EXIT_CODE=exited", "EXIT_STATUS=0"}},
		// The main process is still running (stop-command), or its end
		// has no status: no EXIT_CODE or EXIT_STATUS, as in systemd.
		{"running", "", false, nil, []string{"SERVICE_RESULT=success"}},
		{"running, watchdog", "watchdog", true, nil, []string{"SERVICE_RESULT=watchdog"}},
		{"vanished", "", false, &process.ChildExit{PID: 1, Vanished: true}, []string{"SERVICE_RESULT=success"}},
	} {
		if got := serviceResultEnv(tc.verdict, tc.failed, tc.exit, listed); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// resultFinish runs a process service whose command is script and
// whose finish-command records the three variables, and returns what
// it recorded once the service has stopped.
func resultFinish(t *testing.T, script string, act func(set *ServiceSet, s *ProcessService)) string {
	t.Helper()
	set, _ := newTestSet()
	out := filepath.Join(t.TempDir(), "result")
	s := NewProcessService(set, "result-env")
	s.SetCommand([]string{"/bin/sh", "-c", script})
	s.SetFinishCommand([]string{"/bin/sh", "-c", `echo "$SERVICE_RESULT ${EXIT_CODE-unset} ${EXIT_STATUS-unset}" > ` + out})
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
		act          func(set *ServiceSet, s *ProcessService)
		want         []string
	}{
		{"exit 0", "sleep 0.2; exit 0", nil, []string{"success exited 0"}},
		{"exit 3", "sleep 0.2; exit 3", nil, []string{"exit-code exited 3"}},
		{"signal", "sleep 0.2; kill -USR1 $$", nil, []string{"signal killed USR1"}},
		{"stopped", "exec sleep 30", func(set *ServiceSet, s *ProcessService) { set.StopService(s) },
			[]string{"success killed TERM"}},
		{"watchdog", "exec sleep 30", func(set *ServiceSet, s *ProcessService) {
			set.queueMu.Lock()
			s.watchdogActLocked()
			set.queueMu.Unlock()
		}, []string{"watchdog killed ABRT", "watchdog dumped ABRT"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resultFinish(t, tc.script, tc.act); !slices.Contains(tc.want, got) {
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
