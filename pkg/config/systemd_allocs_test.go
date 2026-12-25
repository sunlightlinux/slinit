package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A unit that names no target and no socket pays nothing for what is said
// about those, whatever the number of its dependencies.
func TestSystemdNotesCostNothingUnused(t *testing.T) {
	names := make([]string, 200)
	for i := range names {
		names[i] = "dep" + strings.Repeat("x", i%7)
	}
	cfg := &SystemdConfig{svcName: "app", unitPath: "/nowhere/app.service", unitDirs: []string{"/nowhere"}, wants: names}
	val := strings.Join(names, ".service ") + ".service"
	for what, f := range map[string]func(){
		"noteTargetsStart": func() { noteTargetsStart(cfg) },
		"noteSocketOwners": func() { noteSocketOwners(cfg, val) },
	} {
		if n := testing.AllocsPerRun(20, f); n != 0 {
			t.Errorf("%s: %v allocations for a unit it has nothing to say about", what, n)
		}
	}
}

// To see that a socket unit is no mask takes no second look at the file.
func TestFindOwnSocketOneStat(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.socket"), []byte("[Socket]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirs := slices.Repeat([]string{filepath.Join(dir, "none")}, 5)
	dirs = append(dirs, dir)
	if p, masked := findOwnSocket("app.socket", dirs); p == "" || masked {
		t.Fatalf("found %q, masked %v", p, masked)
	}
	plain := testing.AllocsPerRun(20, func() { findUnitFile("app.socket", dirs) })
	if n := testing.AllocsPerRun(20, func() { findOwnSocket("app.socket", dirs) }); n > plain+3 {
		t.Errorf("%v allocations, %v to find a file of any kind", n, plain)
	}
}
