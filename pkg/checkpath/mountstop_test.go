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
	// A root of the test's own: outside it, / and /tmp belong to the
	// host's root, nobody here, and safepath refuses the step from them.
	jail := t.TempDir()
	os.Mkdir(filepath.Join(jail, "proc"), 0o755)
	if err := unix.Mount("/proc", filepath.Join(jail, "proc"), "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		t.Fatalf("bind /proc: %v", err)
	}
	if err := unix.Chroot(jail); err != nil {
		t.Fatalf("chroot: %v", err)
	}
	os.Chdir("/")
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
