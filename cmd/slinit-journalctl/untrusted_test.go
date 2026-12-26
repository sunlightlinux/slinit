package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A link at PATH.tmp, the name the cursor went through, is not followed, and
// one at PATH is replaced.
func TestCursorFileFollowsNoLink(t *testing.T) {
	dir := t.TempDir()
	path, other := filepath.Join(dir, "cursor"), filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(other, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{path, path + ".tmp"} {
		if err := os.Symlink(other, l); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeCursorFile(path, "s=1;b=abc"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(other); string(b) != "kept" {
		t.Errorf("the file the link names now holds %q", b)
	}
	if b, _ := os.ReadFile(path); string(b) != "s=1;b=abc\n" {
		t.Errorf("the cursor file holds %q", b)
	}
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("the cursor file is no file of its own: %v %v", fi, err)
	}
}
