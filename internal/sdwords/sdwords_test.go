package sdwords

import (
	"strings"
	"testing"
)

// As extract-word.c and escape.c of systemd 262 have it; before, \ud800
// made three bytes.
func TestSplit(t *testing.T) {
	for _, c := range []struct {
		line     string
		unescape bool
		want     string // words, then the rest, by |; "" for an error
	}{
		{`d  "/a b" c'd e'f  rest  "x y"`, true, `d|/a b|cd ef|rest  "x y"`},
		{`a\x20b \303\251 \u00e9 -`, true, "a b|\u00e9|\u00e9|-"},
		{`a\x20b 'c\'d' "" x`, false, `ax20b|c'd||x`},
		{`a b`, true, `a|b|`},
		{`a "b`, true, ""},
		{`a b\`, false, ""},
		{`a \q`, true, ""},
		{`a \x00`, true, ""},
		{`a \400`, true, ""},
		{`a \ud800`, true, ""},
		{`a \U0000fffe`, true, ""},
		{"a \xff b", false, "a|\xff|b|"},
	} {
		words, rest, err := Split(c.line, Whitespace, c.unescape, 3)
		got := strings.Join(append(words, rest), "|")
		if err != nil {
			got = ""
		}
		if got != c.want {
			t.Errorf("%s: %q (%v), want %q", c.line, got, err, c.want)
		}
	}
}
