package posixglob

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, name string
		want          bool
	}{
		{"getty@*", "getty@tty1", true},
		{"getty@tty[!1]", "getty@tty1", false},
		{"getty@tty[!1]", "getty@tty2", true},
		{"getty@tty[^1]", "getty@tty1", false},
		{"[]x]", "]", true},
		{"[![:digit:]]*", "1a", false},
		{"[![:digit:]]*", "a1", true},
		{"a[b", "a[b", true},
		{"a?c", "abc", true},
		{`dev-a\x2db*`, `dev-a\x2dbc`, true},
		{`\*`, "*", false},
	} {
		if got := Match(c.pattern, c.name); got != c.want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.pattern, c.name, got, c.want)
		}
	}
}

func TestGlob(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"eth0", "lo"} {
		if err := os.WriteFile(filepath.Join(d, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := Glob(d + "/[!l]*"); len(got) != 1 || filepath.Base(got[0]) != "eth0" {
		t.Errorf("[!l]* gave %v, want eth0 alone", got)
	}
	if got := Glob(d + "/[b-a]"); got != nil {
		t.Errorf("[b-a] gave %v", got)
	}
}
