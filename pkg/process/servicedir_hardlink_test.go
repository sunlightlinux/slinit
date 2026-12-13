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

// A hard link in the tree to a file that lies outside it: another
// dynamic-user service's 0600 file, linked in by the service that had
// the directory (fs.protected_hardlinks = 0, or a file it could once
// read and write). The walk chowned through the link, and the other
// service's file, where it lies, became the next owner's, the new
// dynamic UID's. A file with more links than the walk meets inside the
// tree is now left with its owner, and the start says how many there
// were. One whose links are all inside is taken as before.
func TestWalksLeaveAFileHardLinkedFromOutside(t *testing.T) {
	if !inUserNS(t) {
		return
	}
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
	if err := ensureServiceDirsWarn([]ServiceDir{d}, 2000, 2000, testPool, func(m string) { said = append(said, m) }); err != nil {
		t.Fatal(err)
	}
	if got := lstatOf(t, theirs); got != "1500:1500 0600" {
		t.Errorf("the file outside the tree, another service's, is now %s; want 1500:1500 0600", got)
	}
	for _, f := range []string{"plain", "twice", "sub/twice-too"} {
		if got := lstatOf(t, filepath.Join(d.Path, f)); got != "2000:2000 0600" {
			t.Errorf("%s is %s; want 2000:2000 0600", f, got)
		}
	}
	n := 0
	for _, m := range said {
		if strings.Contains(m, "hard link") {
			n++
			if !strings.HasPrefix(m, "1 files in "+d.Path) {
				t.Errorf("warning does not count the one file left: %s", m)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d warnings about hard links, want one: %q", n, said)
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
	err := ensureServiceDirsWarn([]ServiceDir{d}, 2000, 2000, testPool, func(m string) { said = append(said, m) })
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
