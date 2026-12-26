package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/internal/safepath"
)

// A pidfile that is a second name of another file, in a directory others
// can write, is left as it is while fs.protected_hardlinks is off; a stale
// one of its own is replaced, by a shorter pid as well.
func TestPidfileHardLink(t *testing.T) {
	old := safepath.HardlinksProtected
	defer func() { safepath.HardlinksProtected = old }()
	safepath.HardlinksProtected = func() bool { return false }

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	other, link := filepath.Join(t.TempDir(), "other"), filepath.Join(dir, "linked.pid")
	if err := os.WriteFile(other, []byte("kept\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, link); err != nil {
		t.Skip(err)
	}
	if err := writePIDFile(link, 42); err == nil {
		t.Error("a hard-linked pidfile was written")
	}
	if b, _ := os.ReadFile(other); string(b) != "kept\n" {
		t.Errorf("the other file now holds %q", b)
	}

	own := filepath.Join(dir, "own.pid")
	if err := os.WriteFile(own, []byte("1234567\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writePIDFile(own, 42); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(own); string(b) != "42\n" {
		t.Errorf("pidfile holds %q, want 42", b)
	}
}
