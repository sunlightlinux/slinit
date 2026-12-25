package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nstest"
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

// One bad line no longer drops its file; %m before the machine ID exists
// skips only its line.
func TestParseFileKeepsGoodLines(t *testing.T) {
	dir := t.TempDir()
	old := machineIDPath
	machineIDPath = filepath.Join(dir, "machine-id")
	t.Cleanup(func() { machineIDPath = old })
	os.WriteFile(machineIDPath, []byte("uninitialized\n"), 0o644)
	conf := filepath.Join(dir, "t.conf")
	os.WriteFile(conf, []byte("d /run/a\nd /var/log/journal/%m\nd? /bad\nd /run/b\n"), 0o644)
	var warn strings.Builder
	es, unused, bad, err := parseFile(conf, &warn)
	if err != nil || len(es) != 2 || bad != 1 {
		t.Fatalf("entries %d bad %d err %v; warnings:\n%s", len(es), bad, err, warn.String())
	}
	// Both refuse a purge; the second still names its path.
	if len(unused) != 2 || unused[0].path != "" || unused[1].path != "/bad" {
		t.Errorf("the lines not used: %+v", unused)
	}
	if !strings.Contains(warn.String(), "skipping the line") {
		t.Errorf("no skip message for %%m: %s", warn.String())
	}
}

// Specifiers apply to f/F/w arguments after the escapes; %D and %q exist.
func TestSpecifiersInWriteArgs(t *testing.T) {
	e, err := parseLine(`w /p - - - - 100%%`)
	if err != nil || e.arg != "100%" {
		t.Errorf("w 100%%%%: %q %v", e.arg, err)
	}
	if v, err := expandSpecifiers("%D"); err != nil || v != "/usr/share" {
		t.Errorf("%%D: %q %v", v, err)
	}
	if _, err := expandSpecifiers("%q"); err != nil {
		t.Errorf("%%q: %v", err)
	}
}

