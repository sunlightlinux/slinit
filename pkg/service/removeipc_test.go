package service

import (
	"syscall"
	"testing"
	"time"
)

// remove-ipc removes the objects of the service's user, not slinit's,
// once the process has ended, and looks at a bounded number of them.
func TestRemoveIPCAtEnd(t *testing.T) {
	none := []syscall.SysProcIDMap(nil)
	t.Run("host user", func(t *testing.T) { testRemoveIPCAtEnd(t, 0, none, 4242) })
	// In a namespace-user the service was another user on the host, and
	// 4242 there is somebody else.
	t.Run("namespace-user", func(t *testing.T) {
		testRemoveIPCAtEnd(t, syscall.CLONE_NEWUSER, []syscall.SysProcIDMap{{ContainerID: 0, HostID: 100000, Size: 65536}}, 104242)
	})
}

func testRemoveIPCAtEnd(t *testing.T, flags uintptr, maps []syscall.SysProcIDMap, want uint32) {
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
	svc.Record().SetCloneflags(flags)
	svc.Record().SetUidMappings(maps)
	set.queueMu.Unlock()
	set.StopService(svc)
	if got := waitForState(t, svc, StateStopped, 10*time.Second); got != StateStopped {
		t.Fatalf("state %v, want STOPPED", got)
	}
	select {
	case c := <-calls:
		if c.uid != want || c.max <= 0 {
			t.Errorf("removed for uid %d, at most %d entries; want uid %d", c.uid, c.max, want)
		}
	default:
		t.Error("remove-ipc removed nothing")
	}
}
