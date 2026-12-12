package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nstest"
	"golang.org/x/sys/unix"
)

// TestBareRemoveStopsAtMounts: the bare slinit-tmpfiles applies R and
// D's wipe itself, and did so with os.Root.RemoveAll, which goes into a
// file system mounted below the directory and empties it. systemd's
// rm_rf stops at a mount point (rm_rf_inner_child: "Stop at mount
// points"), as this tool's --remove pass already does. A bind mount of
// a data directory below an R or D path (a container's volume below
// /var/lib/containers/storage/tmp, which podman's tmpfiles.d wipes with
// D!) lost its contents at boot.
func TestBareRemoveStopsAtMounts(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("mounts only inside a namespace of the test's own")
	}
	enterJail(t)
	for i, kind := range []string{"R", "D"} {
		root := filepath.Join("/", strconv.Itoa(i))
		os.Mkdir(root, 0o755)
		data := filepath.Join(root, "data")
		os.Mkdir(data, 0o755)
		os.WriteFile(filepath.Join(data, "precious"), []byte("x"), 0o644)
		top := filepath.Join(root, "top")
		mnt := filepath.Join(top, "sub", "mnt")
		os.MkdirAll(mnt, 0o755)
		os.WriteFile(filepath.Join(top, "sub", "junk"), []byte("x"), 0o644)
		if err := unix.Mount(data, mnt, "", unix.MS_BIND, ""); err != nil {
			t.Fatalf("bind mount: %v", err)
		}
		e := entry{kind: kind, path: top, mode: 0o755, uid: -1, gid: -1}
		err := apply(e)
		unix.Unmount(mnt, unix.MNT_DETACH)
		if _, serr := os.Stat(filepath.Join(data, "precious")); serr != nil {
			t.Errorf("%s %s went into the mount below it: %v (apply: %v)", kind, top, serr, err)
		}
		if _, serr := os.Lstat(filepath.Join(top, "sub", "junk")); !os.IsNotExist(serr) {
			t.Errorf("%s %s left junk beside the mount: %v (apply: %v)", kind, top, serr, err)
		}
	}
}

// enterJail chroots the namespace's test process into a directory of its
// own, with /proc bound in: outside it, / and /tmp belong to the host's
// root, nobody here, and safepath refuses the step from them. Only in
// the re-run inside a user and mount namespace.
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
	os.Mkdir("/tmp", 0o1777)
	t.Setenv("TMPDIR", "/tmp")
}
