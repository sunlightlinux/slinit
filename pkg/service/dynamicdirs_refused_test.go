package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// These tests start real services (a sleep under the UID the pool
// gave), so that a refused start goes the way it does in slinit: the
// failed exec, Stopped(), stopDynamicUID.

// ownerMode is "uid:gid mode" of path.
func ownerMode(t *testing.T, path string) string {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d:%d %04o", st.Uid, st.Gid, st.Mode&0o7777)
}

// dirSleeper loads a process service naming dirs: dynamic-user, or
// running as runAs (0: root).
func dirSleeper(set *ServiceSet, name string, dynamic bool, runAs uint32, dirs ...process.ServiceDir) *ProcessService {
	p := NewProcessService(set, name)
	set.AddService(p)
	p.SetCommand([]string{"/bin/sleep", "300"})
	p.Record().SetDynamicUser(dynamic)
	if runAs != 0 {
		p.SetRunAs(runAs, runAs)
	}
	p.Record().SetServiceDirs(dirs, 0)
	return p
}

// settled waits for svc to be started or stopped.
func settled(svc Service) ServiceState {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if s := svc.State(); s == StateStarted || s == StateStopped {
			return s
		}
		time.Sleep(time.Millisecond)
	}
	return svc.State()
}

func startAndSettle(set *ServiceSet, svc Service) ServiceState {
	set.StartService(svc)
	return settled(svc)
}

func stopAndSettle(t *testing.T, set *ServiceSet, svc Service) {
	t.Helper()
	set.StopService(svc)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && svc.State() != StateStopped {
		time.Sleep(time.Millisecond)
	}
	if svc.State() != StateStopped {
		t.Fatalf("%s did not stop: %v", svc.Name(), svc.State())
	}
}

func poolInUse(set *ServiceSet) int {
	p := set.UIDPool()
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.inUse)
}

func stateDir(t *testing.T) process.ServiceDir {
	t.Helper()
	base := t.TempDir()
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	return process.ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o755, Kind: "state"}
}

// A dynamic-user start refused for its directory (another running
// service's, under another UID) kept its UID "because a directory of it
// could not be closed": the directory was listed as the UID's before
// the start got to it, and the stop that follows a refused start found
// it in use. The service had never run. One UID stayed with each such
// name, and with the name unloaded nothing gave it back: 5,000 distinct
// refused names left the pool with all 4336 UIDs in use. A refused
// start leaves the pool as it found it.
func TestRefusedDynamicStartsDoNotKeepUIDs(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	d := stateDir(t)
	set, _ := newTestSet()
	holder := dirSleeper(set, "holder", true, 0, d)
	if st := startAndSettle(set, holder); st != StateStarted {
		t.Fatalf("holder: %v", st)
	}
	defer stopAndSettle(t, set, holder)
	before := poolInUse(set)
	dirBefore := ownerMode(t, d.Path)

	// One name, refused again and again.
	same := dirSleeper(set, "same", true, 0, d)
	for i := 0; i < 5000; i++ {
		if st := startAndSettle(set, same); st != StateStopped {
			t.Fatalf("start %d of a second dynamic-user service on the holder's directory: %v; want refused", i, st)
		}
	}
	if n := poolInUse(set); n != before {
		t.Errorf("after 5000 refused starts of one name the pool has %d UIDs in use; want %d, as before them", n, before)
	}
	if uid, _, ok := set.UIDPool().ReservedFor("same"); ok {
		t.Errorf("UID %d is kept reserved for a service that never ran", uid)
	}

	// 5,000 names (a template's instances), each refused, then unloaded.
	for i := 0; i < 5000; i++ {
		c := dirSleeper(set, fmt.Sprintf("w@%d", i), true, 0, d)
		if st := startAndSettle(set, c); st != StateStopped {
			t.Fatalf("w@%d: %v; want refused", i, st)
		}
		set.UnloadService(c)
	}
	if n := poolInUse(set); n != before {
		min, max := set.UIDPool().Range()
		t.Errorf("after 5000 refused names, each unloaded, the pool has %d of %d UIDs in use; want %d, as before them",
			n, max-min+1, before)
	}
	got, err := set.UIDPool().Allocate("probe")
	if err != nil {
		t.Errorf("the pool gives no UID after the refused starts: %v", err)
	}
	set.UIDPool().Release(got)
	if now := ownerMode(t, d.Path); now != dirBefore {
		t.Errorf("the holder's directory went from %s to %s under the refused starts", dirBefore, now)
	}
}