// L? skips a link whose target is missing.
func TestLinkIgnoreMissing(t *testing.T) {
	dir := t.TempDir()
	l := filepath.Join(dir, "l")
	if err := apply(entry{kind: "L", ignoreMissing: true, path: l, arg: filepath.Join(dir, "nope")}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(l); err == nil {
		t.Error("L? created a link to a missing target")
	}
}

// F with :MODE leaves an existing file's mode; C with :MODE sets it on
// the target it creates; C+ keeps an existing directory's mode.
func TestCreationOnlyModes(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f")
	os.WriteFile(f, []byte("x"), 0o640)
	os.Chmod(f, 0o640)
	if err := apply(entry{kind: "F", path: f, mode: 0o600, modeOnCreate: true, uid: -1, gid: -1}); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(f); st.Mode().Perm() != 0o640 {
		t.Errorf("F :0600 on an existing file gave %v", st.Mode().Perm())
	}

	src := filepath.Join(dir, "src")
	os.WriteFile(src, []byte("s"), 0o644)
	dst := filepath.Join(dir, "dst")
	if err := apply(entry{kind: "C", path: dst, arg: src, mode: 0o600, modeSet: true, modeOnCreate: true, uid: -1, gid: -1}); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(dst); st.Mode().Perm() != 0o600 {
		t.Errorf("C :0600 on a created file gave %v", st.Mode().Perm())
	}

	stree := filepath.Join(dir, "stree")
	os.MkdirAll(filepath.Join(stree, "sub"), 0o755)
	os.WriteFile(filepath.Join(stree, "sub", "n"), []byte("n"), 0o644)
	dtree := filepath.Join(dir, "dtree")
	os.MkdirAll(filepath.Join(dtree, "sub"), 0o700)
	os.Chmod(filepath.Join(dtree, "sub"), 0o700)
	if err := apply(entry{kind: "C", plus: true, path: dtree, arg: stree, uid: -1, gid: -1, keepMode: true}); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(filepath.Join(dtree, "sub")); st.Mode().Perm() != 0o700 {
		t.Errorf("C+ re-moded an existing directory to %v", st.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dtree, "sub", "n")); err != nil {
		t.Errorf("C+ did not merge: %v", err)
	}
}

// A copy given another owner loses setuid and setgid.
func TestCopyPermDropsSetuid(t *testing.T) {
	st := unix.Stat_t{Mode: unix.S_IFREG | 0o4755, Uid: 1000, Gid: 1000}
	if p := copyPerm(&st, 0, 0); p != 0o755 {
		t.Errorf("owner change kept %o", p)
	}
	if p := copyPerm(&st, 1000, 1000); p != 0o4755 {
		t.Errorf("same owner lost setuid: %o", p)
	}
}

// A d or f line without a mode or owner leaves an existing inode's own:
// it used to chmod it to 0755 (0644) and chown it to root on every run.
func TestDefaultsLeaveExistingAlone(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "svc")
	os.Mkdir(dir, 0o700)
	os.Chmod(dir, 0o700)
	e, err := parseLine("d " + dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(e); err != nil {
		t.Fatalf("d on an existing directory: %v", err)
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Errorf("mode changed to %v", st.Mode().Perm())
	}
	f := filepath.Join(dir, "state")
	os.WriteFile(f, nil, 0o600)
	os.Chmod(f, 0o600)
	e, _ = parseLine("f " + f)
	if err := apply(e); err != nil {
		t.Fatalf("f on an existing file: %v", err)
	}
	if st, _ := os.Stat(f); st.Mode().Perm() != 0o600 {
		t.Errorf("file mode changed to %v", st.Mode().Perm())
	}
	// A new one gets the defaults.
	n := filepath.Join(dir, "new")
	e, _ = parseLine("d " + n + " - - -")
	e.uid, e.gid = -1, -1 // not root here
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(n); st.Mode().Perm() != 0o755 {
		t.Errorf("new directory mode %v, want 0755", st.Mode().Perm())
	}
}

// p makes a FIFO, keeps one that is there, and with p+ replaces a file;
// c/b need MAJOR:MINOR.
func TestFIFOAndNodes(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "sub", "fifo")
	e, err := parseLine("p " + f + " 0600 - - -")
	if err != nil {
		t.Fatal(err)
	}
	e.uid, e.gid = -1, -1
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(f)
	if err != nil || st.Mode()&os.ModeNamedPipe == 0 || st.Mode().Perm() != 0o600 {
		t.Fatalf("p: %v %v", st, err)
	}
	if err := apply(e); err != nil {
		t.Errorf("p over an existing FIFO: %v", err)
	}
	plain := filepath.Join(dir, "plain")
	os.WriteFile(plain, nil, 0o644)
	e.path = plain
	if err := apply(e); err == nil {
		t.Error("p over a regular file without + succeeded")
	}
	e.plus = true
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Lstat(plain); st.Mode()&os.ModeNamedPipe == 0 {
		t.Error("p+ did not replace the file")
	}
	if err := apply(entry{kind: "c", path: filepath.Join(dir, "x"), arg: "bogus"}); err == nil {
		t.Error("c without MAJOR:MINOR accepted")
	}
}

