package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNegativeMode(t *testing.T) {
	for mode, want := range map[uint32]bool{
		0o755: false, 0o644: false, 0o1777: false, 0o750: false, 0o000: false, 0o664: false,
		0o705: true, 0o604: true, 0o747: true, 0o607: true, 0o611: false, 0o621: true,
	} {
		if got := negativeMode(mode); got != want {
			t.Errorf("%04o: %v, want %v", mode, got, want)
		}
	}
}

func TestNegativeACL(t *testing.T) {
	for text, want := range map[string]bool{
		"u::rwx,g::r-x,o::r-x":                    false,
		"u::rwx,g::r-x,u:1:r-x,m::r-x,o::r-x":     false,
		"u::rwx,g::---,o::r-x":                    true,
		"u::---,g::r-x,o::r-x":                    false, // the owner is not looked at
		"u::rwx,g::r-x,u:1:---,m::r-x,o::r-x":     true,
		"u::rwx,g::r-x,g:1:r--,m::r-x,o::r-x":     true,
		"u::rwx,g::rwx,u:1:rwx,m::r--,o::r-x":     true, // masked
		"u::rwx,g::---,u:1:---,g:1:---,m::-,o::-": false,
	} {
		spec, err := parseACL(text)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		if got := negativeACL(spec.access); got != want {
			t.Errorf("%s: %v, want %v", text, got, want)
		}
	}
}

// The warning names what a line sets or leaves; a line that sets nothing
// on the path says nothing, and no line fails for it.
func TestNegativeModeWarns(t *testing.T) {
	var got []string
	old := warnf
	warnf = func(format string, a ...any) { got = append(got, fmt.Sprintf(format, a...)) }
	t.Cleanup(func() { warnf = old })
	dir := t.TempDir()
	own := fmt.Sprintf(" %d %d", os.Getuid(), os.Getgid())
	bad := filepath.Join(dir, "bad")
	os.WriteFile(bad, nil, 0o600)
	os.Chmod(bad, 0o604)
	for _, tc := range []struct {
		line string
		warn string
	}{
		{"d " + dir + "/ok 0755" + own, ""},
		{"d " + dir + "/neg 0705" + own, "/neg\": mode 0705"},
		{"z " + bad + " -" + own, "/bad\": mode 0604"}, // left in place
		{"z " + bad + " - - -", ""},
		{"z " + bad + " 0644 - -", ""},
	} {
		got = nil
		e, err := parseLine(tc.line)
		if err != nil {
			t.Fatal(err)
		}
		if err := apply(e); err != nil {
			t.Errorf("%s: %v", tc.line, err)
		}
		if tc.warn == "" && len(got) > 0 || tc.warn != "" && (len(got) != 1 || !strings.Contains(got[0], tc.warn)) {
			t.Errorf("%s: warnings %q, want %q", tc.line, got, tc.warn)
		}
	}
}
