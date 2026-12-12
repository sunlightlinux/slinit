package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// systemd-tmpfiles creates the missing parents of a d/D line with mode 0755
// (mkdir_parents_label(path, 0755)); the line's Mode is for the leaf only.
// applyDir passed the leaf's mode to the parents too, so
//
//	d /srv/app/data 0700 app app
//
// left /srv/app at 0700 root:root and the unprivileged service could not
// reach its own directory. The p, c, b and C types already use 0755.
func TestDirParentsAreCreatedWith0755(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	root := t.TempDir()
	leaf := filepath.Join(root, "a", "b", "leaf")
	if err := apply(entry{kind: "d", path: leaf, mode: 0700, uid: -1, gid: -1}); err != nil {
		t.Fatalf("apply d: %v", err)
	}
	for _, p := range []string{filepath.Join(root, "a"), filepath.Join(root, "a", "b")} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0755 {
			t.Errorf("parent %s mode %o, want 0755", p, fi.Mode().Perm())
		}
	}
	if fi, _ := os.Stat(leaf); fi.Mode().Perm() != 0700 {
		t.Errorf("leaf mode %o, want 0700", fi.Mode().Perm())
	}
}

// f, F and L create their missing parents too (create_item's
// mkdir_parents_item for every creating type). They failed "resolve
// /run/cockpit: no such file or directory" instead, so cockpit's
// f /run/cockpit/active.issue and L /run/cockpit/issue, gssproxy's
// L /var/lib/gssproxy/default.sock and systemd's
// L$ /etc/profile.d/70-systemd-shell-extra.sh were never made.
func TestFileAndLinkCreateParents(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	root := t.TempDir()
	for _, line := range []string{
		"f " + filepath.Join(root, "f", "x", "file") + " 0640 - - - hello",
		"F " + filepath.Join(root, "F", "x", "file") + " 0640",
		"L " + filepath.Join(root, "L", "x", "link") + " - - - - target",
	} {
		e, err := parseLine(line)
		if err != nil {
			t.Fatal(err)
		}
		e.uid, e.gid = -1, -1 // not root here
		if err := apply(e); err != nil {
			t.Errorf("%s: %v", line, err)
			continue
		}
		if _, err := os.Lstat(e.path); err != nil {
			t.Errorf("%s: %v", line, err)
		}
		for _, p := range []string{filepath.Dir(e.path), filepath.Dir(filepath.Dir(e.path))} {
			if fi, err := os.Stat(p); err != nil {
				t.Errorf("%s: parent %s: %v", line, p, err)
			} else if fi.Mode().Perm() != 0o755 {
				t.Errorf("%s: parent %s mode %o, want 0755", line, p, fi.Mode().Perm())
			}
		}
	}
}