// A pool with no UID left also says how many UIDs are kept for a
// directory that could not be closed, and whose: before, only those
// held for a populated cgroup were named, and a pool full of the other
// kind said nothing an operator could act on.
func TestUIDPoolExhaustedNamesDirectoryReservations(t *testing.T) {
	pool := NewUIDPool(61184, 61187)
	dir := []process.ServiceDir{{Path: "/var/lib/x", Kind: "state"}}
	for _, name := range []string{"alpha", "beta", "gamma", "delta"} {
		uid, err := pool.Allocate(name)
		if err != nil {
			t.Fatal(err)
		}
		switch name {
		case "alpha", "beta":
			pool.Reserve(uid, dir)
		case "gamma":
			cg, populated := fakeCgroup(t)
			populated(true)
			if !pool.HoldWhileCgroupPopulated(uid, []string{cg}, false, nil) {
				t.Fatal("gamma: UID not held with its cgroup populated")
			}
		}
	}
	_, err := pool.Allocate("one-more")
	if err == nil {
		t.Fatal("a full pool gave a UID")
	}
	msg := err.Error()
	if !strings.Contains(msg, "2 kept for stopped services with a directory that could not be closed: alpha, beta") {
		t.Errorf("error does not count and name the UIDs kept for a directory: %s", msg)
	}
	if !strings.Contains(msg, "1 held for stopped services whose cgroup still has processes: gamma") {
		t.Errorf("error does not keep the UIDs held for a cgroup apart: %s", msg)
	}
	if strings.Contains(msg, "delta") {
		t.Errorf("error names a running service: %s", msg)
	}
}

// The sequence a review ran, step by step. w@1 runs on the directory;
// w@2, naming the same one, is refused. The refused w@2 kept a UID for
// the directory, so when w@1 had stopped, lost its UID to another
// service and started again, it was itself refused for "another
// service that keeps its UID reserved": w@2, which had never run. And
// that refused start's own stop then closed the directory as if it had
// been w@1's this time: root:<w@1's old GID> 0700 became root:root
// 1700, the marker gone. A refused start now leaves no reservation and
// touches nothing, so the owner starts again.
func TestRefusedStartLeavesTheDirectoryToItsOwner(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	d := stateDir(t)
	set, _ := newTestSet()
	pool := set.UIDPool()

	w1 := dirSleeper(set, "w@1", true, 0, d)
	if st := startAndSettle(set, w1); st != StateStarted {
		t.Fatalf("w@1: %v", st)
	}
	uid1 := w1.Record().DynamicUID()
	running := fmt.Sprintf("%d:%d 0755", uid1, uid1)
	if got := ownerMode(t, d.Path); got != running {
		t.Fatalf("w@1 running: directory %s; want %s", got, running)
	}

	w2 := dirSleeper(set, "w@2", true, 0, d)
	if st := startAndSettle(set, w2); st != StateStopped {
		t.Fatalf("w@2 on w@1's directory: %v; want refused", st)
	}
	if got := ownerMode(t, d.Path); got != running {
		t.Errorf("w@2 refused: directory %s; want %s, unchanged", got, running)
	}
	if uid, _, ok := pool.ReservedFor("w@2"); ok {
		t.Errorf("w@2 refused: UID %d kept reserved for it", uid)
	}
	if n := poolInUse(set); n != 1 {
		t.Errorf("w@2 refused: %d UIDs in use; want 1 (w@1's)", n)
	}

	stopAndSettle(t, set, w1)
	closed := fmt.Sprintf("0:%d 0700", uid1)
	if got := ownerMode(t, d.Path); got != closed {
		t.Fatalf("w@1 stopped: directory %s; want %s", got, closed)
	}
	if pool.InUse(uid1) {
		t.Fatalf("w@1 stopped: UID %d not released", uid1)
	}

	// Another service takes the UID w@1 had.
	pool.mu.Lock()
	pool.last["thief"] = uid1
	pool.mu.Unlock()
	if got, err := pool.Allocate("thief"); err != nil || got != uid1 {
		t.Fatalf("fixture: thief got %d, %v; want %d", got, err, uid1)
	}

	// w@1 again, under another UID: nobody else holds the directory.
	if st := startAndSettle(set, w1); st != StateStarted {
		t.Fatalf("w@1 started again with w@2 never having run: %v; directory %s", st, ownerMode(t, d.Path))
	}
	uid1b := w1.Record().DynamicUID()
	if uid1b == uid1 || uid1b == 0 {
		t.Fatalf("fixture: w@1 runs as %d again", uid1b)
	}
	if got, want := ownerMode(t, d.Path), fmt.Sprintf("%d:%d 0755", uid1b, uid1b); got != want {
		t.Errorf("w@1 started again: directory %s; want %s", got, want)
	}
	stopAndSettle(t, set, w1)
}

