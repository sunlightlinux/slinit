package checkpath

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nstest"
	"golang.org/x/sys/unix"
)

// TestTruncateDirStopsAtMounts: -D emptied the directory with
// os.Root.RemoveAll, which goes into a file system mounted below it and
// empties that too. systemd's rm_rf, and slinit-tmpfiles, stop at a
// mount point.
func TestTruncateDirStopsAtMounts(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("mounts only inside a namespace of the test's own")
	}
	enterJail(t)
	os.Mkdir("/data", 0o755)
	os.WriteFile("/data/precious", []byte("x"), 0o644)
	os.MkdirAll("/top/sub/mnt", 0o755)
	os.WriteFile("/top/sub/junk", []byte("x"), 0o644)
	if err := unix.Mount("/data", "/top/sub/mnt", "", unix.MS_BIND, ""); err != nil {
		t.Fatalf("bind mount: %v", err)
	}
	_, err := Apply(Spec{Path: "/top", Type: TypeDir, Truncate: true, Owner: Owner{-1, -1}})
	unix.Unmount("/top/sub/mnt", unix.MNT_DETACH)
	if _, serr := os.Stat("/data/precious"); serr != nil {
		t.Errorf("-D went into the mount below the directory: %v (Apply: %v)", serr, err)
	}
	if _, serr := os.Lstat("/top/sub/junk"); !os.IsNotExist(serr) {
		t.Errorf("-D left what was beside the mount: %v (Apply: %v)", serr, err)
	}
}

// TestChownChmodNoWiderWindow: with owner and mode both to change, the
// chown came first, so a 0660 0:1 file made -m 0600 -o 2:2 was 0660 2:2
// until the chmod and group 2 could open it and keep the descriptor.
// systemd-tmpfiles narrows the mode to the bits the old and the new
// share before the chown.
func TestChownChmodNoWiderWindow(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("chroots, only inside a namespace of the test's own")
	}
	enterJail(t)
	os.WriteFile("/secret", nil, 0o660)
	unix.Chmod("/secret", 0o660)
	if err := unix.Chown("/secret", 0, 1); err != nil {
		t.Fatal(err)
	}
	var during uint32
	afterChownHook = func() {
		var st unix.Stat_t
		unix.Stat("/secret", &st)
		during = st.Mode & 0o7777
	}
	defer func() { afterChownHook = nil }()
	if _, err := Apply(Spec{Path: "/secret", Type: TypeFile, Mode: 0o600, Owner: Owner{2, 2}}); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	unix.Stat("/secret", &st)
	if st.Mode&0o7777 != 0o600 || st.Uid != 2 || st.Gid != 2 {
		t.Errorf("ended %o %d:%d, want 600 2:2", st.Mode&0o7777, st.Uid, st.Gid)
	}
	if during == 0 {
		t.Fatal("the chown hook did not run")
	}
	if during&^(0o600&0o660) != 0 {
		t.Errorf("mode %o right after the chown to 2:2, want no more than %o", during, 0o600&0o660)
	}
}

// enterJail chroots the namespace's test process into a directory of its
// own, with /proc bound in: outside it, / and /tmp belong to the host's
// root, nobody here, and safepath refuses the step from them.
func enterJail(t *testing.T) {
	t.Helper()
	jail := t.TempDir()
	os.Mkdir(filepath.Join(jail, "proc"), 0o755)
	if err := unix.Mount("/proc", filepath.Join(jail, "proc"), "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		t.Fatalf("bind /proc: %v", err)
	}
	if err := unix.Chroot(jail); err != nil {
		t.Fatalf("chroot: %v", err)
	}
	os.Chdir("/")
}

// TestOwnerAndModeWithoutProc: in a chroot without /proc (an image
// build, a package script) -m and -o failed, as they went through
// /proc/self/fd/N; they now go to the descriptor itself.
func TestOwnerAndModeWithoutProc(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("chroots, only inside a namespace of the test's own")
	}
	if err := unix.Chroot(t.TempDir()); err != nil {
		t.Fatalf("chroot: %v", err)
	}
	os.Chdir("/")
	if _, err := Apply(Spec{Path: "/d", Type: TypeDir, Mode: 0o1777, Owner: Owner{5, 5}}); err != nil {
		t.Errorf("Apply: %v", err)
	}
	var st unix.Stat_t
	unix.Stat("/d", &st)
	if st.Mode&0o7777 != 0o1777 || st.Uid != 5 || st.Gid != 5 {
		t.Errorf("ended %o %d:%d, want 1777 5:5", st.Mode&0o7777, st.Uid, st.Gid)
	}
}
