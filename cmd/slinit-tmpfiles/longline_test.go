package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A group with very many members is a line over 64 KiB; the groups
// after it must still be found.
func TestLookupGroupAfterLongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "group")
	os.WriteFile(path, []byte("big:x:1:"+strings.Repeat("u,", 50<<10)+"\nlater:x:42:\n"), 0o644)
	n, err := lookupPasswdField(path, "later", 2)
	if err != nil || n != 42 {
		t.Errorf("lookup after a long line: %d, %v; want 42", n, err)
	}
}
