package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/safepath"
)

// A file whose name in the line goes between the open and the look at it has
// one name left, elsewhere, and is not changed, whatever kind the line is,
// in a directory others can write.
func TestNameGoneBeforeTheLook(t *testing.T) {
	savedProt, savedStat := safepath.HardlinksProtected, fstat
	t.Cleanup(func() { safepath.HardlinksProtected, fstat = savedProt, savedStat })
	safepath.HardlinksProtected = func() bool { return false }

	me := strconv.Itoa(os.Getuid())
	for _, c := range []struct {
		name string
		e    entry
	}{
		{"w", entry{kind: "w", arg: "1"}},
		{"w+", entry{kind: "w", arg: "1", plus: true}},
		{"f", entry{kind: "f", mode: 0o666, uid: -1, gid: -1}},
		{"F", entry{kind: "F", arg: "1", mode: 0o666, uid: -1, gid: -1}},
		{"z", entry{kind: "z", mode: 0o666, uid: -1, gid: -1}},
		{"a", entry{kind: "a", arg: "u:" + me + ":rwx"}},
		{"t", entry{kind: "t", xargs: []string{"user.slinit=1"}}},
		{"h", entry{kind: "h", arg: "+d"}},
	} {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		other, name := filepath.Join(t.TempDir(), "other"), filepath.Join(dir, "name")
		if err := os.WriteFile(other, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(other, name); err != nil {
			t.Skip("no hard links here:", err)
		}
		looked := false
		fstat = func(fd int, st *unix.Stat_t) error {
			if !looked {
				looked = true
				if err := os.Remove(name); err != nil {
					t.Error(err)
				}
			}
			return unix.Fstat(fd, st)
		}
		c.e.path = name
		err := apply(c.e)
		if !looked {
			t.Fatalf("%s: the file was not looked at", c.name)
		}
		if err == nil || !strings.Contains(err.Error(), "names changed") {
			t.Errorf("%s: error %v, want a refusal", c.name, err)
		}
		if b, _ := os.ReadFile(other); string(b) != "keep" {
			t.Errorf("%s: the other file now holds %q", c.name, b)
		}
		if fi, err := os.Stat(other); err != nil || fi.Mode() != 0o600 {
			t.Errorf("%s: the other file is now %v (%v)", c.name, fi.Mode(), err)
		}
	}
}

// Every file of a tree like /sys has the change time of the look at it.
// Nobody else can write its directories, so none has to be looked at again
// later, and all of them are done.
func TestTreeOfFilesJustChanged(t *testing.T) {
	savedProt, savedStat := safepath.HardlinksProtected, fstat
	t.Cleanup(func() { safepath.HardlinksProtected, fstat = savedProt, savedStat })
	safepath.HardlinksProtected = func() bool { return false }
	dir := t.TempDir()
	const files = 1100
	for i := 0; i < files; i++ {
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fstat = func(fd int, st *unix.Stat_t) error {
		if err := unix.Fstat(fd, st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
			return err
		}
		if err := safepath.Fchmod(fd, st.Mode&0o7777); err != nil {
			return err
		}
		return unix.Fstat(fd, st)
	}
	if err := apply(entry{kind: "Z", path: dir, mode: 0o755, uid: -1, gid: -1}); err != nil {
		t.Error(err)
	}
	done := 0
	for i := 0; i < files; i++ {
		if fi, err := os.Stat(filepath.Join(dir, strconv.Itoa(i))); err == nil && fi.Mode() == 0o755 {
			done++
		}
	}
	if done != files {
		t.Errorf("%d of %d files done", done, files)
	}
}

// With fs.protected_hardlinks on, a name that goes is no reason to refuse:
// no such link can have been a user's.
func TestNameGoneWithHardlinksProtected(t *testing.T) {
	savedProt, savedStat := safepath.HardlinksProtected, fstat
	t.Cleanup(func() { safepath.HardlinksProtected, fstat = savedProt, savedStat })
	safepath.HardlinksProtected = func() bool { return true }
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	other, name := filepath.Join(t.TempDir(), "other"), filepath.Join(dir, "name")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, name); err != nil {
		t.Skip("no hard links here:", err)
	}
	fstat = func(fd int, st *unix.Stat_t) error {
		os.Remove(name)
		return unix.Fstat(fd, st)
	}
	if err := apply(entry{kind: "z", path: name, mode: 0o640, uid: -1, gid: -1}); err != nil {
		t.Error(err)
	}
	if fi, err := os.Stat(other); err != nil || fi.Mode() != 0o640 {
		t.Errorf("the file is now %v (%v), want mode 0640", fi.Mode(), err)
	}
}
