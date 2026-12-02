package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeEditor is a shell editor that replaces the file with each of
// versions in turn, one per run, counting runs in dir/n.
func fakeEditor(t *testing.T, versions ...string) string {
	t.Helper()
	dir := t.TempDir()
	for i, v := range versions {
		if err := os.WriteFile(filepath.Join(dir, "v"+string(rune('0'+i))), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(dir, "ed.sh")
	body := "#!/bin/sh\nn=$(cat " + dir + "/n 2>/dev/null || echo 0)\ncp " + dir + "/v$n \"$1\"\necho $((n+1)) > " + dir + "/n\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestEditUntilValid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "svc")
	validate := descriptionValidator("svc", path)
	good := "type = process\ncommand = /bin/true\n"
	bad := "type = process\ncommand = /bin/true\nno-such-setting = 1\n"

	// A valid edit comes back as written.
	got, err := editUntilValid(fakeEditor(t, good), "svc", []byte("x"), validate, false, strings.NewReader(""), new(strings.Builder))
	if err != nil || string(got) != good {
		t.Fatalf("valid edit: %q %v", got, err)
	}
	// Not a terminal: an edit that does not parse is refused at once.
	var out strings.Builder
	if _, err := editUntilValid(fakeEditor(t, bad), "svc", []byte(good), validate, false, strings.NewReader(""), &out); err == nil {
		t.Fatal("an edit that does not parse was accepted")
	}
	if !strings.Contains(out.String(), "does not parse") {
		t.Errorf("no reason given: %q", out.String())
	}
	// A terminal: offered again, and the second edit is taken.
	got, err = editUntilValid(fakeEditor(t, bad, good), "svc", []byte(good), validate, true, strings.NewReader("\n"), new(strings.Builder))
	if err != nil || string(got) != good {
		t.Fatalf("re-edit: %q %v", got, err)
	}
	// ... or declined.
	if _, err := editUntilValid(fakeEditor(t, bad), "svc", []byte(good), validate, true, strings.NewReader("n\n"), new(strings.Builder)); err == nil {
		t.Fatal("declined re-edit was accepted")
	}
	// An editor that fails changes nothing.
	if _, err := editUntilValid("false", "svc", []byte(good), validate, false, strings.NewReader(""), new(strings.Builder)); err == nil {
		t.Fatal("a failing editor was accepted")
	}
}

func TestOverlayValidator(t *testing.T) {
	dir := t.TempDir()
	desc := filepath.Join(dir, "svc")
	if err := os.WriteFile(desc, []byte("type = process\ncommand = /bin/true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v := overlayValidator("svc", desc)
	if err := v([]byte("# tweak\nrestart = yes\n")); err != nil {
		t.Errorf("valid overlay refused: %v", err)
	}
	if err := v([]byte("no-such-setting = 1\n")); err == nil {
		t.Error("an overlay that does not parse was accepted")
	}
}

func TestInstallFileKeepsModeAndReplacesAtomically(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "svc")
	if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := installFile(p, []byte("new")); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	st, _ := os.Stat(p)
	if string(b) != "new" || st.Mode().Perm() != 0o600 {
		t.Errorf("got %q mode %v, want new 0600", b, st.Mode().Perm())
	}
	// A first overlay: directory made, 0644.
	q := filepath.Join(dir, "conf.d", "svc")
	if err := installFile(q, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(q); err != nil || st.Mode().Perm() != 0o644 {
		t.Errorf("new file: %v %v", st, err)
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".slinitctl-edit-") {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
}

// A description that is a link (to a packaged file) is replaced where it
// points; the link stays a link. Renaming over the link made it a
// private copy that package updates no longer reached.
func TestInstallFileThroughASymlink(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "lib", "svc")
	os.MkdirAll(filepath.Dir(pkg), 0o755)
	os.WriteFile(pkg, []byte("old"), 0o644)
	link := filepath.Join(dir, "etc-svc")
	if err := os.Symlink(pkg, link); err != nil {
		t.Fatal(err)
	}
	if err := installFile(link, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(pkg); string(b) != "new" {
		t.Errorf("target = %q, want new", b)
	}
}

// A systemd unit is checked as the loader reads one, through the unit
// translation: the native parser refused every unit, so edit could not
// install any change to one.
func TestDescriptionValidatorSystemdUnit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "web.service")
	v := descriptionValidator("web", path)
	if err := v([]byte("[Service]\nType=simple\nExecStart=/bin/sleep 1\n")); err != nil {
		t.Errorf("a valid unit refused: %v", err)
	}
	// One the loader refuses: an ExecStart= systemd would refuse too
	// (an argument whose quote never closes).
	if err := v([]byte("[Service]\nExecStart=/bin/sh -c \"unterminated\n")); err == nil {
		t.Error("a unit the loader refuses was accepted")
	}
}
