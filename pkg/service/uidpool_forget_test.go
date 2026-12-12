package service

import (
	"fmt"
	"testing"
)

// UIDPool.last (service name -> last UID) is written by every
// Allocate and deleted by nothing: not by Release, not by the unload of
// the service. Every distinct dynamic-user service name PID 1 ever
// started (transient `slinitctl run` units, templated instances) stays
// in the map until slinit restarts.
func TestUIDPoolForgetsAnUnloadedName(t *testing.T) {
	set, _ := newTestSet()
	pool := set.UIDPool()
	const n = 500
	for i := 0; i < n; i++ {
		svc := NewInternalService(set, fmt.Sprintf("transient-%d", i))
		set.AddService(svc)
		rec := svc.Record()
		rec.SetDynamicUser(true)
		set.StartService(svc)
		set.queueMu.Lock()
		err := rec.allocateDynamicUID()
		set.queueMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		set.StopService(svc)
		if svc.State() != StateStopped {
			t.Fatalf("state %v; want STOPPED", svc.State())
		}
		set.UnloadService(svc)
		if set.FindService(svc.Name(), false) != nil {
			t.Fatal("service still loaded after unload")
		}
	}
	pool.mu.Lock()
	inUse, last := len(pool.inUse), len(pool.last)
	pool.mu.Unlock()
	if inUse != 0 {
		t.Errorf("%d UIDs still in use after every service was stopped and unloaded", inUse)
	}
	if last != 0 {
		t.Errorf("UIDPool.last holds %d names after %d services were started, stopped and unloaded; want 0 (nothing reserved, nothing loaded)", last, n)
	}
}
