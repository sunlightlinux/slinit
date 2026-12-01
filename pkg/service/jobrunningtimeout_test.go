package service

import (
	"testing"
	"time"
)

// jobRunningRig: s depends on dep, which stays STARTING until upDep is
// called, and s itself never reports ready, so only a job timeout ends
// its start.
func jobRunningRig(t *testing.T, running, job time.Duration) (set *ServiceSet, s *testSvc, upDep func()) {
	t.Helper()
	set, _ = newTestSet()
	d := newTestSvc(t, set, "dep")
	d.autoStart = false
	d.interruptible = true
	set.AddService(d)
	s = newTestSvc(t, set, "s")
	s.autoStart = false
	s.interruptible = true // its start can be stopped, as a process's is
	s.SetJobRunningTimeout(running)
	s.SetJobTimeout(job)
	set.AddService(s)
	if err := set.AddDependency(s, d, DepRegular); err != nil {
		t.Fatal(err)
	}
	upDep = func() {
		set.queueMu.Lock()
		d.Started()
		set.processQueuesLocked()
		set.queueMu.Unlock()
	}
	t.Cleanup(func() { set.StopService(s); set.StopService(d) })
	return set, s, upDep
}

// job-running-timeout-sec is systemd's JobRunningTimeoutSec=: counted
// from when the start begins to run, its dependency up, not while it
// waits for one.
func TestJobRunningTimeoutCountsFromBringUp(t *testing.T) {
	set, s, upDep := jobRunningRig(t, 300*time.Millisecond, 0)
	set.StartService(s)
	time.Sleep(600 * time.Millisecond)
	if st := s.State(); st != StateStarting {
		t.Fatalf("s %v while waiting for its dependency, want STARTING (the running timeout counts from BringUp)", st)
	}
	upDep()
	begin := time.Now()
	if got := waitState(t, s, StateStopped, 3*time.Second); got != StateStopped {
		t.Fatalf("s %v, want STOPPED by job-running-timeout-sec", got)
	}
	if took := time.Since(begin); took < 250*time.Millisecond {
		t.Errorf("stopped %v after BringUp, before its 300ms", took)
	}
	if !s.Record().DidStartFail() {
		t.Error("the timed-out start is not a failed one")
	}
}

// The deadline only moves forward: a sooner job-timeout-sec still ends
// the start, and a sooner running timeout replaces a later one.
func TestJobRunningTimeoutOnlyEarlier(t *testing.T) {
	for _, tc := range []struct {
		name         string
		running, job time.Duration
	}{
		{"job-timeout-sec sooner", 10 * time.Second, 500 * time.Millisecond},
		{"running sooner", 300 * time.Millisecond, 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, s, upDep := jobRunningRig(t, tc.running, tc.job)
			set.StartService(s)
			time.Sleep(100 * time.Millisecond)
			upDep()
			if got := waitState(t, s, StateStopped, 2*time.Second); got != StateStopped {
				t.Errorf("s %v two seconds on, want STOPPED by the sooner deadline", got)
			}
		})
	}
}

func TestJobRunningTimeoutShow(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "web")
	svc.Record().SetJobRunningTimeout(1500 * time.Millisecond)
	_, kv := showKV(t, svc)
	wantKV(t, kv, map[string]string{"JobRunningTimeoutUSec": "1500000"})
}

func TestDelegateSubgroupShow(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "rt")
	svc.Record().SetDelegate(true, []string{"memory"})
	svc.Record().SetDelegateSubgroup("supervisor")
	_, kv := showKV(t, svc)
	wantKV(t, kv, map[string]string{"Delegate": "memory", "DelegateSubgroup": "supervisor"})
}
