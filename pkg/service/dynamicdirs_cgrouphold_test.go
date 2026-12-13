package service

import (
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A dynamic-user service stopped with processes left in its cgroup
// keeps its UID: they still run under it. Its directories were closed
// at the stop, and the pool kept the UID without them, so to every
// other start the directory was nobody's: a service without
// dynamic-user naming it took it over, and the files of processes that
// were still running became root's, or the run-as user's, under them;
// a dynamic-user service naming it re-owned it. The directories of a
// UID held this way are that service's still. A start without
// dynamic-user leaves what is in them, a dynamic-user one is refused,
// and since the first opens the directory with the UID's files in it,
// the UID then stays with its service when the cgroup has emptied.
func TestStartsLeaveADirOfAServiceWithProcessesLeft(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	for _, side := range []uint32{0, 65534} {
		cg, populated := fakeCgroup(t)
		populated(true)
		d := stateDir(t)
		secret := filepath.Join(d.Path, "secret")
		set, _ := newTestSet()
		pool := set.UIDPool()

		dyn := NewInternalService(set, "dyn")
		set.AddService(dyn)
		dyn.Record().SetDynamicUser(true)
		dyn.Record().SetCgroupPath(cg)
		dyn.Record().SetServiceDirs([]process.ServiceDir{d}, 0)
		set.StartService(dyn)
		uid := startDirsAs(t, set, dyn, 0)
		fileOf(t, secret, uid)
		set.StopService(dyn)
		if !pool.InUse(uid) {
			t.Fatalf("fixture: UID %d released with processes left in the cgroup", uid)
		}
		if u, m := modeOwner(t, d.Path); u != 0 || m != 0o700 {
			t.Fatalf("fixture: directory %d %v after the stop; want closed", u, m)
		}

		// Another dynamic-user service naming the directory.
		x := NewInternalService(set, "x")
		set.AddService(x)
		x.Record().SetDynamicUser(true)
		x.Record().SetServiceDirs([]process.ServiceDir{d}, 0)
		set.StartService(x)
		set.queueMu.Lock()
		err := x.Record().allocateDynamicUID()
		var params process.ExecParams
		x.Record().ApplyProcessAttrs(&params)
		set.queueMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		xUID := x.Record().DynamicUID()
		params.RunAsUID, params.RunAsGID = xUID, xUID
		if err := process.EnsureServiceDirs(params); err == nil {
			t.Errorf("side %d: a dynamic-user start took the directory of a service whose processes still run as UID %d: secret is now UID %d's",
				side, uid, uidOf(t, secret))
		}
		set.StopService(x)
		if u := uidOf(t, secret); u != uid {
			t.Fatalf("side %d: after the dynamic-user start the secret is UID %d's; want %d", side, u, uid)
		}

		// A service without dynamic-user naming it.
		static, _ := dirService(t, set, "static", false, side, d)
		if u := uidOf(t, secret); u != uid {
			t.Errorf("side %d: the file of processes still running as UID %d passed to UID %d at the start of a service without dynamic-user",
				side, uid, u)
		}
		// The directory is open now, with that UID's file in it: the
		// UID does not go back to the pool when the cgroup empties.
		populated(false)
		got, err := pool.Allocate("other")
		if err != nil {
			t.Fatal(err)
		}
		pool.Release(got)
		if u := uidOf(t, secret); u == uid && !pool.InUse(uid) {
			t.Errorf("side %d: UID %d went back to the pool while its file lies in a directory the other service opened", side, uid)
		}
		set.StopService(static)
	}
}
