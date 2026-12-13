package process

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// lstatOf is "uid:gid mode" of path.
func lstatOf(t *testing.T, path string) string {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	return ownerModeOf(&st)
}

func ownerModeOf(st *unix.Stat_t) string {
	return fmt.Sprintf("%d:%d %04o", st.Uid, st.Gid, st.Mode&0o7777)
}

// chownTree gives dir and everything below it to uid:uid.
func chownTree(t *testing.T, dir string, uid int) {
	t.Helper()
	err := filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, uid, uid)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// poolOwnedIn counts the entries in and below dir a pool UID owns.
func poolOwnedIn(t *testing.T, dir string) (n int) {
	t.Helper()
	filepath.Walk(dir, func(p string, _ os.FileInfo, _ error) error {
		var st unix.Stat_t
		if unix.Lstat(p, &st) == nil && testPool.has(st.Uid) {
			n++
		}
		return nil
	})
	return n
}

// reviewDir is a state directory "svc" under a searchable base.
func reviewDir(t *testing.T) (ServiceDir, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "lib")
	dir := filepath.Join(base, "svc")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}, root
}

// A take-over for root kept the sticky bit of what it took, so a pool
// UID's own directory with mode 1700 became root:root 1700: exactly
// the mark of a directory closed for a walk that did not end. When the
// walk then failed below it (a tree more than 512 levels deep), the
// next start found the top directory closed, walked again, skipped
// that directory as "closed", and returned nil: the service started
// with entries below it still a pool UID's, "every entry a pool UID
// owned is now ..." was logged, and every later start, dynamic-user or
// run-as, skipped it too. The rule is that such a tree fails every
// start until it is put right by hand. A directory the walk makes
// root's no longer looks closed, so each retry gets to the same place
// and fails as the first did.
func TestRootTakeOverDoesNotLeaveADirLookingClosed(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	d, _ := reviewDir(t)
	x := filepath.Join(d.Path, "x")
	secret := filepath.Join(x, "keep", "secret")
	if err := os.MkdirAll(filepath.Dir(secret), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(x+strings.Repeat("/d", 520), 0o755); err != nil {
		t.Fatal(err)
	}
	chownTree(t, d.Path, 1000)
	if err := unix.Chmod(x, 0o1700); err != nil {
		t.Fatal(err)
	}
	starts := []struct {
		name string
		s    serviceDirSetup
	}{
		{"root", serviceDirSetup{leftPool: testPool}},
		{"root again", serviceDirSetup{leftPool: testPool}},
		{"dynamic-user", serviceDirSetup{uid: 2000, gid: 2000, pool: testPool}},
		{"run-as", serviceDirSetup{uid: 3000, gid: 3000, leftPool: testPool}},
		{"root a third time", serviceDirSetup{leftPool: testPool}},
	}
	for _, c := range starts {
		var said []string
		c.s.warn = func(m string) { said = append(said, m) }
		err := ensureServiceDirsWith([]ServiceDir{d}, c.s)
		if err == nil {
			t.Fatalf("start as %s: no error with %d entries below %s still a pool UID's (x is %s); said %q",
				c.name, poolOwnedIn(t, d.Path), d.Path, lstatOf(t, x), said)
		}
		if !strings.Contains(err.Error(), "levels deep") {
			t.Fatalf("start as %s: %v; want the tree refused as too deep", c.name, err)
		}
		if got := lstatOf(t, x); got == "0:0 1700" {
			t.Errorf("start as %s left x %s: the mark of a directory closed for a walk, on one the walk itself made root's", c.name, got)
		}
		for _, m := range said {
			if strings.Contains(m, "every entry") {
				t.Errorf("start as %s failed and still said: %s", c.name, m)
			}
		}
		// The top directory stays closed and marked until a start
		// completes.
		if got := lstatOf(t, d.Path); got != "0:0 1700" {
			t.Errorf("start as %s failed and left the service directory %s; want 0:0 01700", c.name, got)
		}
	}
}

// The same without the depth: a pool UID's 1700 directory is taken by
// a root take-over like any other, with what is in it, and ends
// without the sticky bit.
func TestRootTakeOverTakesAStickyDirWithItsEntries(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	d, _ := reviewDir(t)
	x := filepath.Join(d.Path, "x")
	secret := filepath.Join(x, "secret")
	if err := os.Mkdir(x, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	chownTree(t, d.Path, 1000)
	if err := unix.Chmod(x, 0o1700); err != nil {
		t.Fatal(err)
	}
	if err := ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{leftPool: testPool}); err != nil {
		t.Fatal(err)
	}
	if got := lstatOf(t, x); got != "0:0 0700" {
		t.Errorf("x %s after the take-over; want 0:0 0700", got)
	}
	if got := lstatOf(t, secret); got != "0:0 0600" {
		t.Errorf("x/secret %s after the take-over; want 0:0 0600", got)
	}
	if n := poolOwnedIn(t, d.Path); n != 0 {
		t.Errorf("%d entries still a pool UID's after a take-over that returned nil", n)
	}
}

// A hard link in the tree to a file that lies outside it: another
// dynamic-user service's 0600 file, linked in by the service that had
// the directory (fs.protected_hardlinks = 0, or a file it could once
// read and write). The walk chowned through the link, and the other
// service's file, where it lies, became the next owner's: the new
// dynamic UID's, the run-as user's after a take-over, root's after a
// root take-over. A file with more links than the walk meets inside
// the tree is now left with its owner, and the start says how many
// there were. One whose links are all inside is taken as before.
func TestWalksLeaveAFileHardLinkedFromOutside(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	for _, c := range []struct {
		name string
		s    serviceDirSetup
	}{
		{"dynamic-user", serviceDirSetup{uid: 2000, gid: 2000, pool: testPool}},
		{"run-as", serviceDirSetup{uid: 3000, gid: 3000, leftPool: testPool}},
		{"root", serviceDirSetup{leftPool: testPool}},
	} {
		d, root := reviewDir(t)
		out := filepath.Join(root, "outside")
		theirs := filepath.Join(out, "other-secret")
		if err := os.MkdirAll(filepath.Join(d.Path, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(out, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{theirs, filepath.Join(d.Path, "plain"), filepath.Join(d.Path, "twice")} {
			if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		chownTree(t, d.Path, 1000)
		// Another pool UID's file, linked into the tree twice; and a
		// file of the tree's own with both its links inside.
		if err := os.Chown(theirs, 1500, 1500); err != nil {
			t.Fatal(err)
		}
		for _, l := range []string{"hl-other", "sub/hl-other-too"} {
			if err := os.Link(theirs, filepath.Join(d.Path, l)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Link(filepath.Join(d.Path, "twice"), filepath.Join(d.Path, "sub", "twice-too")); err != nil {
			t.Fatal(err)
		}
		var said []string
		c.s.warn = func(m string) { said = append(said, m) }
		if err := ensureServiceDirsWith([]ServiceDir{d}, c.s); err != nil {
			t.Fatalf("%s start: %v", c.name, err)
		}
		if got := lstatOf(t, theirs); got != "1500:1500 0600" {
			t.Errorf("%s start: the file outside the tree, another service's, is now %s; want 1500:1500 0600", c.name, got)
		}
		want := fmt.Sprintf("%d:%d 0600", c.s.uid, c.s.gid)
		for _, f := range []string{"plain", "twice", "sub/twice-too"} {
			if got := lstatOf(t, filepath.Join(d.Path, f)); got != want {
				t.Errorf("%s start: %s is %s; want %s", c.name, f, got, want)
			}
		}
		n := 0
		for _, m := range said {
			if strings.Contains(m, "hard link") {
				n++
				if !strings.HasPrefix(m, "1 files in "+d.Path) {
					t.Errorf("%s start: warning does not count the one file left: %s", c.name, m)
				}
			}
		}
		if n != 1 {
			t.Errorf("%s start: %d warnings about hard links, want one: %q", c.name, n, said)
		}
	}
}

// The restore of a configuration directory is the same walk.
func TestConfigRestoreLeavesAFileHardLinkedFromOutside(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "etc")
	d := ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o755, Kind: "configuration"}
	theirs := filepath.Join(root, "other-secret")
	if err := os.MkdirAll(d.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{theirs, filepath.Join(d.Path, "plain")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	chownTree(t, d.Path, 1000)
	if err := os.Chown(theirs, 1500, 1500); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(theirs, filepath.Join(d.Path, "hl-other")); err != nil {
		t.Fatal(err)
	}
	var said []string
	err := ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: 2000, gid: 2000, pool: testPool,
		warn: func(m string) { said = append(said, m) }})
	if err != nil {
		t.Fatal(err)
	}
	if got := lstatOf(t, theirs); got != "1500:1500 0600" {
		t.Errorf("the file outside the directory is now %s; want 1500:1500 0600", got)
	}
	if got := lstatOf(t, filepath.Join(d.Path, "plain")); got != "0:0 0600" {
		t.Errorf("plain is %s; want 0:0 0600", got)
	}
	if !strings.Contains(strings.Join(said, "\n"), "1 files in "+d.Path+" have a hard link") {
		t.Errorf("no warning about the file left: %q", said)
	}
}

// A bind mount inside the tree, of a directory that lies elsewhere on
// the same file system, and of a single file: the walks crossed both.
// Read-write, the files of the mount's source, another dynamic-user
// service's, were given to the starting service where they lie.
// Read-only, a start that had to walk failed (EROFS) at every attempt,
// and a take-over left the service directory closed, root:root 1700,
// where before the take-overs existed the service simply started. No
// walk crosses a mount point now: what is mounted there keeps its
// owners, the rest of the tree is taken, and the start goes on.
func TestWalksDoNotCrossAMountPoint(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	for _, readOnly := range []bool{false, true} {
		for _, c := range []struct {
			name string
			s    serviceDirSetup
		}{
			{"dynamic-user", serviceDirSetup{uid: 2000, gid: 2000, pool: testPool}},
			{"run-as", serviceDirSetup{uid: 3000, gid: 3000, leftPool: testPool}},
			{"root", serviceDirSetup{leftPool: testPool}},
		} {
			name := fmt.Sprintf("%s start, read-only %v", c.name, readOnly)
			d, root := reviewDir(t)
			src := filepath.Join(root, "elsewhere")
			mnt := filepath.Join(d.Path, "mnt")
			fileMnt := filepath.Join(d.Path, "file-mnt")
			for _, p := range []string{src, mnt} {
				if err := os.MkdirAll(p, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range []string{filepath.Join(src, "theirs"), filepath.Join(root, "their-file"), fileMnt,
				filepath.Join(d.Path, "a"), filepath.Join(d.Path, "z")} {
				if err := os.WriteFile(f, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			chownTree(t, d.Path, 1000)
			chownTree(t, src, 1500)
			if err := os.Chown(filepath.Join(root, "their-file"), 1500, 1500); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mount(src, mnt, "", unix.MS_BIND, ""); err != nil {
				t.Skipf("bind mount: %v", err)
			}
			defer unix.Unmount(mnt, unix.MNT_DETACH)
			if err := unix.Mount(filepath.Join(root, "their-file"), fileMnt, "", unix.MS_BIND, ""); err != nil {
				t.Skipf("bind mount of a file: %v", err)
			}
			defer unix.Unmount(fileMnt, unix.MNT_DETACH)
			if readOnly {
				for _, m := range []string{mnt, fileMnt} {
					if err := unix.Mount("", m, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
						t.Skipf("remount read-only: %v", err)
					}
				}
			}
			var said []string
			c.s.info = func(m string) { said = append(said, m) }
			for i := 1; i <= 2; i++ {
				if err := ensureServiceDirsWith([]ServiceDir{d}, c.s); err != nil {
					t.Fatalf("%s, attempt %d: %v (service directory %s)", name, i, err, lstatOf(t, d.Path))
				}
			}
			for _, f := range []string{mnt, filepath.Join(mnt, "theirs"), fileMnt, filepath.Join(src, "theirs"), filepath.Join(root, "their-file")} {
				var st unix.Stat_t
				if err := unix.Lstat(f, &st); err != nil {
					t.Fatal(err)
				}
				if st.Uid != 1500 || st.Gid != 1500 {
					t.Errorf("%s: %s, mounted from outside the tree, is now %d:%d's; want 1500:1500", name, f, st.Uid, st.Gid)
				}
			}
			want := fmt.Sprintf("%d:%d 0600", c.s.uid, c.s.gid)
			for _, f := range []string{"a", "z"} {
				if got := lstatOf(t, filepath.Join(d.Path, f)); got != want {
					t.Errorf("%s: %s is %s; want %s", name, f, got, want)
				}
			}
			if got, want := lstatOf(t, d.Path), fmt.Sprintf("%d:%d 0755", c.s.uid, c.s.gid); got != want {
				t.Errorf("%s: service directory %s; want %s", name, got, want)
			}
			if all := strings.Join(said, "\n"); !strings.Contains(all, "2 mount points inside it were not crossed") {
				t.Errorf("%s: the start does not say what it left: %q", name, said)
			}
		}
	}
}

// Where the kernel gives no mount id (before Linux 5.8) a mount point
// is told by its device: another file system mounted inside the tree
// is still not crossed.
func TestWalksDoNotCrossAnotherFileSystemWithoutMountIDs(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	walkMountIDs = false
	defer func() { walkMountIDs = true }()
	d, _ := reviewDir(t)
	mnt := filepath.Join(d.Path, "mnt")
	if err := os.Mkdir(mnt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Path, "a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	chownTree(t, d.Path, 1000)
	if err := unix.Mount("tmpfs", mnt, "tmpfs", 0, "mode=0755"); err != nil {
		t.Skipf("tmpfs mount: %v", err)
	}
	defer unix.Unmount(mnt, unix.MNT_DETACH)
	theirs := filepath.Join(mnt, "theirs")
	if err := os.WriteFile(theirs, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	chownTree(t, mnt, 1500)
	if err := ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: 2000, gid: 2000, pool: testPool}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{mnt, theirs} {
		if got := lstatOf(t, f); !strings.HasPrefix(got, "1500:1500 ") {
			t.Errorf("%s, on another file system, is now %s; want 1500:1500", f, got)
		}
	}
	if got := lstatOf(t, filepath.Join(d.Path, "a")); got != "2000:2000 0600" {
		t.Errorf("a is %s; want 2000:2000 0600", got)
	}
}

// statMount stands in for fstat in the walks: what it says of an entry
// must be what fstat says, the device as fstat encodes it included
// (other services' directories are known by device and inode).
func TestStatMountAgreesWithFstat(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("f", filepath.Join(dir, "l")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(dir, "f2")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, file, filepath.Join(dir, "l"), "/proc", "/dev/null"} {
		fd, err := unix.Open(p, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		var want, got unix.Stat_t
		if err := unix.Fstat(fd, &want); err != nil {
			t.Fatal(err)
		}
		_, ok, err := statMount(fd, &got)
		unix.Close(fd)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Skip("no mount ids from this kernel")
		}
		if got.Dev != want.Dev || got.Ino != want.Ino || got.Mode != want.Mode || got.Uid != want.Uid ||
			got.Gid != want.Gid || got.Nlink != want.Nlink {
			t.Errorf("%s: statMount %d:%d mode %o owner %d:%d links %d; fstat %d:%d mode %o owner %d:%d links %d", p,
				got.Dev, got.Ino, got.Mode, got.Uid, got.Gid, got.Nlink,
				want.Dev, want.Ino, want.Mode, want.Uid, want.Gid, want.Nlink)
		}
	}
}

// The list of the directories other services hold costs its maker a
// look at every loaded service, so a start asks for it only when it has
// a use for it: not for a directory it creates, nor for one that is its
// UID's already, which is every start but the first after the UID
// changed; once, however many directories have to be walked.
func TestOtherServiceDirsAreAskedForOnlyWhenADirectoryIsWalked(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	base := t.TempDir()
	dirs := []ServiceDir{
		{Path: filepath.Join(base, "a"), Base: base, Mode: 0o755, Kind: "state"},
		{Path: filepath.Join(base, "b"), Base: base, Mode: 0o755, Kind: "cache"},
	}
	asked := 0
	setup := func(uid uint32) serviceDirSetup {
		return serviceDirSetup{uid: uid, gid: uid, pool: testPool,
			othersOf: func() ([]DirID, []DirID) { asked++; return nil, nil }}
	}
	if err := ensureServiceDirsWith(dirs, setup(1000)); err != nil {
		t.Fatal(err)
	}
	if asked != 0 {
		t.Errorf("a start that creates its directories asked for the other services' %d times; want 0", asked)
	}
	if err := ensureServiceDirsWith(dirs, setup(1000)); err != nil {
		t.Fatal(err)
	}
	if asked != 0 {
		t.Errorf("a start whose directories are its UID's already asked for the other services' %d times; want 0", asked)
	}
	if err := ensureServiceDirsWith(dirs, setup(1001)); err != nil {
		t.Fatal(err)
	}
	if asked != 1 {
		t.Errorf("a start that re-owns two directories asked for the other services' %d times; want 1", asked)
	}
}

// A directory that cannot be changed at all (a read-only file system)
// fails the start before anything in it is the UID's. The caller was
// told "given" all the same, before the first change was tried, and
// kept the UID reserved for a service that never ran and a directory
// it owns nothing in. It is told once the directory is closed for the
// walk, the first change there is; a walk that fails later has told it.
func TestDirectoryThatCannotBeChangedIsNotGiven(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	base := t.TempDir()
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("tmpfs", base, "tmpfs", 0, ""); err != nil {
		t.Skipf("tmpfs: %v", err)
	}
	defer unix.Unmount(base, unix.MNT_DETACH)
	d := ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o755, Kind: "state"}
	if err := os.Mkdir(d.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	// A stale UID of the pool owns it: the start has to walk.
	if err := os.Chown(d.Path, 1500, 1500); err != nil {
		t.Fatal(err)
	}
	var given []string
	setup := serviceDirSetup{uid: 1000, gid: 1000, pool: testPool,
		given: func(d ServiceDir) { given = append(given, d.Path) }}

	if err := unix.Mount("", base, "", unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
		t.Skipf("remount read-only: %v", err)
	}
	if err := ensureServiceDirsWith([]ServiceDir{d}, setup); err == nil {
		t.Fatal("a start on a read-only directory of another UID succeeded")
	}
	if got := lstatOf(t, d.Path); got != "1500:1500 0755" {
		t.Fatalf("fixture: the read-only directory changed: %s", got)
	}
	if len(given) != 0 {
		t.Errorf("the caller was told %v is the UID's; nothing of it changed", given)
	}

	// Writable again: told, and before the walk can fail.
	if err := unix.Mount("", base, "", unix.MS_REMOUNT, ""); err != nil {
		t.Fatal(err)
	}
	walkObstacle(t, d.Path, 1500)
	if err := ensureServiceDirsWith([]ServiceDir{d}, setup); err == nil {
		t.Fatal("fixture: the walk was not interrupted")
	}
	if len(given) != 1 {
		t.Errorf("a walk that began and failed told the caller %v; want the directory", given)
	}
}

// A file with a hard link outside the tree is left because the walk
// never meets all its links. It counted the names it met, and one link
// met twice counts as two: a process of the old UID, still running,
// with `mv a/L b/L; mv b/L a/L` in a loop between two directories it
// can still write to (group or other may write there, so their change
// of owner does not stop it) had the walk meet L in a and again in b,
// and the file outside, another service's, went to the new owner
// (1 walk in 30 for the reviewer). A link now counts only where it
// cannot be moved from under the walk: in a directory that is root's
// or the new owner's and that neither group nor other can write. Here
// the move is made at the moment that always wins.
func TestLinkMovedBetweenWritableDirectoriesIsNotCountedTwice(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	defer func() { reownDirHook = nil }()
	for _, c := range []struct {
		name string
		s    serviceDirSetup
	}{
		{"dynamic-user", serviceDirSetup{uid: 2000, gid: 2000, pool: testPool}},
		{"run-as", serviceDirSetup{uid: 3000, gid: 3000, leftPool: testPool}},
	} {
		d, root := reviewDir(t)
		victim := filepath.Join(root, "victim")
		if err := os.WriteFile(victim, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		a, b := filepath.Join(d.Path, "a"), filepath.Join(d.Path, "b")
		for _, p := range []string{a, b} {
			if err := os.Mkdir(p, 0o777); err != nil {
				t.Fatal(err)
			}
		}
		chownTree(t, d.Path, 1000)
		for _, p := range []string{a, b} {
			if err := os.Chmod(p, 0o777); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chown(victim, 1500, 1500); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(victim, filepath.Join(a, "L")); err != nil {
			t.Fatal(err)
		}
		// What the process of UID 1000 does, which either directory's
		// mode lets it do whoever owns the directory by now: L is
		// always in the directory the walk is about to read.
		met := 0
		reownDirHook = func(path string) {
			if path != a && path != b {
				return
			}
			met++
			for _, from := range []string{a, b} {
				if from != path {
					os.Rename(filepath.Join(from, "L"), filepath.Join(path, "L"))
				}
			}
		}
		var said []string
		c.s.warn = func(m string) { said = append(said, m) }
		if err := ensureServiceDirsWith([]ServiceDir{d}, c.s); err != nil {
			t.Fatalf("%s start: %v", c.name, err)
		}
		reownDirHook = nil
		if met != 2 {
			t.Fatalf("%s start: fixture: the walk read %d of the two directories", c.name, met)
		}
		if got := lstatOf(t, victim); got != "1500:1500 0600" {
			t.Errorf("%s start: the file outside the tree, another service's, is now %s; want 1500:1500 0600", c.name, got)
		}
		if all := strings.Join(said, "\n"); !strings.Contains(all, "1 files in "+d.Path+" have a hard link") {
			t.Errorf("%s start: no warning for the file left: %q", c.name, said)
		}
	}
}

// The walk remembers each file with more than one link until it has
// met them all, in PID 1's memory: 200,000 files linked from outside
// were 13.5 MB of it. The table is bounded; past the bound further
// such files are left with their owner, and the warning says so.
func TestLinkTableIsBounded(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	defer func(n int) { maxWalkLinks = n }(maxWalkLinks)
	maxWalkLinks = 4
	d, root := reviewDir(t)
	out := filepath.Join(root, "outside")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	const files = 10
	for i := 0; i < files; i++ {
		f := filepath.Join(out, fmt.Sprintf("f%d", i))
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(f, filepath.Join(d.Path, fmt.Sprintf("l%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	chownTree(t, out, 1500)
	if err := os.Chown(d.Path, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	var notes walkNotes
	var st unix.Stat_t
	fd, err := unix.Open(d.Path, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := unix.Fstat(fd, &st); err != nil {
		t.Fatal(err)
	}
	if err := reownServiceDir(fd, d.Path, &st, 2000, 2000, *testPool, nil, &notes, nil, false); err != nil {
		t.Fatal(err)
	}
	if notes.linked != maxWalkLinks || notes.linkedMore != files-maxWalkLinks {
		t.Errorf("the walk remembered %d files and left %d more; want %d and %d", notes.linked, notes.linkedMore, maxWalkLinks, files-maxWalkLinks)
	}
	for i := 0; i < files; i++ {
		if got := lstatOf(t, filepath.Join(out, fmt.Sprintf("f%d", i))); got != "1500:1500 0600" {
			t.Errorf("outside file f%d is now %s; want 1500:1500 0600", i, got)
		}
	}
	if msg := linkedLeft(&notes, d.Path); !strings.Contains(msg, "6 more") {
		t.Errorf("the warning does not tell of the files past the bound: %s", msg)
	}
}

// Without mount ids (a kernel before 5.8, or a seccomp filter that
// denies statx) the walks told a mount point by its device number, for
// every entry. On overlayfs, the root file system of most containers,
// a file reports the device of the layer it lies on, which is not the
// directory's: every regular file of a service directory was skipped
// as "another mount", nothing was re-owned, and the start succeeded
// with all of it still the old UID's. Only a directory with another
// device is a mount point there; a file is never left for its device.
func TestWalkWithoutMountIDsReownsFilesOnOverlayfs(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	for _, ids := range []bool{true, false} {
		walkMountIDs = ids
		defer func() { walkMountIDs = true }()
		root := t.TempDir()
		if err := os.Chmod(root, 0o755); err != nil {
			t.Fatal(err)
		}
		low := filepath.Join(root, "low")
		if err := os.MkdirAll(filepath.Join(low, "svc", "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"lowfile", "sub/lowfile"} {
			if err := os.WriteFile(filepath.Join(low, "svc", f), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		chownTree(t, filepath.Join(low, "svc"), 1000)
		// The upper layer on a file system of its own, so that the
		// files of the two layers and the merged directories report
		// three devices.
		tm := filepath.Join(root, "tm")
		if err := os.Mkdir(tm, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := unix.Mount("tmpfs", tm, "tmpfs", 0, ""); err != nil {
			t.Skipf("tmpfs: %v", err)
		}
		defer unix.Unmount(tm, unix.MNT_DETACH)
		up, work, merged := filepath.Join(tm, "up"), filepath.Join(tm, "work"), filepath.Join(root, "merged")
		for _, p := range []string{up, work, merged} {
			if err := os.Mkdir(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		for _, opt := range []string{"", ",userxattr"} {
			if err = unix.Mount("overlay", merged, "overlay", 0, "lowerdir="+low+",upperdir="+up+",workdir="+work+opt); err == nil {
				break
			}
		}
		if err != nil {
			t.Skipf("overlayfs cannot be mounted here: %v", err)
		}
		defer unix.Unmount(merged, unix.MNT_DETACH)
		dir := filepath.Join(merged, "svc")
		upfile := filepath.Join(dir, "upfile")
		if err := os.WriteFile(upfile, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Lchown(upfile, 1000, 1000); err != nil {
			t.Fatal(err)
		}
		var ds, fs unix.Stat_t
		if unix.Lstat(dir, &ds) != nil || unix.Lstat(filepath.Join(dir, "lowfile"), &fs) != nil {
			t.Fatal("fixture: stat")
		}
		if ds.Dev == fs.Dev {
			t.Skip("this overlayfs gives a file its directory's device: nothing to tell apart")
		}
		// A real mount point inside is still not crossed.
		inner := filepath.Join(dir, "mnt")
		if err := os.Mkdir(inner, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Lchown(inner, 1000, 1000); err != nil {
			t.Fatal(err)
		}
		if err := unix.Mount("tmpfs", inner, "tmpfs", 0, ""); err != nil {
			t.Fatal(err)
		}
		defer unix.Unmount(inner, unix.MNT_DETACH)
		if err := os.WriteFile(filepath.Join(inner, "f"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		chownTree(t, inner, 1000)

		var info []string
		d := ServiceDir{Path: dir, Base: merged, Mode: 0o755, Kind: "state"}
		err = ensureServiceDirsWith([]ServiceDir{d}, serviceDirSetup{uid: 2000, gid: 2000, pool: testPool,
			info: func(m string) { info = append(info, m) }})
		if err != nil {
			t.Fatalf("mount ids %v: %v", ids, err)
		}
		for _, f := range []string{"lowfile", "upfile", "sub/lowfile"} {
			if got := lstatOf(t, filepath.Join(dir, f)); got != "2000:2000 0644" {
				t.Errorf("mount ids %v: %s on overlayfs is %s after the start; want 2000:2000 0644", ids, f, got)
			}
		}
		if got := lstatOf(t, filepath.Join(inner, "f")); got != "1000:1000 0644" {
			t.Errorf("mount ids %v: the file on the mount inside the directory is %s; want it left, 1000:1000 0644", ids, got)
		}
		if all := strings.Join(info, "\n"); !strings.Contains(all, "1 mount points inside it were not crossed") {
			t.Errorf("mount ids %v: want one mount point reported, not crossed: %q", ids, info)
		}
		unix.Unmount(inner, unix.MNT_DETACH)
		unix.Unmount(merged, unix.MNT_DETACH)
		unix.Unmount(tm, unix.MNT_DETACH)
	}
}

// A link counts in a directory that is the new owner's already only
// when no process runs under that UID: a dynamic-user service that got
// its UID back while processes it left still run under it (the pool
// says so, ExecParams.DynamicUIDBusy) has those processes in
// directories they own, where they can move a link from under the
// walk as the old UID could elsewhere (1 walk in 30 in the review).
// Then only a directory that is root's counts.
func TestLinkInTheNewOwnersDirectoryCountsOnlyWhenTheUIDIsIdle(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	defer func() { reownDirHook = nil }()
	for _, busy := range []bool{true, false} {
		d, root := reviewDir(t)
		victim := filepath.Join(root, "victim")
		if err := os.WriteFile(victim, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		a, b := filepath.Join(d.Path, "a"), filepath.Join(d.Path, "b")
		for _, p := range []string{a, b} {
			if err := os.Mkdir(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		// A file of the tree's own, another pool UID's, with both its
		// links in those directories.
		if err := os.WriteFile(filepath.Join(a, "own"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(filepath.Join(a, "own"), filepath.Join(b, "own-too")); err != nil {
			t.Fatal(err)
		}
		chownTree(t, d.Path, 2000)
		for _, p := range []string{victim, filepath.Join(a, "own")} {
			if err := os.Chown(p, 1500, 1500); err != nil {
				t.Fatal(err)
			}
		}
		// The top is a stale pool UID's, so the start walks.
		if err := os.Chown(d.Path, 1000, 1000); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(victim, filepath.Join(a, "L")); err != nil {
			t.Fatal(err)
		}
		// What a process of UID 2000 does in its own directories.
		if busy {
			reownDirHook = func(path string) {
				for _, from := range []string{a, b} {
					if (path == a || path == b) && from != path {
						os.Rename(filepath.Join(from, "L"), filepath.Join(path, "L"))
					}
				}
			}
		}
		var said []string
		s := serviceDirSetup{uid: 2000, gid: 2000, pool: testPool, uidBusy: busy, warn: func(m string) { said = append(said, m) }}
		if err := ensureServiceDirsWith([]ServiceDir{d}, s); err != nil {
			t.Fatal(err)
		}
		reownDirHook = nil
		own := lstatOf(t, filepath.Join(a, "own"))
		if busy {
			if got := lstatOf(t, victim); got != "1500:1500 0600" {
				t.Errorf("UID with processes left: the file outside the tree is now %s; want 1500:1500 0600", got)
			}
			if own != "1500:1500 0600" {
				t.Errorf("UID with processes left: a file with links in its directories is %s; want it left, 1500:1500 0600", own)
			}
			if all := strings.Join(said, "\n"); !strings.Contains(all, "2 files in "+d.Path+" have a hard link") {
				t.Errorf("UID with processes left: no warning for the two files left: %q", said)
			}
		} else if own != "2000:2000 0600" {
			// Nothing runs under the UID: nobody moves anything, and
			// a file with all its links inside is taken as before.
			t.Errorf("idle UID: a file with both links inside is %s; want 2000:2000 0600", own)
		}
	}
}

// And the start hands the walk what it was told (DynamicUIDBusy).
func TestEnsureServiceDirsPassesOnThatTheUIDIsBusy(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	for _, busy := range []bool{true, false} {
		d, _ := reviewDir(t)
		a, b := filepath.Join(d.Path, "a"), filepath.Join(d.Path, "b")
		for _, p := range []string{a, b} {
			if err := os.Mkdir(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		own := filepath.Join(a, "own")
		if err := os.WriteFile(own, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(own, filepath.Join(b, "own-too")); err != nil {
			t.Fatal(err)
		}
		chownTree(t, d.Path, 2000)
		if err := os.Chown(own, 1500, 1500); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(d.Path, 1000, 1000); err != nil {
			t.Fatal(err)
		}
		err := EnsureServiceDirs(ExecParams{RunAsUID: 2000, RunAsGID: 2000, DynamicUser: true,
			DynamicUIDMin: testPool.Min, DynamicUIDMax: testPool.Max, DynamicUIDBusy: busy,
			ServiceDirs: []ServiceDir{d}})
		if err != nil {
			t.Fatal(err)
		}
		want := "2000:2000 0600"
		if busy {
			want = "1500:1500 0600"
		}
		if got := lstatOf(t, own); got != want {
			t.Errorf("DynamicUIDBusy %v: a file with both links in the UID's own directories is %s; want %s", busy, got, want)
		}
	}
}
