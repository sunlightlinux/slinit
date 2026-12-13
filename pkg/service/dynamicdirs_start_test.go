package service

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// startDirsAs does to a service's directories what its start does:
// the UID from the pool when it is dynamic (run-as uid otherwise), the
// ExecParams of the record, process.EnsureServiceDirs. It returns the
// UID the directories were prepared for.
func startDirsAs(t *testing.T, set *ServiceSet, svc *InternalService, uid uint32) uint32 {
	t.Helper()
	rec := svc.Record()
	if rec.DynamicUser() {
		set.queueMu.Lock()
		err := rec.allocateDynamicUID()
		set.queueMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		uid = rec.DynamicUID()
	}
	var params process.ExecParams
	set.queueMu.Lock()
	rec.ApplyProcessAttrs(&params)
	set.queueMu.Unlock()
	params.RunAsUID, params.RunAsGID = uid, uid
	if err := process.EnsureServiceDirs(params); err != nil {
		t.Fatalf("service %s: directories: %v", svc.Name(), err)
	}
	return uid
}

// dirService loads a service naming dirs and starts it, directories
// included.
func dirService(t *testing.T, set *ServiceSet, name string, dynamic bool, uid uint32, dirs ...process.ServiceDir) (*InternalService, uint32) {
	t.Helper()
	svc := NewInternalService(set, name)
	set.AddService(svc)
	svc.Record().SetDynamicUser(dynamic)
	svc.Record().SetServiceDirs(dirs, 0)
	set.StartService(svc)
	return svc, startDirsAs(t, set, svc, uid)
}

func uidOf(t *testing.T, path string) uint32 {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st.Uid
}

// fileOf makes path a file of uid's.
func fileOf(t *testing.T, path string, uid uint32) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(path, int(uid), int(uid)); err != nil {
		t.Skipf("uid %d not mapped: %v", uid, err)
	}
}

// stalePoolUID is a UID of the pool no service of the set holds: the
// owner a directory was left with by a service that ran under it.
func stalePoolUID(t *testing.T, set *ServiceSet) uint32 {
	t.Helper()
	min, max := set.UIDPool().Range()
	for uid := min; uid <= max; uid++ {
		if !set.UIDPool().InUse(uid) {
			return uid
		}
	}
	t.Fatal("no free pool UID")
	return 0
}

