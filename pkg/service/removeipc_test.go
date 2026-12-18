package service

import (
	"testing"
	"time"
)

// remove-ipc removes the objects of the service's user, not slinit's,
// once the process has ended, and looks at a bounded number of them.
func TestRemoveIPCAtEnd(t *testing.T) {
	type call struct {
		uid uint32
		max int
	}
	calls := make(chan call, 4)
	old := removeIPC
	removeIPC = func(uid uint32, max int) []error { calls <- call{uid, max}; return nil }
	t.Cleanup(func() { removeIPC = old })

	set, _ := newTestSet()
	svc := NewProcessService(set, "ipc")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.Record().SetRemoveIPC(true)
	set.AddService(svc)
	set.StartService(svc)
	if got := waitForState(t, svc, StateStarted, 10*time.Second); got != StateStarted {
		t.Fatalf("state %v, want STARTED", got)
	}
	if len(calls) != 0 {
		t.Fatal("objects removed while the service runs")
	}
	set.queueMu.Lock()
	svc.runAsUID = 4242 // after the start, which would need root for it
	set.queueMu.Unlock()
	set.StopService(svc)
	if got := waitForState(t, svc, StateStopped, 10*time.Second); got != StateStopped {
		t.Fatalf("state %v, want STOPPED", got)
	}
	select {
	case c := <-calls:
		if c.uid != 4242 || c.max <= 0 {
			t.Errorf("removed for uid %d, at most %d entries", c.uid, c.max)
		}
	default:
		t.Error("remove-ipc removed nothing")
	}
}
