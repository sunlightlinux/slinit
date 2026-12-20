package logging

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

// The log moves to a descriptor of its own for a console only. Opened
// anew, a file that fd 2 was redirected to would be written from its start.
func TestGuardConsole(t *testing.T) {
	file := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(file, []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, path string
		out        io.Writer // nil: fd 2
		guarded    bool
	}{
		{"a device", os.DevNull, nil, true},
		{"a file", file, nil, false},
		{"gone", file + "-none", nil, false},
		{"a logger with an output of its own", os.DevNull, io.Discard, false},
	} {
		l := New(LevelInfo)
		if c.out != nil {
			l.SetOutput(c.out)
		}
		before := l.out()
		l.GuardConsole(c.path)
		con, guarded := l.out().(*Console)
		if guarded != c.guarded || (!guarded && l.out() != before) {
			t.Errorf("%s: output %T, want a Console: %v", c.name, l.out(), c.guarded)
		}
		if guarded {
			con.Close()
		}
	}
}
