package main

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// TestStringListAppend verifies the flag.Value adapter accumulates
// repeated --read-only-path / --read-write-path occurrences in order.
func TestStringListAppend(t *testing.T) {
	var sl stringList
	for _, v := range []string{"/a", "/b", "/c"} {
		if err := sl.Set(v); err != nil {
			t.Fatalf("Set(%q): %v", v, err)
		}
	}
	if !reflect.DeepEqual([]string(sl), []string{"/a", "/b", "/c"}) {
		t.Errorf("got %v, want [/a /b /c]", sl)
	}
	if got, want := sl.String(), "/a,/b,/c"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}

// TestStringListRejectsEmpty makes sure an empty value (e.g. from a
// stray "--read-only-path=" on the command line) is rejected rather
// than silently appended.
func TestStringListRejectsEmpty(t *testing.T) {
	var sl stringList
	if err := sl.Set(""); err == nil {
		t.Error("expected error on empty value")
	}
}

func TestParseMountTree(t *testing.T) {
	const mi = `22 1 0:20 / / rw,relatime - ext4 /dev/sda1 rw
30 22 0:30 / /srv rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw
31 30 0:31 / /srv/a\040b rw,noatime - tmpfs tmpfs rw
32 30 0:32 / /srv/auto rw,relatime - autofs systemd-1 rw
33 32 0:33 / /srv/auto ro,nosuid - nfs host:/x rw
34 30 0:34 / /srv/over rw,relatime shared:5 - tmpfs tmpfs rw
35 34 0:35 / /srv/over ro - tmpfs tmpfs rw
36 30 0:36 / /srv/trig rw,relatime - autofs systemd-1 rw
37 22 0:37 / /srvx rw - tmpfs tmpfs rw
`
	got := parseMountTree(mi, "/srv")
	want := []mountPoint{
		{id: 30, point: "/srv", flags: unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC | unix.MS_RELATIME},
		{id: 31, point: "/srv/a b", flags: unix.MS_NOATIME},
		{id: 33, point: "/srv/auto", ro: true, flags: unix.MS_NOSUID | unix.MS_STRICTATIME},
		{id: 35, point: "/srv/over", ro: true, flags: unix.MS_STRICTATIME},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseMountTree(/srv) =\n%+v\nwant\n%+v", got, want)
	}
	if n := len(parseMountTree(mi, "/")); n != 6 {
		t.Errorf("parseMountTree(/) found %d mounts; want 6", n)
	}
	if got := parseMountTree(mi, "/nowhere"); len(got) != 0 {
		t.Errorf("parseMountTree(/nowhere) = %+v; want nothing", got)
	}
}

func TestParseMountOpts(t *testing.T) {
	ro, flags := parseMountOpts("ro,nosuid,nodev,noexec,nodiratime,relatime,nosymfollow")
	want := uintptr(unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC |
		unix.MS_NODIRATIME | unix.MS_RELATIME | unix.MS_NOSYMFOLLOW)
	if !ro || flags != want {
		t.Errorf("got ro=%v flags=%#x; want ro=true flags=%#x", ro, flags, want)
	}
	if ro, _ := parseMountOpts("rw,relatime"); ro {
		t.Error("rw read as ro")
	}
}

// Mount flags in a temporary-filesystem option list are flags, not tmpfs
// data (which made the mount fail with EINVAL); suid and dev never lift
// nosuid and nodev.
func TestTmpfsOptions(t *testing.T) {
	flags, data := tmpfsOptions("size=1M,noexec,mode=0700,suid,ro,nosymfollow")
	want := uintptr(unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC | unix.MS_RDONLY | unix.MS_NOSYMFOLLOW)
	if flags != want || data != "size=1M,mode=0700" {
		t.Errorf("flags %#x data %q, want %#x %q", flags, data, want, "size=1M,mode=0700")
	}
}

