package posixglob

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// glob(3) leaves hidden files to a pattern that names the dot, and a
// trailing slash asks for directories.
func TestGlobHiddenAndTrailingSlash(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"a.env", ".a.env.swp", "dir/x", ".hid/x", "dir2/.x"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(d, n)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("dir", filepath.Join(d, "lnk")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(d)
	for _, c := range []struct {
		pattern string
		want    []string
	}{
		{"*", []string{"a.env", "dir", "dir2", "lnk"}},
		{"?a*", nil},
		{"[.]a*", nil},
		{"[!x]a*", nil},
		{".a*", []string{".a.env.swp"}},
		{`\.a*`, []string{".a.env.swp"}},
		{"*/x", []string{"dir/x", "lnk/x"}},
		{"*/*", []string{"dir/x", "lnk/x"}},
		{".h*/*", []string{".hid/x"}},
		{"*/", []string{"dir/", "dir2/", "lnk/"}},
		{"di?/", []string{"dir/"}},
		{"a*/", nil},
		{"dir/", []string{"dir/"}},
		{"a.env/", nil},
		{"a.env", []string{"a.env"}},
		{`a\.env`, []string{"a.env"}},
		{"nothing", nil},
		{"dir//?", []string{"dir/x"}},
		{"lnk/../a*", []string{"lnk/../a.env"}},
		{"", nil},
	} {
		if got := Glob(c.pattern); !slices.Equal(got, c.want) {
			t.Errorf("Glob(%q) = %q, want %q", c.pattern, got, c.want)
		}
		var abs []string
		for _, w := range c.want {
			abs = append(abs, d+"/"+w)
		}
		if got := Glob(d + "/" + c.pattern); c.pattern != "" && !slices.Equal(got, abs) {
			t.Errorf("Glob(%q) = %q, want %q", d+"/"+c.pattern, got, abs)
		}
	}
	if got := Glob("/"); !slices.Equal(got, []string{"/"}) {
		t.Errorf("Glob(/) = %q", got)
	}
}

// Braces as glibc's GLOB_BRACE; a match of two alternatives comes once.
func TestGlobBrace(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"a", "b", ".c", "ab"} {
		if err := os.WriteFile(filepath.Join(d, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(d)
	for _, c := range []struct {
		pattern string
		want    []string
	}{
		{"{b,a,x}", []string{"a", "b"}},
		{"a{,b}", []string{"a", "ab"}},
		{"{a,?}", []string{"a", "b"}},
		{"{x,{.c,y}}", []string{".c"}},
		{"{a", nil},
		{`\{a,b}`, nil},
		{strings.Repeat("{a,b}", 30), nil},
	} {
		if got := GlobBrace(c.pattern); !slices.Equal(got, c.want) {
			t.Errorf("GlobBrace(%.20q) = %q, want %q", c.pattern, got, c.want)
		}
	}
}

func TestBase(t *testing.T) {
	for _, c := range []struct{ pattern, dir, first string }{
		{"/run/foo/*.req", "/run/foo", "*.req"},
		{"/srv/*/ready", "/srv", "*"},
		{"/*", "/", "*"},
		{"/run/ready", "/run", "ready"},
		{`/run/a\b/x?`, "/run/ab", "x?"},
		{`/run/a\*b/x?`, "/run", `a\*b`}, // one level early: Glob lists it too
		{"/run/{a,b}/c", "/run", "{a,b}"},
		{"/run/{a/b,c}x/d", "/run", "{a/b,c}x"},
		{"/run/{a/b", "/run", "{a/b"},
		{"/", "/", ""},
	} {
		if dir, first := Base(c.pattern); dir != c.dir || first != c.first {
			t.Errorf("Base(%q) = %q, %q; want %q, %q", c.pattern, dir, first, c.dir, c.first)
		}
	}
}

func TestMatchBrace(t *testing.T) {
	for _, c := range []struct {
		c, name string
		want    bool
	}{
		{"*.req", "a.req", true}, {"*.req", ".a.req", false}, {"{a/b,c}x", "a", true},
		{"{a/b,c}x", "cx", true}, {"{a/b,c}x", "c", false}, {"{,s/}q*", "q1", true}, {"{,s/}q*", "s", true},
	} {
		if got := MatchBrace(c.c, c.name); got != c.want {
			t.Errorf("MatchBrace(%q, %q) = %v", c.c, c.name, got)
		}
	}
}

// The alternatives of a pattern look at one listing of a directory: with a
// thousand of them it was read a thousand times.
func TestGlobBraceListsOnce(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"a.req", "b.job", "sub"} {
		if err := os.Mkdir(filepath.Join(d, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	listed := map[string]int{}
	old := dirNames
	defer func() { dirNames = old }()
	dirNames = func(dir string) []string { listed[dir]++; return old(dir) }
	got := GlobBrace(d + "/{*.req,*.job,x*,y*}")
	if want := []string{d + "/a.req", d + "/b.job"}; !slices.Equal(got, want) {
		t.Errorf("matches %q, want %q", got, want)
	}
	if listed[d] != 1 || len(listed) != 1 {
		t.Errorf("listed %v, want the directory once", listed)
	}
}
