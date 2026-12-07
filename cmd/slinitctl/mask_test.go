package main

import (
	"os"
	"path/filepath"
	"strings"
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

func TestListUnitFiles(t *testing.T) {
	etc, lib := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(etc, "boot"), []byte("type = internal\nwaits-for.d = boot.d\n"), 0o644)
	os.MkdirAll(filepath.Join(etc, "boot.d"), 0o755)
	os.WriteFile(filepath.Join(etc, "on"), []byte("type = internal\n"), 0o644)
	os.Symlink("../on", filepath.Join(etc, "boot.d", "on"))
	os.WriteFile(filepath.Join(lib, "off"), []byte("type = internal\n"), 0o644)
	os.WriteFile(filepath.Join(lib, "hidden"), []byte("type = internal\n"), 0o644)
	os.Symlink(os.DevNull, filepath.Join(etc, "hidden"))
	os.WriteFile(filepath.Join(etc, "on.override"), []byte("x"), 0o644)
	old := maskSearchDirs
	maskSearchDirs = []string{etc, lib}
	t.Cleanup(func() { maskSearchDirs = old })
	var b strings.Builder
	cmdListUnitFiles(&b, maskSearchDirs, listFilter{legend: true})
	out := b.String()
	state := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			state[f[0]] = f[1]
		}
	}
	for n, want := range map[string]string{"on": "enabled", "off": "disabled", "hidden": "masked", "boot": "disabled"} {
		if state[n] != want {
			t.Errorf("%s: %q, want %q:\n%s", n, state[n], want, out)
		}
	}
	if !strings.Contains(out, "4 service files listed.") {
		t.Errorf("count:\n%s", out)
	}
	if strings.Contains(out, "override") || strings.Contains(out, "boot.d") {
		t.Errorf("a non-description listed:\n%s", out)
	}
}
