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
// names is left alone. The start's ExecParams say the UID is dynamic.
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
	if set.UIDPool().InUse(uid) {
		t.Error("UID not released at stop")
	}
}
