package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Escapes in the columns were taken as they stand: d /run/a\x20b made a
// directory of that very name, and an x line written so kept nothing.
func TestColumnEscapes(t *testing.T) {
	for line, want := range map[string]string{
		`d /run/a\x20b 0700`:             "/run/a b",
		`d /run/a\sb\tc 0700`:            "/run/a b\tc",
		`d "/run/a\"b c" 0700`:           `/run/a"b c`,
		`d '/run/it\'s' 0700`:            "/run/it's",
		`d /run/dev-disk\x2dby 0700`:     "/run/dev-disk-by",
		`d /run/\303\251\u00e9 0700`:     "/run/\u00e9\u00e9",
		`d /run/a\\b 0700`:               `/run/a\b`,
		`d /run/100%%\x25% 0700`:         "/run/100%%",    // specifiers after escapes
		"d /run/\xff\xfe 0700":           "/run/\xff\xfe", // no UTF-8, kept
		`d /run/x\x5c\x2a 0700`:          `/run/x\*`,      // for the glob: a literal *
		`\x64 /run/type \0600700 - - \-`: "",
	} {
		e, err := parseLine(line)
		if want == "" {
			if err == nil {
				t.Errorf("%s: accepted", line)
			}
			continue
		}
		if err != nil || e.path != want || e.mode != 0o700 {
			t.Errorf("%s: path %q mode %#o (%v), want %q", line, e.path, e.mode, err, want)
		}
	}
	for _, line := range []string{
		`d /run/a\qb 0700`, `d /run/a\`, `d /run/a\ b 0700`, `d /run/a\x2 0700`,
		`d /run/a\x00b 0700`, `x /tmp/\*`, `L /run/l - - - - /a\qb`, `d /run/\U0000ffff`, `d /run/\ud800`,
	} {
		if e, err := parseLine(line); err == nil {
			t.Errorf("%s: accepted as %q", line, e.path)
		}
	}
	for _, kind := range []string{"L", "C"} {
		if e, err := parseLine(kind + ` /run/l - - - - /srv/a\x20b`); err != nil || e.arg != "/srv/a b" {
			t.Errorf("%s: argument %q (%v)", kind, e.arg, err)
		}
	}
}

// Only the line with the bad escape is lost, and what a refused line names
// is known by its real name, so --clean and --remove leave that.
func TestBadEscapeLosesItsLineOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.conf")
	os.WriteFile(path, []byte("d /run/one\nd /run/a\\q\nx /run/b\\x20c 9\nd /run/two\n"), 0o644)
	out, unused, bad, err := parseFile(path, io.Discard)
	if err != nil || bad != 2 || len(out) != 2 || out[1].path != "/run/two" {
		t.Errorf("read %d lines, %d bad (%v)", len(out), bad, err)
	}
	var names []string
	for _, e := range unused {
		names = append(names, e.path)
	}
	if !strings.Contains(strings.Join(names, "|"), "/run/b c") {
		t.Errorf("the refused x line names %q", names)
	}
}
