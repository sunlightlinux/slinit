package service

import (
	"os"
	"path/filepath"
	"testing"
)

// fakeCgroup is a directory standing in for a service's own cgroup:
// populated writes its cgroup.events.
func fakeCgroup(t *testing.T) (path string, populated func(bool)) {
	t.Helper()
	path = t.TempDir()
	populated = func(on bool) {
		t.Helper()
		v := "populated 0\nfrozen 0\n"
		if on {
			v = "populated 1\nfrozen 0\n"
		}
		if err := os.WriteFile(filepath.Join(path, "cgroup.events"), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return path, populated
}

// dynWithCgroup loads and starts a dynamic-user service whose own
// cgroup is cg, as if its process got the UID, and returns the UID.
func dynWithCgroup(t *testing.T, set *ServiceSet, name, cg string) (*InternalService, uint32) {
	t.Helper()
	svc := NewInternalService(set, name)
	set.AddService(svc)
	rec := svc.Record()
	rec.SetDynamicUser(true)
	rec.SetCgroupPath(cg)
	return svc, startDyn(t, set, svc)
}

func startDyn(t *testing.T, set *ServiceSet, svc *InternalService) uint32 {
	t.Helper()
	set.StartService(svc)
	set.queueMu.Lock()
	err := svc.Record().allocateDynamicUID()
	set.queueMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return svc.Record().DynamicUID()
}

// A process that outlives a dynamic-user service (it left the process
// group, or kill-mode = process spared it) still runs under the
// service's UID. The stop gave the UID back to the pool all the same,
// and the next service to be given it shared its identity with that
// process, which could signal and ptrace the new service's processes
// and open its files. While the service's own cgroup has processes the
// UID now stays out of the pool.
func TestDynamicUIDHeldWhileCgroupPopulated(t *testing.T) {
	cg, populated := fakeCgroup(t)
	populated(true)
	set, _ := newTestSet()
	pool := set.UIDPool()
	svc, uid := dynWithCgroup(t, set, "dyn", cg)

	set.StopService(svc)
	if !pool.InUse(uid) || pool.Owner(uid) != "dyn" {
		t.Fatalf("UID %d back in the pool with processes left in the service's cgroup (owner %q)", uid, pool.Owner(uid))
	}
	// No other service gets it, even one whose name asks for it first.
	pool.mu.Lock()
	pool.last["thief"] = uid
	pool.mu.Unlock()
	got, err := pool.Allocate("thief")
	if err != nil {
		t.Fatal(err)
	}
	if got == uid {
		t.Fatalf("UID %d given to another service while processes of the first still run", uid)
	}
	pool.Release(got)

	// The service itself gets it back, and a stop with the cgroup
	// empty gives it up.
	if again := startDyn(t, set, svc); again != uid {
		t.Errorf("restart got UID %d, want its reserved %d", again, uid)
	}
	populated(false)
	set.StopService(svc)
	if pool.InUse(uid) {
		t.Errorf("UID %d still held after a stop that left the cgroup empty", uid)
	}
}

// The processes a stop's SIGKILL reached may still be in the cgroup the
// moment the service is STOPPED. The UID held for them is looked at
// again at the pool's next allocation and goes back once the cgroup is
// empty, also when the service has been unloaded since — a transient
// service must not cost the pool a UID for good.
func TestDynamicUIDReturnsOnceCgroupDrains(t *testing.T) {
	for _, unload := range []bool{false, true} {
		cg, populated := fakeCgroup(t)
		populated(true)
		set, _ := newTestSet()
		pool := set.UIDPool()
		svc, uid := dynWithCgroup(t, set, "dyn", cg)
		set.StopService(svc)
		if unload {
			set.UnloadService(svc)
		}
		if !pool.InUse(uid) {
			t.Fatalf("unload=%v: UID %d released with the cgroup populated", unload, uid)
		}

		got, err := pool.Allocate("other")
		if err != nil {
			t.Fatal(err)
		}
		if got == uid || !pool.InUse(uid) {
			t.Fatalf("unload=%v: UID %d given away with the cgroup populated", unload, uid)
		}
		pool.Release(got)

		populated(false)
		got, err = pool.Allocate("other")
		if err != nil {
			t.Fatal(err)
		}
		pool.Release(got)
		if pool.InUse(uid) {
			t.Errorf("unload=%v: UID %d still held after the cgroup drained", unload, uid)
		}
		pool.mu.Lock()
		_, remembered := pool.last["dyn"]
		pool.mu.Unlock()
		if remembered != !unload {
			t.Errorf("unload=%v: pool remembers the name = %v", unload, remembered)
		}
	}
}

// With no cgroup of its own there is nothing to look at: the UID is
// released as before.
func TestDynamicUIDReleasedWithoutOwnCgroup(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "dyn")
	set.AddService(svc)
	svc.Record().SetDynamicUser(true)
	uid := startDyn(t, set, svc)
	set.StopService(svc)
	if set.UIDPool().InUse(uid) {
		t.Errorf("UID %d held for a service with no cgroup of its own", uid)
	}
}
