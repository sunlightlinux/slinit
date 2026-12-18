package safepath

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/nstest"
)

// deepTree makes root/tree/d/d/... with depth levels below tree and a
// file in each, by descriptor: the path is longer than PATH_MAX.
func deepTree(t *testing.T, root string, depth int) {
	t.Helper()
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= depth; i++ {
		name := "d"
		if i == 0 {
			name = "tree"
		}
		if err := unix.Mkdirat(fd, name, 0o755); err != nil {
			t.Fatal(err)
		}
		nfd, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		unix.Close(fd)
		fd = nfd
		f, err := unix.Openat(fd, "f", unix.O_CREAT|unix.O_WRONLY|unix.O_CLOEXEC, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		unix.Close(f)
	}
	unix.Close(fd)
}

func openDir(t *testing.T, path string) int {
	t.Helper()
	fd, err := unix.Open(path, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return fd
}

// A tree was removed with one descriptor held for each of its levels,
// and its depth is the choice of whoever made it: PID 1 ran out of
// descriptors on a service's runtime directory.
func TestRemoveDeepTreeHoldsFewDescriptors(t *testing.T) {
	const depth = 3000
	root := t.TempDir()
	deepTree(t, root, depth)
	fds := func() int {
		ents, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Skipf("no /proc: %v", err)
		}
		return len(ents)
	}
	dfd := openDir(t, root)
	before, most, calls := fds(), 0, 0
	beforeDescendHook = func(string) {
		if calls++; calls%50 == 0 {
			most = max(most, fds())
		}
	}
	defer func() { beforeDescendHook = nil }()
	if err := RemoveAllAt(dfd, "tree"); err != nil {
		t.Fatalf("RemoveAllAt: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "tree")); !os.IsNotExist(err) {
		t.Errorf("the tree is still there: %v", err)
	}
	if calls != depth {
		t.Errorf("went into %d directories, want %d", calls, depth)
	}
	if most > before+maxOpenLevels+10 {
		t.Errorf("%d descriptors open at once, %d before: they grow with the depth", most, before)
	}
}

// The way back up is "..", which somebody moving a directory of the
// tree elsewhere decides: the removal ends there and does not go on in
// the directory it finds itself in.
func TestRemoveDoesNotFollowAMovedDirectoryUp(t *testing.T) {
	old := maxOpenLevels
	maxOpenLevels = 1
	defer func() { maxOpenLevels = old }()
	root := t.TempDir()
	// tree/x/y/z/w: y is closed when w is entered, and z then moved.
	os.MkdirAll(filepath.Join(root, "tree/x/y/z/w"), 0o755)
	// The same name as in the tree, which a wrong ".." would remove.
	os.MkdirAll(filepath.Join(root, "other"), 0o755)
	os.WriteFile(filepath.Join(root, "other", "keep"), nil, 0o644)
	beforeDescendHook = func(name string) {
		if name == "w" {
			if err := os.Rename(filepath.Join(root, "tree/x/y/z"), filepath.Join(root, "other/z")); err != nil {
				t.Error(err)
			}
		}
	}
	defer func() { beforeDescendHook = nil }()
	err := RemoveAllAt(openDir(t, root), "tree")
	if !errors.Is(err, unix.ESTALE) {
		t.Errorf("RemoveAllAt = %v, want ESTALE", err)
	}
	for _, p := range []string{"other/keep", "other/z"} {
		if _, err := os.Stat(filepath.Join(root, p)); err != nil {
			t.Errorf("%s, outside the tree, is gone: %v", p, err)
		}
	}
}

// The depth is bounded: a tree whose owner keeps moving the part passed
// below the part ahead has no end, and every level is kept in memory.
func TestRemoveStopsAtADepth(t *testing.T) {
	old := maxLevels
	maxLevels = 100
	defer func() { maxLevels = old }()
	root := t.TempDir()
	deepTree(t, root, 300)
	calls := 0
	beforeDescendHook = func(string) { calls++ }
	defer func() { beforeDescendHook = nil }()
	if err := RemoveAllAt(openDir(t, root), "tree"); !errors.Is(err, errTooDeep) {
		t.Errorf("RemoveAllAt = %v, want %v", err, errTooDeep)
	}
	if calls >= maxLevels {
		t.Errorf("went %d levels down, want fewer than %d", calls, maxLevels)
	}
}

// Where statx is denied, as by a container's seccomp filter, a tree is
// removed all the same.
func TestRemoveWithoutStatx(t *testing.T) {
	old := statx
	statx = func(int, string, int, int, *unix.Statx_t) error { return unix.EPERM }
	defer func() { statx = old }()
	root := t.TempDir()
	deepTree(t, root, 50)
	if err := RemoveAllAt(openDir(t, root), "tree"); err != nil {
		t.Errorf("RemoveAllAt: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "tree")); !os.IsNotExist(err) {
		t.Errorf("the tree is still there: %v", err)
	}
}

// A directory moved out of the bind mount the tree is seen through has no
// "..": the removal ends there, and that is no success.
func TestRemoveReportsADirectoryMovedOutOfTheMount(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	old := maxOpenLevels
	maxOpenLevels = 1
	defer func() { maxOpenLevels = old; beforeDescendHook = nil }()
	root := t.TempDir()
	src, view := filepath.Join(root, "src"), filepath.Join(root, "view")
	os.MkdirAll(filepath.Join(src, "sub/x/y/z/w"), 0o755)
	os.Mkdir(view, 0o755)
	if err := unix.Mount(filepath.Join(src, "sub"), view, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(view, unix.MNT_DETACH)
	beforeDescendHook = func(n string) {
		if n == "w" {
			if err := os.Rename(filepath.Join(src, "sub/x/y/z"), filepath.Join(src, "z")); err != nil {
				t.Error(err)
			}
		}
	}
	if err := RemoveContentsAt(openDir(t, view), "."); !errors.Is(err, unix.ESTALE) {
		t.Errorf("RemoveContentsAt = %v with x left, want ESTALE", err)
	}
}

// A file mounted on a file is named like a directory's mount, and stays.
func TestRemoveNamesAMountedFile(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "tree/a"), 0o755)
	data, f := filepath.Join(root, "data"), filepath.Join(root, "tree/a/f")
	os.WriteFile(data, []byte("x"), 0o644)
	os.WriteFile(f, nil, 0o644)
	if err := unix.Mount(data, f, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(f, unix.MNT_DETACH)
	if m, err := RemoveTreeAt(openDir(t, root), "tree"); m != "f" || err == nil {
		t.Errorf("RemoveTreeAt = %q, %v; want f named and an error", m, err)
	}
	if b, _ := os.ReadFile(data); string(b) != "x" {
		t.Error("the mounted file was changed")
	}
}

// An empty directory its owner may not read can be removed all the same,
// and that is no failure.
func TestRemoveEmptyUnreadableDirectory(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "tree"), 0o755)
	if err := os.Mkdir(filepath.Join(root, "tree/none"), 0); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAllAt(openDir(t, root), "tree"); err != nil {
		t.Errorf("RemoveAllAt: %v", err)
	}
}
