package process

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
)

// staticStart is the start of a service that is not dynamic-user, as
// uid:gid, by a manager that knows the pool's range (testPool) and the
// directories of the other running services.
func staticStart(d ServiceDir, uid, gid uint32, others map[DirID]struct{}) error {
	return ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: uid, gid: gid, leftPool: testPool, others: others})
}

// reachable makes the test's temporary directories searchable by the
// other UIDs, and skips where one above them is not.
func reachable(t *testing.T, dir string) {
	t.Helper()
	root := filepath.Dir(filepath.Dir(dir)) // t.TempDir()
	for _, p := range []string{filepath.Dir(root), root} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p := filepath.Dir(filepath.Dir(root)); p != "/"; p = filepath.Dir(p) {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm()&0o001 == 0 {
			t.Skipf("%s cannot be searched by other users", p)
		}
	}
}

// snapshot is owner, group and mode of everything in and below dir.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var st syscall.Stat_t
		if err := syscall.Lstat(p, &st); err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		m[rel] = fmt.Sprintf("%d:%d %07o", st.Uid, st.Gid, st.Mode)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The hole: a directory closed at a dynamic-user service's stop
// (root:<gid> 0700, the UID back in the pool) is opened again by a
// start that is not dynamic-user, of the same service after a reload
// turned dynamic-user off or of another service naming the directory.
// Only the directory itself was chmodded and chowned: what is in it
// stayed the released UID's, which the pool hands to the next
// dynamic-user service, and that one read and rewrote it. The start
// now takes the contents over with the directory.
func TestStaticStartTakesOverADirClosedAtADynamicStop(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const u1 = 1000
	for _, c := range []struct {
		why      string
		uid, gid uint32
	}{
		{"static start as root", 0, 0},
		{"static start as run-as 3000", 3000, 3000},
	} {
		root := t.TempDir()
		base := filepath.Join(root, "lib")
		d := ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o755, Kind: "state"}
		reachable(t, d.Path)
		secret := filepath.Join(d.Path, "secret")
		if err := ensureServiceDirs([]ServiceDir{d}, u1, u1, testPool); err != nil {
			t.Fatal(err)
		}
		if err := asUID(u1, "sh", "-c", "echo s3cret > "+secret+" && chmod 600 "+secret); err != nil {
			t.Fatalf("X as %d writing its secret: %v", u1, err)
		}
		if err := LockDynamicServiceDir(d, u1, u1); err != nil {
			t.Fatal(err)
		}
		var said []string
		err := ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: c.uid, gid: c.gid, leftPool: testPool,
			warn: func(m string) { said = append(said, m) }})
		if err != nil {
			t.Fatal(err)
		}
		if u, g, m := ownerOf(t, d.Path); u != c.uid || g != c.gid || fullMode(t, d.Path) != 0o755 {
			t.Errorf("%s: directory %d:%d %v; want %d:%d 0755", c.why, u, g, m, c.uid, c.gid)
		}
		if u, g, _ := ownerOf(t, secret); u != c.uid || g != c.gid {
			t.Errorf("%s: the secret is %d:%d's; want the service's, %d:%d", c.why, u, g, c.uid, c.gid)
		}
		if len(said) != 1 {
			t.Errorf("%s: %d lines logged about the take-over; want 1: %q", c.why, len(said), said)
		}
		// Y, another dynamic service, holds U1 now.
		if err := asUID(u1, "sh", "-c", "cat "+secret+" >/dev/null || echo evil > "+secret); err == nil {
			t.Errorf("%s: a stranger holding the recycled UID %d read or rewrote the secret", c.why, u1)
		}
		// The next start finds nothing to do, and says nothing.
		if err := ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: c.uid, gid: c.gid, leftPool: testPool,
			warn: func(m string) { said = append(said, m) }}); err != nil || len(said) != 1 {
			t.Errorf("%s: second start: %v, lines %q", c.why, err, said)
		}
	}
}

