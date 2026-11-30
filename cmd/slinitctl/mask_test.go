package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMaskUnmask(t *testing.T) {
	dir := t.TempDir()
	if err := cmdMask(dir, "foo"); err != nil {
		t.Fatal(err)
	}
	if got := cmdIsEnabled([]string{dir}, "", "foo"); got != 1 {
		t.Errorf("is-enabled of a masked service: %d, want 1 (masked)", got)
	}
	if err := cmdMask(dir, "foo"); err != nil {
		t.Errorf("masking twice: %v", err)
	}
	if err := cmdUnmask(dir, "foo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "foo")); !os.IsNotExist(err) {
		t.Errorf("unmask left %v", err)
	}
	// A real description is neither masked over nor removed by unmask.
	real := filepath.Join(dir, "bar")
	os.WriteFile(real, []byte("type = internal\n"), 0o644)
	if err := cmdMask(dir, "bar"); err == nil {
		t.Error("masked over a real description")
	}
	if err := cmdUnmask(dir, "bar"); err != nil {
		t.Errorf("unmask of an unmasked service: %v", err)
	}
	if _, err := os.Stat(real); err != nil {
		t.Errorf("unmask touched a real description: %v", err)
	}
	for _, bad := range []string{"../x", "a/b", ""} {
		if err := cmdMask(dir, bad); err == nil {
			t.Errorf("mask %q accepted", bad)
		}
	}
}