// h's argument: +/-/= and systemd's letters; an attribute the file
// system cannot take skips the line instead of failing it.
func TestAttrs(t *testing.T) {
	v, m, err := parseAttrs("+C")
	if err != nil || v != 0x800000 || m != 0x800000 {
		t.Errorf("+C: %#x %#x %v", v, m, err)
	}
	v, m, err = parseAttrs("-i")
	if err != nil || v != 0 || m != 0x10 {
		t.Errorf("-i: %#x %#x %v", v, m, err)
	}
	if v, m, err = parseAttrs("=a"); err != nil || v != 0x20 || m&0x10 == 0 {
		t.Errorf("=a: %#x %#x %v", v, m, err)
	}
	for _, bad := range []string{"", "+", "+Z"} {
		if _, _, err := parseAttrs(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	f := filepath.Join(t.TempDir(), "f")
	os.WriteFile(f, nil, 0o644)
	err = apply(entry{kind: "h", path: f, arg: "+C"})
	var skip errSkipped
	if err != nil && !asSkip(err, &skip) {
		t.Errorf("h +C failed rather than skipped: %v", err)
	}
	if err := apply(entry{kind: "h", path: filepath.Join(t.TempDir(), "missing"), arg: "+d"}); err != nil {
		t.Errorf("h on a missing path: %v", err)
	}
}

func TestUnderPrefixes(t *testing.T) {
	for _, c := range []struct {
		path      string
		pre, excl []string
		want      bool
	}{
		{"/run/x", nil, nil, true},
		{"/run/x", []string{"/run"}, nil, true},
		{"/runner", []string{"/run"}, nil, false},
		{"/run/other/a", []string{"/run"}, []string{"/run/other"}, false},
		{"/var/x", []string{"/run", "/var"}, nil, true},
	} {
		if got := underPrefixes(c.path, c.pre, c.excl); got != c.want {
			t.Errorf("%s %v %v: %v", c.path, c.pre, c.excl, got)
		}
	}
}

// p+ keeps a FIFO that is already there (a reader may be on it); H walks
// past a socket and a FIFO without opening them.
func TestNodeKeepAndAttrsSkipSpecials(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "fifo")
	unix.Mkfifo(f, 0o600)
	var before unix.Stat_t
	unix.Stat(f, &before)
	if err := apply(entry{kind: "p", plus: true, path: f, mode: 0o600, uid: -1, gid: -1}); err != nil {
		t.Fatal(err)
	}
	var after unix.Stat_t
	unix.Stat(f, &after)
	if before.Ino != after.Ino {
		t.Error("p+ recreated a FIFO that was already there")
	}

	sock := filepath.Join(dir, "sock")
	fd, _ := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	defer unix.Close(fd)
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: sock}); err != nil {
		t.Fatal(err)
	}
	err := apply(entry{kind: "H", path: dir, arg: "+d"})
	var skip errSkipped
	if err != nil && !asSkip(err, &skip) {
		t.Errorf("H over a tree with a socket and a FIFO: %v", err)
	}
}

// Without CAP_CHOWN a copy cannot keep a foreign owner: the chown would
// fail and stop the copy half-way, so the copy is the invoking user's,
// unless the line names the owner.
func TestCopyOwnerWithoutChown(t *testing.T) {
	old := canChown
	t.Cleanup(func() { canChown = old })
	foreign := &unix.Stat_t{Uid: 12345, Gid: 54321}

	canChown = func() bool { return true }
	if u, g := copyOwner(foreign, entry{uid: -1, gid: -1}); u != 12345 || g != 54321 {
		t.Errorf("with CAP_CHOWN: %d:%d, want the source's", u, g)
	}
	canChown = func() bool { return false }
	if u, g := copyOwner(foreign, entry{uid: -1, gid: -1}); u != os.Geteuid() || g != os.Getegid() {
		t.Errorf("without CAP_CHOWN: %d:%d, want the invoking user's", u, g)
	}
	if u, g := copyOwner(foreign, entry{uid: 7, gid: -1}); u != 7 || g != os.Getegid() {
		t.Errorf("explicit user: %d:%d, want 7 and the invoking group", u, g)
	}
}

// A column may be quoted with ' or "; an empty one is an empty column.
// Where a ' was an ordinary character before 4.21.0 (inside a word, in
// the Argument) it still is.
func TestSplitFieldsQuotes(t *testing.T) {
	for line, want := range map[string]string{
		`d '/tmp/a b' 0755 - -`:           "d|/tmp/a b|0755|-|-",
		`d "/tmp/a b" 0755 - -`:           "d|/tmp/a b|0755|-|-",
		`d '/tmp/"x"' 0755`:               `d|/tmp/"x"|0755`,
		`d '/tmp/a'b' c' 0755`:            "d|/tmp/ab c|0755",
		`d /t/it's 0750 - -`:              "d|/t/it's|0750|-|-",
		`d /t/'a' 0750`:                   "d|/t/'a'|0750",
		`w /x - - - - it's`:               "w|/x|-|-|-|-|it's",
		`w /x - - - - 'a' b`:              "w|/x|-|-|-|-|'a'|b",
		`f '/a b' - - - - say "hi there"`: "f|/a b|-|-|-|-|say|hi there",
		`w /x - - - - say "hi there`:      "w|/x|-|-|-|-|say|hi there",
		`f /x 0600 - - '' data`:           "f|/x|0600|-|-||data",
		`f /x '' "" '' "" data`:           "f|/x|||||data",
		`w /x - - - - "" b`:               "w|/x|-|-|-|-|b",
	} {
		f, rest, _, err := splitColumns(line)
		f = append(f, argWords(rest)...)
		if got := strings.Join(f, "|"); err != nil || got != want {
			t.Errorf("%s: %q (%v), want %q", line, got, err, want)
		}
	}
}