// A directory still owned by a pool UID (never closed: dynamic-user
// turned off while the service ran, a power loss; or a configuration
// directory given away by 4.15 to 4.17) is taken over the same way:
// what a pool UID owns becomes the service's, without setuid/setgid,
// and for root without group and other write; entries of root and of
// other users stay, and no link is followed.
func TestStaticStartTakesOverAPoolOwnedTree(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	for _, c := range []struct {
		kind      string
		uid       uint32
		wantLoose uint32 // mode of a 0666 file afterwards
	}{
		{"state", 3000, 0o666},
		{"state", 0, 0o644},
		{"configuration", 3000, 0o666},
		{"configuration", 0, 0o644},
	} {
		why := fmt.Sprintf("%s directory, uid %d", c.kind, c.uid)
		base, dir, outside := stateTree(t, 1000)
		mustWrite(t, filepath.Join(dir, "roots"))
		mustWrite(t, filepath.Join(dir, "users"))
		mustOwn(t, filepath.Join(dir, "users"), 4000, 4000, 0o644)
		mustWrite(t, filepath.Join(dir, "sub", "other"))
		mustOwn(t, filepath.Join(dir, "sub", "other"), 2000, 2000, 0o666)
		d := ServiceDir{Path: dir, Base: base, Mode: 0o750, Kind: c.kind}
		if err := staticStart(d, c.uid, c.uid, nil); err != nil {
			t.Fatalf("%s: %v", why, err)
		}
		for _, f := range []string{"", "secret", "sub", "sub/deeper", "sub/deeper/secret", "suid", "sub/link", "sub/other"} {
			if u, g, _ := ownerOf(t, filepath.Join(dir, f)); u != c.uid || g != c.uid {
				t.Errorf("%s: %s is %d:%d's; want %d:%d", why, f, u, g, c.uid, c.uid)
			}
		}
		if left := poolOwned(t, dir); len(left) != 0 {
			t.Errorf("%s: entries a pool UID still owns: %v", why, left)
		}
		if m := fullMode(t, dir); m != 0o750 {
			t.Errorf("%s: directory mode %04o; want the configured 0750", why, m)
		}
		if m := fullMode(t, filepath.Join(dir, "suid")); m&0o6000 != 0 {
			t.Errorf("%s: a file taken from a pool UID kept mode %04o", why, m)
		}
		if m := fullMode(t, filepath.Join(dir, "sub", "deeper")); m != 0o755 {
			t.Errorf("%s: setgid directory mode %04o; want 0755", why, m)
		}
		if m := fullMode(t, filepath.Join(dir, "sub", "other")); m != c.wantLoose {
			t.Errorf("%s: a 0666 file is %04o; want %04o", why, m, c.wantLoose)
		}
		if u, _, _ := ownerOf(t, filepath.Join(dir, "roots")); u != 0 {
			t.Errorf("%s: root's file passed to %d", why, u)
		}
		if u, _, _ := ownerOf(t, filepath.Join(dir, "users")); u != 4000 {
			t.Errorf("%s: another user's file passed to %d", why, u)
		}
		if u, _, _ := ownerOf(t, outside); u != 0 {
			t.Errorf("%s: a link out of the tree was followed (target now %d's)", why, u)
		}
	}
}

// A directory that shows no sign of a dynamic-user service is treated
// exactly as before, whatever is in it: a start that knows the pool's
// range and one that does not leave the same owners and modes on
// every entry, pool-owned ones included.
func TestStaticStartLeavesOrdinaryDirsAsBefore(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	for _, c := range []struct {
		why        string
		topUID     int
		topGID     int
		topMode    uint32
		uid, gid   uint32
		configured os.FileMode
	}{
		{"the service's own", 3000, 3000, 0o755, 3000, 3000, 0o755},
		{"the service's own, other group", 3000, 4000, 0o700, 3000, 3000, 0o750},
		{"another user's", 4000, 4000, 0o755, 3000, 3000, 0o755},
		{"root's, open, root service", 0, 0, 0o755, 0, 0, 0o755},
		{"root's, 0700, root service", 0, 0, 0o700, 0, 0, 0o700},
		{"root's, 0700, run-as service", 0, 0, 0o700, 3000, 3000, 0o755},
		{"root's, sticky and open", 0, 0, 0o1777, 3000, 3000, 0o755},
		{"root's with a pool group, readable by it", 0, 1000, 0o750, 0, 0, 0o750},
		{"root's with a group below the pool, 0700", 0, 500, 0o700, 0, 0, 0o700},
		{"an account in the pool's range, its own", 1500, 1500, 0o755, 1500, 1500, 0o755},
		{"root's, 0700, the service's group in the pool's range", 0, 1500, 0o700, 0, 1500, 0o700},
	} {
		var got [2]map[string]string
		for i, known := range []bool{false, true} {
			base, dir, _ := stateTree(t, 1000)
			mustWrite(t, filepath.Join(dir, "users"))
			mustOwn(t, filepath.Join(dir, "users"), 4000, 4000, 0o644)
			mustOwn(t, dir, c.topUID, c.topGID, os.FileMode(c.topMode&0o777))
			if err := syscall.Chmod(dir, c.topMode); err != nil {
				t.Fatal(err)
			}
			d := ServiceDir{Path: dir, Base: base, Mode: c.configured, Kind: "state"}
			var err error
			if known {
				err = staticStart(d, c.uid, c.gid, nil)
			} else {
				err = ensureServiceDirs([]ServiceDir{d}, c.uid, c.gid, nil)
			}
			if err != nil {
				t.Fatalf("%s: %v", c.why, err)
			}
			got[i] = snapshot(t, dir)
		}
		if !reflect.DeepEqual(got[0], got[1]) {
			t.Errorf("%s: a start that knows the pool's range changed what one that does not leaves:\n before %v\n now    %v",
				c.why, got[0], got[1])
		}
		if got[1]["secret"] != fmt.Sprintf("1000:1000 %07o", syscall.S_IFREG|0o600) {
			t.Errorf("%s: fixture: the pool UID's file is %s", c.why, got[1]["secret"])
		}
	}
}

