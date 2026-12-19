package switchroot

import (
	"os"
	"path/filepath"
	"testing"
)

// openat2 answers EAGAIN to a path with ".." while anything on the machine
// renames or mounts. That is no reason to refuse the new root: its
// /sbin/init is often a link such as ../lib/systemd/systemd.
func TestCheckInitWhileSomethingRenames(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	for _, d := range []string{"sbin", "lib"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "lib/init"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../lib/init", filepath.Join(root, "sbin/init")); err != nil {
		t.Fatal(err)
	}
	a, b := filepath.Join(other, "a"), filepath.Join(other, "b")
	if err := os.WriteFile(a, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				os.Rename(a, b)
				os.Rename(b, a)
			}
		}
	}()
	defer func() { close(stop); <-done }()
	for range 20000 {
		if err := checkInit(root, "/sbin/init"); err != nil {
			t.Fatal(err)
		}
	}
}
