package process

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// What is mounted below a service directory is not the service's: a
// disk left mounted in /run/foo was emptied when foo stopped, and by
// `slinitctl clean`. It is left, and the rest of the directory goes.
func TestRemoveServiceDirLeavesAMount(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	root := t.TempDir()
	data := filepath.Join(root, "data")
	dir := filepath.Join(root, "run", "foo")
	mnt := filepath.Join(dir, "sub", "mnt")
	for _, p := range []string{data, mnt, filepath.Join(dir, "gone")} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	precious := filepath.Join(data, "precious")
	if err := os.WriteFile(precious, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(data, mnt, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	d := ServiceDir{Path: dir, Base: filepath.Join(root, "run")}
	err := RemoveServiceDir(d)
	if err == nil || !strings.Contains(err.Error(), `"mnt" below it is a mount point`) {
		t.Errorf("RemoveServiceDir = %v, want an error that names the mount point", err)
	}
	if _, err := os.Stat(precious); err != nil {
		t.Errorf("what was mounted in the directory was removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "gone")); !os.IsNotExist(err) {
		t.Errorf("the rest of the directory is still there: %v", err)
	}
	if err := unix.Unmount(mnt, 0); err != nil {
		t.Fatal(err)
	}
	if err := RemoveServiceDir(d); err != nil {
		t.Errorf("once unmounted: %v", err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("the directory is still there: %v", err)
	}
}
