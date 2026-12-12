package process

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// inUserNS re-runs the calling test as root of a fresh user (and mount)
// namespace with the user's subordinate ids mapped (unshare
// --map-auto), as internal/dirtrust's test does, and reports whether
// the caller is already inside (true: go on with the test body). The
// test is skipped where there are no subordinate ids.
func inUserNS(t *testing.T) bool {
	t.Helper()
	if os.Getenv("PROCESS_REOWN_IN_NS") != "" {
		return true
	}
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("no unshare")
	}
	args := []string{"--user", "--map-root-user", "--map-auto", "--mount"}
	if exec.Command(unshare, append(args, "true")...).Run() != nil {
		t.Skip("unshare --map-auto --mount not permitted (no subordinate ids)")
	}
	cmd := exec.Command(unshare, append(args, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.count=1")...)
	cmd.Env = append(os.Environ(), "PROCESS_REOWN_IN_NS=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("in user namespace: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "--- SKIP") {
		t.Skipf("in user namespace:\n%s", out)
	}
	return false
}

// testPool stands for the dynamic-user range in these tests: 1000 and
// 2000 are pool UIDs, 3000 is a stranger's.
var testPool = &UIDRange{Min: 1000, Max: 2999}

func ownerOf(t *testing.T, path string) (uint32, uint32, os.FileMode) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	return st.Uid, st.Gid, fi.Mode()
}

// stateTree is a state directory left by a dynamic service that ran as
// old: a 0600 secret, a nested directory, a setuid file, a symlink out
// of the tree at a file root owns, and that file.
func stateTree(t *testing.T, old int) (base, dir, outside string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	base = filepath.Join(root, "lib")
	dir = filepath.Join(base, "svc")
	outside = filepath.Join(root, "outside")
	if err := os.MkdirAll(filepath.Join(dir, "sub", "deeper"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"secret", "sub/deeper/secret", "suid"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(outside, []byte("root's"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "sub", "link")); err != nil {
		t.Fatal(err)
	}
	err := filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, old, old)
	})
	if err != nil {
		t.Skipf("no second user mapped: %v", err)
	}
	// After the chown, which clears set-id bits on an executable: the
	// setgid bit without group execute survives a chown.
	if err := syscall.Chmod(filepath.Join(dir, "suid"), 0o6640); err != nil {
		t.Fatal(err)
	}
	// A setgid directory keeps the bit across a chown.
	if err := syscall.Chmod(filepath.Join(dir, "sub", "deeper"), 0o2755); err != nil {
		t.Fatal(err)
	}
	return base, dir, outside
}

// The gap: a dynamic service's state directory is owned by the UID it
// ran as last time. Started again under another UID, only the
// directory itself was re-owned: its files stayed with the old UID,
// which the pool hands to the next dynamic service to start, and the
// service could no longer read its own secret.
func TestEnsureServiceDirsDynamicReownsTree(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const oldUID, newUID = 1000, 2000
	base, dir, outside := stateTree(t, oldUID)
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"", "secret", "sub", "sub/deeper", "sub/deeper/secret", "suid", "sub/link"} {
		if u, g, _ := ownerOf(t, filepath.Join(dir, f)); u != newUID || g != newUID {
			t.Errorf("%s/%s owned by %d:%d; want %d:%d", dir, f, u, g, newUID, newUID)
		}
	}
	if u, _, _ := ownerOf(t, outside); u != 0 {
		t.Errorf("symlink target outside the tree re-owned to %d: the link was followed", u)
	}
	if _, _, m := ownerOf(t, filepath.Join(dir, "suid")); m&(os.ModeSetuid|os.ModeSetgid) != 0 {
		t.Errorf("suid file kept mode %v: a dynamic UID must not own a setuid file", m)
	}
	if _, _, m := ownerOf(t, filepath.Join(dir, "sub", "deeper")); m&os.ModeSetgid != 0 || m.Perm() != 0o755 {
		t.Errorf("setgid directory mode %v after re-own; want 0755 without setgid", m)
	}
	if _, _, m := ownerOf(t, filepath.Join(dir, "secret")); m.Perm() != 0o600 {
		t.Errorf("secret mode %v; want 0600 kept", m.Perm())
	}
}

