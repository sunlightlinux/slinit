package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// A link at PATH.tmp, the name the cursor went through, is not followed, and
// one at PATH is replaced.
func TestCursorFileFollowsNoLink(t *testing.T) {
	dir := t.TempDir()
	path, other := filepath.Join(dir, "cursor"), filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(other, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{path, path + ".tmp"} {
		if err := os.Symlink(other, l); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeCursorFile(path, "s=1;b=abc"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(other); string(b) != "kept" {
		t.Errorf("the file the link names now holds %q", b)
	}
	if b, _ := os.ReadFile(path); string(b) != "s=1;b=abc\n" {
		t.Errorf("the cursor file holds %q", b)
	}
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("the cursor file is no file of its own: %v %v", fi, err)
	}
}

// The text of an error from the other side, a container's init with -M,
// cannot act on the terminal.
func TestServerErrorIsEscaped(t *testing.T) {
	for name, read := range map[string]func(net.Conn) error{
		"query":  func(c net.Conn) error { _, err := collectStream(c); return err },
		"follow": func(c net.Conn) error { return runFollow(c, options{}) },
	} {
		here, there := net.Pipe()
		go func() {
			if name == "follow" {
				_, _, _ = control.ReadPacket(there)
			}
			_ = control.WritePacket(there, control.RplyJournalErr, []byte("no\x1b[2J\nforged"))
		}()
		err := read(here)
		here.Close()
		there.Close()
		if err == nil || strings.ContainsAny(err.Error(), "\x1b\n") || !strings.Contains(err.Error(), `server: no\x1b[2J\x0aforged`) {
			t.Errorf("%s: error %q", name, err)
		}
	}
}
