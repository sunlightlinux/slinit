package safepath

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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

// With fs.protected_hardlinks off, a user who can write a directory of
// root's can give a link of root's from elsewhere a second name there,
// and that name is still root's. Such a link (two names, in a group- or
// other-writable directory) is not followed; in a directory only root
// can write, or with one name, it is. self = the test's euid stands for
// root.
func TestHardlinkedSymlinkInWritableDir(t *testing.T) {
	old := HardlinksProtected
	defer func() { HardlinksProtected = old }()
	self := uint32(os.Geteuid())
	for _, c := range []struct {
		mode      os.FileMode
		hardlink  bool
		protected bool
		ok        bool
	}{
		{0o770, true, false, false},
		{os.ModeSticky | 0o777, true, false, false},
		{0o755, true, false, true},
		{0o770, false, false, true},
		{0o770, true, true, true},
	} {
		base := t.TempDir()
		secret := filepath.Join(base, "secret")
		shared := filepath.Join(base, "shared")
		for _, d := range []string{secret, shared, filepath.Join(base, "etc")} {
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		orig := filepath.Join(base, "etc", "alt")
		link := filepath.Join(shared, "logs")
		if err := os.Symlink(secret, orig); err != nil {
			t.Fatal(err)
		}
		if c.hardlink {
			if err := os.Link(orig, link); err != nil {
				t.Skipf("cannot hard-link a symlink here: %v", err)
			}
		} else if err := os.Symlink(secret, link); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(shared, c.mode); err != nil {
			t.Fatal(err)
		}
		HardlinksProtected = func() bool { return c.protected }
		fd, err := OpenFileFor(filepath.Join(link, "out.log"), unix.O_WRONLY|unix.O_CREAT, 0o600, self)
		if err == nil {
			unix.Close(fd)
		}
		if (err == nil) != c.ok {
			t.Errorf("mode %v hardlink %v protected %v: err = %v, want ok = %v",
				c.mode, c.hardlink, c.protected, err, c.ok)
		}
		if _, serr := os.Stat(filepath.Join(secret, "out.log")); (serr == nil) != c.ok {
			t.Errorf("mode %v hardlink %v protected %v: file in the link's target: %v",
				c.mode, c.hardlink, c.protected, serr)
		}
	}
}

// A file whose name goes right after the open is another's by its one name
// left, and is not opened; one made that moment is, and one just written to.
func TestOpenFileForNameGone(t *testing.T) {
	old, oldSleep := HardlinksProtected, soleNameSleep
	defer func() { HardlinksProtected, soleNameSleep, afterOpenHook = old, oldSleep, nil }()
	HardlinksProtected = func() bool { return false }
	soleNameSleep = func(time.Duration) { t.Error("waited, which PID 1 must not") }
	self := uint32(os.Geteuid())
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	other, name := filepath.Join(t.TempDir(), "other"), filepath.Join(dir, "out.log")
	if err := os.WriteFile(other, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, name); err != nil {
		t.Skip(err)
	}
	open := func() (*os.File, error) {
		fd, err := OpenFileFor(name, unix.O_WRONLY|unix.O_CREAT|unix.O_APPEND, 0o600, self)
		if err != nil {
			return nil, err
		}
		return os.NewFile(uintptr(fd), name), nil
	}
	afterOpenHook = func() { os.Remove(name) }
	if f, err := open(); err == nil {
		f.Close()
		t.Error("opened a file by a name that is gone")
	}
	afterOpenHook = nil
	for i := 0; i < 50; i++ { // made, then opened again as soon as written
		f, err := open()
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		f.WriteString("line\n")
		f.Close()
	}
}

// A link is judged and read as the one that was opened, whatever has its
// name a moment later; and with fs.protected_hardlinks off one whose name is
// gone by then, in a directory others can write, is not followed.
func TestLinkChangedWhileFollowed(t *testing.T) {
	old := HardlinksProtected
	defer func() { HardlinksProtected, afterStepHook = old, nil }()
	self := uint32(os.Geteuid())
	for _, c := range []struct {
		name      string
		protected bool
		elsewhere bool // the link has a second name, in another directory
		change    func(link, other string) error
		want      string // the directory reached, "" for none
	}{
		{"nothing", false, false, func(string, string) error { return nil }, "first"},
		{"replaced", true, false, func(link, other string) error {
			if err := os.Symlink("second", other); err != nil {
				return err
			}
			return os.Rename(other, link)
		}, "first"},
		{"removed", false, true, func(link, _ string) error { return os.Remove(link) }, ""},
	} {
		HardlinksProtected = func() bool { return c.protected }
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		for _, d := range []string{"first", "second"} {
			if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		link, other := filepath.Join(dir, "link"), filepath.Join(dir, "other")
		if err := os.Symlink("first", link); err != nil {
			t.Fatal(err)
		}
		if c.elsewhere {
			if err := unix.Linkat(unix.AT_FDCWD, link, unix.AT_FDCWD, filepath.Join(t.TempDir(), "l"), 0); err != nil {
				t.Skip(err)
			}
		}
		changed := false
		afterStepHook = func(comp string) {
			if comp == "link" && !changed {
				changed = true
				if err := c.change(link, other); err != nil {
					t.Error(err)
				}
			}
		}
		got := ""
		if fd, _, err := OpenParentFor(filepath.Join(link, "f"), self); err == nil {
			p, _ := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
			got = filepath.Base(p)
			unix.Close(fd)
		}
		if !changed {
			t.Fatalf("%s: the link was not opened", c.name)
		}
		if got != c.want {
			t.Errorf("%s: reached %q, want %q", c.name, got, c.want)
		}
	}
}

// A directory that may be written and searched but not read (0333, or an NFS
// export with root_squash) keeps no service from starting, for a file or for
// a link on the way to it. Any other failure to read it is named as what it
// is.
func TestDirectoryThatCannotBeRead(t *testing.T) {
	old, oldSettle := HardlinksProtected, soleNameSettle
	defer func() { HardlinksProtected, soleNameSettle, afterOpenHook = old, oldSettle, nil }()
	HardlinksProtected = func() bool { return false }
	self := uint32(os.Geteuid())
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "out.log")
	open := func(path string) error {
		fd, err := OpenFileFor(path, unix.O_WRONLY|unix.O_CREAT, 0o600, self)
		if err == nil {
			unix.Close(fd)
		}
		return err
	}
	paths := []string{file, filepath.Join(dir, "link", "out.log")}
	for _, errno := range []error{unix.EACCES, unix.EPERM} {
		soleNameSettle = func(int) error { return errno }
		for _, p := range paths {
			if err := open(p); err != nil {
				t.Errorf("%v: %v", errno, err)
			}
		}
	}
	soleNameSettle = func(int) error { return unix.EMFILE }
	for _, p := range paths {
		if err := open(p); !errors.Is(err, unix.EMFILE) {
			t.Errorf("error %v, want %v", err, unix.EMFILE)
		}
	}
	// The one look still counts.
	soleNameSettle = func(int) error { return unix.EACCES }
	afterOpenHook = func() { os.Remove(file) }
	if err := open(file); err == nil {
		t.Error("opened a file by a name that is gone")
	}
	afterOpenHook = nil

	// The real thing; root may read any directory.
	soleNameSettle = oldSettle
	if err := os.Chmod(dir, 0o333); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if err := open(p); err != nil {
			t.Error("mode 0333:", err)
		}
	}
	if err := os.Chmod(dir, 0o777); err != nil { // for the cleanup
		t.Fatal(err)
	}
}