// A directory a running dynamic-user service owns, that this service
// names too: its files are that service's and stay so; the directory
// itself is chmodded and chowned as it always was. Another running
// service's directory inside a tree being taken over is not entered.
func TestStaticStartLeavesARunningServicesFiles(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const running, stale, static = 1500, 1000, 3000
	// The same directory.
	base, dir, _ := stateTree(t, running)
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := staticStart(d, static, static, idSet(idOf(t, dir))); err != nil {
		t.Fatal(err)
	}
	if u, _, _ := ownerOf(t, dir); u != static {
		t.Errorf("shared directory owned by %d; want %d as before", u, static)
	}
	for _, f := range []string{"secret", "sub", "sub/deeper/secret", "suid"} {
		if u, _, _ := ownerOf(t, filepath.Join(dir, f)); u != running {
			t.Errorf("%s of the running dynamic-user service passed to %d", f, u)
		}
	}
	if m := fullMode(t, filepath.Join(dir, "suid")); m != 0o6640 {
		t.Errorf("mode of the running service's file changed to %04o", m)
	}
	// Closed, it is nobody's, whoever names it: taken over.
	base, dir, _ = stateTree(t, stale)
	d = ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := LockDynamicServiceDir(d, stale, stale); err != nil {
		t.Fatal(err)
	}
	if err := staticStart(d, static, static, idSet(idOf(t, dir))); err != nil {
		t.Fatal(err)
	}
	if left := poolOwned(t, dir); len(left) != 0 {
		t.Errorf("a closed directory taken over with pool UIDs' entries left: %v", left)
	}
	// A running service's directory inside the tree.
	base, dir, _ = stateTree(t, stale)
	inner := otherTree(t, filepath.Join(dir, "sub"), "data", running, stale)
	d = ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := staticStart(d, static, static, idSet(idOf(t, inner))); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]uint32{"": running, "f": running, "d/g": running, "olds": stale} {
		if u, _, _ := ownerOf(t, filepath.Join(inner, f)); u != want {
			t.Errorf("%s in a running service's directory is %d's after the take-over; want %d's", filepath.Join(inner, f), u, want)
		}
	}
	for _, f := range []string{"", "secret", "sub", "sub/deeper/secret"} {
		if u, _, _ := ownerOf(t, filepath.Join(dir, f)); u != static {
			t.Errorf("%s owned by %d after the take-over; want %d", f, u, static)
		}
	}
}

