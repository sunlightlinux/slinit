package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Modifiers follow the type letter; every line carrying one used to fail
// as an unsupported type.
func TestTypeModifiers(t *testing.T) {
	for line, want := range map[string]entry{
		"d- /p 0755 - - -":    {kind: "d", allowFail: true},
		"L+ /p - - - - /t":    {kind: "L", plus: true},
		"r! /p":               {kind: "r", boot: true},
		"f+! /p - - - - x":    {kind: "f", plus: true, boot: true},
		"d$ /p":               {kind: "d"},
		"z= /p":               {kind: "z"},
		"w^ /p - - - - cred":  {kind: "w", cred: true},
		"x /tmp/keep":         {kind: "x"},
		"C /etc/x":            {kind: "C"},
		"q /var/lib/machines": {kind: "q"},
	} {
		e, err := parseLine(line)
		if err != nil {
			t.Errorf("%q: %v", line, err)
			continue
		}
		if e.kind != want.kind || e.allowFail != want.allowFail || e.plus != want.plus || e.boot != want.boot || e.cred != want.cred {
			t.Errorf("%q: %+v", line, e)
		}
	}
	for _, bad := range []string{"d? /p", "d~ /p", "L^ /p - - - - x"} {
		if _, err := parseLine(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// ~: the argument is Base64.
	e, err := parseLine("f~ /p - - - - aGVsbG8K")
	if err != nil || e.arg != "hello\n" {
		t.Errorf("f~: %q %v", e.arg, err)
	}
}

func TestSpecifiers(t *testing.T) {
	dir := t.TempDir()
	old := machineIDPath
	machineIDPath = filepath.Join(dir, "machine-id")
	t.Cleanup(func() { machineIDPath = old })
	os.WriteFile(machineIDPath, []byte("0123456789abcdef0123456789abcdef\n"), 0o644)

	got, err := expandSpecifiers("%t/x-%m/%%/%S")
	if err != nil || got != "/run/x-0123456789abcdef0123456789abcdef/%//var/lib" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := expandSpecifiers("/a/%Y"); err == nil {
		t.Error("unknown specifier %Y accepted")
	}
	if _, err := parseLine("d /run/%Q"); err == nil {
		t.Error("a line with an unknown specifier parsed")
	}
}

// L+ replaces a symlink pointing elsewhere and a file, never a directory;
// plain L leaves what is there.
func TestLinkPlus(t *testing.T) {
	dir := t.TempDir()
	l := filepath.Join(dir, "l")
	os.Symlink("/old", l)
	if err := apply(entry{kind: "L", path: l, arg: "/new"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(l); got != "/old" {
		t.Errorf("plain L replaced the link: %q", got)
	}
	if err := apply(entry{kind: "L", plus: true, path: l, arg: "/new"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(l); got != "/new" {
		t.Errorf("L+ left %q", got)
	}
	d := filepath.Join(dir, "d")
	os.Mkdir(d, 0o755)
	if err := apply(entry{kind: "L", plus: true, path: d, arg: "/new"}); err == nil {
		t.Error("L+ removed a directory")
	}
}

// w+ appends.
func TestWritePlus(t *testing.T) {
	f := filepath.Join(t.TempDir(), "knob")
	os.WriteFile(f, []byte("a"), 0o644)
	if err := apply(entry{kind: "w", plus: true, path: f, arg: "b"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f); string(b) != "ab" {
		t.Errorf("w+ wrote %q", b)
	}
}

// C copies a tree when the target is missing, keeps an existing one, and
// skips a missing source.
func TestCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	os.MkdirAll(filepath.Join(src, "sub"), 0o750)
	os.WriteFile(filepath.Join(src, "sub", "f"), []byte("data"), 0o640)
	os.Symlink("f", filepath.Join(src, "sub", "l"))
	dst := filepath.Join(dir, "dst")

	e := entry{kind: "C", path: dst, arg: src, uid: -1, gid: -1, keepMode: true}
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "sub", "f")); string(b) != "data" {
		t.Errorf("copied file holds %q", b)
	}
	if l, _ := os.Readlink(filepath.Join(dst, "sub", "l")); l != "f" {
		t.Errorf("symlink copied as %q", l)
	}
	if st, _ := os.Stat(filepath.Join(dst, "sub", "f")); st.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
	os.WriteFile(filepath.Join(src, "sub", "f"), []byte("new"), 0o640)
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "sub", "f")); string(b) != "data" {
		t.Error("C overwrote an existing target")
	}
	e.arg = filepath.Join(dir, "nope")
	e.path = filepath.Join(dir, "dst2")
	var skip errSkipped
	if err := apply(e); err == nil || !asSkip(err, &skip) {
		t.Errorf("missing source: %v, want skipped", err)
	}
}

func asSkip(err error, s *errSkipped) bool {
	v, ok := err.(errSkipped)
	*s = v
	return ok
}

// e adjusts an existing directory and ignores a missing one.
func TestAdjust(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	if err := apply(entry{kind: "e", path: dir, mode: 0o700, uid: -1, gid: -1}); err != nil {
		t.Fatalf("missing path: %v", err)
	}
	os.Mkdir(dir, 0o755)
	if err := apply(entry{kind: "e", path: dir, mode: 0o700, uid: -1, gid: -1}); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
}

// ~MODE and :MODE, as tmpfiles.d(5) has them.
func TestModePrefixes(t *testing.T) {
	e, err := parseLine("d /p ~2750 - - -")
	if err != nil || !e.maskMode || e.mode != 0o2750 {
		t.Fatalf("~2750: %+v %v", e, err)
	}
	e, err = parseLine("d- /root :0700 - :0 -")
	if err != nil || !e.modeOnCreate || !e.gidOnCreate || e.mode != 0o700 {
		t.Fatalf(":0700: %+v %v", e, err)
	}
	// Masking: a file with no execute bits keeps none, and loses setgid.
	if got := maskedMode(0o2755, unix.S_IFREG|0o644); got != 0o644 {
		t.Errorf("masked %o, want 644", got)
	}
	if got := maskedMode(0o2750, unix.S_IFDIR|0o755); got != 0o2750 {
		t.Errorf("dir masked %o, want 2750", got)
	}

	dir := filepath.Join(t.TempDir(), "d")
	os.Mkdir(dir, 0o755)
	if err := apply(entry{kind: "d", path: dir, mode: 0o700, modeOnCreate: true, uid: -1, gid: -1}); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o755 {
		t.Errorf(":0700 changed an existing directory to %v", st.Mode().Perm())
	}
	fresh := filepath.Join(t.TempDir(), "n")
	if err := apply(entry{kind: "d", path: fresh, mode: 0o700, modeOnCreate: true, uid: -1, gid: -1}); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(fresh); st.Mode().Perm() != 0o700 {
		t.Errorf(":0700 on a new directory gave %v", st.Mode().Perm())
	}
}
