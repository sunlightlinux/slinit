package confdir

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplace(t *testing.T) {
	dirs := []string{"/usr/lib/x.d", "/run/x.d", "/etc/x.d"}
	for _, c := range []struct {
		name, replace string
		all, want     map[string]string
	}{
		{"in place", "/usr/lib/x.d/b.conf",
			map[string]string{"a.conf": "/usr/lib/x.d/a.conf", "b.conf": "/usr/lib/x.d/b.conf"},
			map[string]string{"a.conf": "/usr/lib/x.d/a.conf", "b.conf": "one", "b.conf~001": "two"}},
		{"not installed yet", "/usr/lib/x.d/b.conf",
			map[string]string{"a.conf": "/usr/lib/x.d/a.conf"},
			map[string]string{"a.conf": "/usr/lib/x.d/a.conf", "b.conf": "one", "b.conf~001": "two"}},
		{"overridden in /etc", "/usr/lib/x.d/b.conf",
			map[string]string{"b.conf": "/etc/x.d/b.conf"},
			map[string]string{"b.conf": "/etc/x.d/b.conf"}},
		{"above the one in /usr/lib", "/etc/x.d/b.conf",
			map[string]string{"b.conf": "/usr/lib/x.d/b.conf"},
			map[string]string{"b.conf": "one", "b.conf~001": "two"}},
	} {
		got := Replace(c.all, dirs, c.replace, map[string]string{"0000": "one", "0001": "two"})
		if !maps.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestCat(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a := write("a.conf", "# about a\n\n  # more\nd /a\n;x\n")
	b := write("b.conf", "d /b") // no newline at the end
	empty := write("empty.conf", "")
	null, link := filepath.Join(dir, "null.conf"), filepath.Join(dir, "link.conf")
	if err := errors.Join(os.Symlink("/dev/null", null), os.Symlink("b.conf", link)); err != nil {
		t.Fatal(err)
	}
	files := []string{a, b, empty, null, link}
	tail := "\n# " + b + "\nd /b\n\n# " + empty + " is a mask.\n\n# " + null + " is a mask.\n\n# " + link + " -> " + b + "\nd /b\n"
	for tldr, want := range map[bool]string{
		false: "# " + a + "\n# about a\n\n  # more\nd /a\n;x\n" + tail,
		true:  "# " + a + "\nd /a\n;x\n" + tail,
	} {
		var out strings.Builder
		if err := Cat(&out, files, tldr); err != nil || out.String() != want {
			t.Errorf("Cat(tldr %v) = %v:\n%s\nwant:\n%s", tldr, err, out.String(), want)
		}
	}
	// One that cannot be read is an error; the rest is still printed.
	var out strings.Builder
	err = Cat(&out, []string{filepath.Join(dir, "missing"), b}, false)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(out.String(), "d /b\n") {
		t.Errorf("missing file: %v, %q", err, out.String())
	}
}
