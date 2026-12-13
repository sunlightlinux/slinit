package process

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

// idOf is what the directory at path is.
func idOf(t *testing.T, path string) DirID {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	return DirID{Dev: uint64(st.Dev), Ino: st.Ino}
}

func idSet(ids ...DirID) map[DirID]struct{} {
	m := map[DirID]struct{}{}
	for _, id := range ids {
		m[id] = struct{}{}
	}
	return m
}

// otherTree makes dir/name, the directory of another running service
// (UID owner) inside this service's tree, with a file and a
// subdirectory of that UID, and a file the tree's old UID left there.
func otherTree(t *testing.T, dir, name string, owner, old int) string {
	t.Helper()
	o := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Join(o, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"f", "d/g", "olds"} {
		if err := os.WriteFile(filepath.Join(o, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"", "f", "d", "d/g"} {
		if err := os.Chown(filepath.Join(o, f), owner, owner); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chown(filepath.Join(o, "olds"), old, old); err != nil {
		t.Fatal(err)
	}
	return o
}

// A re-own does not enter a directory another running service names
// (serviceDirSetup.others): nothing in it changes owner, not even a
// file the tree's previous UID left there, and the rest of the tree is
// re-owned as before. The directory is known by device and inode: here
// a process of the previous UID, which owns the directory around it,
// moved it to another name and put a directory of its own in its place
// before the start. The moved one is still left alone, and the one in
// its place is taken like anything else.
func TestEnsureServiceDirsReownLeavesOtherServicesDirs(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const oldUID, newUID, otherUID = 1000, 2000, 1500
	base, dir, _ := stateTree(t, oldUID)
	if err := os.Chmod(filepath.Dir(filepath.Dir(base)), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	plain := otherTree(t, dir, "data", otherUID, oldUID)
	moved := otherTree(t, sub, "data", otherUID, oldUID)
	others := idSet(idOf(t, plain), idOf(t, moved))
	if err := asUID(oldUID, "sh", "-c", "cd "+sub+" && mv data away && mkdir data && : > data/decoy"); err != nil {
		t.Skipf("the previous UID cannot reach its directory here: %v", err)
	}
	moved = filepath.Join(sub, "away")

	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	var said []string
	err := ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: newUID, gid: newUID, pool: testPool, others: others,
		info: func(m string) { said = append(said, m) }})
	if err != nil {
		t.Fatal(err)
	}
	if len(said) != 1 || !strings.Contains(said[0], "2 directories of other running services") {
		t.Errorf("the start said %q; want one line for the two directories it left", said)
	}
	for _, o := range []string{plain, moved} {
		for f, want := range map[string]uint32{"": otherUID, "f": otherUID, "d": otherUID, "d/g": otherUID, "olds": oldUID} {
			if u, g, _ := ownerOf(t, filepath.Join(o, f)); u != want || g != want {
				t.Errorf("%s in another running service's directory is %d:%d after the re-own; want %d:%d, as it was",
					filepath.Join(o, f), u, g, want, want)
			}
		}
	}
	for _, f := range []string{"", "secret", "sub", "sub/deeper/secret", "sub/data", "sub/data/decoy"} {
		if u, _, _ := ownerOf(t, filepath.Join(dir, f)); u != newUID {
			t.Errorf("%s owned by %d after the re-own; want %d", filepath.Join(dir, f), u, newUID)
		}
	}

	// Without the list (that service stopped) the same directories
	// are walked like the rest.
	if err := os.Chown(dir, oldUID, oldUID); err != nil {
		t.Fatal(err)
	}
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err != nil {
		t.Fatal(err)
	}
	if left := append(ownedBy(t, dir, oldUID), ownedBy(t, dir, otherUID)...); len(left) != 0 {
		t.Errorf("a re-own with no other service running left pool UIDs' entries: %v", left)
	}
}

// The same against a process still running as the previous UID inside
// the tree while the walk is at work: with its working directory next
// to the other service's directory it gets nothing of its own into the
// new service's tree, and the other service's directory comes out as
// it went in.
func TestEnsureServiceDirsReownOthersAgainstALiveHolder(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const oldUID, newUID, otherUID = 1000, 2000, 1500
	base, dir, _ := stateTree(t, oldUID)
	if err := os.Chmod(filepath.Dir(filepath.Dir(base)), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	other := otherTree(t, sub, "data", otherUID, oldUID)
	bigDir(t, sub, holderFiles, oldUID)
	// As lateWriter, and it also tries to move the other service's
	// directory away and to get into it once the walk is seen.
	holder := startAs(t, oldUID, sub, "sh", "-c", `: > ready
while [ -z "$(find big -maxdepth 1 ! -uid $(id -u) -print -quit 2>/dev/null)" ]; do :; done
mv data gone
mkdir data
chmod 0777 .
echo evil > late
chmod 4777 late
echo evil > data/late
echo evil > gone/late
exit 0`)
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	err := ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: newUID, gid: newUID, pool: testPool, others: idSet(idOf(t, other))})
	if err != nil {
		t.Fatal(err)
	}
	finished(t, holder)
	for _, p := range ownedBy(t, dir, oldUID) {
		if p != filepath.Join(other, "olds") {
			t.Errorf("the re-own ended with %s owned by the previous UID", p)
		}
	}
	for f, want := range map[string]uint32{"": otherUID, "f": otherUID, "d": otherUID, "d/g": otherUID, "olds": oldUID} {
		if u, _, _ := ownerOf(t, filepath.Join(other, f)); u != want {
			t.Errorf("%s in the other service's directory is %d's after the re-own; want %d's", filepath.Join(other, f), u, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(other, "late")); err == nil {
		t.Error("the previous UID wrote into the other service's directory")
	}
	if u, _, _ := ownerOf(t, sub); u != newUID || fullMode(t, sub) != 0o755 {
		t.Errorf("the holder's directory ended UID %d's, mode %04o; want %d's, 0755", u, fullMode(t, sub), newUID)
	}
}

// A walk does not enter a closed directory inside the tree. The inner
// service's app/data was closed at its stop with the marker (root's,
// GID 1000, 0700): the re-own of app for another UID took the files in
// it and left the marker, so the inner service's next start under the
// same UID, which the pool prefers, trusted the marker, walked nothing
// and could not read its own files. The same for a take-over of app
// by a start that is not dynamic-user, and for a directory closed for
// a walk that did not end. Each is left whole to the start of the
// service that names it, and the start says which it left.
func TestReownDoesNotEnterAClosedDirInsideTheTree(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const inner, outerOld, outerNew, static = 1000, 1500, 2000, 3000
	for _, c := range []struct {
		why   string
		start func(d ServiceDir, info func(string)) error
		owner uint32
	}{
		{"dynamic-user re-own", func(d ServiceDir, info func(string)) error {
			return ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: outerNew, gid: outerNew, pool: testPool, info: info})
		}, outerNew},
		{"take-over without dynamic-user", func(d ServiceDir, info func(string)) error {
			return ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: static, gid: static, leftPool: testPool, info: info})
		}, static},
	} {
		base, app, _ := stateTree(t, outerOld)
		reachable(t, app)
		// The inner service ran as 1000 in app/data and stopped.
		data := ServiceDir{Path: filepath.Join(app, "data"), Base: base, Mode: 0o755, Kind: "state"}
		if err := ensureServiceDirs([]ServiceDir{data}, inner, inner, testPool); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(data.Path, "f")
		if err := asUID(inner, "sh", "-c", "echo mine > "+f+" && chmod 600 "+f); err != nil {
			t.Skipf("UID %d cannot reach its directory here: %v", inner, err)
		}
		if err := LockDynamicServiceDir(data, inner, inner); err != nil {
			t.Fatal(err)
		}
		// A directory whose walk did not end, with a pool UID's file.
		half := filepath.Join(app, "sub", "half")
		if err := os.Mkdir(half, 0o755); err != nil {
			t.Fatal(err)
		}
		mustWrite(t, filepath.Join(half, "g"))
		mustOwn(t, filepath.Join(half, "g"), inner, inner, 0o600)
		mustOwn(t, half, 0, 0, 0o700)
		if err := syscall.Chmod(half, walkClosedMode); err != nil {
			t.Fatal(err)
		}

		var said []string
		d := ServiceDir{Path: app, Base: base, Mode: 0o755, Kind: "state"}
		if err := c.start(d, func(m string) { said = append(said, m) }); err != nil {
			t.Fatalf("%s: %v", c.why, err)
		}
		if u, g, _ := ownerOf(t, data.Path); u != 0 || g != inner || fullMode(t, data.Path) != 0o700 {
			t.Errorf("%s: the closed directory is %d:%d %04o; want 0:%d 0700, as its stop left it", c.why, u, g, fullMode(t, data.Path), inner)
		}
		if u, _, _ := ownerOf(t, f); u != inner {
			t.Errorf("%s: a file in the stopped service's closed directory passed to UID %d", c.why, u)
		}
		if u, _, _ := ownerOf(t, filepath.Join(half, "g")); u != inner || fullMode(t, half) != walkClosedMode {
			t.Errorf("%s: a directory closed for a walk was entered (file UID %d's, mode %04o)", c.why, u, fullMode(t, half))
		}
		for _, p := range []string{"", "secret", "sub", "sub/deeper/secret"} {
			if u, _, _ := ownerOf(t, filepath.Join(app, p)); u != c.owner {
				t.Errorf("%s: %s is UID %d's; want %d's", c.why, filepath.Join(app, p), u, c.owner)
			}
		}
		if len(said) != 2 {
			t.Errorf("%s: %d lines about what was left; want one for each closed directory: %q", c.why, len(said), said)
		}
		// The inner service starts again under the UID it had: the
		// marker holds, and the files are its own.
		if err := ensureServiceDirs([]ServiceDir{data}, inner, inner, testPool); err != nil {
			t.Fatal(err)
		}
		if err := asUID(inner, "sh", "-c", "cat "+f+" >/dev/null && echo more >> "+f); err != nil {
			t.Errorf("%s: the inner service, started again as UID %d, cannot use its own file: %v", c.why, inner, err)
		}
	}
}

