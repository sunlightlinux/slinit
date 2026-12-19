package journal

import (
	"os"
	"path/filepath"
	"testing"
)

// An ID file that cannot be put in place leaves no temporary file.
func TestWriteIDFileLeavesNoTemporary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "boot-id")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeIDFile(path, "0123456789abcdef0123456789abcdef"); err == nil {
		t.Fatal("setup: written over a directory")
	}
	if _, err := os.Lstat(path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("the temporary file is still there (%v)", err)
	}
}
