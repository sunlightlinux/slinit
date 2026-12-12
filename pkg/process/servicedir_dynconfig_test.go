package process

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// asOnly runs a command as uid:uid with no other group.
func asOnly(uid uint32, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid, Groups: []uint32{uid}}}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}

// configBase is a directory to hold configuration directories, that
// other UIDs can reach. The test is skipped when the temporary
// directory sits under one they cannot search.
func configBase(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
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
	base := filepath.Join(root, "etc")
	if err := os.Mkdir(base, 0o755); err != nil {
		t.Fatal(err)
	}
	return base
}

func mustOwn(t *testing.T, path string, uid, gid int, mode os.FileMode) {
	t.Helper()
	if err := os.Lchown(path, uid, gid); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(path); err != nil {
		t.Fatal(err)
	} else if fi.Mode()&os.ModeSymlink != 0 {
		return
	}
	if err := os.Chmod(path, mode); err != nil { // after the chown, which drops setuid/setgid
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fullMode is the permission bits with setuid, setgid and sticky.
func fullMode(t *testing.T, path string) uint32 {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st.Mode & 0o7777
}

func hasXattr(path, name string) bool {
	_, err := syscall.Getxattr(path, name, make([]byte, 64))
	return err == nil
}

// A dynamic-user service's configuration directory that exists is left
// exactly as the administrator made it (owner, group, mode with its
// setgid bit) by the start and by the stop, whatever
// configuration-directory-mode says.
func TestDynamicConfigDirExistingIsLeftAsFound(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const dyn = 1000
	for _, c := range []struct {
		uid, gid int
		mode     os.FileMode
		bits     uint32
	}{
		{3000, 3001, 0o775 | os.ModeSetgid, 0o2775},
		{0, 4, 0o750, 0o750},
		{0, 0, 0o755, 0o755},
	} {
		base := configBase(t)
		d := ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o700, Kind: "configuration"}
		if err := os.Mkdir(d.Path, 0o755); err != nil {
			t.Fatal(err)
		}
		conf := filepath.Join(d.Path, "x.conf")
		mustWrite(t, conf)
		mustOwn(t, conf, c.uid, c.gid, 0o664)
		mustOwn(t, d.Path, c.uid, c.gid, c.mode)
		check := func(when string) {
			t.Helper()
			u, g, _ := ownerOf(t, d.Path)
			if int(u) != c.uid || int(g) != c.gid || fullMode(t, d.Path) != c.bits {
				t.Errorf("%s: directory %d:%d %04o; want it as found, %d:%d %04o",
					when, u, g, fullMode(t, d.Path), c.uid, c.gid, c.bits)
			}
			if u, g, _ := ownerOf(t, conf); int(u) != c.uid || int(g) != c.gid || fullMode(t, conf) != 0o664 {
				t.Errorf("%s: file in it %d:%d %04o; want it as found", when, u, g, fullMode(t, conf))
			}
		}
		var said []string
		if err := ensureServiceDirsWarn([]ServiceDir{d}, dyn, dyn, testPool, func(m string) { said = append(said, m) }); err != nil {
			t.Fatal(err)
		}
		check("after the start")
		if err := LockDynamicServiceDir(d, dyn, dyn); err != nil {
			t.Fatal(err)
		}
		check("after the stop")
		if len(said) != 0 {
			t.Errorf("start said %q about a directory it left alone", said)
		}
	}
}

// One slinit creates is root's, with the configured mode less group
// and other write: the service reads it through "other" and cannot
// write.
func TestDynamicConfigDirCreatedIsRoots(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const dyn = 1000
	for _, c := range []struct{ mode, want os.FileMode }{{0o777, 0o755}, {0o775, 0o755}, {0o750, 0o750}} {
		base := configBase(t)
		d := ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: c.mode, Kind: "configuration"}
		if err := ensureServiceDirs([]ServiceDir{d}, dyn, dyn, testPool); err != nil {
			t.Fatal(err)
		}
		if u, g, m := ownerOf(t, d.Path); u != 0 || g != 0 || m.Perm() != c.want {
			t.Errorf("mode %o: created directory %d:%d %v; want 0:0 %v", c.mode, u, g, m.Perm(), c.want)
		}
		if err := asOnly(dyn, "sh", "-c", "echo x > "+d.Path+"/new"); err == nil {
			t.Errorf("mode %o: the service wrote into its configuration directory", c.mode)
		}
		if c.want&0o005 == 0o005 {
			if err := asOnly(dyn, "ls", d.Path); err != nil {
				t.Errorf("mode %o: the service cannot read its configuration directory: %v", c.mode, err)
			}
		}
	}
}