// What a walk says about closed directories is bounded: the first
// maxWalkNotes by name, then one line with the count of the rest.
func TestReownClosedDirNotesAreBounded(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	base, app, _ := stateTree(t, 1500)
	for i := 0; i < maxWalkNotes+5; i++ {
		c := filepath.Join(app, fmt.Sprintf("closed%02d", i))
		if err := os.Mkdir(c, 0o700); err != nil {
			t.Fatal(err)
		}
		mustOwn(t, c, 0, 1000, 0o700)
	}
	var said []string
	d := ServiceDir{Path: app, Base: base, Mode: 0o755, Kind: "state"}
	err := ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: 2000, gid: 2000, pool: testPool,
		info: func(m string) { said = append(said, m) }})
	if err != nil {
		t.Fatal(err)
	}
	if len(said) != maxWalkNotes+1 || !strings.Contains(said[len(said)-1], "5 more closed directories") {
		t.Errorf("%d lines, the last %q; want %d and one counting 5 more", len(said), said[len(said)-1], maxWalkNotes)
	}
}

// A dynamic-user start whose directory is another running service's
// as well, under another UID, is refused: the re-own used to take the
// whole tree from the running service, at each start of either. The
// lazily made set comes from the list the service layer hands over. A
// stop-command of a running service is not refused: it leaves the
// directory as it is. A directory that is the starting UID's already,
// or that its own stop closed, is no conflict.
func TestDynamicStartRefusesAnotherRunningServicesDir(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const running, starting = 1500, 2000
	base, dir, _ := stateTree(t, running)
	d := ServiceDir{Path: dir, Base: base, Mode: 0o750, Kind: "state"}
	before := snapshot(t, dir)
	setup := serviceDirSetup{uid: starting, gid: starting, pool: testPool, othersOf: func() ([]DirID, []DirID) { return []DirID{idOf(t, dir)}, nil }}
	err := ensureServiceDirsWith([]ServiceDir{d}, setup)
	if err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "another service") {
		t.Errorf("start on a running service's directory: %v; want a refusal naming %s", err, dir)
	}
	if after := snapshot(t, dir); !reflect.DeepEqual(before, after) {
		t.Errorf("the refused start changed the running service's tree:\n before %v\n after  %v", before, after)
	}
	var said []string
	setup.control, setup.warn = true, func(m string) { said = append(said, m) }
	if err := ensureServiceDirsWith([]ServiceDir{d}, setup); err != nil {
		t.Errorf("a stop-command on a directory another service has: %v; want it to go on", err)
	}
	if after := snapshot(t, dir); !reflect.DeepEqual(before, after) || len(said) != 1 {
		t.Errorf("the stop-command's start changed the tree, or said %q; want it untouched and one line", said)
	}
	// Its own already: no walk, no conflict, whoever else names it.
	setup = serviceDirSetup{uid: running, gid: running, pool: testPool, othersOf: func() ([]DirID, []DirID) { return []DirID{idOf(t, dir)}, nil }}
	if err := ensureServiceDirsWith([]ServiceDir{d}, setup); err != nil {
		t.Errorf("start on a shared directory that is this UID's already: %v", err)
	}
	if err := LockDynamicServiceDir(d, running, running); err != nil {
		t.Fatal(err)
	}
	if err := ensureServiceDirsWith([]ServiceDir{d}, setup); err != nil {
		t.Errorf("start on a shared directory its own stop closed: %v", err)
	}
	// Nobody else on it: re-owned as ever.
	if err := ensureServiceDirs([]ServiceDir{d}, starting, starting, testPool); err != nil {
		t.Fatal(err)
	}
	if left := ownedBy(t, dir, running); len(left) != 0 {
		t.Errorf("a re-own with no other service on the directory left %v", left)
	}
}

