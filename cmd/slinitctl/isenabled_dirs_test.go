package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// is-enabled reads the directories on disk, never the daemon, so it
// works with none running; with -p it still reads the default ones.
// "not found" named only the last directory it looked in, which read as
// though that was the only one, and gave no hint that -d names another.
func TestIsEnabledNotFoundNamesEveryDir(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	rc := cmdIsEnabled([]string{a, b}, "", "absent")
	os.Stderr = old
	w.Close()
	msg, _ := io.ReadAll(r)
	if rc != 4 {
		t.Errorf("rc %d, want 4", rc)
	}
	for _, want := range []string{a + ", " + b, "-d"} {
		if !strings.Contains(string(msg), want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
}