// A take-over that cannot be completed fails the start and leaves the
// directory closed and marked (root:root, mode 1700): the pool UID
// does not get in, and the next start walks again, a file the first
// walk had not reached included. The same mark is left by a
// dynamic-user re-own that did not end, and by a stop that found the
// directory another UID's: a start that is not dynamic-user takes
// those over as well.
func TestStaticStartResumesAnInterruptedWalk(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const pool, static = 1000, 3000
	for _, c := range []struct {
		why   string
		close func(d ServiceDir) error // leaves the directory closed
	}{
		{"its own take-over, interrupted", func(d ServiceDir) error {
			unmount := roObstacle(t, d.Path, pool)
			defer unmount()
			if err := staticStart(d, static, static, nil); err == nil {
				return fmt.Errorf("a take-over across a read-only mount succeeded")
			}
			return nil
		}},
		{"a dynamic-user re-own, interrupted", func(d ServiceDir) error {
			unmount := roObstacle(t, d.Path, pool)
			defer unmount()
			if err := ensureServiceDirs([]ServiceDir{d}, 2000, 2000, testPool); err == nil {
				return fmt.Errorf("a re-own across a read-only mount succeeded")
			}
			return nil
		}},
		{"a stop that found it another UID's", func(d ServiceDir) error {
			if err := os.Chown(d.Path, 4000, 4000); err != nil {
				return err
			}
			return LockDynamicServiceDir(d, pool, pool)
		}},
	} {
		base, dir, _ := stateTree(t, pool)
		reachable(t, dir)
		d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
		if err := c.close(d); err != nil {
			t.Fatalf("%s: %v", c.why, err)
		}
		if u, g, _ := ownerOf(t, dir); u != 0 || g != 0 || fullMode(t, dir) != walkClosedMode {
			t.Errorf("%s: directory %d:%d %04o; want 0:0 %04o", c.why, u, g, fullMode(t, dir), walkClosedMode)
		}
		if err := asUID(pool, "ls", dir); err == nil {
			t.Errorf("%s: the pool UID can enter the closed directory", c.why)
		}
		late := filepath.Join(dir, "sub", "late")
		mustWrite(t, late)
		mustOwn(t, late, pool, pool, 0o600)
		if err := staticStart(d, static, static, nil); err != nil {
			t.Fatalf("%s: the next start: %v", c.why, err)
		}
		if left := poolOwned(t, dir); len(left) != 0 {
			t.Errorf("%s: entries a pool UID still owns after the resumed walk: %v", c.why, left)
		}
		if u, _, _ := ownerOf(t, dir); u != static || fullMode(t, dir) != 0o755 {
			t.Errorf("%s: directory %d %04o after the resumed walk; want %d 0755", c.why, u, fullMode(t, dir), static)
		}
		if u, _, _ := ownerOf(t, late); u != static {
			t.Errorf("%s: a file the first walk had not reached is %d's", c.why, u)
		}
	}
}

// The take-over against a process still running as the pool UID with
// its working directory in the tree (one that outlived the dynamic
// service): each directory is the new owner's before it is read, so
// what the process does once it sees the walk at work leaves nothing
// of its own behind.
func TestStaticStartAgainstALiveHolder(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const pool, static = 1000, 3000
	base, dir, _ := stateTree(t, pool)
	reachable(t, dir)
	sub := filepath.Join(dir, "sub")
	bigDir(t, sub, holderFiles, pool)
	holder := startAs(t, pool, sub, "sh", "-c", lateWriter)
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := staticStart(d, static, static, nil); err != nil {
		t.Fatal(err)
	}
	finished(t, holder)
	if left := poolOwned(t, dir); len(left) != 0 {
		t.Errorf("the take-over ended with entries a pool UID owns: %v", left)
	}
	if u, _, _ := ownerOf(t, sub); u != static || fullMode(t, sub) != 0o755 {
		t.Errorf("the holder's directory ended UID %d's, mode %04o; want %d's, 0755 as it was", u, fullMode(t, sub), static)
	}
}

// A take-over for a run-as user that does not finish, then a
// dynamic-user start: part of the tree is the run-as user's already,
// and the re-own takes entries of the directory's previous owner, a
// pool UID, or its own. The take-over leaves its UID on the directory
// for the length of the walk (reownPrevXattr), so the re-own takes
// those entries too; the attribute is gone once either completes.
func TestDynamicStartAfterAnInterruptedStaticTakeOver(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const pool, static, dynamic = 1000, 3000, 2000
	saved := reownPrevXattr
	reownPrevXattr = "user.slinit.reown-prev" // trusted.* is refused in a user namespace
	defer func() { reownPrevXattr = saved }()

	base, dir, _ := stateTree(t, pool)
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := syscall.Setxattr(base, reownPrevXattr, []byte("0"), 0); err != nil {
		t.Skipf("this file system takes no %s: %v", reownPrevXattr, err)
	}
	unmount := roObstacle(t, dir, pool)
	if err := staticStart(d, static, static, nil); err == nil {
		t.Fatal("a take-over across a read-only mount succeeded")
	}
	unmount()
	if !hasXattr(dir, reownPrevXattr) {
		t.Errorf("the interrupted take-over left no %s on the directory", reownPrevXattr)
	}
	// What the interrupted walk had reached (readdir order decides
	// which entries; this one surely).
	mustOwn(t, filepath.Join(dir, "secret"), static, static, 0o600)
	if err := ensureServiceDirs([]ServiceDir{d}, dynamic, dynamic, testPool); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"", "secret", "sub", "sub/deeper/secret"} {
		if u, _, _ := ownerOf(t, filepath.Join(dir, f)); u != dynamic {
			t.Errorf("%s is UID %d's after the dynamic-user start; want %d's", filepath.Join(dir, f), u, dynamic)
		}
	}
	if left := ownedBy(t, dir, static); len(left) != 0 {
		t.Errorf("entries the interrupted take-over gave to UID %d were left by the re-own: %v", static, left)
	}
	if hasXattr(dir, reownPrevXattr) {
		t.Errorf("%s left on the directory after a complete re-own", reownPrevXattr)
	}
	// A take-over that completes leaves none either.
	base, dir, _ = stateTree(t, pool)
	d = ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := staticStart(d, static, static, nil); err != nil {
		t.Fatal(err)
	}
	if hasXattr(dir, reownPrevXattr) {
		t.Errorf("%s left on the directory after a complete take-over", reownPrevXattr)
	}
}

