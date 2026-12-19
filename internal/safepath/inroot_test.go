package safepath

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// inRootCases runs fn with openat2 and with the walk that stands in for
// it on kernels without one.
func inRootCases(t *testing.T, fn func(t *testing.T)) {
	t.Run("openat2", fn)
	t.Run("walk", func(t *testing.T) {
		openat2 = func(int, string, *unix.OpenHow) (int, error) { return -1, unix.ENOSYS }
		defer func() { openat2 = unix.Openat2 }()
		fn(t)
	})
}

// readInRoot reads path inside root through OpenInRoot.
func readInRoot(t *testing.T, root, path string) (string, error) {
	t.Helper()
	fd, err := OpenInRoot(root, path, unix.O_RDONLY)
	if err != nil {
		return "", err
	}
	defer unix.Close(fd)
	b, err := os.ReadFile("/proc/self/fd/" + strconv.Itoa(fd))
	return string(b), err
}

// A tree's absolute symlinks and ".." resolve inside it, never on the
// host: an image's run/x -> /etc/secret names its own etc/secret.
func TestOpenInRootStaysInRoot(t *testing.T) {
	inRootCases(t, func(t *testing.T) {
		host := t.TempDir()
		os.WriteFile(filepath.Join(host, "secret"), []byte("host"), 0o600)
		root := t.TempDir()
		os.MkdirAll(filepath.Join(root, "run", "sub"), 0o755)
		os.MkdirAll(filepath.Join(root, host), 0o755)
		os.WriteFile(filepath.Join(root, host, "secret"), []byte("image"), 0o600)
		os.Symlink(filepath.Join(host, "secret"), filepath.Join(root, "run/abs"))
		os.Symlink("../../../../../../.."+host+"/secret", filepath.Join(root, "run/sub/rel"))
		os.Symlink(host, filepath.Join(root, "run/dir"))
		for _, p := range []string{"run/abs", "/run/sub/rel", "../../run/dir/secret", host + "/secret"} {
			got, err := readInRoot(t, root, p)
			if err != nil {
				t.Errorf("%s: %v", p, err)
			} else if got != "image" {
				t.Errorf("%s resolved outside the root: read %q", p, got)
			}
		}
		os.Remove(filepath.Join(root, host, "secret"))
		if got, err := readInRoot(t, root, "run/abs"); err == nil {
			t.Errorf("run/abs with no target in the root read %q", got)
		}
	})
}

func TestOpenInRootDirectory(t *testing.T) {
	inRootCases(t, func(t *testing.T) {
		root := t.TempDir()
		os.MkdirAll(filepath.Join(root, "var/log/j"), 0o755)
		os.WriteFile(filepath.Join(root, "var/log/f"), nil, 0o600)
		fd, err := OpenInRoot(root, "/var/log/j", unix.O_RDONLY|unix.O_DIRECTORY)
		if err != nil {
			t.Fatal(err)
		}
		unix.Close(fd)
		if fd, err := OpenInRoot(root, "/var/log/f", unix.O_RDONLY|unix.O_DIRECTORY); err == nil {
			unix.Close(fd)
			t.Error("a file opened as a directory")
		}
	})
}

// openat2 fails RESOLVE_IN_ROOT with EAGAIN when a rename or mount
// anywhere on the system raced the ".." check — the man page says to
// retry. Passing it on failed opens under nothing but load (seen in the
// full unit run). Retried, then resolved by the walk.
func TestOpenInRootRetriesEAGAIN(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "f"), []byte("x"), 0o600)
	for _, fails := range []int{1, 1000} {
		calls := 0
		openat2 = func(dfd int, p string, how *unix.OpenHow) (int, error) {
			if calls++; calls <= fails {
				return -1, unix.EAGAIN
			}
			return unix.Openat2(dfd, p, how)
		}
		got, err := readInRoot(t, root, "f")
		openat2 = unix.Openat2
		if err != nil || got != "x" {
			t.Errorf("%d EAGAINs: read %q, %v", fails, got, err)
		}
	}
}

// The walk used without openat2 gives a descriptor that a program started
// meanwhile does not inherit, as openat2's O_CLOEXEC does.
func TestWalkInRootCloseOnExec(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rfd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(rfd)
	fd, err := walkInRoot(rfd, "f", unix.O_PATH|unix.O_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if fl, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil || fl&unix.FD_CLOEXEC == 0 {
		t.Errorf("descriptor flags %#x (%v), want FD_CLOEXEC", fl, err)
	}
}

// The walk holds a descriptor per directory it is below, so how deep it
// goes is bounded: a deep path in someone else's tree, here reached
// through symlinks as well, must not use up the process's descriptors.
func TestWalkInRootDepthBounded(t *testing.T) {
	root := t.TempDir()
	dir := root
	for range inRootMaxDepth + 10 {
		dir = filepath.Join(dir, "d")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(strings.Repeat("d/", inRootMaxDepth/2), filepath.Join(root, "half")); err != nil {
		t.Fatal(err)
	}
	rfd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(rfd)
	for _, c := range []struct {
		what, path string
		want       error
	}{
		{"at the bound", strings.Repeat("d/", inRootMaxDepth), nil},
		{"past the bound", strings.Repeat("d/", inRootMaxDepth+1), unix.ENAMETOOLONG},
		{"past the bound through a symlink", "half/" + strings.Repeat("d/", inRootMaxDepth/2+1), unix.ENAMETOOLONG},
		{"long but never deep", strings.Repeat("d/../", 800) + "d", nil},
		{"longer than PATH_MAX", strings.Repeat("./", unix.PathMax/2), unix.ENAMETOOLONG},
	} {
		fd, err := walkInRoot(rfd, c.path, unix.O_PATH)
		if fd >= 0 {
			unix.Close(fd)
		}
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.what, err, c.want)
		}
	}
}
