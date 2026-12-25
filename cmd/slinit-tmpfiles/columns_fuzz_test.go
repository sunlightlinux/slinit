package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/internal/sdwords"
)

// The columns of a line, with their quotes and escapes, are what
// systemd-tmpfiles reads: a path understood otherwise is another file
// created, or removed.
func FuzzTmpfilesColumns(f *testing.F) {
	for _, s := range []string{
		`d "/tmp/a b" 0755 - - -`, `f '/a' - - - 10d  key = "a  b"`, `x /run/a\x20b\sc\303\251\u00e9`,
		`d /a"b c"d 0755`, `d "" ""`, `d /a\`, `d "/a`, `L /l - - - - \U0001f600`, `w /x - - - - "" b`, `d \U0000ffff`, `d \uffff`, `d '/a"b' "c'd"`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		if strings.ContainsAny(line, "\x00\n\r") {
			return // not in a line of a file; a \r is no blank here
		}
		cols, rest, _, err := splitColumns(line)
		// A ' that is not the first of its word is an ordinary character
		// here, and a quote to systemd (TestSplitFieldsQuotes).
		if strings.Contains(line, "'") && (err != nil || strings.Contains(strings.Join(cols, ""), "'")) {
			return
		}
		want, wantRest, wantErr := sdwords.Split(line, sdwords.Whitespace, true, numColumns)
		if (err != nil) != (wantErr != nil) {
			t.Fatalf("%q: %v, systemd: %v", line, err, wantErr)
		}
		if err == nil && (!slices.Equal(cols, want) || rest != wantRest) {
			t.Fatalf("%q: %q and %q, systemd: %q and %q", line, cols, rest, want, wantRest)
		}
	})
}
