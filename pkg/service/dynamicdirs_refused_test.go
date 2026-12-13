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
			if !pool.HoldWhileCgroupPopulated(uid, cg, false) {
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
