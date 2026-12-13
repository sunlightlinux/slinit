package service

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// poolCounts is what the pool holds, for the messages of these tests.
func poolCounts(set *ServiceSet) string {
	p := set.UIDPool()
	p.mu.Lock()
	defer p.mu.Unlock()
	return fmt.Sprintf("inUse=%d reserved=%d drain=%d drainDirs=%d reservedDirs=%d last=%d unloaded=%d",
		len(p.inUse), len(p.reserved), len(p.drain), len(p.drainDirs), len(p.reservedDirs), len(p.last), len(p.unloaded))
}

// A UID held for the processes left in its service's cgroup keeps the
// service's directories as its own. A start of that service that got
// the UID back and failed before it reached the directories (a failing
// assert-*, a condition-* skip, a NOTIFY_SOCKET or AppArmor failure)
// lost them: the pool forgot the list when it handed the UID back, the
// record was given none, and the stop that followed held the UID again
// with no directory. From then on the directory was nobody's: a run-as
// service naming it took it over, the secret going from 61328 to 65534
// while the cgroup was still populated, and a second dynamic-user
// service was no longer refused.
func TestHeldDirsSurviveAStartThatFailsBeforeItsDirectories(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	cg, populated := fakeCgroup(t)
	populated(true)
	d := stateDir(t)
	secret := filepath.Join(d.Path, "secret")
	set, _ := newTestSet()
	pool := set.UIDPool()

	dyn := dirSleeper(set, "dyn", true, 0, d)
	dyn.Record().SetCgroupPath(cg)
	if st := startAndSettle(set, dyn); st != StateStarted {
		t.Skipf("a process service with a stand-in cgroup does not start here: %v", st)
	}
	uid := dyn.Record().DynamicUID()
	fileOf(t, secret, uid)
	stopAndSettle(t, set, dyn)
	if len(pool.HeldDirs("")) != 1 {
		t.Fatalf("fixture: after the stop with processes left: %s", poolCounts(set))
	}
	closed := ownerMode(t, d.Path)

	// The start that fails before StartProcess.
	dyn.Record().SetPredicates([]Predicate{{Kind: PredPathExists, Param: "/nonexistent/slinit-test", IsAssert: true}})
	if st := startAndSettle(set, dyn); st != StateStopped {
		t.Fatalf("start with a failing assert: %v", st)
	}
	if !pool.InUse(uid) {
		t.Fatalf("UID %d released with the cgroup populated: %s", uid, poolCounts(set))
	}
	if held := pool.HeldDirs(""); len(held) != 1 || held[0].Path != d.Path {
		t.Errorf("after a start that failed before its directories the held UID has directories %v; want %s (%s)",
			held, d.Path, poolCounts(set))
	}
	if got := ownerMode(t, d.Path); got != closed {
		t.Errorf("directory %s after the failed start; want %s", got, closed)
	}

	// A second dynamic-user service on the directory is still refused.
	x := dirSleeper(set, "x", true, 0, d)
	if st := startAndSettle(set, x); st != StateStopped {
		t.Errorf("a second dynamic-user service started on the directory of a UID with processes left: secret is UID %d's", uidOf(t, secret))
		stopAndSettle(t, set, x)
	}
	// And a run-as service leaves what is in it.
	static := dirSleeper(set, "static", false, 65534, d)
	if st := startAndSettle(set, static); st != StateStarted {
		t.Fatalf("static: %v", st)
	}
	if u := uidOf(t, secret); u != uid {
		t.Errorf("the secret of UID %d, whose processes still run, passed to UID %d", uid, u)
	}
	stopAndSettle(t, set, static)
}

// The same through the pool alone: the directories come back with the
// UID, whichever way it was kept.
func TestReservedForReturnsTheDirsOfACgroupHold(t *testing.T) {
	cg, populated := fakeCgroup(t)
	populated(true)
	pool := NewUIDPool(0, 0)
	uid, err := pool.Allocate("dyn")
	if err != nil {
		t.Fatal(err)
	}
	dirs := []process.ServiceDir{{Path: "/var/lib/dyn", Kind: "state"}}
	if !pool.HoldWhileCgroupPopulated(uid, cg, false, dirs) {
		t.Fatal("not held")
	}
	got, back, ok := pool.ReservedFor("dyn")
	if !ok || got != uid || len(back) != 1 || back[0].Path != "/var/lib/dyn" {
		t.Errorf("ReservedFor = %d %v %v; want %d with /var/lib/dyn", got, back, ok, uid)
	}
}

