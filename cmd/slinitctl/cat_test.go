package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// `slinitctl cat` prints what the daemon loaded the service from and
// what applies on top of it: for a systemd unit, its drop-ins and the
// slinit description it reads as; for a slinit file, its .override.
func TestCatShowsTheServiceFiles(t *testing.T) {
	set, conn := editTestDaemon(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "web.service"), []byte("[Service]\nExecStart=/usr/bin/web\nMemoryMax=1G\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, "web.service.d"), 0o755)
	os.WriteFile(filepath.Join(dir, "web.service.d", "override.conf"), []byte("[Service]\nExecStart=\nExecStart=/usr/local/bin/web\n"), 0o644)
	addEditTestService(set, "web", dir)

	var out bytes.Buffer
	if err := cmdCat(conn, []string{"web"}, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"# " + filepath.Join(dir, "web.service") + "\n[Service]\nExecStart=/usr/bin/web\n",
		"# " + filepath.Join(dir, "web.service.d", "override.conf") + "\n",
		"# slinit reads it as:\n",
		"command = /usr/local/bin/web\n",
		"cgroup-memory-max = 1073741824\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if strings.Index(got, "override.conf") > strings.Index(got, "slinit reads it as") {
		t.Errorf("the drop-in comes after the translation:\n%s", got)
	}

	os.WriteFile(filepath.Join(dir, "plain"), []byte("type = internal\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "plain.override"), []byte("description = x\n"), 0o644)
	addEditTestService(set, "plain", dir)
	out.Reset()
	if err := cmdCat(conn, []string{"plain"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "type = internal\n") || !strings.Contains(got, "plain.override\ndescription = x\n") {
		t.Errorf("slinit file and its override:\n%s", got)
	}
}

func TestParseCleanArgs(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		what  uint8
		names []string
		bad   bool
	}{
		{args: []string{"a"}, what: control.CleanDefault, names: []string{"a"}},
		{args: []string{"--what=state,cache", "a", "b"}, what: control.CleanState | control.CleanCache, names: []string{"a", "b"}},
		{args: []string{"--what", "logs", "--what=fdstore", "a"}, what: control.CleanLogs | control.CleanFDStore, names: []string{"a"}},
		{args: []string{"--what=state", "--what=", "a"}, what: control.CleanDefault, names: []string{"a"}},
		{args: []string{"--what=all", "a"}, what: control.CleanAll, names: []string{"a"}},
		{args: []string{"--what=bogus", "a"}, bad: true},
		{args: []string{"--what=state"}, bad: true},
		{args: []string{"-x", "a"}, bad: true},
	} {
		what, names, err := parseCleanArgs(tc.args)
		if tc.bad {
			if err == nil {
				t.Errorf("%q: accepted", tc.args)
			}
			continue
		}
		if err != nil || what != tc.what || strings.Join(names, ",") != strings.Join(tc.names, ",") {
			t.Errorf("%q: what=%b names=%q err=%v, want what=%b names=%q", tc.args, what, names, err, tc.what, tc.names)
		}
	}
}

// For a user instance, cat reads a systemd unit as slinit -u loads it:
// %t is the user's $XDG_RUNTIME_DIR, not /run.
func TestCatUserScope(t *testing.T) {
	set, conn := editTestDaemon(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "pw.service"), []byte("[Service]\nExecStart=/usr/bin/pw %t/pw.sock\n"), 0o644)
	addEditTestService(set, "pw", dir)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/77")
	for user, want := range map[bool]string{true: "command = /usr/bin/pw /run/user/77/pw.sock\n", false: "command = /usr/bin/pw /run/pw.sock\n"} {
		catUserScope = user
		var out bytes.Buffer
		if err := cmdCat(conn, []string{"pw"}, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("user=%v: no %q in:\n%s", user, want, out.String())
		}
	}
	catUserScope = false
}

// An instance read from its template: cat shows the template, the
// instance's drop-in and the translation for the instance, and
// is-enabled finds it; a mask of the template masks it.
func TestCatAndFindTemplateInstance(t *testing.T) {
	set, conn := editTestDaemon(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "get@.service"), []byte("[Service]\nExecStart=/bin/get %i\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, "get@tty1.service.d"), 0o755)
	os.WriteFile(filepath.Join(dir, "get@tty1.service.d", "o.conf"), []byte("[Service]\nMemoryMax=1G\n"), 0o644)
	addEditTestService(set, "get@tty1", dir)

	var out bytes.Buffer
	if err := cmdCat(conn, []string{"get@tty1"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"get@.service\n", "get@tty1.service.d/o.conf\n", "command = /bin/get tty1\n", "cgroup-memory-max = 1073741824\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}

	if f, m := findSystemdUnit("get@tty1", []string{dir}); !f || m {
		t.Errorf("get@tty1: found %v masked %v, want found", f, m)
	}
	if f, _ := findSystemdUnit("other@tty1", []string{dir}); f {
		t.Error("other@tty1 found, with no template")
	}
	over := t.TempDir()
	if err := os.Symlink("/dev/null", filepath.Join(over, "get@.service")); err != nil {
		t.Fatal(err)
	}
	if f, m := findSystemdUnit("get@tty1", []string{over, dir}); f || !m {
		t.Errorf("template masked: found %v masked %v, want masked", f, m)
	}
}
