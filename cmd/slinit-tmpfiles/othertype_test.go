package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// f and e on something of another type changed its mode: f on a directory
// made it 0644, which nobody can enter, and reported success. systemd
// refuses the first and passes over the second.
func TestOtherTypeIsNotTouched(t *testing.T) {
	dir := t.TempDir()
	sub, fifo, file, link := filepath.Join(dir, "sub"), filepath.Join(dir, "fifo"), filepath.Join(dir, "file"), filepath.Join(dir, "link")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("file", link); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		kind, path string
		mode       uint32
		skip       bool
	}{
		{"f", sub, 0o755, false},
		{"f", fifo, 0o600, false},
		{"f", link, 0o600, true}, // the mode is the target's
		{"e", file, 0o600, true},
		{"e", fifo, 0o600, true},
	} {
		err := apply(entry{kind: c.kind, path: c.path, mode: 0o640, modeSet: true, uid: -1, gid: -1})
		if err == nil || isSkip(err) != c.skip {
			t.Errorf("%s %s: error %v, want one, skipped=%v", c.kind, c.path, err, c.skip)
		}
		var st unix.Stat_t
		if err := unix.Stat(c.path, &st); err != nil {
			t.Fatal(err)
		}
		if got := st.Mode & 0o7777; got != c.mode {
			t.Errorf("%s %s: mode %#o, want %#o as before", c.kind, c.path, got, c.mode)
		}
	}
	// What the lines are for still works.
	for kind, path := range map[string]string{"f": file, "e": sub} {
		if err := apply(entry{kind: kind, path: path, mode: 0o700, modeSet: true, uid: -1, gid: -1}); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: mode %v", kind, fi.Mode())
		}
	}
}
