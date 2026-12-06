package service

import (
	"syscall"
	"testing"
)

// success-exit-status on the transition harness: the restart decision a
// process end reaches (doStop, Stopped) reads the list. A listed exit is
// a success: on-failure stops for good and is not failed, on-success
// comes back; an unlisted one is what it always was.
func TestScenarioSuccessExitStatusDecidesRestart(t *testing.T) {
	for _, c := range []struct {
		name        string
		mode        AutoRestartMode
		es          ExitStatus
		listCodes   []int
		listSigs    []syscall.Signal
		wantRestart bool
		wantFailed  bool
	}{
		{"on-failure/listed", RestartOnFailure, makeExited(3), []int{3}, nil, false, false},
		{"on-failure/unlisted", RestartOnFailure, makeExited(3), nil, nil, true, false},
		{"on-failure/listed-signal", RestartOnFailure, makeSignaled(syscall.SIGKILL), nil, []syscall.Signal{syscall.SIGKILL}, false, false},
		{"on-success/listed", RestartOnSuccess, makeExited(3), []int{3}, nil, true, false},
		{"on-success/listed-signal", RestartOnSuccess, makeSignaled(syscall.SIGKILL), nil, []syscall.Signal{syscall.SIGKILL}, true, false},
		{"on-success/unlisted", RestartOnSuccess, makeExited(3), nil, nil, false, true},
		{"no/listed", RestartNever, makeExited(3), []int{3}, nil, false, false},
		{"no/unlisted", RestartNever, makeExited(3), nil, nil, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, _ := newTestSet()
			s := addTestSvcs(t, set, "svc")[0]
			s.SetAutoRestart(c.mode)
			s.SetSuccessExitStatus(c.listCodes, c.listSigs)

			set.StartService(s)
			settle(set)
			if s.State() != StateStarted || s.upCount != 1 {
				t.Fatalf("setup: %v, upCount %d", s.State(), s.upCount)
			}

			s.endProcess(c.es)
			if c.wantRestart {
				if s.upCount != 2 || s.State() != StateStarted {
					t.Errorf("no restart: %v, upCount %d", s.State(), s.upCount)
				}
				return
			}
			if s.upCount != 1 || s.State() != StateStopped {
				t.Errorf("restarted, or not stopped: %v, upCount %d", s.State(), s.upCount)
			}
			if got := s.IsFailed(); got != c.wantFailed {
				t.Errorf("IsFailed = %v, want %v", got, c.wantFailed)
			}
		})
	}
}
