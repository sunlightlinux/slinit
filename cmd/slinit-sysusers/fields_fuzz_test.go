package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/internal/sdwords"
)

// The columns of a line are what systemd-sysusers reads, byte for byte, and
// what an accepted line puts into /etc/passwd cannot make a field or a line
// of its own there.
func FuzzSysusersColumns(f *testing.F) {
	for _, s := range []string{
		`u a - "A \"b\" c" /home/a /bin/sh`, `u 'a' 5:6`, `m a b`, `r - 1-5`, "u a - \"caf\xff\" /\xff", `u a "`, `u a \`,
		"u a - 'x\ty'", `u a - "" '' ""`, "u a - x:y",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		if strings.Contains(line, "\x00") {
			return // ends the line for systemd
		}
		got, err := splitFields(line)
		want, _, wantErr := sdwords.Split(line, sdwords.Whitespace, false, -1)
		if (err != nil) != (wantErr != nil) || err == nil && !slices.Equal(got, want) {
			t.Fatalf("%q: %q, %v; systemd: %q, %v", line, got, err, want, wantErr)
		}
		e, err := parseLine(line)
		if err != nil {
			return
		}
		for _, s := range []string{e.name, e.gecos, e.home, e.shell} {
			if hasControl(s) || strings.Contains(s, ":") {
				t.Fatalf("%q: accepted with %q", line, s)
			}
		}
	})
}
