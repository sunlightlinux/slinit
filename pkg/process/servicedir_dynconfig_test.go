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
		{0, 0, 0o700, 0o700},
	} {
		base := configBase(t)
		d := ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o750, Kind: "configuration"}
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
		d:    ServiceDir{Path: p, Base: base, Mode: 0o750, Kind: "configuration"},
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

// checkRestored checks a complete restore; top is the mode the
// directory itself must have ended with.
func (l legacyTree) checkRestored(t *testing.T, top uint32) {
	t.Helper()
	if left := poolOwned(t, l.d.Path); len(left) != 0 {
		t.Errorf("still owned by a pool UID after the restore: %v", left)
	}
	for p, want := range map[string]uint32{l.w666: 0o644, l.dir777: 0o1755, l.inDir: 0o640, l.suid: 0o755, l.d.Path: top} {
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
	l.checkRestored(t, 0o755)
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
// walks again: a start never goes on with pool-owned entries left. The
// directory is root's and closed in between, marked by the attribute
// (which keeps its mode) or, where the file system refuses that, by
// its own mode (and it ends with the configured mode).
func TestDynamicConfigDirInterruptedRestoreResumes(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	saved := configRestoreXattr
	defer func() { configRestoreXattr = saved }()
	for _, c := range []struct {
		why, xattr    string
		marked        bool
		closed, final uint32
	}{
		{"mark recorded", "user.slinit.config-restore", true, 0o700, 0o755},
		{"mark refused", "trusted.slinit.config-restore", false, configRestoreMode, 0o750},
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
		if !strings.Contains(err.Error(), "levels deep") || !strings.Contains(err.Error(), "by hand") ||
			!strings.Contains(err.Error(), `/d/d/d`) {
			t.Errorf("%s: the error does not name the path and what to do: %.200s", c.why, err)
		}
		u, g, _ := ownerOf(t, l.d.Path)
		if u != 0 || g != 0 || fullMode(t, l.d.Path) != c.closed || hasXattr(l.d.Path, c.xattr) != c.marked {
			t.Errorf("%s: after the failed walk the directory is %d:%d %04o, attribute %v; want 0:0 %04o, attribute %v",
				c.why, u, g, fullMode(t, l.d.Path), hasXattr(l.d.Path, c.xattr), c.closed, c.marked)
		}
		if err := asOnly(1000, "ls", l.d.Path); err == nil {
			t.Errorf("%s: the pool UID still gets into the directory after the failed walk", c.why)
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
		l.checkRestored(t, c.final)
		if hasXattr(l.d.Path, c.xattr) {
			t.Errorf("%s: the mark is still there after the complete restore", c.why)
		}
	}
}

// A mark that cannot be read (here: longer than any mode) is a mark:
// the directory, closed by the restore that set it, is not "left as
// found" with what a pool UID owns in it.
func TestDynamicConfigDirUnreadableMarkIsAMark(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	saved := configRestoreXattr
	defer func() { configRestoreXattr = saved }()
	configRestoreXattr = "user.slinit.config-restore"
	for _, v := range []string{strings.Repeat("7", 200), "not a mode"} {
		l := newLegacyTree(t, 0)
		if err := os.Chmod(l.d.Path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Setxattr(l.d.Path, configRestoreXattr, []byte(v), 0); err != nil {
			t.Fatal(err)
		}
		if err := ensureServiceDirs([]ServiceDir{l.d}, 2000, 2000, testPool); err != nil {
			t.Fatal(err)
		}
		l.checkRestored(t, 0o750) // the configured mode: the one it had is not known
		if hasXattr(l.d.Path, configRestoreXattr) {
			t.Errorf("mark %.12q: still there after the restore", v)
		}
	}
}

// ACLs on the directory and on a taken directory in it, default ones
// included, would give a pool UID back what the restore takes away:
// they go, after the chown, when the old owner can no longer set them.
func TestDynamicConfigDirRestoreDropsACLs(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	setfacl, err := exec.LookPath("setfacl")
	if err != nil {
		t.Skip("no setfacl")
	}
	saved := configRestoreXattr
	defer func() { configRestoreXattr = saved }()
	for _, x := range []string{"user.slinit.config-restore", "trusted.slinit.config-restore"} {
		configRestoreXattr = x
		l := newLegacyTree(t, 1000)
		for _, p := range []string{l.d.Path, l.dir777} {
			for _, a := range [][]string{{"-m", "u:1000:rwx"}, {"-d", "-m", "u:1000:rwx"}} {
				if out, err := exec.Command(setfacl, append(a, p)...).CombinedOutput(); err != nil {
					t.Skipf("setfacl: %v %s", err, out)
				}
			}
		}
		if err := ensureServiceDirs([]ServiceDir{l.d}, 2000, 2000, testPool); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{l.d.Path, l.dir777} {
			for _, n := range []string{"system.posix_acl_access", "system.posix_acl_default"} {
				if hasXattr(p, n) {
					t.Errorf("%s: %s still has %s after the restore", x, p, n)
				}
			}
		}
		if err := asOnly(1000, "sh", "-c", "echo evil > "+l.d.Path+"/new || echo evil > "+l.dir777+"/new"); err == nil {
			t.Errorf("%s: the pool UID still writes into the restored directory", x)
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
	l.checkRestored(t, 0o755)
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

// A mark that cannot be read for any reason but its length (an LSM's
// EACCES, EIO, a file system without attributes) is no reason to touch
// a directory: one that is not a pool UID's and does not show the mark
// by its mode is left as found, and the start goes on.
func TestDynamicConfigDirFailedMarkReadLeavesTheDirectoryAlone(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	savedGet, savedX := configRestoreGet, configRestoreXattr
	defer func() { configRestoreGet, configRestoreXattr = savedGet, savedX }()
	configRestoreXattr = "user.slinit.config-restore"
	for _, errno := range []syscall.Errno{syscall.EACCES, syscall.EIO, syscall.ENOMEM, syscall.ESTALE, syscall.EOPNOTSUPP, syscall.EPERM, syscall.ENODATA} {
		configRestoreGet = func(int, string, []byte) (int, error) { return -1, errno }
		for _, c := range []struct {
			uid, gid int
			mode     os.FileMode
		}{{0, 4, 0o750}, {0, 0, 0o700}, {3000, 3001, 0o775}} {
			l := newLegacyTree(t, 0)
			mustOwn(t, l.d.Path, c.uid, c.gid, c.mode)
			if err := ensureServiceDirs([]ServiceDir{l.d}, 2000, 2000, testPool); err != nil {
				t.Fatalf("%v: the start failed over a directory that needs nothing: %v", errno, err)
			}
			u, g, m := ownerOf(t, l.d.Path)
			if int(u) != c.uid || int(g) != c.gid || m.Perm() != c.mode {
				t.Errorf("%v: directory %d:%d %v became %d:%d %v", errno, c.uid, c.gid, c.mode, u, g, m.Perm())
			}
			if u, _, _ := ownerOf(t, l.w666); u != 1000 || hasXattr(l.d.Path, configRestoreXattr) {
				t.Errorf("%v: the directory was walked or marked", errno)
			}
		}
		// What the directory itself shows still counts: a pool UID's
		// one, and one marked by its mode, are restored.
		l := newLegacyTree(t, 1000)
		if err := ensureServiceDirs([]ServiceDir{l.d}, 2000, 2000, testPool); err != nil {
			t.Fatalf("%v: %v", errno, err)
		}
		l.checkRestored(t, 0o755)
		l = newLegacyTree(t, 0)
		if err := os.Chmod(l.d.Path, os.ModeSticky); err != nil {
			t.Fatal(err)
		}
		if !ConfigDirRestorePending(l.d.Path) {
			t.Errorf("ConfigDirRestorePending: false for a directory marked by its mode")
		}
		if err := ensureServiceDirs([]ServiceDir{l.d}, 2000, 2000, testPool); err != nil {
			t.Fatalf("%v: %v", errno, err)
		}
		l.checkRestored(t, 0o750)
		if ConfigDirRestorePending(l.d.Path) {
			t.Errorf("ConfigDirRestorePending: true after a complete restore")
		}
	}
}

// Where no mark could be set there is none to remove: a failure of
// that last step does not fail a complete restore.
func TestDynamicConfigDirUnmarkedRestoreIgnoresTheRemove(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	savedRm, savedX := configRestoreRemove, configRestoreXattr
	defer func() { configRestoreRemove, configRestoreXattr = savedRm, savedX }()
	configRestoreRemove = func(int, string) error { return syscall.EACCES }
	configRestoreXattr = "trusted.slinit.config-restore" // refused here
	l := newLegacyTree(t, 1000)
	if err := ensureServiceDirs([]ServiceDir{l.d}, 2000, 2000, testPool); err != nil {
		t.Fatalf("a complete restore failed at removing a mark it never set: %v", err)
	}
	l.checkRestored(t, 0o750)
	// One that was set and cannot be removed does fail it.
	configRestoreXattr = "user.slinit.config-restore"
	l = newLegacyTree(t, 1000)
	if err := ensureServiceDirs([]ServiceDir{l.d}, 2000, 2000, testPool); err == nil {
		t.Error("a restore whose mark stays on the directory reported success")
	}
}
