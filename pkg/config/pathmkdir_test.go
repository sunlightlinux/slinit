package config

import (
	"strings"
	"testing"
)

// start-on-path-make-directory takes yes (0755), no, or an octal mode.
func TestStartOnPathMakeDirectoryParse(t *testing.T) {
	hdr := "type = process\ncommand = /bin/true\nstart-on-path-changed = /run/x\n"
	for _, tc := range []struct {
		src  string
		want uint32
		bad  bool
	}{
		{"", 0, false},
		{"start-on-path-make-directory = yes\n", 0o755, false},
		{"start-on-path-make-directory = no\n", 0, false},
		{"start-on-path-make-directory = 0700\n", 0o700, false},
		{"start-on-path-make-directory = 750\n", 0o750, false},
		{"start-on-path-make-directory = yes\nstart-on-path-make-directory = no\n", 0, false},
		{"start-on-path-make-directory = 0789\n", 0, true},
		{"start-on-path-make-directory = 17777\n", 0, true},
		{"start-on-path-make-directory = soon\n", 0, true},
	} {
		d, err := Parse(strings.NewReader(hdr+tc.src), "x", "x")
		if tc.bad {
			if err == nil {
				t.Errorf("%q accepted", tc.src)
			}
			continue
		}
		if err != nil || d.StartOnPathMkdir != tc.want {
			t.Errorf("%q: %v mode %o, want %o", tc.src, err, d.StartOnPathMkdir, tc.want)
		}
	}
}