// A run-as account whose UID lies in the pool's range takes over a
// directory another pool UID left: the files that are its own already
// keep their setuid/setgid bits, which the take-over drops from what
// it takes.
func TestStaticTakeOverLeavesTheServicesOwnFiles(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const left, own = 1000, 1500
	base, dir, _ := stateTree(t, left)
	mine := filepath.Join(dir, "mine")
	mustWrite(t, mine)
	mustOwn(t, mine, own, own, 0o755)
	if err := syscall.Chmod(mine, 0o6755); err != nil {
		t.Fatal(err)
	}
	mineDir := filepath.Join(dir, "minedir")
	if err := os.Mkdir(mineDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mustOwn(t, mineDir, own, own, 0o755)
	if err := syscall.Chmod(mineDir, 0o2775); err != nil {
		t.Fatal(err)
	}
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := staticStart(d, own, own, nil); err != nil {
		t.Fatal(err)
	}
	if m := fullMode(t, mine); m != 0o6755 {
		t.Errorf("the service's own file is mode %04o after the take-over; want 6755 kept", m)
	}
	if m := fullMode(t, mineDir); m != 0o2775 {
		t.Errorf("the service's own directory is mode %04o after the take-over; want 2775 kept", m)
	}
	if left := ownedBy(t, dir, left); len(left) != 0 {
		t.Errorf("entries of the other pool UID left: %v", left)
	}
	if m := fullMode(t, filepath.Join(dir, "suid")); m&0o6000 != 0 {
		t.Errorf("a file taken from the other pool UID kept mode %04o", m)
	}
}

// Closing a directory sets the mode that marks it before the chown and
// again after: stopped at the chown, it is already closed, and still
// its earlier owner's, which every start recognizes. With the chown
// first it was root's with the mode it had: nothing to go by.
func TestClosingADirMarksItBeforeTheChown(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	saved := closeChown
	defer func() { closeChown = saved }()
	closeChown = func(int, int, int) error { return syscall.EIO }
	for _, c := range []struct {
		why   string
		owner int
		close func(d ServiceDir) error
		mode  uint32
	}{
		{"re-own for another dynamic UID", 1500, func(d ServiceDir) error {
			return ensureServiceDirs([]ServiceDir{d}, 2000, 2000, testPool)
		}, walkClosedMode},
		{"take-over without dynamic-user", 1500, func(d ServiceDir) error { return staticStart(d, 3000, 3000, nil) }, walkClosedMode},
		{"stop, the directory still the UID's", 1500, func(d ServiceDir) error { return LockDynamicServiceDir(d, 1500, 1500) }, 0o700},
		{"stop, the directory another UID's", 3000, func(d ServiceDir) error { return LockDynamicServiceDir(d, 1500, 1500) }, walkClosedMode},
	} {
		base, dir, _ := stateTree(t, c.owner)
		d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
		if err := c.close(d); err == nil {
			t.Fatalf("%s: went on although the chown failed", c.why)
		}
		if u, _, _ := ownerOf(t, dir); int(u) != c.owner || fullMode(t, dir) != c.mode {
			t.Errorf("%s: stopped at the chown the directory is UID %d's, mode %04o; want %d's still and %04o already",
				c.why, u, fullMode(t, dir), c.owner, c.mode)
		}
	}
}
