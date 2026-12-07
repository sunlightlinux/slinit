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
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, true); err != nil {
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
		why     string
		kind    string
		dynamic bool
		top     int // owner set on the top directory first; -1 keeps oldUID
		want    uint32
	}{
		{"static run-as", "state", false, -1, oldUID},
		{"configuration directory", "configuration", true, -1, oldUID},
		{"top already this UID's", "state", true, newUID, oldUID},
		{"cache", "cache", true, -1, newUID},
		{"logs", "logs", true, -1, newUID},
		{"runtime", "runtime", true, -1, newUID},
	} {
		base, dir, _ := stateTree(t, oldUID)
		if c.top >= 0 {
			if err := os.Chown(dir, c.top, c.top); err != nil {
				t.Fatal(err)
			}
		}
		d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: c.kind}
		if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, c.dynamic); err != nil {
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
		if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, true); err != nil {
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

// A file hard-linked into the tree that the directory's previous owner
// did not own is someone else's inode: the start fails, the inode keeps
// its owner, and the directory keeps the old one, so the next start
// walks again.
func TestEnsureServiceDirsRefusesForeignHardlink(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const oldUID, newUID = 1000, 2000
	base, dir, outside := stateTree(t, oldUID)
	if err := os.Link(outside, filepath.Join(dir, "sub", "stolen")); err != nil {
		t.Fatal(err)
	}
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, true)
	if err == nil || !strings.Contains(err.Error(), "links") {
		t.Fatalf("err = %v; want a refusal of the hard link", err)
	}
	if u, _, _ := ownerOf(t, outside); u != 0 {
		t.Errorf("hard-linked root file re-owned to %d", u)
	}
	if u, _, _ := ownerOf(t, dir); u != oldUID {
		t.Errorf("directory re-owned to %d after a failed walk; want %d kept", u, oldUID)
	}
	// The service's own file with two links is its own: re-owned.
	base, dir, _ = stateTree(t, oldUID)
	if err := os.Link(filepath.Join(dir, "secret"), filepath.Join(dir, "sub", "again")); err != nil {
		t.Fatal(err)
	}
	d = ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, true); err != nil {
		t.Fatal(err)
	}
	if u, _, _ := ownerOf(t, filepath.Join(dir, "secret")); u != newUID {
		t.Errorf("service's own multi-linked file owned by %d; want %d", u, newUID)
	}
}

// Fail-closed: an entry that cannot be re-owned (a read-only mount in
// the tree) fails the start and leaves the directory with its old
// owner.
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
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, true); err == nil {
		t.Fatal("start went on with a tree it could not re-own")
	}
	if u, _, _ := ownerOf(t, dir); u != oldUID {
		t.Errorf("directory re-owned to %d after a failed walk; want %d kept", u, oldUID)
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
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, true); err != nil {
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
	if err := ensureServiceDirs([]ServiceDir{d}, u1, u1, true); err != nil {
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
	if err := ensureServiceDirs([]ServiceDir{d}, u2, u2, true); err != nil {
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
