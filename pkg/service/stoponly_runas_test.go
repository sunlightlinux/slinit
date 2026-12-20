package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// stopOnlyLogger keeps the errors as they are printed.
type stopOnlyLogger struct {
	testLogger
	lmu  sync.Mutex
	text []string
}

func (l *stopOnlyLogger) Error(format string, args ...interface{}) {
	l.lmu.Lock()
	defer l.lmu.Unlock()
	l.text = append(l.text, fmt.Sprintf(format, args...))
}

func (l *stopOnlyLogger) logged() string {
	l.lmu.Lock()
	defer l.lmu.Unlock()
	return strings.Join(l.text, "\n")
}

// A scripted service with a stop-command and no start-command, whose run-as
// names a user that is not there: its start fails, as that of every other
// service does. It was STARTED without a look at run-as, and its
// stop-command then ran as slinit's own user.
func TestStopCommandOnlyNeedsItsUser(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	log := &stopOnlyLogger{}
	set := NewServiceSet(log)
	s := NewScriptedService(set, "stop-only")
	s.SetStopCommand([]string{"/bin/sh", "-c", "id -u >> " + ran})
	s.Record().SetRunAsSpec("slinit-test-no-such-user")
	set.AddService(s)
	set.StartService(s)
	st := waitState(t, s, StateStopped, 5*time.Second)
	failed := false
	set.WithGraphLock(func() { failed = s.Record().startFailed })
	if st != StateStopped || !failed {
		t.Errorf("%v (start failed: %v), want a failed start", st, failed)
	}
	set.StopService(s)
	waitState(t, s, StateStopped, 10*time.Second)
	time.Sleep(200 * time.Millisecond)
	if b, err := os.ReadFile(ran); err == nil {
		t.Errorf("the stop-command ran as slinit's own user, %q", strings.TrimSpace(string(b)))
	}
	if errs := log.logged(); !strings.Contains(errs, "refusing to start") {
		t.Errorf("errors %q", errs)
	}
}

// With a run-as that resolves at the start, or none, such a service starts
// as before, and its stop-command runs.
func TestStopCommandOnlyStartsWithItsUser(t *testing.T) {
	for _, spec := range []string{"", fmt.Sprintf("%d:%d", os.Geteuid(), os.Getegid())} {
		ran := filepath.Join(t.TempDir(), "ran")
		set, _ := newTestSet()
		s := NewScriptedService(set, "stop-only")
		s.SetStopCommand([]string{"/bin/sh", "-c", "id -u >> " + ran})
		s.Record().SetRunAsSpec(spec)
		set.AddService(s)
		set.StartService(s)
		if st := waitState(t, s, StateStarted, 5*time.Second); st != StateStarted {
			t.Fatalf("run-as %q: %v, want STARTED", spec, st)
		}
		set.StopService(s)
		if st := waitState(t, s, StateStopped, 10*time.Second); st != StateStopped {
			t.Fatalf("run-as %q: %v after the stop", spec, st)
		}
		if spec != "" && os.Geteuid() != 0 {
			// Its user is found (the service took it), but only root
			// may set a process's ids, its own included.
			if s.Record().runAsSpec != "" {
				t.Errorf("run-as %q was not looked up", spec)
			}
			continue
		}
		if b, err := os.ReadFile(ran); err != nil || strings.TrimSpace(string(b)) != fmt.Sprint(os.Geteuid()) {
			t.Errorf("run-as %q: the stop-command ran as %q, %v", spec, b, err)
		}
	}
}
