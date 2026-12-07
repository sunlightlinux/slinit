package service

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A dynamic-user service's stop closes its directories before the UID
// goes back to the pool: root's, 0700, the service's GID kept as the
// marker the next start reads. A directory another running service
// names is left alone, and the UID then stays reserved for the
// service. The start's ExecParams say the UID is dynamic, and carry
// the pool's range.
func TestDynamicUserStopClosesServiceDirs(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	base := t.TempDir()
	own := process.ServiceDir{Path: filepath.Join(base, "dyn"), Base: base, Mode: 0o755, Kind: "state"}
	shared := process.ServiceDir{Path: filepath.Join(base, "shared"), Base: base, Mode: 0o755, Kind: "cache"}

	set, _ := newTestSet()
	svc := NewInternalService(set, "dyn")
	set.AddService(svc)
	other := NewInternalService(set, "other")
	set.AddService(other)
	other.Record().SetServiceDirs([]process.ServiceDir{shared}, 0)
	set.StartService(other)

	rec := svc.Record()
	rec.SetDynamicUser(true)
	rec.SetServiceDirs([]process.ServiceDir{own, shared}, 0)
	set.StartService(svc)
	set.queueMu.Lock()
	err := rec.allocateDynamicUID()
	set.queueMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	uid := rec.DynamicUID()
	var params process.ExecParams
	rec.ApplyProcessAttrs(&params)
	if !params.DynamicUser {
		t.Error("ExecParams.DynamicUser not set for a dynamic-user start")
	}
	if min, max := set.UIDPool().Range(); params.DynamicUIDMin != min || params.DynamicUIDMax != max {
		t.Errorf("ExecParams pool range %d..%d; want %d..%d", params.DynamicUIDMin, params.DynamicUIDMax, min, max)
	}
	for _, d := range []string{own.Path, shared.Path} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(d, int(uid), int(uid)); err != nil {
			t.Skipf("uid %d not mapped: %v", uid, err)
		}
	}

	set.StopService(svc)
	if svc.State() != StateStopped {
		t.Fatalf("state %v; want STOPPED", svc.State())
	}
	fi, err := os.Stat(own.Path)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	if st.Uid != 0 || st.Gid != uid || fi.Mode().Perm() != 0o700 {
		t.Errorf("own directory %d:%d %v after stop; want 0:%d 0700", st.Uid, st.Gid, fi.Mode().Perm(), uid)
	}
	fi, err = os.Stat(shared.Path)
	if err != nil {
		t.Fatal(err)
	}
	if st := fi.Sys().(*syscall.Stat_t); st.Uid != uid || fi.Mode().Perm() != 0o755 {
		t.Errorf("directory another running service names closed: %d %v", st.Uid, fi.Mode().Perm())
	}
	// The shared directory is still uid's and open: the UID must not
	// reach another service. It stays reserved for "dyn".
	pool := set.UIDPool()
	if !pool.InUse(uid) {
		t.Fatal("UID released at stop although a directory of it stayed open")
	}
	if got, err := pool.Allocate("intruder"); err != nil || got == uid {
		t.Errorf("another service got %d (%v); the reserved UID %d must not be handed out", got, err, uid)
	}
	// Its next start gets the UID back; once nothing else uses the
	// shared directory, its stop closes both and releases the UID.
	set.StopService(other)
	set.StartService(svc)
	set.queueMu.Lock()
	err = rec.allocateDynamicUID()
	set.queueMu.Unlock()
	if err != nil || rec.DynamicUID() != uid {
		t.Fatalf("restart got UID %d (%v); want the reserved %d", rec.DynamicUID(), err, uid)
	}
	set.StopService(svc)
	if pool.InUse(uid) {
		t.Error("UID not released once every directory was closed")
	}
	if fi, err := os.Stat(shared.Path); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("shared directory not closed once free: %v %v", fi.Mode(), err)
	}
}

// A service unloaded while its UID is reserved: the unload closes the
// directories again and releases the UID if they all close, and keeps
// it reserved otherwise; another service never gets it.
func TestDynamicUserUnloadReservedUID(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	base := t.TempDir()
	shared := process.ServiceDir{Path: filepath.Join(base, "shared"), Base: base, Mode: 0o755, Kind: "state"}
	for _, free := range []bool{false, true} {
		set, _ := newTestSet()
		other := NewInternalService(set, "other")
		set.AddService(other)
		other.Record().SetServiceDirs([]process.ServiceDir{shared}, 0)
		set.StartService(other)
		svc := NewInternalService(set, "dyn")
		set.AddService(svc)
		rec := svc.Record()
		rec.SetDynamicUser(true)
		rec.SetServiceDirs([]process.ServiceDir{shared}, 0)
		set.StartService(svc)
		set.queueMu.Lock()
		err := rec.allocateDynamicUID()
		set.queueMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		uid := rec.DynamicUID()
		os.RemoveAll(shared.Path)
		if err := os.Mkdir(shared.Path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(shared.Path, int(uid), int(uid)); err != nil {
			t.Skipf("uid %d not mapped: %v", uid, err)
		}
		set.StopService(svc)
		if free {
			set.StopService(other)
		}
		set.UnloadService(svc)
		if got := set.UIDPool().InUse(uid); got == free {
			t.Errorf("directory free=%v: UID in use after unload = %v; want %v", free, got, !free)
		}
	}
}

// A lock-down that fails (here the directory's place holds a plain
// file) leaves the same exposure as one skipped: the UID stays
// reserved.
func TestDynamicUserFailedLockKeepsUID(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	base := t.TempDir()
	d := process.ServiceDir{Path: filepath.Join(base, "dyn"), Base: base, Mode: 0o755, Kind: "state"}
	if err := os.WriteFile(d.Path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	set, _ := newTestSet()
	svc := NewInternalService(set, "dyn")
	set.AddService(svc)
	rec := svc.Record()
	rec.SetDynamicUser(true)
	rec.SetServiceDirs([]process.ServiceDir{d}, 0)
	set.StartService(svc)
	set.queueMu.Lock()
	err := rec.allocateDynamicUID()
	set.queueMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	uid := rec.DynamicUID()
	set.StopService(svc)
	if !set.UIDPool().InUse(uid) {
		t.Error("UID released although closing a directory failed")
	}
}
