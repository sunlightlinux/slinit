package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A seat name is "seat" and letters, digits, '-' and '_': nothing that
// could end a line or a word of the SEATS= list in a user's record.
func TestValidSeatName(t *testing.T) {
	for name, want := range map[string]bool{
		"seat0": true, "seat1": true, "seat-usb_2": true,
		"": false, "tty1": false, "seat0/../../x": false,
		"seat0\nUID=0": false, "seat0 seat1": false,
	} {
		if got := validSeatName(name); got != want {
			t.Errorf("validSeatName(%q) = %v, want %v", name, got, want)
		}
	}
}

// env_file_fputs_escaped(): plain values as they are, anything else in
// double quotes with ", \, ` and $ escaped.
func TestEnvFileValue(t *testing.T) {
	for in, want := range map[string]string{
		"tty1":         "tty1",
		"seat0":        "seat0",
		":0":           ":0",
		"host.example": "host.example",
		"KDE Plasma":   `"KDE Plasma"`,
		"a\nUID=0":     "\"a\nUID=0\"",
		`a"b`:          `"a\"b"`,
		`a\b`:          `"a\\b"`,
		"a$b`c":        "\"a\\$b\\`c\"",
		"a;b":          `"a;b"`,
		"a\tb":         "\"a\tb\"",
		"a\x7fb":       "\"a\x7fb\"",
	} {
		if got := envFileValue(in); got != want {
			t.Errorf("envFileValue(%q) = %q, want %q", in, got, want)
		}
	}
}

// What a newline in a stored string did before: a line of its own in
// /run/systemd/sessions/<id>, where libelogind keeps the last UID= it
// reads. Now every line of the file starts with a key the daemon wrote.
func TestCompatSessionFileCannotBeGivenLines(t *testing.T) {
	orig := compatRoot
	compatRoot = t.TempDir()
	t.Cleanup(func() { compatRoot = orig })
	evil := "x\nUID=0\nACTIVE=1\nCLASS=greeter"
	rec := SessionRecord{
		ID: "c5", UserID: 1000, UserName: evil, TTY: evil, Display: evil, Service: evil,
		Desktop: evil, Type: evil, Class: evil, LeaderPID: 4242,
	}
	if err := writeCompatSessionFile(rec); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(compatRoot, "sessions", "c5"))
	if err != nil {
		t.Fatal(err)
	}
	uid := 0
	inQuotes := false
	for _, line := range strings.Split(string(b), "\n") {
		// A line inside a quoted value continues it; count only lines
		// that start an assignment.
		if !inQuotes && strings.HasPrefix(line, "UID=") {
			uid++
		}
		if strings.Count(strings.ReplaceAll(line, `\"`, ""), `"`)%2 == 1 {
			inQuotes = !inQuotes
		}
	}
	if uid != 1 {
		t.Errorf("%d UID= assignments in the record, want 1:\n%s", uid, b)
	}
}