// Quoting that cannot be what was meant fails the line instead of
// shifting or swallowing what follows.
func TestParseLineQuotes(t *testing.T) {
	for _, line := range []string{
		`d '/t/a 0750 - -`,
		`d "/t/a 0750 - -`,
		`d /t/5"disk 0750 - -`,
		`f /t/a 0644 - - 'x data`,
		`f /t/a 0644 0 0 'hello world'`, // the Age column left out
		`'' /t/a`,
		`d '' 0755`,
		`d t/a 0755`,
		`x t/*`,
	} {
		if e, err := parseLine(line); err == nil {
			t.Errorf("%s: accepted as %+v", line, e)
		}
	}
	e, err := parseLine(`f /t/a '' '' '' '' data`)
	if err != nil || e.arg != "data" || !e.modeDefault || !e.uidDefault || !e.gidDefault || e.age != "" {
		t.Errorf("empty columns: %+v (%v)", e, err)
	}
	e, err = parseLine(`f '/t/a b' 0600 0 0 '1 d' data`)
	if err != nil || e.path != "/t/a b" || e.age != "1 d" || e.arg != "data" {
		t.Errorf("quoted path and age: %+v (%v)", e, err)
	}
}

// An empty quoted column is warned about with its file and line, and the
// line still counts; one in the Argument is none of it.
func TestEmptyColumnWarns(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "a.conf")
	os.WriteFile(conf, []byte("d /a \"\" 0 0\nd /b - 0 0\nf /c 0644 0 0 '' data\nw /d - - - - \"\" x\n"), 0o644)
	var warn strings.Builder
	es, _, bad, err := parseFile(conf, &warn)
	if err != nil || bad != 0 || len(es) != 4 {
		t.Fatalf("%d lines, %d bad, %v", len(es), bad, err)
	}
	lines := strings.Split(strings.TrimSpace(warn.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], conf+":1: warning: an empty quoted column counts as") ||
		!strings.Contains(lines[1], conf+":3: warning: ") {
		t.Errorf("warnings: %q", lines)
	}
}

// The whole copy goes by that rule, files, directories and links alike.
func TestCopyForeignWithoutChown(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("chroots, only inside a namespace of the test's own")
	}
	old := canChown
	t.Cleanup(func() { canChown = old })
	canChown = func() bool { return false }
	// A root of its own: the host's /tmp is not root's in here.
	if err := unix.Chroot(t.TempDir()); err != nil {
		t.Fatalf("chroot: %v", err)
	}
	os.Chdir("/")
	const src = "/src"
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("f", filepath.Join(src, "sub", "l")); err != nil {
		t.Fatal(err)
	}
	paths := []string{"", "sub", "sub/f", "sub/l"}
	for _, p := range paths {
		if err := os.Lchown(filepath.Join(src, p), 1, 2); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		columns  string
		uid, gid uint32
	}{{"- - -", uint32(os.Geteuid()), uint32(os.Getegid())}, {"- 3 -", 3, uint32(os.Getegid())}} {
		dst := "/dst" + tc.columns[2:3]
		e, err := parseLine("C " + dst + " " + tc.columns + " - " + src)
		if err != nil {
			t.Fatal(err)
		}
		if err := apply(e); err != nil {
			t.Fatal(err)
		}
		for _, p := range paths {
			var st unix.Stat_t
			if err := unix.Lstat(filepath.Join(dst, p), &st); err != nil || st.Uid != tc.uid || st.Gid != tc.gid {
				t.Errorf("%q of %s: owner %d:%d (%v), want %d:%d", p, tc.columns, st.Uid, st.Gid, err, tc.uid, tc.gid)
			}
		}
	}
}
