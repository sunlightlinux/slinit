package main

import (
	"io"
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

// A line over 64 KiB ended the read with an error, for which all lines of
// the file were dropped, and --purge refused to run.
func TestParseFileLongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.conf")
	long := strings.Repeat("x", 100<<10)
	os.WriteFile(path, []byte("d /run/one\n# "+long+"\nf /run/two - - - - "+long+"\nd /run/three\n"), 0o644)
	out, unused, bad, err := parseFile(path, io.Discard)
	if err != nil || bad != 0 || len(unused) != 0 {
		t.Fatalf("bad %d, unused %d, err %v", bad, len(unused), err)
	}
	if len(out) != 3 || out[1].arg != long || out[2].path != "/run/three" {
		t.Errorf("%d lines of 3 read", len(out))
	}
}
