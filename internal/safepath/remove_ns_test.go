package safepath

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nstest"
	"golang.org/x/sys/unix"
)

// TestRemoveAllAtRechecksAfterOpen: a directory that becomes a mount
// point between the stat that found it and its open (a mount made in
// that window) is left with what is in it: removeChildren checks the
// directory it opened again.
func TestRemoveAllAtRechecksAfterOpen(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("mounts only inside a namespace of the test's own")
	}
	root := t.TempDir()
	data := filepath.Join(root, "data")
	os.Mkdir(data, 0o755)
	os.WriteFile(filepath.Join(data, "precious"), nil, 0o644)
	sub := filepath.Join(root, "tree", "sub")
	os.MkdirAll(sub, 0o755)
	mounted := false
	beforeDescendHook = func(name string) {
		if name == "sub" && !mounted {
			if err := unix.Mount(data, sub, "", unix.MS_BIND, ""); err != nil {
				t.Errorf("bind mount: %v", err)
			}
			mounted = true
		}
	}
	defer func() { beforeDescendHook = nil }()
	dfd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(dfd)
	RemoveAllAt(dfd, "tree") // the mount keeps "tree" from going: an error
	unix.Unmount(sub, unix.MNT_DETACH)
	if !mounted {
		t.Fatal("the hook did not run")
	}
	if _, err := os.Stat(filepath.Join(data, "precious")); err != nil {
		t.Errorf("the walk went into a mount made after its stat: %v", err)
	}
}