func TestTmpfsOptionsNegation(t *testing.T) {
	if flags, _ := tmpfsOptions("ro,rw,noexec,exec"); flags != uintptr(unix.MS_NOSUID|unix.MS_NODEV) {
		t.Errorf("a later negation did not clear the flag: %#x", flags)
	}
	if flags, _ := tmpfsOptions("rw,ro"); flags&unix.MS_RDONLY == 0 {
		t.Error("ro after rw is not read-only")
	}
	// The atime modes exclude each other: the last one named wins.
	for opts, want := range map[string]uintptr{
		"strictatime,noatime":  unix.MS_NOATIME,
		"noatime,relatime":     unix.MS_RELATIME,
		"noatime,strictatime":  unix.MS_STRICTATIME,
		"noatime,size=1M":      unix.MS_NOATIME,
		"noatime,nodiratime":   unix.MS_NOATIME | unix.MS_NODIRATIME,
		"nosymfollow,noatime,": unix.MS_NOSYMFOLLOW | unix.MS_NOATIME,
	} {
		if flags, _ := tmpfsOptions(opts); flags != want|unix.MS_NOSUID|unix.MS_NODEV {
			t.Errorf("tmpfsOptions(%q) = %#x, want %#x", opts, flags, want|unix.MS_NOSUID|unix.MS_NODEV)
		}
	}
}

// What the remount of a tree may leave alone: a mount another mount
// lies in the way of. One that is merely not at its path, as while a
// directory above it is being renamed, is not that.
func TestMountShadowed(t *testing.T) {
	const mi = `22 1 0:20 / / rw,relatime - ext4 /dev/sda1 rw
30 22 0:30 / /srv rw,relatime - tmpfs tmpfs rw
31 30 0:31 / /srv/u/a/vol rw,relatime - tmpfs vol rw
32 22 0:32 / /home rw,relatime - ext4 /dev/sda2 rw
33 32 0:33 / /home/u/vol rw,relatime - tmpfs vol rw
34 32 0:34 / /home rw,relatime - tmpfs inaccessible rw
35 30 0:35 / /srv/over rw,relatime - tmpfs a rw
36 35 0:36 / /srv/over ro - tmpfs b rw
37 30 0:37 / /srv/deep/er rw - tmpfs c rw
38 37 0:38 / /srv/deep/er/sub rw - tmpfs d rw
39 30 0:39 / /srv/deep rw - tmpfs e rw
40 22 0:40 / /data/u rw - ext4 /dev/sdb1 rw
41 40 0:41 / /data/u/b/vol rw - tmpfs vol rw
42 22 0:42 /data /data rw - ext4 /dev/sda1 rw
43 42 0:40 / /data/u rw - ext4 /dev/sdb1 rw
44 43 0:41 / /data/u/b/vol rw - tmpfs vol rw
`
	entries := parseMountTable(mi)
	for id, want := range map[int]bool{
		22: false, // the root
		30: false,
		31: false, // nothing in its way: a path that misses it is a moved path
		32: true,  // /home, under the tmpfs mounted on /home later
		33: true,  // and what was mounted below it
		34: false, // the tmpfs itself
		35: true,  // a mount stacked on it
		36: false,
		37: true, // a later mount on a directory above it
		38: true, // and with it what hangs below
		39: false,
		// /data bound onto itself with what was mounted below it: the
		// originals are under the bind, the copies are what the paths
		// lead to, the same paths.
		40: true, 41: true,
		42: false, 43: false, 44: false,
		99: false, // not listed
	} {
		if got := mountShadowed(entries, id); got != want {
			t.Errorf("mount %d: shadowed = %v, want %v", id, got, want)
		}
	}
	idx := indexMounts(entries)
	for anc, want := range map[int]bool{37: true, 30: true, 22: true, 1: true, 39: false, 38: false, 32: false} {
		if got := idx.hangsBelow(38, anc); got != want {
			t.Errorf("38 hangs below %d = %v, want %v", anc, got, want)
		}
	}
	for path, want := range map[string]int{
		"/": 22, "/srv/u/a/vol/x": 31, "/home/u/vol": 34, "/srv/over": 36, "/srv/deep/er/sub": 39,
		"/data/u/b/vol": 44, "/data/u/a/vol": 43, "/nowhere": 22,
	} {
		if got := mountAtPath(entries, path); got != want {
			t.Errorf("mountAtPath(%s) = %d, want %d", path, got, want)
		}
	}
	if got := mountAtPath(parseMountTable("5 4 0:1 / /a rw - tmpfs t rw\n"), "/a"); got != -1 {
		t.Errorf("a table without a root: %d", got)
	}
	// A table that loops (it cannot, but it is text) ends.
	mountAtPath(parseMountTable("1 2 0:1 / / rw - tmpfs t rw\n2 1 0:2 / / rw - tmpfs t rw\n3 9 0:3 / / rw - tmpfs t rw\n"), "/")
	indexMounts(parseMountTable("1 2 0:1 / /a rw - tmpfs t rw\n2 1 0:2 / /b rw - tmpfs t rw\n")).hangsBelow(1, 7)
}

