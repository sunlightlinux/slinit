package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The '$' modifier marks a line for --purge, which removes what the
// line creates and nothing else.
func TestPurge(t *testing.T) {
	root := t.TempDir()
	keepDir := filepath.Join(root, "keep")
	purgeDir := filepath.Join(root, "gone")
	purgeFile := filepath.Join(root, "gone.txt")
	for _, d := range []string{keepDir, filepath.Join(purgeDir, "sub")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(purgeDir, "sub", "f"), []byte("x"), 0o644)
	os.WriteFile(purgeFile, nil, 0o644)
	os.WriteFile(filepath.Join(keepDir, "f"), nil, 0o644)

	var lines []entry
	for _, l := range []string{
		"d$ " + purgeDir + " 0755 - -",
		"f$ " + purgeFile + " 0644 - -",
		"d " + keepDir + " 0755 - -",
		"z$ " + keepDir + " 0755 - -", // not a type that creates
	} {
		e, err := parseLine(l)
		if err != nil {
			t.Fatalf("%s: %v", l, err)
		}
		lines = append(lines, e)
	}
	if !lines[0].purge || lines[2].purge {
		t.Fatal("'$' did not set purge on exactly its line")
	}
	if got := passes(false, false, false, true); !reflect.DeepEqual(got, []pass{passPurge}) {
		t.Fatalf("passes: %v", got)
	}
	for _, e := range lines {
		e, ok := forPass(e, passPurge)
		if !ok {
			continue
		}
		if err := apply(e); err != nil {
			t.Fatalf("purge %s: %v", e.path, err)
		}
	}
	for _, p := range []string{purgeDir, purgeFile} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s survived --purge (%v)", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(keepDir, "f")); err != nil {
		t.Errorf("a line without '$' (or of a type that creates nothing) was purged: %v", err)
	}
}
