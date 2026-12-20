package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestExpandEnvironment(t *testing.T) {
	get := func(n string) string { return map[string]string{"FOO": "foo", "PATH": "/bin"}[n] }
	for in, want := range map[string]string{
		"":                       "",
		"plain":                  "plain",
		"/opt/bin:$PATH":         "/opt/bin:/bin",
		"${FOO}bar$FOO-x":        "foobarfoo-x",
		"$UNSET.":                ".",
		"$$FOO $${FOO}":          "$FOO ${FOO}",
		"/lib${LDP:+:$LDP}":      "/lib",
		"/lib${FOO:+:$FOO}":      "/lib:foo",
		"/s:${XDD:-/usr/share/}": "/s:/usr/share/",
		"/s:${FOO:-/usr/share/}": "/s:foo",
		"${A:-${B:-$FOO}}/x":     "foo/x",
		"$":                      "$",
		"5$ and $.":              "5$ and $.",
		"${FOO":                  "${FOO",
		"${FOO:?no} $FOO":        "${FOO:?no} foo",
		"${A:-open $FOO":         "${A:-open foo",
		"${FOO:":                 "${FOO:",
		"${not a name}|${}|$1|":  "|||",
	} {
		if got := expandEnvironment(in, get); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestReadEnvironmentD(t *testing.T) {
	root := t.TempDir()
	user, etc, lib := filepath.Join(root, "user"), filepath.Join(root, "etc"), filepath.Join(root, "lib")
	for _, d := range []string{user, etc, lib} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(to, path string) {
		t.Helper()
		if err := os.Symlink(to, path); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(lib, "10-a.conf"), "A=lib\nORDER=10\n")
	write(filepath.Join(lib, "60-flatpak.conf"), "XDG_DATA_DIRS=/flat:${XDG_DATA_DIRS:-/usr/share}\n")
	write(filepath.Join(lib, "70-masked.conf"), "MASKED=1\n")
	write(filepath.Join(lib, "71-emptied.conf"), "EMPTIED=1\n")
	write(filepath.Join(etc, "20-b.conf"), "# comment\nORDER=20\nB=$A-b\n2BAD=x\nno assignment\n")
	link("/dev/null", filepath.Join(etc, "70-masked.conf"))
	write(filepath.Join(etc, "71-emptied.conf"), "")
	write(filepath.Join(etc, "30-not-conf.txt"), "TXT=1\n")
	link("/nonexistent/environment", filepath.Join(etc, "99-environment.conf"))
	write(filepath.Join(user, "10-a.conf"), "A=\"user's own\" \nPATH=$HOME/bin:$PATH\n")

	var warnings []string
	warn := func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
	getenv := func(n string) string { return map[string]string{"HOME": "/home/u", "PATH": "/bin"}[n] }
	dirs := []string{user, etc, filepath.Join(root, "absent"), lib}
	got := readEnvironmentD(dirs, getenv, warn)
	want := map[string]string{
		"A": "user's own", "B": "user's own-b", "ORDER": "20",
		"PATH": "/home/u/bin:/bin", "XDG_DATA_DIRS": "/flat:/usr/share",
	}
	if !maps.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings: %q", warnings)
	}

	// What is no file is left out, and does not hold the start up.
	if err := syscall.Mkfifo(filepath.Join(user, "50-fifo.conf"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readEnvironmentD(dirs, getenv, warn); !maps.Equal(got, want) {
		t.Errorf("with a fifo: %q", got)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "50-fifo.conf") {
		t.Errorf("warnings: %q", warnings)
	}
}

// KEY= with nothing after it is ignored, as by systemd: a value set before
// stays. One that expands to nothing is set.
func TestEnvironmentDEmptyValue(t *testing.T) {
	dir := t.TempDir()
	text := "A=1\nA=\nB=\nC=1\nC=$NONE\nD=1\nD=\"\"\n"
	if err := os.WriteFile(filepath.Join(dir, "a.conf"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	got := readEnvironmentD([]string{dir}, func(string) string { return "" }, t.Errorf)
	if want := map[string]string{"A": "1", "C": "", "D": "1"}; !maps.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Values made of each other do not grow without end.
func TestEnvironmentDValueBounded(t *testing.T) {
	dir := t.TempDir()
	text := "A=0123456789abcdef\n" + strings.Repeat("A=$A$A$A$A\n", 12) + "B=ok\n"
	if err := os.WriteFile(filepath.Join(dir, "a.conf"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	warned := 0
	got := readEnvironmentD([]string{dir}, func(string) string { return "" }, func(string, ...any) { warned++ })
	if n := len(got["A"]); n != 16<<12 || got["B"] != "ok" || warned != 6 {
		t.Errorf("A has %d bytes, B is %q, %d warnings", n, got["B"], warned)
	}
}