func TestParseFdinfoMountID(t *testing.T) {
	if id, err := parseFdinfoMountID("pos:\t0\nflags:\t012000000\nmnt_id:\t431\nino:\t2\n"); err != nil || id != 431 {
		t.Errorf("mnt_id: %d, %v", id, err)
	}
	for _, bad := range []string{"", "pos:\t0\n", "mnt_id:\tx\n", "mnt_id:\t-1\n"} {
		if id, err := parseFdinfoMountID(bad); err == nil {
			t.Errorf("%q: id %d, no error", bad, id)
		}
	}
}

// Which of two mounts on one path is on top is read from the parent
// ids. The table lists mounts in the order they were made, and a mount
// moved onto a newer one is listed before it: "the later line is the
// one on top" then names the mount underneath, which no path reaches.
func TestMountTreeTopByParent(t *testing.T) {
	const mi = `22 1 0:20 / / rw - ext4 /dev/sda1 rw
30 50 0:30 / /srv ro - tmpfs moved-on-top rw
31 30 0:31 / /srv/sub rw - tmpfs below-the-top rw
50 22 0:50 / /srv rw - tmpfs newer-underneath rw
51 50 0:51 / /srv/sub rw - tmpfs below-the-newer rw
60 61 0:60 / /srv/deep/x rw - tmpfs moved-on-top rw
61 30 0:61 / /srv/deep/x rw - tmpfs newer-underneath rw
62 30 0:62 / /srv/deep rw - tmpfs cover rw
`
	ids := func(tree []mountPoint) (out []int) {
		for _, m := range tree {
			out = append(out, m.id)
		}
		return out
	}
	// One for each path: /srv: 30 lies on 50. /srv/sub: the path leads
	// to 31, on 30; 51 is under 30. /srv/deep/x: both are under the
	// cover, and 60 lies on 61.
	if got, want := ids(parseMountTree(mi, "/srv")), []int{30, 31, 60, 62}; !reflect.DeepEqual(got, want) {
		t.Errorf("mounts by path below /srv: %v, want %v", got, want)
	}
	if got := ids(parseMountTree(mi, "/srv/sub")); !reflect.DeepEqual(got, []int{31}) {
		t.Errorf("mounts by path below /srv/sub: %v, want 31", got)
	}
	// The tree to remount: the mount at the top and all that hangs
	// below it, 61 under 60 and both under the cover included; 51
	// hangs below 50, which is under the top.
	entries := parseMountTable(mi)
	if got, want := ids(mountTreeOf(entries, "/srv")), []int{30, 31, 60, 61, 62}; !reflect.DeepEqual(got, want) {
		t.Errorf("tree of /srv: %v, want %v", got, want)
	}
	if got, want := ids(mountTreeOf(entries, "/")), []int{22, 30, 31, 50, 51, 60, 61, 62}; !reflect.DeepEqual(got, want) {
		t.Errorf("tree of /: %v, want %v", got, want)
	}
	if got := mountTreeOf(entries, "/nowhere"); got != nil {
		t.Errorf("tree of /nowhere: %v", got)
	}
}