// A log that is written to has another change time at each look. That is tried
// a few times, and then the error says that it is the file that changes.
func TestOpenFileForChangingFile(t *testing.T) {
	old, oldStat := HardlinksProtected, soleNameStat
	defer func() { HardlinksProtected, soleNameStat = old, oldStat }()
	HardlinksProtected = func() bool { return false }
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		changes, goneAt int // looks with a new change time; the look that finds nothing
		want            string
	}{
		{0, 100, ""},
		{3, 100, ""},
		{4, 100, "kept changing while it was opened"},
		{1000, 100, "kept changing while it was opened"},
		{1000, 3, "names changed"},
	} {
		looks := 0
		soleNameStat = func(fd int, name string, cur *unix.Stat_t, flags int) error {
			if looks == c.goneAt {
				return unix.ENOENT
			}
			err := oldStat(fd, name, cur, flags)
			cur.Ctim.Sec += int64(min(looks, c.changes))
			if looks++; looks > 5 {
				t.Fatalf("%d changes: look %d", c.changes, looks)
			}
			return err
		}
		fd, err := OpenFileFor(filepath.Join(dir, "out.log"), unix.O_WRONLY|unix.O_CREAT, 0o600, uint32(os.Geteuid()))
		if err == nil {
			unix.Close(fd)
		}
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%d changes, gone at look %d: error %v, want %q", c.changes, c.goneAt, err, c.want)
		}
	}
}

// The tools' check gives the reason too: a directory that cannot be read, or
// a file that is written to all the time, is not one whose names changed.
func TestWriteFileForReason(t *testing.T) {
	old, oldStat, oldSettle, oldSleep := HardlinksProtected, soleNameStat, soleNameSettle, soleNameSleep
	reset := func() { soleNameSpent.since, soleNameSpent.d = time.Time{}, 0 }
	reset()
	defer func() {
		HardlinksProtected, soleNameStat, soleNameSettle, soleNameSleep = old, oldStat, oldSettle, oldSleep
		reset()
	}()
	HardlinksProtected = func() bool { return false }
	soleNameSleep = func(time.Duration) {}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	write := func(want string) {
		t.Helper()
		err := WriteFileFor(filepath.Join(dir, "pid"), []byte("1"), 0o600, uint32(os.Geteuid()))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v, want %q", err, want)
		}
	}
	age := time.Hour
	soleNameStat = func(fd int, name string, cur *unix.Stat_t, flags int) error {
		err := oldStat(fd, name, cur, flags)
		cur.Ctim = unix.NsecToTimespec(time.Now().Add(-age).UnixNano())
		return err
	}
	soleNameSettle = func(int) error { return unix.EACCES }
	write("reading its directory: permission denied")
	soleNameSettle, age = oldSettle, 0
	write("kept changing")
}