// A dynamic-user re-own leaves root's entries where they are, and the
// service then cannot change them (a root service used the directory
// in between). The start says so in one line, with their number;
// nothing when there are none, and nothing from a take-over without
// dynamic-user, which takes only what a pool UID owns anyway.
func TestDynamicReownWarnsAboutRootOwnedEntries(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	withRoots := func() (ServiceDir, string) {
		base, dir, _ := stateTree(t, 1000)
		mustWrite(t, filepath.Join(dir, "roots"))
		if err := os.Mkdir(filepath.Join(dir, "sub", "rootdir"), 0o755); err != nil {
			t.Fatal(err)
		}
		mustWrite(t, filepath.Join(dir, "sub", "rootdir", "inside"))
		return ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}, dir
	}
	var said []string
	warn := func(m string) { said = append(said, m) }
	d, dir := withRoots()
	if err := ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: 2000, gid: 2000, pool: testPool, warn: warn}); err != nil {
		t.Fatal(err)
	}
	if len(said) != 1 || !strings.Contains(said[0], "3 entries owned by root left in place in "+dir) {
		t.Errorf("after a re-own over three root-owned entries the start said %q; want one line counting 3 in %s", said, dir)
	}
	if u, _, _ := ownerOf(t, filepath.Join(dir, "roots")); u != 0 {
		t.Errorf("root's file passed to UID %d", u)
	}
	said = nil
	base, plain, _ := stateTree(t, 1000)
	d = ServiceDir{Path: plain, Base: base, Mode: 0o755, Kind: "state"}
	if err := ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: 2000, gid: 2000, pool: testPool, warn: warn}); err != nil {
		t.Fatal(err)
	}
	if len(said) != 0 {
		t.Errorf("a re-own of a tree without root's entries said %q", said)
	}
	d, _ = withRoots()
	if err := ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: 3000, gid: 3000, leftPool: testPool, warn: warn}); err != nil {
		t.Fatal(err)
	}
	if len(said) != 1 || strings.Contains(said[0], "owned by root") {
		t.Errorf("a take-over without dynamic-user said %q; want its one line and nothing about root's entries", said)
	}
}
