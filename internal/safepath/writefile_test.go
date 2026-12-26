package safepath

import (
	"os"
	"path/filepath"
	"testing"
)

// A name removed between the open and the look leaves a file that has one
// name, but another: it is not written.
func TestWriteFileForNameGone(t *testing.T) {
	old := HardlinksProtected
	defer func() { HardlinksProtected, afterOpenHook = old, nil }()
	HardlinksProtected = func() bool { return false }
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	other, name := filepath.Join(t.TempDir(), "other"), filepath.Join(dir, "pid")
	if err := os.WriteFile(other, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, name); err != nil {
		t.Skip(err)
	}
	afterOpenHook = func() { os.Remove(name) }
	if err := WriteFileFor(name, []byte("1"), 0o644, uint32(os.Geteuid())); err == nil {
		t.Error("written")
	}
	if b, _ := os.ReadFile(other); string(b) != "keep" {
		t.Errorf("the other file now holds %q", b)
	}
	afterOpenHook = nil
	for _, want := range []string{"123", "4"} { // made, then replaced at once
		if err := WriteFileFor(name, []byte(want), 0o644, uint32(os.Geteuid())); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(name); string(b) != want {
			t.Errorf("holds %q, want %q", b, want)
		}
	}
}
