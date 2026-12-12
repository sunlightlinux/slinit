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
// that service has stopped the directory is like any other in the
// tree.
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

		// inner stopped: its directory is closed and nobody's own any
		// more. The next re-own of app takes what a pool UID owns in
		// it, as in any other directory of the tree.
		set.StopService(inner)
		set.StopService(outer)
		if err := os.Chown(app.Path, int(stale), int(stale)); err != nil {
			t.Fatal(err)
		}
		set.StartService(outer)
		outerUID = startDirsAs(t, set, outer, 0)
		if u := uidOf(t, filepath.Join(data.Path, "f")); u != outerUID {
			t.Errorf("%s is UID %d's after a re-own with 'inner' stopped; want outer's, %d",
				filepath.Join(data.Path, "f"), u, outerUID)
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
		return p.OtherServiceDirs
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
