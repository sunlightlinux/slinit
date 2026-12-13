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
