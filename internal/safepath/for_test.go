package safepath

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// A user's absolute link in that user's directory: refused for root's
// rule (self 0), followed for a caller running as that user (a user
// instance), which gains nothing by following its own user's links.
func TestOpenFileForSelf(t *testing.T) {
	skipIfRoot(t)
	base, target := t.TempDir(), t.TempDir()
	if err := os.Symlink(target, filepath.Join(base, "sub")); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(base, "sub", "f")
	if fd, err := OpenFileFor(p, unix.O_WRONLY|unix.O_CREAT, 0o600, 0); err == nil {
		unix.Close(fd)
		t.Fatal("self 0 followed a user's absolute link")
	}
	if _, err := os.Lstat(filepath.Join(target, "f")); err == nil {
		t.Fatal("created through the refused link")
	}
	fd, err := OpenFileFor(p, unix.O_WRONLY|unix.O_CREAT, 0o600, uint32(os.Geteuid()))
	if err != nil {
		t.Fatalf("self euid refused its own link: %v", err)
	}
	unix.Close(fd)
}

func TestOpenFileForLeafLink(t *testing.T) {
	base := t.TempDir()
	os.WriteFile(filepath.Join(base, "real"), nil, 0o600)
	os.Symlink("real", filepath.Join(base, "leaf"))
	if fd, err := OpenFileFor(filepath.Join(base, "leaf"), unix.O_RDONLY, 0, uint32(os.Geteuid())); err == nil {
		unix.Close(fd)
		t.Fatal("followed a leaf link")
	}
}

func TestMkdirAllFor(t *testing.T) {
	skipIfRoot(t)
	base, target := t.TempDir(), t.TempDir()
	if err := MkdirAllFor(filepath.Join(base, "a", "b"), 0o755, 0); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(base, "a", "b")); err != nil || !fi.IsDir() {
		t.Fatalf("not made: %v", err)
	}
	os.Symlink(target, filepath.Join(base, "l"))
	if err := MkdirAllFor(filepath.Join(base, "l", "x"), 0o755, 0); err == nil {
		t.Fatal("made a directory through a user's link")
	}
	if _, err := os.Lstat(filepath.Join(target, "x")); err == nil {
		t.Fatal("directory made in the link's target")
	}
}

// A file with a second hard link in a user's directory is refused when
// fs.protected_hardlinks is off, and opened when it is on.
func TestOpenFileForHardlink(t *testing.T) {
	skipIfRoot(t)
	old := HardlinksProtected
	defer func() { HardlinksProtected = old }()
	base := t.TempDir()
	f := filepath.Join(base, "out.log")
	os.WriteFile(f, nil, 0o600)
	os.Link(f, filepath.Join(base, "other"))
	HardlinksProtected = func() bool { return false }
	if fd, err := OpenFileFor(f, unix.O_WRONLY|unix.O_APPEND, 0, 0); err == nil {
		unix.Close(fd)
		t.Error("opened a hard-linked file in a user's directory with protected_hardlinks off")
	}
	HardlinksProtected = func() bool { return true }
	fd, err := OpenFileFor(f, unix.O_WRONLY|unix.O_APPEND, 0, 0)
	if err != nil {
		t.Fatalf("protected_hardlinks on: %v", err)
	}
	unix.Close(fd)
}

// With fs.protected_hardlinks off, a hard-linked file is refused in any
// directory a user other than root (or self) can write: their own, or
// one root owns that is group- or other-writable (root:foo 0770, a
// sticky 1777 like /tmp). In one only root can write (0755), an
// administrator's own hard link opens. self = the test's euid stands
// for root, so the test user's directories stand for root's.
func TestOpenFileForHardlinkWritableDir(t *testing.T) {
	old := HardlinksProtected
	defer func() { HardlinksProtected = old }()
	HardlinksProtected = func() bool { return false }
	self := uint32(os.Geteuid())
	for _, c := range []struct {
		mode os.FileMode
		ok   bool
	}{{0o755, true}, {0o770, false}, {0o775, false}, {0o757, false}, {os.ModeSticky | 0o777, false}} {
		dir := filepath.Join(t.TempDir(), "d")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(dir, "out.log")
		os.WriteFile(f, nil, 0o600)
		if err := os.Link(f, filepath.Join(t.TempDir(), "other")); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, c.mode); err != nil {
			t.Fatal(err)
		}
		fd, err := OpenFileFor(f, unix.O_WRONLY|unix.O_APPEND, 0, self)
		if err == nil {
			unix.Close(fd)
		}
		if (err == nil) != c.ok {
			t.Errorf("directory mode %v: err = %v, want ok = %v", c.mode, err, c.ok)
		}
	}
}