// A UID held for its cgroup is kept for its directories instead once a
// service without dynamic-user opens one of them (KeepForDir). Such a
// UID was given back only by its own service's next stop or unload,
// and a service that was unloaded already has neither: with templated
// or transient services (dyn@i stops with a process left and is
// unloaded, a run-as service starts on its directory, the process
// exits, the run-as service stops) each cycle left one UID reserved
// for good, 1,000 after 1,000 cycles. The same when the dynamic
// service is unloaded while the other one still runs on its directory.
// The UID of an unloaded service is now given back, its directories
// closed as an unload closes them, once its cgroup is empty and no
// service that is not stopped names them.
func TestKeptUIDOfAnUnloadedServiceIsGivenBack(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	for _, order := range []string{"unloaded before the other service starts", "unloaded while the other service runs"} {
		set, _ := newTestSet()
		pool := set.UIDPool()
		before := poolInUse(set)
		const cycles = 1000
		var lastDir string
		for i := 0; i < cycles; i++ {
			cg, populated := fakeCgroup(t)
			populated(true)
			d := stateDir(t)
			lastDir = d.Path
			dyn := NewInternalService(set, fmt.Sprintf("dyn@%d", i))
			set.AddService(dyn)
			dyn.Record().SetDynamicUser(true)
			dyn.Record().SetCgroupPath(cg)
			dyn.Record().SetServiceDirs([]process.ServiceDir{d}, 0)
			set.StartService(dyn)
			uid := startDirsAs(t, set, dyn, 0)
			set.StopService(dyn)
			if order == "unloaded before the other service starts" {
				set.UnloadService(dyn)
			}
			static := NewInternalService(set, "static")
			set.AddService(static)
			static.Record().SetServiceDirs([]process.ServiceDir{d}, 0)
			set.StartService(static)
			startDirsAs(t, set, static, 65534)
			if order == "unloaded while the other service runs" {
				set.UnloadService(dyn)
			}
			if !pool.InUse(uid) {
				t.Fatalf("%s, cycle %d: UID %d given back while its files lie in a directory the other service has open: %s",
					order, i, uid, poolCounts(set))
			}
			populated(false) // the process left behind exits
			set.StopService(static)
			set.UnloadService(static)
			if i == 0 && pool.InUse(uid) {
				t.Errorf("%s: UID %d still kept after the first cycle: %s; directory %s", order, uid, poolCounts(set), ownerMode(t, d.Path))
			}
		}
		if n := poolInUse(set); n != before {
			t.Errorf("%s: after %d cycles the pool has %d UIDs in use; want %d (%s)", order, cycles, n, before, poolCounts(set))
		}
		// The directory was closed when the UID went: nobody but root
		// enters it, whoever is given the UID next.
		if got := ownerMode(t, lastDir); got != "0:0 1700" {
			t.Errorf("%s: directory %s once the UID was given back; want 0:0 1700, closed", order, got)
		}
		p := set.UIDPool()
		p.mu.Lock()
		names := len(p.last)
		p.mu.Unlock()
		if names != 0 {
			t.Errorf("%s: the pool still remembers %d service names", order, names)
		}
	}
}

// The stop of a dynamic-user service does not close a directory while
// another service's directory lies inside it and that service is not
// stopped. A service stopped with processes left in its cgroup was not
// counted: the stop of the outer service closed a/ over the a/b those
// processes still work in, "cut off from nothing" as the comment had
// it. Its directory counts as in use while its UID is held for them;
// the outer service's UID stays kept meanwhile and goes back at its
// next stop, or its unload, once they are gone.
func TestStopLeavesOpenAParentOfADirWithProcessesLeft(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	cg, populated := fakeCgroup(t)
	populated(true)
	outerDir := stateDir(t)
	innerDir := process.ServiceDir{Path: filepath.Join(outerDir.Path, "b"), Base: outerDir.Base, Mode: 0o755, Kind: "state"}
	set, _ := newTestSet()
	pool := set.UIDPool()

	outer, outerUID := dirService(t, set, "outer", true, 0, outerDir)
	inner := NewInternalService(set, "inner")
	set.AddService(inner)
	inner.Record().SetDynamicUser(true)
	inner.Record().SetCgroupPath(cg)
	inner.Record().SetServiceDirs([]process.ServiceDir{innerDir}, 0)
	set.StartService(inner)
	innerUID := startDirsAs(t, set, inner, 0)
	set.StopService(inner)
	if !pool.InUse(innerUID) {
		t.Fatalf("fixture: inner's UID %d released with processes left", innerUID)
	}
	open := ownerMode(t, outerDir.Path)

	set.StopService(outer)
	if got := ownerMode(t, outerDir.Path); got != open {
		t.Errorf("the outer directory went from %s to %s at the outer service's stop, over a directory whose processes still run", open, got)
	}
	if !pool.InUse(outerUID) {
		t.Errorf("the outer service's UID %d was given back with its directory left open", outerUID)
	}
	// The processes gone, the unload closes the directory and both
	// UIDs are back.
	populated(false)
	set.UnloadService(outer)
	if got, want := ownerMode(t, outerDir.Path), fmt.Sprintf("0:%d 0700", outerUID); got != want {
		t.Errorf("outer directory %s after the unload; want %s", got, want)
	}
	if n := poolInUse(set); n != 0 {
		t.Errorf("%d UIDs in use after the processes ended and the outer service was unloaded; want 0 (%s)", n, poolCounts(set))
	}
}
