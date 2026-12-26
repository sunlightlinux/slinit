package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/posixglob"
)

// The expected expansions are glibc's glob(GLOB_BRACE) on a real tree.
func TestExpandBraces(t *testing.T) {
	cases := map[string][]string{
		"/a/{b,c}/d":    {"/a/b/d", "/a/c/d"},
		"/a/{b,{c,d}}e": {"/a/be", "/a/ce", "/a/de"},
		"/a/{b}":        {"/a/b"},
		"/a/{b,c":       {"/a/{b,c"},
		"/a/b,c}":       {"/a/b,c}"},
		`/a/\{b,c}`:     {`/a/\{b,c}`},
		"/{x,y}/{1,2}":  {"/x/1", "/x/2", "/y/1", "/y/2"},
		"/a/{}":         {"/a/"},
		"/a/{,b}":       {"/a/", "/a/b"},
		"/{b}/{c,d}":    {"/b/c", "/b/d"},
	}
	for in, want := range cases {
		if got := posixglob.ExpandBraces(in); !reflect.DeepEqual(got, want) {
			t.Errorf("expandBraces(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExpandGlob(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"cpu0/online", "cpu1/online", "cpu1/x", ".hidden/online", "cpufreq"} {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, nil, 0o644)
	}
	os.Symlink("nowhere", filepath.Join(root, "dangling.lock"))
	rel := func(ps []string) []string {
		var out []string
		for _, p := range ps {
			out = append(out, strings.TrimPrefix(p, root+"/"))
		}
		return out
	}
	cases := map[string][]string{
		"/cpu*/online":     {"cpu0/online", "cpu1/online"}, // cpufreq is no directory
		"/*":               {"cpu0", "cpu1", "cpufreq", "dangling.lock"},
		"/.*":              {".hidden"}, // never . or .. (systemd#5644)
		"/*/online":        {"cpu0/online", "cpu1/online"},
		"/.*/online":       {".hidden/online"},
		"/cpu[01]/x":       {"cpu1/x"},
		"/cpu{0,1}/on?ine": {"cpu0/online", "cpu1/online"},
		"/nothing*":        nil,
		"/*.lock":          {"dangling.lock"}, // lstat: a dangling link exists
		"/cpu?/missing":    nil,
		"/[c-]*":           {"cpu0", "cpu1", "cpufreq"}, // a trailing - is literal
		"/\\.*":            {".hidden"},                 // an escaped dot spells the dot
		"/*/":              {"cpu0", "cpu1"},            // a trailing slash: directories only
	}
	for pat, want := range cases {
		if got := rel(expandGlob(root + pat)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %q, want %q", pat, got, want)
		}
	}
}

// z expands its glob; r keeps a glob-looking path literal.
func TestApplyGlob(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "a.conf"), filepath.Join(root, "b.conf")
	os.WriteFile(a, nil, 0o600)
	os.WriteFile(b, nil, 0o600)
	if err := apply(entry{kind: "z", path: filepath.Join(root, "*.conf"), mode: 0o640, modeSet: true, uid: -1, gid: -1}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{a, b} {
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o640 {
			t.Errorf("%s: mode %v after z on a glob", p, fi.Mode().Perm())
		}
	}
	if err := apply(entry{kind: "r", path: filepath.Join(root, "*.conf")}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a); err != nil {
		t.Errorf("r expanded a glob: %v", err)
	}
	// No match is not an error.
	if err := apply(entry{kind: "z", path: filepath.Join(root, "none*"), mode: 0o640, modeSet: true, uid: -1, gid: -1}); err != nil {
		t.Errorf("z on a glob matching nothing: %v", err)
	}
}

// Thirty {a,b} are a billion patterns; the expansion stops at the cap
// instead of spending the boot on one line.
func TestExpandBracesBounded(t *testing.T) {
	if got := expandGlob("/x/" + strings.Repeat("{a,b}", 30) + "*"); got != nil {
		t.Errorf("an exploding brace pattern matched %d paths", len(got))
	}
	if n := len(posixglob.ExpandBraces(strings.Repeat("{a,b}", 30))); n > 2*posixglob.MaxBraceExpansions {
		t.Errorf("expansion went to %d patterns", n)
	}
}

func FuzzGlobPattern(f *testing.F) {
	for _, s := range []string{"/a/{b,c}*", "[!a]*", "[]]", "[[:digit:]x]", "{a,{b,c}}d", `\{*`, "[", "{,}", "[-a]", "[a-]"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 256 {
			return
		}
		pats := posixglob.ExpandBraces(s)
		if len(pats) == 0 {
			t.Fatalf("expandBraces(%q) gave nothing", s)
		}
		for _, p := range pats {
			_, _ = filepath.Match(posixglob.Pattern(p), "name")
		}
	})
}

// A line's trailing slash is dropped before the glob, as systemd's
// path_simplify drops it: z /x/*/ adjusts files as well as directories.
func TestApplyGlobTrailingSlash(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "f")
	os.WriteFile(f, nil, 0o600)
	if err := apply(entry{kind: "z", path: root + "/*/", mode: 0o640, modeSet: true, uid: -1, gid: -1}); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(f); fi.Mode().Perm() != 0o640 {
		t.Errorf("z /x/*/ left the file at %v", fi.Mode().Perm())
	}
}
