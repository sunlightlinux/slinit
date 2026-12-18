package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// A C line whose target lies below its source copies the source once, not
// the copy into itself again and again.
func TestCopyBelowItsSource(t *testing.T) {
	// Should that come back, it ends at few descriptors and not at a full
	// disk.
	var old unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &old); err != nil {
		t.Fatal(err)
	}
	low := old
	low.Cur = min(old.Cur, 128)
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &low); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Setrlimit(unix.RLIMIT_NOFILE, &old) })

	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"copy", "sub/copy"} {
		dst := filepath.Join(src, name)
		e := entry{kind: "C", plus: true, path: dst, arg: src, uid: -1, gid: -1, keepMode: true}
		for range 2 { // at every boot
			if err := apply(e); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if _, err := os.Stat(filepath.Join(dst, "file")); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if _, err := os.Lstat(filepath.Join(dst, name)); !os.IsNotExist(err) {
				t.Errorf("%s was copied into itself: %v", name, err)
			}
		}
		if err := os.RemoveAll(dst); err != nil {
			t.Fatal(err)
		}
	}
}
