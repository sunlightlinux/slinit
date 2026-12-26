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
// one name left, elsewhere, and is not changed, whatever kind the line is.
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
