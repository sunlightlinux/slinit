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