// "A refused start changes nothing in the directory", where the other
// service is stopped and holds the directory through its reserved UID
// alone. The stop that follows the refused start asked a different
// question (does a service that is not stopped name it?), got "no", and
// closed the directory: the holder's open directory, <its UID> 0755,
// became root:root 1700.
func TestRefusedStartChangesNothingInAHeldDirectory(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	d := stateDir(t)
	set, _ := newTestSet()
	pool := set.UIDPool()

	app := dirSleeper(set, "app", true, 0, d)
	if st := startAndSettle(set, app); st != StateStarted {
		t.Fatalf("app: %v", st)
	}
	appUID := app.Record().DynamicUID()
	side := dirSleeper(set, "side", false, 0, d) // a root service on the same directory
	if st := startAndSettle(set, side); st != StateStarted {
		t.Fatalf("side: %v", st)
	}
	stopAndSettle(t, set, app)
	if _, _, ok := pool.ReservedFor("app"); !ok {
		t.Fatal("fixture: app's UID not kept while side runs on its directory")
	}
	stopAndSettle(t, set, side)
	held := fmt.Sprintf("%d:%d 0755", appUID, appUID)
	if got := ownerMode(t, d.Path); got != held {
		t.Fatalf("fixture: directory %s; want %s", got, held)
	}
	inUse := poolInUse(set)

	x := dirSleeper(set, "x", true, 0, d)
	if st := startAndSettle(set, x); st != StateStopped {
		t.Fatalf("x on the directory app's UID is kept for: %v; want refused", st)
	}
	if got := ownerMode(t, d.Path); got != held {
		t.Errorf("after the refused start the directory is %s; want %s, unchanged", got, held)
	}
	if n := poolInUse(set); n != inUse {
		t.Errorf("after the refused start %d UIDs in use; want %d", n, inUse)
	}
	if uid, _, ok := pool.ReservedFor("app"); !ok || uid != appUID {
		t.Errorf("app's UID %d no longer kept for it (%d, %v)", appUID, uid, ok)
	}
}

