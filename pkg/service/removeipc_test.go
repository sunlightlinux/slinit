package service

import (
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/nstest"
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
	svc.startedHostUID = hostUIDOf(4242, flags, maps) // a start as 4242 would need root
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

// A reload while the service runs changes who the next start is. The
// objects to remove are those of the user this run was started as.
func TestRemoveIPCAfterReload(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true}) {
		return
	}
	userNS := []syscall.SysProcIDMap{{ContainerID: 0, HostID: 1000, Size: 1000}}
	for _, c := range []struct {
		name            string
		uid, then       uint32
		flags, thenFlag uintptr
		want            []uint32
	}{
		{"run-as changed", 5, 6, 0, 0, []uint32{5}},
		{"run-as taken out", 5, 0, 0, 0, []uint32{5}},
		{"run-as put in", 0, 6, 0, 0, nil},
		{"map taken out", 5, 5, syscall.CLONE_NEWUSER, 0, []uint32{1005}},
		{"map put in", 5, 5, 0, syscall.CLONE_NEWUSER, []uint32{5}},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls := make(chan uint32, 4)
			old := removeIPC
			removeIPC = func(uid uint32, max int) []error { calls <- uid; return nil }
			t.Cleanup(func() { removeIPC = old })
			set, _ := newTestSet()
			svc := NewProcessService(set, "ipc")
			configure := func(uid uint32, flags uintptr) {
				svc.SetRunAs(uid, uid)
				svc.Record().SetCloneflags(flags)
				svc.Record().SetUidMappings(nil)
				svc.Record().SetGidMappings(nil)
				if flags != 0 {
					svc.Record().SetUidMappings(userNS)
					svc.Record().SetGidMappings(userNS)
				}
			}
			svc.SetCommand([]string{"/bin/sleep", "60"})
			svc.Record().SetRemoveIPC(true)
			configure(c.uid, c.flags)
			set.AddService(svc)
			set.StartService(svc)
			if got := waitForState(t, svc, StateStarted, 10*time.Second); got != StateStarted {
				t.Fatalf("state %v, want STARTED", got)
			}
			set.queueMu.Lock()
			configure(c.then, c.thenFlag)
			set.queueMu.Unlock()
			set.StopService(svc)
			if got := waitForState(t, svc, StateStopped, 10*time.Second); got != StateStopped {
				t.Fatalf("state %v, want STOPPED", got)
			}
			var got []uint32
			for len(calls) > 0 {
				got = append(got, <-calls)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("removed for %v; want %v", got, c.want)
			}
		})
	}
}