// Only a dynamic service's own kinds are re-owned, and only when the
// directory's owner differs: a static run-as service keeps the old
// behaviour, the configuration directory is the admin's, and a tree
// already owned by this UID is not walked (the cost is paid only when
// the UID changed).
func TestEnsureServiceDirsReownOnlyWhenDynamicAndDiffers(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const oldUID, newUID = 1000, 2000
	for _, c := range []struct {
		why  string
		kind string
		pool *UIDRange
		top  int // owner set on the top directory first; -1 keeps oldUID
		want uint32
	}{
		{"static run-as", "state", nil, -1, oldUID},
		// The administrator's: never the service's. One left to a
		// pool UID is taken back with what pool UIDs own in it; one
		// that is root's is not walked.
		{"configuration directory left to a pool UID", "configuration", testPool, -1, 0},
		{"configuration directory of root's", "configuration", testPool, 0, oldUID},
		{"top already this UID's", "state", testPool, newUID, oldUID},
		{"cache", "cache", testPool, -1, newUID},
		{"logs", "logs", testPool, -1, newUID},
		{"runtime", "runtime", testPool, -1, newUID},
	} {
		base, dir, _ := stateTree(t, oldUID)
		if c.top >= 0 {
			if err := os.Chown(dir, c.top, c.top); err != nil {
				t.Fatal(err)
			}
		}
		d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: c.kind}
		if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, c.pool); err != nil {
			t.Fatalf("%s: %v", c.why, err)
		}
		if u, _, _ := ownerOf(t, filepath.Join(dir, "sub/deeper/secret")); u != c.want {
			t.Errorf("%s: secret owned by %d; want %d", c.why, u, c.want)
		}
	}
}

// A directory the service's stop closed for this UID (root's, the
// service's GID kept, 0700) is not walked; one closed for another UID
// is.
func TestEnsureServiceDirsLockedMarker(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const oldUID, newUID = 1000, 2000
	for _, c := range []struct {
		why  string
		gid  int
		want uint32
	}{
		{"closed for this UID", newUID, oldUID},
		{"closed for another UID", oldUID, newUID},
	} {
		base, dir, _ := stateTree(t, oldUID)
		if err := os.Chown(dir, 0, c.gid); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
		if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err != nil {
			t.Fatalf("%s: %v", c.why, err)
		}
		if u, _, _ := ownerOf(t, filepath.Join(dir, "secret")); u != c.want {
			t.Errorf("%s: secret owned by %d; want %d", c.why, u, c.want)
		}
		if u, g, m := ownerOf(t, dir); u != newUID || g != newUID || m.Perm() != 0o755 {
			t.Errorf("%s: directory %d:%d %v after start; want %d:%d 0755", c.why, u, g, m.Perm(), newUID, newUID)
		}
	}
}

