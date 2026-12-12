package safepath

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// RemoveAllAt removes a tree and a symlink in it, never what the link
// names; RemoveContentsAt leaves the directory itself. (Stopping at a
// mount point needs a mount namespace: TestBareRemoveStopsAtMounts in
// slinit-tmpfiles and TestTruncateDirStopsAtMounts in checkpath.)
func TestRemoveAllAtDoesNotFollowLinks(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "outside")
	os.Mkdir(outside, 0o755)
	os.WriteFile(filepath.Join(outside, "keep"), nil, 0o644)
	for _, contents := range []bool{false, true} {
		tree := filepath.Join(root, "tree")
		os.MkdirAll(filepath.Join(tree, "a", "b"), 0o755)
		os.WriteFile(filepath.Join(tree, "a", "b", "f"), nil, 0o644)
		os.Symlink(outside, filepath.Join(tree, "a", "link"))
		dfd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if contents {
			err = RemoveContentsAt(dfd, "tree")
		} else {
			err = RemoveAllAt(dfd, "tree")
		}
		unix.Close(dfd)
		if err != nil {
			t.Fatalf("contents=%v: %v", contents, err)
		}
		if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
			t.Errorf("contents=%v: the link's target lost its file: %v", contents, err)
		}
		ents, err := os.ReadDir(tree)
		switch {
		case contents && (err != nil || len(ents) != 0):
			t.Errorf("RemoveContentsAt: %v, %v left, want the directory there and empty", err, ents)
		case !contents && !os.IsNotExist(err):
			t.Errorf("RemoveAllAt: the tree is still there: %v", err)
		}
		os.RemoveAll(tree)
	}
}
