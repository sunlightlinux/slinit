package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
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

// unreadableCgroup makes cg's cgroup.events unreadable in a way root
// cannot read through either: a directory in its place (EISDIR).
func unreadableCgroup(t *testing.T, cg string) (restore func(populated bool)) {
	t.Helper()
	ev := filepath.Join(cg, "cgroup.events")
	if err := os.Remove(ev); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(ev, 0o755); err != nil {
		t.Fatal(err)
	}
	return func(populated bool) {
		t.Helper()
		if err := os.Remove(ev); err != nil {
			t.Fatal(err)
		}
		v := "populated 0\n"
		if populated {
			v = "populated 1\n"
		}
		if err := os.WriteFile(ev, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A cgroup.events that cannot be read says nothing about what runs
// under the UID. It was read as "empty": EACCES, or EMFILE, ENFILE and
// EIO in a PID 1 short of descriptors, released the UID at the stop,
// and a failed read at any later allocation released one that was held.
// Only a cgroup that is gone (ENOENT, ENODEV) holds no process.
func TestDynamicUIDHeldWhenCgroupUnreadable(t *testing.T) {
	cg, populated := fakeCgroup(t)
	populated(true)
	set, logger := newTestSet()
	pool := set.UIDPool()
	svc, uid := dynWithCgroup(t, set, "dyn", cg)

	restore := unreadableCgroup(t, cg)
	set.StopService(svc)
	if !pool.InUse(uid) {
		t.Fatalf("UID %d released at the stop though its cgroup could not be read", uid)
	}
	// Later allocations, the read still failing: held, and said once.
	for i := 0; i < 3; i++ {
		got, err := pool.Allocate("other")
		if err != nil {
			t.Fatal(err)
		}
		pool.Release(got)
		if got == uid || !pool.InUse(uid) {
			t.Fatalf("UID %d released by an allocation that could not read its cgroup", uid)
		}
	}
	said := 0
	logger.mu.Lock()
	for _, l := range logger.errors {
		if strings.Contains(l, "cgroup.events") {
			said++
		}
	}
	logger.mu.Unlock()
	if said != 1 {
		t.Errorf("the unreadable cgroup was reported %d times for the UID, want once", said)
	}

	// Readable again and populated: held. Empty: released.
	restore(true)
	got, _ := pool.Allocate("other")
	pool.Release(got)
	if !pool.InUse(uid) {
		t.Fatalf("UID %d released with the cgroup populated", uid)
	}
	populated(false)
	got, _ = pool.Allocate("other")
	pool.Release(got)
	if pool.InUse(uid) {
		t.Errorf("UID %d still held after the cgroup drained", uid)
	}
}

// A cgroup that is gone holds no process: the UID goes back.
func TestDynamicUIDReleasedWhenCgroupGone(t *testing.T) {
	cg, populated := fakeCgroup(t)
	populated(true)
	set, _ := newTestSet()
	pool := set.UIDPool()
	svc, uid := dynWithCgroup(t, set, "dyn", cg)
	set.StopService(svc)
	if !pool.InUse(uid) {
		t.Fatal("UID released with the cgroup populated")
	}
	if err := os.RemoveAll(cg); err != nil {
		t.Fatal(err)
	}
	got, _ := pool.Allocate("other")
	pool.Release(got)
	if pool.InUse(uid) {
		t.Errorf("UID %d still held though its cgroup is gone", uid)
	}
}

// A pool with no UID left says how many are held for cgroups that still
// have processes, and whose: that is what the operator can act on.
func TestUIDPoolExhaustedNamesDrainingServices(t *testing.T) {
	pool := NewUIDPool(61184, 61187)
	for _, name := range []string{"alpha", "beta", "gamma", "delta"} {
		cg, populated := fakeCgroup(t)
		populated(true)
		uid, err := pool.Allocate(name)
		if err != nil {
			t.Fatal(err)
		}
		if name != "delta" { // delta is simply running
			if !pool.HoldWhileCgroupPopulated(uid, []string{cg}, false, nil) {
				t.Fatalf("%s: UID not held with its cgroup populated", name)
			}
		}
	}
	_, err := pool.Allocate("one-more")
	if err == nil {
		t.Fatal("a full pool gave a UID")
	}
	msg := err.Error()
	if !strings.Contains(msg, "3 held") {
		t.Errorf("error does not count the UIDs held for populated cgroups: %s", msg)
	}
	for _, name := range []string{"alpha", "beta", "gamma"} {
		if !strings.Contains(msg, name) {
			t.Errorf("error does not name %s: %s", name, msg)
		}
	}
	if strings.Contains(msg, "delta") {
		t.Errorf("error names a running service as held: %s", msg)
	}
}

// A reload can give a running dynamic-user service another cgroup. What its
// stop leaves is in the one it ran in, and keeps the UID: through an unload,
// through further runs in the new cgroup, and when the stop kept the UID for
// a directory.
func TestDynamicUIDHeldForTheCgroupOfTheRun(t *testing.T) {
	for _, then := range []string{"unload", "start", "start, unload", "directory, unload"} {
		t.Run(then, func(t *testing.T) {
			set, _ := newTestSet()
			pool := set.UIDPool()
			old, oldPopulated := fakeCgroup(t)
			next, nextPopulated := fakeCgroup(t)
			oldPopulated(true)
			nextPopulated(false)
			svc, uid := dynWithCgroup(t, set, "dyn", old)
			rec := svc.Record()
			runsIn(rec, old)
			set.queueMu.Lock()
			rec.SetCgroupPath(next)
			set.queueMu.Unlock()
			if strings.HasPrefix(then, "directory") {
				// One the stop does not close, and the unload can.
				gone := filepath.Join(t.TempDir(), "gone")
				set.queueMu.Lock()
				rec.dynamicDirs = []process.ServiceDir{{Path: gone, Kind: "state"}}
				rec.dirRefused = gone
				set.queueMu.Unlock()
			}
			set.StopService(svc)
			mustReachState(t, svc, StateStopped)

			if strings.HasPrefix(then, "start") {
				if again := startDyn(t, set, svc); again != uid {
					t.Fatalf("the next start got UID %d, want its %d", again, uid)
				}
				if !rec.dynamicUIDBusy {
					t.Error("the next start does not know of the process that has its UID")
				}
				set.StopService(svc)
				mustReachState(t, svc, StateStopped)
			}
			if strings.HasSuffix(then, "unload") {
				set.UnloadService(svc)
			}
			held := func() bool {
				other, err := pool.Allocate("other") // looks at the cgroups
				if err != nil {
					t.Fatal(err)
				}
				pool.Release(other)
				return pool.InUse(uid)
			}
			if !held() {
				t.Error("the UID is free while a process in the old cgroup has it")
			}
			oldPopulated(false)
			if held() {
				t.Error("the UID is still held with the old cgroup empty")
			}
		})
	}
}