// A refused restart of a service whose UID was kept for the directory
// since its last run: the refusal and the stop that follows must agree
// that the directory is another service's. They asked two questions
// (the start: what did other services' starts open; the stop: what do
// other services name now), and a running service that no longer names
// the directory it opened (a reload) answered them differently: the
// start was refused for the sidecar's directory, and the stop closed
// it under the sidecar, root:root 1700, and released the UID with the
// service's files still in it. The directory a start was refused for is
// now left as it is, and the UID stays kept, as it was.
func TestRefusedRestartKeepsItsReservationAndTheDirectory(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	const sidecar = 65534
	d := stateDir(t)
	elsewhere := stateDir(t)
	set, _ := newTestSet()
	pool := set.UIDPool()

	app := dirSleeper(set, "app", true, 0, d)
	if st := startAndSettle(set, app); st != StateStarted {
		t.Fatalf("app: %v", st)
	}
	appUID := app.Record().DynamicUID()
	side := dirSleeper(set, "side", false, sidecar, d)
	if st := startAndSettle(set, side); st != StateStarted {
		t.Fatalf("side: %v", st)
	}
	defer stopAndSettle(t, set, side)
	stopAndSettle(t, set, app)
	if uid, _, ok := pool.ReservedFor("app"); !ok || uid != appUID {
		t.Fatalf("fixture: app's UID %d not kept while side runs (%d, %v)", appUID, uid, ok)
	}
	sides := fmt.Sprintf("%d:%d 0755", sidecar, sidecar)
	if got := ownerMode(t, d.Path); got != sides {
		t.Fatalf("fixture: directory %s; want %s", got, sides)
	}
	// side, still running in the directory, is reloaded to name another.
	side.Record().SetServiceDirs([]process.ServiceDir{elsewhere}, 0)

	if st := startAndSettle(set, app); st != StateStopped {
		t.Fatalf("app restarted while side runs in the directory: %v; want refused", st)
	}
	if got := ownerMode(t, d.Path); got != sides {
		t.Errorf("after the refused restart the directory is %s; want %s, unchanged", got, sides)
	}
	if uid, dirs, ok := pool.ReservedFor("app"); !ok || uid != appUID || len(dirs) != 1 || dirs[0].Path != d.Path {
		t.Errorf("after the refused restart app's UID %d is not kept for the directory as before: %d %v %v", appUID, uid, dirs, ok)
	}
}

// The stop does not count a stopped holder (closing cuts it off from
// nothing), the start does. So a service whose own UID was kept for a
// directory that a stopped service holds as well is refused at start,
// and its stop would then find the directory free to close: what makes
// the two agree is that the directory a start was refused for is never
// closed by that start's stop. Two services do not come to hold one
// directory this way through starts alone, since the second is
// refused; the pool is given the second claim by hand here, as a
// directory moved under another service's name would leave it.
func TestRefusedStartWithAKeptUIDLeavesAHeldDirectory(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	d := stateDir(t)
	set, _ := newTestSet()
	pool := set.UIDPool()

	app := dirSleeper(set, "app", true, 0, d)
	if st := startAndSettle(set, app); st != StateStarted {
		t.Fatalf("app: %v", st)
	}
	appUID := app.Record().DynamicUID()
	side := dirSleeper(set, "side", false, 0, d)
	if st := startAndSettle(set, side); st != StateStarted {
		t.Fatalf("side: %v", st)
	}
	stopAndSettle(t, set, app)
	stopAndSettle(t, set, side)
	held := fmt.Sprintf("%d:%d 0755", appUID, appUID)
	if got := ownerMode(t, d.Path); got != held {
		t.Fatalf("fixture: directory %s; want %s", got, held)
	}

	x := dirSleeper(set, "x", true, 0, d)
	xUID, err := pool.Allocate("x")
	if err != nil {
		t.Fatal(err)
	}
	pool.Reserve(xUID, []process.ServiceDir{d})

	if st := startAndSettle(set, x); st != StateStopped {
		t.Fatalf("x on the directory app's UID is kept for: %v; want refused", st)
	}
	if got := ownerMode(t, d.Path); got != held {
		t.Errorf("after the refused start the directory is %s; want %s, unchanged", got, held)
	}
	if uid, dirs, ok := pool.ReservedFor("x"); !ok || uid != xUID || len(dirs) != 1 {
		t.Errorf("x's UID %d is no longer kept for the directory as before the refused start: %d %v %v", xUID, uid, dirs, ok)
	}
}
