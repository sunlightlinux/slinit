package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// PID 1 holds a unit file in memory whole, so it reads no more of one
// than maxUnitFile. The files are sparse.
func TestUnitFileIsBounded(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.service")
	if err := os.WriteFile(p, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(p, maxUnitFile); err != nil {
		t.Fatal(err)
	}
	if b, err := readUnitFile(p); err != nil || len(b) != maxUnitFile {
		t.Errorf("at the limit: %d bytes, %v", len(b), err)
	}
	if err := os.Truncate(p, maxUnitFile+1); err != nil {
		t.Fatal(err)
	}
	if _, err := readUnitFile(p); err == nil || !strings.Contains(err.Error(), "larger than 4 MiB") {
		t.Errorf("above the limit: %v", err)
	}
}
