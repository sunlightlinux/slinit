package process

import (
	"os"
	"path/filepath"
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
	err := ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: newUID, gid: newUID, pool: testPool, others: others})
	if err != nil {
		t.Fatal(err)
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