// Two dynamic-user services, and a dynamic-user and a static one, that
// name the same configuration directory both go on reading it: no start
// and no stop of one takes it from the other.
func TestDynamicConfigDirSharedStaysReadable(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const a, b, static = 1000, 1001, 3000
	base := configBase(t)
	d := ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o755, Kind: "configuration"}
	if err := os.Mkdir(d.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(d.Path, "x.conf")
	mustWrite(t, conf)
	reads := func(when string, uids ...uint32) {
		t.Helper()
		for _, u := range uids {
			if err := asOnly(u, "cat", conf); err != nil {
				t.Errorf("%s: UID %d cannot read the configuration: %v", when, u, err)
			}
		}
	}
	dirs := []ServiceDir{d}
	if err := ensureServiceDirs(dirs, a, a, testPool); err != nil {
		t.Fatal(err)
	}
	if err := ensureServiceDirs(dirs, b, b, testPool); err != nil {
		t.Fatal(err)
	}
	reads("two dynamic services running", a, b)
	if err := LockDynamicServiceDir(d, b, b); err != nil {
		t.Fatal(err)
	}
	reads("one of them stopped", a)

	// A static service's directory: its run-as user's, as ever.
	if err := ensureServiceDirs(dirs, static, static, nil); err != nil {
		t.Fatal(err)
	}
	if err := ensureServiceDirs(dirs, b, b, testPool); err != nil {
		t.Fatal(err)
	}
	if u, g, m := ownerOf(t, d.Path); u != static || g != static || m.Perm() != 0o755 {
		t.Errorf("a dynamic start changed a running static service's directory to %d:%d %v", u, g, m.Perm())
	}
	reads("static and dynamic running", static, b)
	if err := asOnly(static, "sh", "-c", "echo x > "+d.Path+"/own"); err != nil {
		t.Errorf("the static service lost its directory: %v", err)
	}
	if err := LockDynamicServiceDir(d, b, b); err != nil {
		t.Fatal(err)
	}
	reads("dynamic stopped", static)
	if u, _, _ := ownerOf(t, d.Path); u != static {
		t.Errorf("the dynamic stop changed the static service's directory owner to %d", u)
	}
}

// legacyTree is a configuration directory as a start of 4.15 to 4.17
// left it: the dynamic UID's, with what services wrote in it.
type legacyTree struct {
	d                                                         ServiceDir
	w666, dir777, inDir, suid, link, outside, roots, stranger string
}

