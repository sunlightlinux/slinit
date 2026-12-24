package main

import (
	"os"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/nstest"
)

// Where the new sysfs cannot be moved to /sys (here / is shared), the old
// /sys stays: it was detached first, and the service had none.
func TestOwnSysMoveRefused(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	runtime.LockOSThread() // for good: the thread ends with the test
	if err := unix.Unshare(unix.CLONE_NEWNET | unix.CLONE_NEWNS); err != nil {
		t.Skipf("unshare: %v", err)
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_SLAVE, ""); err != nil {
		t.Fatal(err)
	}
	// One that can be detached, unlike a user namespace's inherited /sys.
	if err := unix.Mount("tmpfs", "/sys", "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("/sys/old", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("sysfs", "/mnt", "sysfs", 0, ""); err != nil {
		t.Skipf("no sysfs may be mounted here: %v", err)
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_SHARED, ""); err != nil {
		t.Fatal(err)
	}
	if err := remountSysForNetns("test"); err == nil {
		t.Error("the move out of a shared mount was not refused")
	}
	if _, err := os.Stat("/sys/old"); err != nil {
		t.Errorf("the old /sys is gone: %v", err)
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_SLAVE, ""); err != nil {
		t.Fatal(err)
	}
	if err := remountSysForNetns("test"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("/sys/class/net/lo"); err != nil {
		t.Errorf("no new sysfs: %v", err)
	}
	if data, err := readMountinfo(); err != nil {
		t.Error(err)
	} else {
		for _, m := range parseMountTable(data) {
			if m.point == "/sys" && m.fstype == "tmpfs" {
				t.Error("the old /sys was not detached")
			}
		}
	}
}