// A dynamic-user start whose directory has another owner re-owns the
// tree. A running service's own directory inside it (state-directory =
// app/data under this service's app) was re-owned with the rest: the
// files of a running service changed owner under it. The walk now
// leaves such a directory alone, and knows it by what it is, so a
// rename inside the tree does not bring it back into the walk. Once
// that service has stopped its directory is closed, and a closed
// directory is not entered either: its service's next start takes it.
func TestDynamicStartLeavesARunningServicesNestedDir(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	for _, renamed := range []bool{false, true} {
		base := t.TempDir()
		app := process.ServiceDir{Path: filepath.Join(base, "app"), Base: base, Mode: 0o755, Kind: "state"}
		data := process.ServiceDir{Path: filepath.Join(app.Path, "data"), Base: base, Mode: 0o755, Kind: "state"}
		set, _ := newTestSet()

		inner, innerUID := dirService(t, set, "inner", true, 0, data)
		fileOf(t, filepath.Join(data.Path, "f"), innerUID)
		if err := os.Mkdir(filepath.Join(data.Path, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		fileOf(t, filepath.Join(data.Path, "sub", "g"), innerUID)
		if err := os.Chown(filepath.Join(data.Path, "sub"), int(innerUID), int(innerUID)); err != nil {
			t.Fatal(err)
		}

		// app was left by an earlier run of "outer" under another UID.
		stale := stalePoolUID(t, set)
		fileOf(t, filepath.Join(app.Path, "own"), stale)
		if err := os.Chown(app.Path, int(stale), int(stale)); err != nil {
			t.Fatal(err)
		}
		where := data.Path
		if renamed {
			where = filepath.Join(app.Path, "moved")
			if err := os.Rename(data.Path, where); err != nil {
				t.Fatal(err)
			}
		}

		outer, outerUID := dirService(t, set, "outer", true, 0, app)
		if outerUID == innerUID || outerUID == stale {
			t.Fatalf("fixture: outer got UID %d (inner %d, stale %d)", outerUID, innerUID, stale)
		}
		for _, p := range []string{app.Path, filepath.Join(app.Path, "own")} {
			if u := uidOf(t, p); u != outerUID {
				t.Errorf("renamed=%v: %s is UID %d's after outer's start; want its own, %d", renamed, p, u, outerUID)
			}
		}
		for _, p := range []string{where, filepath.Join(where, "f"), filepath.Join(where, "sub"), filepath.Join(where, "sub", "g")} {
			if u := uidOf(t, p); u != innerUID {
				t.Errorf("renamed=%v: %s of running service 'inner' (UID %d) is UID %d's after outer's start",
					renamed, p, innerUID, u)
			}
		}
		if renamed {
			continue
		}

		// inner stopped: its directory is closed, with the marker that
		// says its contents are inner's UID's. A re-own of app does not
		// go in: taking the files and leaving the marker had inner's
		// next start, under the same UID, skip its walk and run on
		// files outer owned.
		set.StopService(inner)
		set.StopService(outer)
		if err := os.Chown(app.Path, int(stale), int(stale)); err != nil {
			t.Fatal(err)
		}
		set.StartService(outer)
		startDirsAs(t, set, outer, 0)
		if u := uidOf(t, filepath.Join(data.Path, "f")); u != innerUID {
			t.Errorf("%s in the stopped service's closed directory is UID %d's after a re-own of the tree around it; want %d's still",
				filepath.Join(data.Path, "f"), u, innerUID)
		}
		set.StartService(inner)
		if got := startDirsAs(t, set, inner, 0); got != innerUID {
			t.Fatalf("fixture: inner restarted as %d; want %d", got, innerUID)
		}
		for _, p := range []string{data.Path, filepath.Join(data.Path, "f"), filepath.Join(data.Path, "sub", "g")} {
			if u := uidOf(t, p); u != innerUID {
				t.Errorf("%s is UID %d's after inner started again as %d", p, u, innerUID)
			}
		}
	}
}

// What a start hands the directory code: the directories of the other
// services that are not stopped, as their starts opened them, and
// nothing of a stopped one or of its own.
func TestApplyProcessAttrsListsOtherRunningServicesDirs(t *testing.T) {
	base := t.TempDir()
	dir := func(n string) process.ServiceDir {
		return process.ServiceDir{Path: filepath.Join(base, n), Base: base, Mode: 0o755, Kind: "state"}
	}
	set, _ := newTestSet()
	a, _ := dirService(t, set, "a", false, 0, dir("a"))
	b, _ := dirService(t, set, "b", false, 0, dir("b"))
	none := NewInternalService(set, "none")
	set.AddService(none)
	set.StartService(none)

	id := func(n string) process.DirID {
		var st syscall.Stat_t
		if err := syscall.Stat(filepath.Join(base, n), &st); err != nil {
			t.Fatal(err)
		}
		return process.DirID{Dev: uint64(st.Dev), Ino: st.Ino}
	}
	others := func(svc *InternalService) []process.DirID {
		var p process.ExecParams
		set.queueMu.Lock()
		svc.Record().ApplyProcessAttrs(&p)
		set.queueMu.Unlock()
		if p.OtherServiceDirs == nil {
			return nil
		}
		ids, _ := p.OtherServiceDirs()
		return ids
	}
	if got := others(a); len(got) != 1 || got[0] != id("b") {
		t.Errorf("a is handed %v; want b's directory %v only", got, id("b"))
	}
	if got := others(none); got != nil {
		t.Errorf("a service without directories is handed %v; want nothing (and no list made)", got)
	}
	set.StopService(b)
	if got := others(a); len(got) != 0 {
		t.Errorf("a is handed %v after b stopped; want nothing", got)
	}
	if b.Record().dirIDs != nil {
		t.Error("a stopped service keeps what its directories were")
	}
}

// A dynamic-user service stopped, its directory closed and its UID
// back in the pool; then dynamic-user is turned off (a reload while it
// is stopped) and it starts again, or a service that is not
// dynamic-user and names the same directory starts. The start opened
// the directory with every file in it still the released UID's, which
// the pool gives to the next dynamic-user service. The start is now
// told the pool's range and takes the files over. While a
// dynamic-user service that names the directory runs, its files are
// left to it.
func TestStaticStartTakesOverWhatADynamicServiceLeft(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	const runAs = 65534
	base := t.TempDir()
	d := process.ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o755, Kind: "state"}
	secret := filepath.Join(d.Path, "secret")
	set, _ := newTestSet()

	// The same service, dynamic-user turned off while it is stopped.
	x, xUID := dirService(t, set, "x", true, 0, d)
	fileOf(t, secret, xUID)
	set.StopService(x)
	if set.UIDPool().InUse(xUID) {
		t.Fatalf("fixture: UID %d not released at stop", xUID)
	}
	if u, m := modeOwner(t, d.Path); u != 0 || m != 0o700 {
		t.Fatalf("fixture: directory %d %v after the stop; want closed", u, m)
	}
	x.Record().SetDynamicUser(false)
	set.StartService(x)
	startDirsAs(t, set, x, runAs)
	if u := uidOf(t, secret); u != runAs {
		t.Errorf("after a start with dynamic-user off the secret is UID %d's (the pool's, released: %v); want the service's, %d",
			u, !set.UIDPool().InUse(u), runAs)
	}
	if u, m := modeOwner(t, d.Path); u != runAs || m != 0o755 {
		t.Errorf("directory %d %v; want %d 0755", u, m, runAs)
	}
	set.StopService(x)

	// Another service, not dynamic-user (a root one: its start leaves
	// the directory's owner as it is), naming a directory a running
	// dynamic-user service owns: nothing in it changes hands.
	d2 := process.ServiceDir{Path: filepath.Join(base, "y"), Base: base, Mode: 0o755, Kind: "state"}
	secret = filepath.Join(d2.Path, "secret")
	dyn, dynUID := dirService(t, set, "dyn", true, 0, d2)
	fileOf(t, secret, dynUID)
	static, _ := dirService(t, set, "static", false, 0, d2)
	if u := uidOf(t, secret); u != dynUID {
		t.Errorf("a running dynamic-user service's file passed to UID %d at the start of a service sharing its directory", u)
	}
	// The dynamic one stops while the other runs: the directory
	// cannot be closed and its UID stays reserved for it. The files
	// are still its own, and a later start of the other service,
	// both stopped by then, leaves them to it.
	set.StopService(dyn)
	if !set.UIDPool().InUse(dynUID) {
		t.Fatalf("fixture: UID %d released while a running service names its directory", dynUID)
	}
	set.StopService(static)
	set.StartService(static)
	startDirsAs(t, set, static, 0)
	if u := uidOf(t, secret); u != dynUID {
		t.Errorf("the file of a stopped service whose UID %d stays reserved passed to UID %d", dynUID, u)
	}
	// Its next stop, with nobody else on the directory, closes it and
	// releases the UID; the next static start takes over.
	set.StopService(static)
	set.StartService(dyn)
	if got := startDirsAs(t, set, dyn, 0); got != dynUID {
		t.Fatalf("fixture: dyn restarted as %d; want its reserved %d", got, dynUID)
	}
	set.StopService(dyn)
	if set.UIDPool().InUse(dynUID) {
		t.Fatalf("fixture: UID %d not released once its directory closed", dynUID)
	}
	set.StartService(static)
	startDirsAs(t, set, static, 0)
	if u := uidOf(t, secret); u != 0 {
		t.Errorf("with the dynamic-user service stopped and its UID released the secret is UID %d's after the static start; want root's", u)
	}
	if u, m := modeOwner(t, d2.Path); u != 0 || m != 0o755 {
		t.Errorf("directory %d %v; want 0 0755", u, m)
	}
}

// The pool's range goes with every start that has directories, and
// with no other: process.EnsureServiceDirs looks into nothing without
// it.
func TestApplyProcessAttrsPoolRangeForStaticStarts(t *testing.T) {
	base := t.TempDir()
	set, _ := newTestSet()
	withDirs, _ := dirService(t, set, "a", false, 0, process.ServiceDir{Path: filepath.Join(base, "a"), Base: base, Mode: 0o755, Kind: "state"})
	none := NewInternalService(set, "none")
	set.AddService(none)
	min, max := set.UIDPool().Range()
	var p process.ExecParams
	withDirs.Record().ApplyProcessAttrs(&p)
	if p.DynamicUser || p.DynamicUIDMin != min || p.DynamicUIDMax != max {
		t.Errorf("static service with directories: DynamicUser %v, range %d..%d; want false, %d..%d",
			p.DynamicUser, p.DynamicUIDMin, p.DynamicUIDMax, min, max)
	}
	p = process.ExecParams{}
	none.Record().ApplyProcessAttrs(&p)
	if p.DynamicUIDMin != 0 || p.DynamicUIDMax != 0 {
		t.Errorf("service without directories carries the range %d..%d", p.DynamicUIDMin, p.DynamicUIDMax)
	}
	// A dynamic-user service that holds no UID is not a static one:
	// no range, so nothing of its tree can pass to its static user.
	withDirs.Record().SetDynamicUser(true)
	p = process.ExecParams{}
	withDirs.Record().ApplyProcessAttrs(&p)
	if p.DynamicUser || p.DynamicUIDMin != 0 || p.DynamicUIDMax != 0 {
		t.Errorf("dynamic-user service without a UID: DynamicUser %v, range %d..%d; want false and none",
			p.DynamicUser, p.DynamicUIDMin, p.DynamicUIDMax)
	}
}

// Two dynamic-user services naming the same directory: the second
// one's start re-owned the whole tree from the first while it ran
// ("r=64437 a=63724: file now 63724"). Two UIDs cannot both own it:
// the start is refused and nothing of the running service's changes.
// With the first one stopped (directory closed, UID released) the
// second starts and takes the tree.
func TestTwoDynamicUserServicesSharingOneDirectory(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	base := t.TempDir()
	d := process.ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o755, Kind: "state"}
	f := filepath.Join(d.Path, "f")
	set, _ := newTestSet()
	r, rUID := dirService(t, set, "r", true, 0, d)
	fileOf(t, f, rUID)

	a := NewInternalService(set, "a")
	set.AddService(a)
	a.Record().SetDynamicUser(true)
	a.Record().SetServiceDirs([]process.ServiceDir{d}, 0)
	set.StartService(a)
	start := func() (uint32, error) {
		rec := a.Record()
		set.queueMu.Lock()
		err := rec.allocateDynamicUID()
		var params process.ExecParams
		rec.ApplyProcessAttrs(&params)
		set.queueMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		params.RunAsUID, params.RunAsGID = rec.DynamicUID(), rec.DynamicUID()
		return rec.DynamicUID(), process.EnsureServiceDirs(params)
	}
	aUID, err := start()
	if aUID == rUID {
		t.Fatalf("fixture: the pool gave both services UID %d", aUID)
	}
	if err == nil {
		t.Errorf("r=%d a=%d: the second service's start went on; file now UID %d's, directory %d's",
			rUID, aUID, uidOf(t, f), uidOf(t, d.Path))
	}
	if u := uidOf(t, f); u != rUID {
		t.Errorf("running r's file passed to UID %d", u)
	}
	if u := uidOf(t, d.Path); u != rUID {
		t.Errorf("running r's directory passed to UID %d", u)
	}
	// r stopped: closed and released, and a's start takes the tree.
	set.StopService(a)
	set.StopService(r)
	if set.UIDPool().InUse(rUID) {
		t.Fatalf("fixture: r's UID %d not released", rUID)
	}
	set.StartService(a)
	aUID, err = start()
	if err != nil {
		t.Fatalf("a's start with r stopped: %v", err)
	}
	if u := uidOf(t, f); u != aUID {
		t.Errorf("with r stopped the file is UID %d's after a's start; want a's, %d", u, aUID)
	}
}