func newLegacyTree(t *testing.T, owner int) legacyTree {
	t.Helper()
	base := configBase(t)
	p := filepath.Join(base, "x")
	l := legacyTree{
		d:    ServiceDir{Path: p, Base: base, Mode: 0o700, Kind: "configuration"},
		w666: filepath.Join(p, "w666"), dir777: filepath.Join(p, "dir777"),
		inDir: filepath.Join(p, "dir777", "f"), suid: filepath.Join(p, "suid"),
		link: filepath.Join(p, "link"), outside: filepath.Join(base, "outside"),
		roots: filepath.Join(p, "roots.conf"), stranger: filepath.Join(p, "stranger"),
	}
	if err := os.MkdirAll(l.dir777, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{l.w666, l.inDir, l.suid, l.outside, l.roots, l.stranger} {
		mustWrite(t, f)
	}
	if err := os.Symlink(l.outside, l.link); err != nil {
		t.Fatal(err)
	}
	mustOwn(t, l.outside, 1000, 4242, 0o666)
	mustOwn(t, l.roots, 0, 4242, 0o664)
	mustOwn(t, l.stranger, 3000, 3000, 0o666)
	mustOwn(t, l.w666, 1000, 1000, 0o666)
	mustOwn(t, l.inDir, 1001, 1001, 0o660)
	mustOwn(t, l.dir777, 1001, 1001, 0o777|os.ModeSticky)
	mustOwn(t, l.suid, 1000, 1000, 0o755|os.ModeSetuid|os.ModeSetgid)
	mustOwn(t, l.link, 1000, 1000, 0)
	mustOwn(t, p, owner, owner, 0o775)
	return l
}

// poolOwned lists what a pool UID owns in and below dir.
func poolOwned(t *testing.T, dir string) []string {
	t.Helper()
	var left []string
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if u, _, _ := ownerOf(t, p); testPool.has(u) {
			left = append(left, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return left
}

func (l legacyTree) checkRestored(t *testing.T) {
	t.Helper()
	if left := poolOwned(t, l.d.Path); len(left) != 0 {
		t.Errorf("still owned by a pool UID after the restore: %v", left)
	}
	for p, want := range map[string]uint32{l.w666: 0o644, l.dir777: 0o1755, l.inDir: 0o640, l.suid: 0o755, l.d.Path: 0o755} {
		u, g, _ := ownerOf(t, p)
		if u != 0 || g != 0 || fullMode(t, p) != want {
			t.Errorf("%s is %d:%d %04o; want 0:0 %04o", p, u, g, fullMode(t, p), want)
		}
	}
	if u, g, _ := ownerOf(t, l.link); u != 0 || g != 0 {
		t.Errorf("the link is %d:%d; want 0:0", u, g)
	}
	for p, want := range map[string][3]uint32{l.outside: {1000, 4242, 0o666}, l.roots: {0, 4242, 0o664}, l.stranger: {3000, 3000, 0o666}} {
		u, g, _ := ownerOf(t, p)
		if u != want[0] || g != want[1] || fullMode(t, p) != want[2] {
			t.Errorf("%s, not a pool UID's and in the tree, or outside it, became %d:%d %04o; want it untouched (%d:%d %04o)",
				p, u, g, fullMode(t, p), want[0], want[1], want[2])
		}
	}
}

// A configuration directory left to the dynamic UID by 4.15 to 4.17 is
// taken back at the next start with everything a pool UID owns in it,
// and those entries lose setuid/setgid and group and other write: the
// next holders of those UIDs can change nothing there.
func TestDynamicConfigDirLegacyRestore(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	saved := configRestoreXattr
	defer func() { configRestoreXattr = saved }()
	configRestoreXattr = "user.slinit.config-restore"
	l := newLegacyTree(t, 1000)
	var said []string
	warn := func(m string) { said = append(said, m) }
	if err := ensureServiceDirsWarn([]ServiceDir{l.d}, 2000, 2000, testPool, warn); err != nil {
		t.Fatal(err)
	}
	l.checkRestored(t)
	if hasXattr(l.d.Path, configRestoreXattr) {
		t.Error("the restore mark is still on the directory after a complete restore")
	}
	for _, u := range []uint32{1000, 1001} {
		if err := asOnly(u, "sh", "-c", "echo evil > "+l.w666+" || echo evil > "+l.inDir+" || echo evil > "+l.dir777+"/new"); err == nil {
			t.Errorf("the next holder of UID %d changed the configuration directory", u)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0], l.d.Path) || strings.Contains(said[0], "w666") {
		t.Errorf("want one line naming %s and no entry, got %q", l.d.Path, said)
	}
	said = nil
	if err := ensureServiceDirsWarn([]ServiceDir{l.d}, 2000, 2000, testPool, warn); err != nil {
		t.Fatal(err)
	}
	if len(said) != 0 {
		t.Errorf("second start said %q", said)
	}
}

// A restore that does not finish fails the start, and the next start
// walks again: a start never goes on with pool-owned entries left. With
// the mark recorded the directory stays closed in between; where the
// file system refuses the mark, it stays the pool UID's, which is what
// the next start goes by.
func TestDynamicConfigDirInterruptedRestoreResumes(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	saved := configRestoreXattr
	defer func() { configRestoreXattr = saved }()
	for _, c := range []struct {
		why, xattr string
		marked     bool
	}{
		{"mark recorded", "user.slinit.config-restore", true},
		{"mark refused", "trusted.slinit.config-restore", false},
	} {
		configRestoreXattr = c.xattr
		l := newLegacyTree(t, 1000)
		deep := l.d.Path
		for i := 0; i < maxReownDepth+5; i++ {
			deep = filepath.Join(deep, "d")
		}
		if err := os.MkdirAll(deep, 0o755); err != nil {
			t.Fatal(err)
		}
		err := ensureServiceDirs([]ServiceDir{l.d}, 2000, 2000, testPool)
		if err == nil {
			t.Fatalf("%s: the start went on over a tree it could not walk", c.why)
		}
		u, g, m := ownerOf(t, l.d.Path)
		if c.marked {
			if u != 0 || g != 0 || m.Perm() != 0o700 || !hasXattr(l.d.Path, c.xattr) {
				t.Errorf("%s: after the failed walk the directory is %d:%d %v, mark %v; want 0:0 0700 and marked",
					c.why, u, g, m.Perm(), hasXattr(l.d.Path, c.xattr))
			}
		} else if u != 1000 {
			t.Errorf("%s: after the failed walk the directory is UID %d's; want the pool UID kept, to walk again", c.why, u)
		}
		// Failing again changes nothing.
		if err := ensureServiceDirs([]ServiceDir{l.d}, 2000, 2000, testPool); err == nil {
			t.Fatalf("%s: the second start went on over the same tree", c.why)
		}
		// The obstacle gone, and an entry the first walk surely had
		// not reached.
		if err := os.RemoveAll(filepath.Join(l.d.Path, "d")); err != nil {
			t.Fatal(err)
		}
		late := filepath.Join(l.dir777, "late")
		mustWrite(t, late)
		mustOwn(t, late, 1001, 1001, 0o666)
		if err := ensureServiceDirs([]ServiceDir{l.d}, 2000, 2000, testPool); err != nil {
			t.Fatalf("%s: %v", c.why, err)
		}
		l.checkRestored(t)
		if hasXattr(l.d.Path, c.xattr) {
			t.Errorf("%s: the mark is still there after the complete restore", c.why)
		}
	}
}

// A directory the administrator chowned back by hand is the
// administrator's: it is not walked, and what a pool UID owns in it
// stays (slinit-service(5) says to check the tree). The mark of a
// restore that did not finish makes the start walk it.
func TestDynamicConfigDirRootOwnedIsWalkedOnlyWhenMarked(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	saved := configRestoreXattr
	defer func() { configRestoreXattr = saved }()
	configRestoreXattr = "user.slinit.config-restore"
	l := newLegacyTree(t, 0)
	if err := ensureServiceDirs([]ServiceDir{l.d}, 2000, 2000, testPool); err != nil {
		t.Fatal(err)
	}
	if u, _, _ := ownerOf(t, l.w666); u != 1000 || fullMode(t, l.d.Path) != 0o775 {
		t.Errorf("a root-owned, unmarked directory was changed: file owner %d, directory mode %04o", u, fullMode(t, l.d.Path))
	}
	if err := syscall.Setxattr(l.d.Path, configRestoreXattr, []byte("775"), 0); err != nil {
		t.Fatal(err)
	}
	if err := ensureServiceDirs([]ServiceDir{l.d}, 2000, 2000, testPool); err != nil {
		t.Fatal(err)
	}
	l.checkRestored(t)
}

// Control: a service that is not dynamic-user gets its configuration
// directory chowned to its run-as user, with the mode as written, as
// it always did, existing or created.
func TestStaticConfigurationDirectoryIsStillChowned(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	for _, exists := range []bool{true, false} {
		base := configBase(t)
		d := ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o770, Kind: "configuration"}
		if exists {
			if err := os.Mkdir(d.Path, 0o755); err != nil {
				t.Fatal(err)
			}
			mustOwn(t, d.Path, 1000, 4, 0o755)
		}
		if err := ensureServiceDirs([]ServiceDir{d}, 3000, 3001, nil); err != nil {
			t.Fatal(err)
		}
		if u, g, m := ownerOf(t, d.Path); u != 3000 || g != 3001 || m.Perm() != 0o770 {
			t.Errorf("exists %v: static configuration directory is %d:%d %v; want 3000:3001 -rwxrwx---", exists, u, g, m.Perm())
		}
	}
}
