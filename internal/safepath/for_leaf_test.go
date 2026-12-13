package safepath

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// OpenFor returns a descriptor for a path whose last component is not
// a directory, follows a link in that place, and still refuses a file
// used as a directory.
func TestOpenForLeaf(t *testing.T) {
	dir := t.TempDir()
	self := uint32(os.Geteuid())
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("file", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	var want unix.Stat_t
	if err := unix.Stat(file, &want); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{file, filepath.Join(dir, "link"), dir + "/./file"} {
		fd, err := OpenFor(p, self)
		if err != nil {
			t.Errorf("OpenFor(%s): %v", p, err)
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil || st.Ino != want.Ino || st.Dev != want.Dev {
			t.Errorf("OpenFor(%s): not the file (%v)", p, err)
		}
		unix.Close(fd)
	}
	if fd, err := OpenFor(file+"/below", self); !errors.Is(err, unix.ENOTDIR) {
		t.Errorf("OpenFor below a file: fd %d, %v; want ENOTDIR", fd, err)
	}
	if fd, err := OpenFor(filepath.Join(dir, "missing"), self); !errors.Is(err, unix.ENOENT) {
		t.Errorf("OpenFor of a missing path: fd %d, %v; want ENOENT", fd, err)
	}
	fd, err := OpenFor(dir+"/", self)
	if err != nil {
		t.Fatalf("OpenFor of a directory with a trailing slash: %v", err)
	}
	unix.Close(fd)
	if fd, err := OpenDir(file); !errors.Is(err, unix.ENOTDIR) {
		t.Errorf("OpenDir of a file: fd %d, %v; want ENOTDIR", fd, err)
	}

	fd, err = MkdirOpenFor(filepath.Join(dir, "a", "b"), 0o755, self)
	if err != nil {
		t.Fatalf("MkdirOpenFor: %v", err)
	}
	defer unix.Close(fd)
	var got, made unix.Stat_t
	if err := unix.Fstat(fd, &got); err != nil {
		t.Fatal(err)
	}
	if err := unix.Stat(filepath.Join(dir, "a", "b"), &made); err != nil || made.Ino != got.Ino {
		t.Errorf("MkdirOpenFor returned another directory than it made: %v", err)
	}
}
