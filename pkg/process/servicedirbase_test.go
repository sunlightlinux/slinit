package process

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// belowBaseFixture is a base (standing in for /var/lib) holding foo, a
// directory only its owner can write — root's on a real system, here
// the test's — with sub pointing at victim outside the base: what a
// root service could leave in its own state directory, or a root
// service in a shared parent another service names.
func belowBaseFixture(t *testing.T) (base, victim string) {
	t.Helper()
	root := t.TempDir()
	base = filepath.Join(root, "lib")
	victim = filepath.Join(root, "victim")
	for _, d := range []string{filepath.Join(base, "foo"), filepath.Join(victim, "x")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(victim, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(base, "foo", "sub")); err != nil {
		t.Fatal(err)
	}
	return base, victim
}

// A symlink below the base was followed when its directory could only
// be written by root (or by slinit's own user): ensureServiceDirs
// chmod'ed (and chowned to run-as) an existing directory at the link's
// target and created new ones there. Below the base no symlink is
// followed now, whoever owns the directory holding it.
func TestEnsureServiceDirRefusesSymlinkBelowBase(t *testing.T) {
	base, victim := belowBaseFixture(t)
	for _, name := range []string{"foo/sub/x", "foo/sub/newdir"} {
		err := ensureServiceDirs([]ServiceDir{{Path: filepath.Join(base, name), Base: base, Mode: 0o777}}, 0, 0, nil)
		if err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Errorf("%s: err = %v; want a symbolic-link refusal", name, err)
		}
	}
	if fi, _ := os.Stat(filepath.Join(victim, "x")); fi.Mode().Perm() != 0o700 {
		t.Errorf("the link's target re-moded to %v", fi.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(victim, "newdir")); err == nil {
		t.Error("a directory was created at the link's target")
	}
	// A symlink in the base itself, the system's, is still followed;
	// its directory is made 0755 as / is, whatever the umask (a
	// group-writable one, as under umask 002, rightly refuses it).
	if err := os.Chmod(filepath.Dir(base), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(base), "liblink")
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	if err := ensureServiceDirs([]ServiceDir{{Path: filepath.Join(link, "foo", "y"), Base: link, Mode: 0o750}}, 0, 0, nil); err != nil {
		t.Errorf("symlink in the base: %v", err)
	}
}

// Removing a runtime directory (at stop) or any service directory
// (slinitctl clean) went through os.RemoveAll(path), which follows a
// symlink in a parent: with runtime-directory = foo foo/a/b and a run-as
// user owning /run/foo, a link foo/a -> /etc had PID 1 delete /etc/b.
// RemoveServiceDir walks below the base by descriptor and refuses it.
func TestRemoveServiceDirDoesNotFollowSymlinkBelowBase(t *testing.T) {
	base, victim := belowBaseFixture(t)
	if err := os.WriteFile(filepath.Join(victim, "x", "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := RemoveServiceDir(ServiceDir{Path: filepath.Join(base, "foo", "sub", "x"), Base: base})
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("err = %v; want a symbolic-link refusal", err)
	}
	if _, err := os.Stat(filepath.Join(victim, "x", "keep")); err != nil {
		t.Errorf("the link's target was removed: %v", err)
	}
}

// What RemoveServiceDir does remove: the whole tree, a symlink inside it
// as a link (its target untouched, as os.RemoveAll does), and a missing
// directory is no error.
func TestRemoveServiceDirRemovesTree(t *testing.T) {
	base, victim := belowBaseFixture(t)
	dir := filepath.Join(base, "foo", "run")
	for _, d := range []string{"a/b", "c"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a", "b", "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "x", "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(victim, "x"), filepath.Join(dir, "c", "out")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveServiceDir(ServiceDir{Path: dir, Base: base}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("%s still there: %v", dir, err)
	}
	if _, err := os.Stat(filepath.Join(victim, "x", "keep")); err != nil {
		t.Errorf("a link's target was removed: %v", err)
	}
	if err := RemoveServiceDir(ServiceDir{Path: dir, Base: base}); err != nil {
		t.Errorf("missing directory: %v", err)
	}
}

// adminLinkFixture is a base holding foo, a link its owner (root on a
// real system, here the test's user) made directly in it to a directory
// elsewhere: ln -s /data/foo /var/lib/foo. systemd follows it, and
// slinit did until 4.15.0's refusal of every link below the base.
func adminLinkFixture(t *testing.T) (base, target string) {
	t.Helper()
	root := t.TempDir()
	base, target = filepath.Join(root, "lib"), filepath.Join(root, "data", "foo")
	for _, d := range []string{base, target} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, filepath.Join(base, "foo")); err != nil {
		t.Fatal(err)
	}
	return base, target
}

// An admin's link directly in the base, for a directory that is not the
// leaf, is followed when creating and when removing: the directory is
// made, and removed, in the link's target; the link and the target stay.
func TestServiceDirAdminLinkInBaseFollowed(t *testing.T) {
	base, target := adminLinkFixture(t)
	d := ServiceDir{Path: filepath.Join(base, "foo", "bar"), Base: base, Mode: 0o750}
	if err := ensureServiceDirs([]ServiceDir{d}, 0, 0, nil); err != nil {
		t.Fatalf("create through the admin link: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(target, "bar")); err != nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("not created in the link's target: %v %v", fi, err)
	}
	if err := os.WriteFile(filepath.Join(target, "bar", "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveServiceDir(d); err != nil {
		t.Fatalf("remove through the admin link: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(target, "bar")); !os.IsNotExist(err) {
		t.Errorf("the directory in the link's target is still there: %v", err)
	}
	if fi, err := os.Lstat(filepath.Join(base, "foo")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the admin link was removed: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("the link's target was removed: %v", err)
	}
}

// What stays refused: the same link as the leaf (since 3.10.0), and a
// link directly in a base others can write (not the admin's).
func TestServiceDirLinkInBaseRefused(t *testing.T) {
	base, target := adminLinkFixture(t)
	leaf := ServiceDir{Path: filepath.Join(base, "foo"), Base: base, Mode: 0o777}
	if err := ensureServiceDirs([]ServiceDir{leaf}, 0, 0, nil); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("leaf link: %v; want refused", err)
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o755 {
		t.Errorf("leaf link: target re-moded to %v", fi.Mode().Perm())
	}
	if err := os.Chmod(base, 0o777); err != nil {
		t.Fatal(err)
	}
	d := ServiceDir{Path: filepath.Join(base, "foo", "bar"), Base: base, Mode: 0o750}
	if err := ensureServiceDirs([]ServiceDir{d}, 0, 0, nil); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("link in a base others can write: %v; want refused", err)
	}
	if _, err := os.Stat(filepath.Join(target, "bar")); err == nil {
		t.Error("created through a link in a base others can write")
	}
	if err := os.MkdirAll(filepath.Join(target, "bar"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RemoveServiceDir(d); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("remove through a link in a base others can write: %v; want refused", err)
	}
	if _, err := os.Stat(filepath.Join(target, "bar")); err != nil {
		t.Errorf("removed through a link in a base others can write: %v", err)
	}
}