// A table read while two directories change places can name two
// mounts by one path, each line true of another moment. Both are
// mounts of the tree, and such a table proves nothing about what is
// out of reach: one of the two was dropped as "the mount under the
// other", and the start went on with it writable.
func TestTornMountTable(t *testing.T) {
	const whole = `22 1 0:20 / / rw - ext4 /dev/sda1 rw
30 22 0:30 / /srv rw - ext4 /dev/sdb1 rw
41 30 0:41 / /srv/u/a/c rw - tmpfs ONE rw
42 30 0:42 / /srv/u/b/c rw - tmpfs TWO rw
43 42 0:43 / /srv/u/b/c/sub rw - tmpfs below rw
50 30 0:50 / /srv/gone//deleted rw - tmpfs gone rw
51 50 0:51 / /srv/gone/sub rw - tmpfs below-gone rw
`
	if !tableConsistent(parseMountTable(whole)) {
		t.Error("a table of one moment taken for torn")
	}
	for name, torn := range map[string]string{
		// TWO read after the swap, ONE before it.
		"two mounts of one parent at one path": strings.ReplaceAll(whole, "/srv/u/b/c", "/srv/u/a/c"),
		// The mount below TWO read after the swap, TWO before it.
		"a mount not below its parent": strings.Replace(whole, "/srv/u/b/c/sub", "/srv/u/a/c/sub", 1),
	} {
		entries := parseMountTable(torn)
		if tableConsistent(entries) {
			t.Errorf("%s: taken for a table of one moment", name)
		}
		var ids []int
		for _, m := range mountTreeOf(entries, "/srv") {
			ids = append(ids, m.id)
		}
		if want := []int{30, 41, 42, 43, 50, 51}; !reflect.DeepEqual(ids, want) {
			t.Errorf("%s: tree of /srv %v, want %v", name, ids, want)
		}
		// Nothing is known about the mounts the lines disagree on, nor
		// about what hangs below them; the mount under the removed
		// directory is another matter.
		shaky := unsettledMounts(entries)
		idx := indexMounts(entries)
		for i, want := range map[int]bool{2: strings.HasPrefix(name, "two"), 3: true, 4: true, 6: false} {
			if got := idx.onTheWay(shaky, entries[i].mountPoint); got != want {
				t.Errorf("%s: mount %d has an unsettled mount on its way = %v, want %v", name, entries[i].id, got, want)
			}
		}
	}
	// A mount that changes its path between two readings is on the way
	// to what is below either path, and to nothing else.
	a := parseMountTable(whole)
	b := parseMountTable(strings.ReplaceAll(whole, "/srv/u/b/c", "/srv/u/x/c"))
	shaky := unsettledMounts(a, b, a, a)
	idx := indexMounts(a)
	for i, want := range map[int]bool{2: false, 3: true, 4: true, 5: false, 6: false} {
		if got := idx.onTheWay(shaky, a[i].mountPoint); got != want {
			t.Errorf("mount %d has a moved mount on its way = %v, want %v", a[i].id, got, want)
		}
	}
	if !idx.onTheWay(unsettledMounts(a, a[:3]), a[4].mountPoint) {
		t.Error("a mount missing from a reading is taken for settled")
	}
	if shaky := unsettledMounts(a, a, a, a); len(shaky) != 0 {
		t.Errorf("four readings alike: %v unsettled", shaky)
	}
}

// mount(2) is given a descriptor by a detour through /proc/self/fd as
// the working directory. When the directory the runner came from
// cannot be entered again (root has no search permission in a user's
// FUSE mount), the detour must not end anywhere unsaid: it ended in
// "/" without a word, where a relative --chdir was then resolved, and
// in /proc/self/fd when "/" could not be entered either.
func TestInProcFDWorkingDirNotRestored(t *testing.T) {
	if _, err := procSelf(); err != nil {
		t.Skipf("no /proc: %v", err)
	}
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	start := t.TempDir()
	if err := os.Mkdir(start+"/sub", 0o755); err != nil {
		t.Fatal(err)
	}
	openDot := openWorkingDir
	restore := func() {
		openWorkingDir, fchdir, chdirRoot, lostWorkingDir = openDot, unix.Fchdir, func() error { return unix.Chdir("/") }, nil
		if err := os.Chdir(orig); err != nil {
			t.Fatal(err)
		}
	}
	defer restore()
	// failBack makes the way back fail: the second fchdir of a detour.
	failBack := func() {
		calls := 0
		fchdir = func(fd int) error {
			if calls++; calls%2 == 0 {
				return unix.EACCES
			}
			return unix.Fchdir(fd)
		}
	}
	ran := false
	detour := func() error { return inProcFD(func() error { ran = true; return nil }) }

	// The ordinary detour comes back.
	if err := os.Chdir(start); err != nil {
		t.Fatal(err)
	}
	if err := detour(); err != nil || !ran || lostWorkingDir != nil {
		t.Fatalf("detour: err %v, ran %v, lost %v", err, ran, lostWorkingDir)
	}
	if wd, _ := os.Getwd(); wd != start {
		t.Fatalf("working directory %s after the detour, want %s", wd, start)
	}
	if err := enterServiceDir("sub"); err != nil {
		t.Fatalf("relative --chdir: %v", err)
	}

	// No way back: "/", and said so.
	if err := os.Chdir(start); err != nil {
		t.Fatal(err)
	}
	failBack()
	if err := detour(); err != nil {
		t.Fatalf("detour without a way back: %v", err)
	}
	if wd, _ := os.Getwd(); wd != "/" {
		t.Errorf("working directory %s, want /", wd)
	}
	if lostWorkingDir == nil {
		t.Fatal("the lost working directory was not recorded")
	}
	if err := enterServiceDir("sub"); err == nil || !strings.Contains(err.Error(), "relative to") {
		t.Errorf("relative --chdir after the working directory was lost: %v", err)
	}
	if wd, _ := os.Getwd(); wd != "/" {
		t.Errorf("the relative --chdir was resolved, against /: now in %s", wd)
	}
	if err := enterServiceDir(start + "/sub"); err != nil {
		t.Errorf("absolute --chdir: %v", err)
	}

	// The directory cannot even be opened (root in a user's FUSE mount
	// without allow_other gets EACCES for "."): the same, and no start
	// is refused for it. It was, for a while: with no --chdir and with
	// an absolute one too.
	restore()
	if err := os.Chdir(start); err != nil {
		t.Fatal(err)
	}
	openWorkingDir = func() (int, error) { return -1, unix.EACCES }
	if err := detour(); err != nil {
		t.Fatalf("detour from a directory that cannot be opened: %v", err)
	}
	if wd, _ := os.Getwd(); wd != "/" || lostWorkingDir == nil {
		t.Errorf("working directory %s, loss recorded: %v; want / and recorded", wd, lostWorkingDir)
	}
	if err := enterServiceDir("sub"); err == nil {
		t.Error("relative --chdir entered from a directory that could not be opened")
	}
	if err := enterServiceDir(start + "/sub"); err != nil {
		t.Errorf("absolute --chdir: %v", err)
	}

	// Nor "/": the call fails, and what it wraps is no errno a caller
	// could take for a missing path.
	restore()
	failBack()
	chdirRoot = func() error { return unix.ENOENT }
	err = detour()
	if err == nil || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EACCES) {
		t.Errorf("detour that ends in /proc/self/fd: err %v", err)
	}
}