// The walk takes over only what is the service's: files of the
// directory's previous owner, of the new UID, or of a pool UID. A file
// of root's hard-linked in, or a login user's file renamed in, is left
// as it is (the start goes on); a directory of another user is still
// descended into, and the pool files in it re-owned.
func TestEnsureServiceDirsReownTakesOnlyServiceFiles(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const oldUID, newUID, stranger = 1000, 2000, 3000
	base, dir, outside := stateTree(t, oldUID)
	if err := os.Link(outside, filepath.Join(dir, "sub", "stolen")); err != nil {
		t.Fatal(err)
	}
	theirs := filepath.Join(dir, "theirs")
	if err := os.WriteFile(theirs, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	foreignDir := filepath.Join(dir, "foreign")
	if err := os.Mkdir(foreignDir, 0o755); err != nil {
		t.Fatal(err)
	}
	inForeign := filepath.Join(foreignDir, "mine")
	if err := os.WriteFile(inForeign, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for p, u := range map[string]int{theirs: stranger, foreignDir: stranger, inForeign: oldUID} {
		if err := os.Chown(p, u, u); err != nil {
			t.Fatal(err)
		}
	}
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]uint32{outside: 0, theirs: stranger, foreignDir: stranger, inForeign: newUID, filepath.Join(dir, "secret"): newUID} {
		if u, _, _ := ownerOf(t, p); u != want {
			t.Errorf("%s owned by %d; want %d", p, u, want)
		}
	}
}

// After an interrupted walk the directory is root:root, the previous
// owner unknown: multi-linked files of pool UIDs (rsync --link-dest,
// git objects) are re-owned, not refused, so the service is not
// locked out of every later start.
func TestEnsureServiceDirsUnknownPrevTakesPoolHardlinks(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const oldUID, newUID = 1000, 2000
	base, dir, _ := stateTree(t, oldUID)
	if err := os.Link(filepath.Join(dir, "secret"), filepath.Join(dir, "sub", "again")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err != nil {
		t.Fatal(err)
	}
	if u, _, _ := ownerOf(t, filepath.Join(dir, "secret")); u != newUID {
		t.Errorf("multi-linked pool file owned by %d; want %d", u, newUID)
	}
}

// The group does not decide: a service that chgrps its directory does
// not force a walk at every start, and gets its group back.
func TestEnsureServiceDirsChgrpDoesNotForceWalk(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const oldUID, newUID = 1000, 2000
	base, dir, _ := stateTree(t, oldUID)
	if err := os.Chown(dir, newUID, 3000); err != nil {
		t.Fatal(err)
	}
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err != nil {
		t.Fatal(err)
	}
	if u, _, _ := ownerOf(t, filepath.Join(dir, "secret")); u != oldUID {
		t.Errorf("a chgrp of the top forced a walk (secret now %d)", u)
	}
	if u, g, _ := ownerOf(t, dir); u != newUID || g != newUID {
		t.Errorf("directory %d:%d; want %d:%d", u, g, newUID, newUID)
	}
}

// A directory of more than reownBatch entries is re-owned whole; a tree
// deeper than maxReownDepth fails the start instead of running PID 1
// out of descriptors, and one within it does not.
func TestEnsureServiceDirsReownBatchesAndDepth(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const oldUID, newUID = 1000, 2000
	base, dir, _ := stateTree(t, oldUID)
	many := filepath.Join(dir, "many")
	if err := os.Mkdir(many, 0o755); err != nil {
		t.Fatal(err)
	}
	n := reownBatch + 10
	for i := 0; i < n; i++ {
		p := filepath.Join(many, fmt.Sprint(i))
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(p, oldUID, oldUID); err != nil {
			t.Fatal(err)
		}
	}
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err != nil {
		t.Fatal(err)
	}
	left := 0
	for i := 0; i < n; i++ {
		if u, _, _ := ownerOf(t, filepath.Join(many, fmt.Sprint(i))); u != newUID {
			left++
		}
	}
	if left != 0 {
		t.Errorf("%d of %d files in a large directory not re-owned", left, n)
	}
	for _, c := range []struct {
		depth int
		fail  bool
	}{{maxReownDepth - 2, false}, {maxReownDepth + 5, true}} {
		base, dir, _ := stateTree(t, oldUID)
		deep := dir
		for i := 0; i < c.depth; i++ {
			deep = filepath.Join(deep, "d")
		}
		if err := os.MkdirAll(deep, 0o755); err != nil {
			t.Fatal(err)
		}
		d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
		err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool)
		if c.fail != (err != nil) {
			t.Errorf("depth %d: err = %v; want failure %v", c.depth, err, c.fail)
		}
		if c.fail && err != nil && !strings.Contains(err.Error(), "levels deep") {
			t.Errorf("depth %d: unclear error %v", c.depth, err)
		}
	}
}

// Fail-closed: an entry that cannot be re-owned (a read-only mount in
// the tree) fails the start, and leaves the directory closed and
// unmarked, so the next start walks it all again.
func TestEnsureServiceDirsReownFailureFailsStart(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const oldUID, newUID = 1000, 2000
	base, dir, _ := stateTree(t, oldUID)
	ro := filepath.Join(dir, "ro")
	if err := os.Mkdir(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mount("tmpfs", ro, "tmpfs", 0, "mode=0755"); err != nil {
		t.Skipf("tmpfs mount: %v", err)
	}
	defer syscall.Unmount(ro, syscall.MNT_DETACH)
	if err := os.WriteFile(filepath.Join(ro, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(filepath.Join(ro, "f"), oldUID, oldUID); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mount("", ro, "", syscall.MS_REMOUNT|syscall.MS_RDONLY, ""); err != nil {
		t.Skipf("remount ro: %v", err)
	}
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err == nil {
		t.Fatal("start went on with a tree it could not re-own")
	}
	// Closed during the walk and left so: root:root 0700, not the stop
	// marker, and the old UID cannot enter.
	if u, g, m := ownerOf(t, dir); u != 0 || g != 0 || m.Perm() != 0o700 {
		t.Errorf("directory %d:%d %v after a failed walk; want 0:0 0700", u, g, m.Perm())
	}
	if err := asUID(oldUID, "ls", dir); err == nil {
		t.Error("the old UID can still enter the directory after a failed walk")
	}
	// The next start, the obstacle gone, walks the whole tree again.
	if err := syscall.Unmount(ro, syscall.MNT_DETACH); err != nil {
		t.Fatal(err)
	}
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"secret", "sub/deeper/secret", "sub/link"} {
		if u, _, _ := ownerOf(t, filepath.Join(dir, f)); u != newUID {
			t.Errorf("after the retry %s owned by %d; want %d", f, u, newUID)
		}
	}
	if u, _, m := ownerOf(t, dir); u != newUID || m.Perm() != 0o755 {
		t.Errorf("directory %d %v after the retry; want %d 0755", u, m.Perm(), newUID)
	}
}

// An ACL entry naming the old UID would keep granting it access after
// the re-own: dropped, as systemd's chown_one does.
func TestEnsureServiceDirsReownDropsACL(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	setfacl, err := exec.LookPath("setfacl")
	if err != nil {
		t.Skip("no setfacl")
	}
	const oldUID, newUID = 1000, 2000
	base, dir, _ := stateTree(t, oldUID)
	secret := filepath.Join(dir, "secret")
	if out, err := exec.Command(setfacl, "-m", "u:3000:r", secret).CombinedOutput(); err != nil {
		t.Skipf("setfacl: %v %s", err, out)
	}
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err != nil {
		t.Fatal(err)
	}
	if _, err := syscall.Getxattr(secret, "system.posix_acl_access", make([]byte, 256)); err != syscall.ENODATA {
		t.Errorf("ACL still on %s after re-own (getxattr err %v)", secret, err)
	}
}

// The stop-time lock-down: a dynamic service X ran as U1 and left a
// 0600 secret; the pool gives U1 to service Y while X is stopped. Y
// must not read X's secret (before: it could, the directory was U1's
// 0755); X started again as U2 reads and writes its own files (before:
// it could not, they were U1's).
func TestDynamicServiceDirsTwoUIDs(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const u1, u2 = 1000, 2000
	root := t.TempDir()
	for _, p := range []string{filepath.Dir(root), root} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	base := filepath.Join(root, "lib")
	d := ServiceDir{Path: filepath.Join(base, "x"), Base: base, Mode: 0o755, Kind: "state"}
	secret := filepath.Join(d.Path, "secret")
	// X starts as U1 and writes its secret.
	if err := ensureServiceDirs([]ServiceDir{d}, u1, u1, testPool); err != nil {
		t.Fatal(err)
	}
	if err := asUID(u1, "sh", "-c", "echo s3cret > "+secret+" && chmod 600 "+secret); err != nil {
		t.Fatalf("X as %d writing its secret: %v", u1, err)
	}
	// X stops.
	if err := LockDynamicServiceDir(d, u1, u1); err != nil {
		t.Fatal(err)
	}
	// Y holds U1 now.
	if err := asUID(u1, "cat", secret); err == nil {
		t.Errorf("a stranger holding the recycled UID %d read the stopped service's secret", u1)
	}
	// X starts again as U2.
	if err := ensureServiceDirs([]ServiceDir{d}, u2, u2, testPool); err != nil {
		t.Fatal(err)
	}
	if err := asUID(u2, "sh", "-c", "cat "+secret+" && echo more >> "+secret); err != nil {
		t.Errorf("X as %d cannot read/write its own secret: %v", u2, err)
	}
	if err := asUID(u1, "cat", secret); err == nil {
		t.Errorf("old UID %d still reads the secret while X runs as %d", u1, u2)
	}
}

// asUID runs a command as uid:uid (no supplementary groups).
func asUID(uid uint32, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid}}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}

// The marker is given only to a directory the stopping UID still owns:
// one owned by anyone else becomes root:root, and the next start under
// that UID walks it rather than trust contents nobody vouched for.
func TestLockDynamicServiceDirMarkerOnlyForOwnTree(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	for _, c := range []struct {
		why     string
		owner   int
		wantGID uint32
	}{
		{"still the service's", 1000, 1000},
		{"owned by another UID", 3000, 0},
		{"already closed for this UID", -1, 1000},
	} {
		owner := c.owner
		if owner < 0 {
			owner = 3000
		}
		base, dir, _ := stateTree(t, owner)
		if c.owner < 0 {
			if err := os.Chown(dir, 0, 1000); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
		if err := LockDynamicServiceDir(d, 1000, 1000); err != nil {
			t.Fatal(err)
		}
		if u, g, m := ownerOf(t, dir); u != 0 || g != c.wantGID || m.Perm() != 0o700 {
			t.Errorf("%s: %d:%d %v after stop; want 0:%d 0700", c.why, u, g, m.Perm(), c.wantGID)
		}
	}
	// A configuration directory is the admin's: left alone.
	base, dir, _ := stateTree(t, 1000)
	if err := LockDynamicServiceDir(ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "configuration"}, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	if u, _, m := ownerOf(t, dir); u != 1000 || m.Perm() != 0o755 {
		t.Errorf("configuration directory closed at stop: %d %v", u, m.Perm())
	}
}

// The lock-down goes through descriptors, never the path: with the leaf
// of a nested directory (foo/bar) swapped for a symlink, or replaced by
// a plain file, the stop refuses and changes nothing.
func TestLockDynamicServiceDirSwappedLeaf(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	root := t.TempDir()
	base := filepath.Join(root, "lib")
	victim := filepath.Join(root, "victim")
	for _, p := range []string{filepath.Join(base, "foo"), victim} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{filepath.Join(base, "foo"), victim} {
		if err := os.Chown(p, 1000, 1000); err != nil {
			t.Fatal(err)
		}
	}
	bar := filepath.Join(base, "foo", "bar")
	if err := os.Symlink(victim, bar); err != nil {
		t.Fatal(err)
	}
	d := ServiceDir{Path: bar, Base: base, Mode: 0o755, Kind: "state"}
	if err := LockDynamicServiceDir(d, 1000, 1000); err == nil {
		t.Error("lock-down went through a symlinked leaf")
	}
	if u, g, m := ownerOf(t, victim); u != 1000 || g != 1000 || m.Perm() != 0o755 {
		t.Errorf("symlink target %d:%d %v after the stop; want 1000:1000 0755 untouched", u, g, m.Perm())
	}
	if err := os.Remove(bar); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bar, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(bar, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	if err := LockDynamicServiceDir(d, 1000, 1000); err == nil {
		t.Error("lock-down went through a plain file in the directory's place")
	}
	if u, _, m := ownerOf(t, bar); u != 1000 || m.Perm() != 0o644 {
		t.Errorf("plain file %d %v after the stop; want 1000 0644 untouched", u, m.Perm())
	}
}

// roObstacle mounts a read-only tmpfs holding a file of owner in dir,
// so a walk over dir fails there; the returned func removes it.
func roObstacle(t *testing.T, dir string, owner int) func() {
	t.Helper()
	ro := filepath.Join(dir, "ro")
	if err := os.Mkdir(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mount("tmpfs", ro, "tmpfs", 0, "mode=0755"); err != nil {
		t.Skipf("tmpfs mount: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ro, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(filepath.Join(ro, "f"), owner, owner); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mount("", ro, "", syscall.MS_REMOUNT|syscall.MS_RDONLY, ""); err != nil {
		t.Skipf("remount ro: %v", err)
	}
	return func() {
		if err := syscall.Unmount(ro, syscall.MNT_DETACH); err != nil {
			t.Fatal(err)
		}
	}
}

// A static run-as service (uid 70, outside the pool) turned dynamic:
// its first walk is interrupted. The next start must resume with uid
// 70 as the previous owner, or 70's files stay 70's and the service
// can never read its data. With the attribute recorded the directory
// is closed during the walk; where the file system refuses it, the
// directory keeps owner 70 until the walk ends. Either way the second
// start completes the re-own.
func TestEnsureServiceDirsResumesNonPoolPrev(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const static, newUID = 70, 2000
	for _, c := range []struct {
		why     string
		xattr   string
		wantTop uint32 // owner after the interrupted walk
	}{
		{"attribute recorded", "user.slinit.reown-prev", 0},
		{"attribute refused", "trusted.slinit.reown-prev", static},
	} {
		saved := reownPrevXattr
		reownPrevXattr = c.xattr
		base, dir, _ := stateTree(t, static)
		unmount := roObstacle(t, dir, static)
		d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
		if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err == nil {
			t.Fatalf("%s: walk over a read-only mount succeeded", c.why)
		}
		if u, _, _ := ownerOf(t, dir); u != c.wantTop {
			t.Errorf("%s: directory owned by %d after the interrupted walk; want %d", c.why, u, c.wantTop)
		}
		unmount()
		// A file of the old owner the interrupted walk had not reached
		// yet (readdir order decides which; this one surely not).
		late := filepath.Join(dir, "sub", "late")
		if err := os.WriteFile(late, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(late, static, static); err != nil {
			t.Fatal(err)
		}
		if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err != nil {
			t.Fatalf("%s: second start: %v", c.why, err)
		}
		for _, f := range []string{"secret", "sub/deeper/secret", "sub/late"} {
			if u, _, _ := ownerOf(t, filepath.Join(dir, f)); u != newUID {
				t.Errorf("%s: %s owned by %d after the resumed walk; want %d", c.why, f, u, newUID)
			}
		}
		if _, err := syscall.Getxattr(dir, c.xattr, make([]byte, 16)); err == nil {
			t.Errorf("%s: %s left on the directory after the walk", c.why, c.xattr)
		}
		reownPrevXattr = saved
	}
}

// Root is never a pool UID, whatever the range says.
func TestUIDRangeNeverRoot(t *testing.T) {
	if (UIDRange{Min: 0, Max: 10}).has(0) {
		t.Error("UID 0 counted as a pool UID")
	}
}
