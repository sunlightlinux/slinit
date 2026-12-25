package posixglob

import (
	"strings"
	"testing"
)

func TestSet(t *testing.T) {
	for _, c := range []struct {
		patterns, name string
		want           bool
	}{
		{"", "", true}, {"", "a", false}, {"*", "", true}, {"?", "", false}, {"a", "a", true}, {"a", "ab", false},
		{"a*", "a/b", true}, {"a?b", "a/b", true}, {"[!a]b", "/b", true}, {"[.-0]", "/", true},
		{"**a**", "bab", true}, {"*b?", "abab", false}, {"*b?", "ababa", true}, {"a*b*c", "aXbXbc", true},
		{"[[:digit:]]?", "5x", true}, {"[!0-9]", "5", false}, {"[z-a]", "m", false}, {"[a", "[a", true},
		{`a\*`, `a\b`, true}, {"?", "é", true}, {"??", "é", false}, {"*[^é]", "é", false}, {"[à-ü]*", "é1", true},
		{"[^a]", "\xff", true}, {"x y", "y", true}, {"x y*", "x", true}, {"xy y", "xy", true}, {"x yz", "z", false},
	} {
		if got := NewSet(strings.Split(c.patterns, " ")).Match(c.name); got != c.want {
			t.Errorf("%q on %q: %v, want %v", c.patterns, c.name, got, c.want)
		}
	}
	if NewSet(nil).Match("") {
		t.Error("no pattern matches")
	}
}

func FuzzSet(f *testing.F) {
	f.Add("a*b?", "[!a-c]*[[:alnum:]]", "abcabc")
	f.Add(strings.Repeat("a*", 40), "*b", strings.Repeat("a", 100))
	f.Add("[]a-]", "[a-", "]")
	f.Fuzz(func(t *testing.T, p1, p2, name string) {
		// Match takes a slash for the end of a component, and lets a *
		// end within a character.
		for _, s := range []string{p1, p2, name} {
			if strings.ContainsFunc(s, func(r rune) bool { return r == '/' || r >= 0x80 }) || len(s) > 300 {
				return
			}
		}
		want := Match(p1, name) || Match(p2, name)
		if got := NewSet([]string{p1, p2}).Match(name); got != want {
			t.Errorf("%q, %q on %q: %v, Match says %v", p1, p2, name, got, want)
		}
	})
}