// Which mounts a read-write path turns back is told by the ids of the
// mounts that were turned read-only, not by the paths they had in the
// reading of the table made then: with a directory above them swapped
// in between, the path recorded named the other mount, the one that
// was read-only before the sandbox, and that one was turned writable
// while the one meant stayed read-only.
func TestCopiesOfMadeRO(t *testing.T) {
	// /srv bound onto itself for a read-write path. 41 was writable
	// and was listed at /srv/u/b/vol when it was turned read-only; 42
	// was read-only all along. 51 and 52 are their copies.
	const mi = `22 1 0:20 / / ro - ext4 /dev/sda1 rw
30 22 0:30 / /srv ro - ext4 /dev/sdb1 rw
41 30 0:41 / /srv/u/a/vol ro - tmpfs mine rw
42 30 0:42 / /srv/u/b/vol ro - tmpfs theirs rw
43 30 0:43 /sub /srv/u/c ro - tmpfs part rw
50 30 0:30 / /srv ro - ext4 /dev/sdb1 rw
51 50 0:41 / /srv/u/a/vol ro - tmpfs mine rw
52 50 0:42 / /srv/u/b/vol ro - tmpfs theirs rw
53 50 0:43 / /srv/u/c ro - tmpfs whole rw
`
	defer func(old map[int]bool) { madeRO = old }(madeRO)
	madeRO = map[int]bool{41: true, 43: true}
	got := copiesOfMadeRO(parseMountTable(mi), "/srv", "/srv")
	// 53 is the same file system as 43 at the same place, and another
	// directory of it.
	if want := map[int]bool{41: true, 43: true, 51: true}; !reflect.DeepEqual(got, want) {
		t.Errorf("turned back: %v, want %v", got, want)
	}
	// A bind elsewhere: as far below the one as below the other.
	got = copiesOfMadeRO(parseMountTable(strings.ReplaceAll(mi, " /srv", " /mnt")+"60 22 0:41 / /dst/u/a/vol ro - tmpfs mine rw\n61 22 0:41 / /dst/u/b/vol ro - tmpfs mine rw\n"), "/mnt", "/dst")
	if want := map[int]bool{60: true}; !reflect.DeepEqual(got, want) {
		t.Errorf("turned back below /dst: %v, want %v", got, want)
	}
}

// White space the kernel does not escape is part of a name.
func TestMountTableNames(t *testing.T) {
	const line = "36 25 8:17 /a\u00a0b /mnt/no\u00a0break rw shared:7 - ext4 /dev/sdb1 rw\n"
	got := parseMountTable(line)
	if len(got) != 1 || got[0].point != "/mnt/no\u00a0break" || got[0].root != "/a\u00a0b" || got[0].fstype != "ext4" {
		t.Errorf("parseMountTable: %+v", got)
	}
	if p, err := stillSharedMount(strings.NewReader(line)); p != "/mnt/no\u00a0break" || err != nil {
		t.Errorf("stillSharedMount: %q, %v", p, err)
	}
}
