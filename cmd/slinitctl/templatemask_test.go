package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The client half of the native-template rule: mask tp@x.service, where
// tp is a native template on the path, masks the instance of that name
// (argument "x.service"), which is what the daemon runs, not tp@x.
func TestMaskOfANativeTemplateInstanceKeepsItsArgument(t *testing.T) {
	etc, lib := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(lib, "tp"), []byte("type = process\ncommand = /bin/tp $1\n"), 0o644)
	oldDirs := maskSearchDirs
	maskSearchDirs = []string{etc, lib}
	t.Cleanup(func() { maskSearchDirs = oldDirs })
	exists := func(rel string) bool { _, err := os.Lstat(filepath.Join(etc, rel)); return err == nil }

	if err := cmdMask(etc, "tp@x.service"); err != nil || !exists("tp@x.service") || exists("tp@x") {
		t.Errorf("mask tp@x.service: %v; link tp@x.service %v, tp@x %v", err, exists("tp@x.service"), exists("tp@x"))
	}
	if p := maskedIn("tp@x"); p != "" {
		t.Errorf("tp@x is masked by %s, the mask of another instance", p)
	}
	if err := cmdUnmask(etc, "tp@x"); err != nil || !exists("tp@x.service") {
		t.Errorf("unmask tp@x: %v; the mask of tp@x.service kept: %v", err, exists("tp@x.service"))
	}
	if err := cmdUnmask(etc, "tp@x.service"); err != nil || exists("tp@x.service") {
		t.Errorf("unmask tp@x.service: %v; link left: %v", err, exists("tp@x.service"))
	}
	// With no template of that name the suffix is the unit's.
	if err := cmdMask(etc, "ut@x.service"); err != nil || !exists("ut@x") {
		t.Errorf("mask ut@x.service: %v; link ut@x made: %v", err, exists("ut@x"))
	}
}
