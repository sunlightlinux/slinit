package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// runPurge runs the tool's main with args in the directory root, with
// each file's "@" replaced by root, and returns the output and exit code.
func runPurge(t *testing.T, root string, files map[string]string, args ...string) (string, int) {
	t.Helper()
	confs := t.TempDir() // no comma in a subtest's name: --dirs splits there
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(confs, name), []byte(strings.ReplaceAll(text, "@", root)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	argv := []string{"--dirs=" + confs}
	for _, a := range args {
		argv = append(argv, strings.ReplaceAll(a, "@", root))
	}
	cmd := exec.Command(os.Args[0], argv...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "SLINIT_TMPFILES_MAIN=1")
	out, _ := cmd.CombinedOutput()
	return string(out), cmd.ProcessState.ExitCode()
}

// mktree makes files (and, with a trailing slash, directories) below root.
func mktree(t *testing.T, root string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		full := filepath.Join(root, p)
		dir := filepath.Dir(full)
		if strings.HasSuffix(p, "/") {
			dir = full
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if dir != full {
			if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// left lists what is below root, sorted, space-separated.
func left(t *testing.T, root string) string {
	t.Helper()
	var out []string
	filepath.WalkDir(root, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if p != root {
			out = append(out, strings.TrimPrefix(p, root+"/"))
		}
		return nil
	})
	sort.Strings(out)
	return strings.Join(out, " ")
}

// --purge removes what the lines marked $ create, and leaves what
// systemd-tmpfiles --purge leaves.
func TestPurge(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tree  string
		conf  string
		args  string // default: --purge a.conf
		left  string
		rc    int
		says  string
		files map[string]string
	}{
		{name: "marked lines only",
			tree: "gone/sub/f gone.txt keep/f",
			conf: "d$ @/gone\nf$ @/gone.txt\nd @/keep\nz$ @/keep\n",
			left: "keep keep/f"},
		{name: "another line's path stays with its parents",
			tree: "p/state/keep/db p/state/log p/state/g1 p/state/sub/x",
			conf: "d$ @/p/state\nx @/p/state/keep\nd @/p/state/keep 0700\nx @/p/state/g?\n",
			left: "p p/state p/state/g1 p/state/keep p/state/keep/db"},
		{name: "a nested marked line goes before its parent",
			tree: "p/a/b/f p/c/d/f",
			conf: "d$ @/p\nd$ @/p/a/b\ne$ @/p/c/*\n",
			left: ""},
		{name: "an x line inside a nested marked line",
			tree: "p/a/keep p/a/f p/f",
			conf: "d$ @/p\nd$ @/p/a\nx @/p/a/keep\n",
			left: "p p/a p/a/keep"},
		{name: "duplicate in a later file is ignored",
			tree:  "q/f",
			files: map[string]string{"a.conf": "d @/q 0700\n", "b.conf": "d$ @/q 0755\n"},
			args:  "--purge a.conf b.conf",
			left:  "q q/f", says: "conflicts with an earlier d line"},
		{name: "the same line marked is no conflict",
			tree: "q/f",
			conf: "d @/q 0700\nd$ @/q 0700\n",
			left: ""},
		{name: "a relative path fails the line",
			tree: "data/f", conf: "d$ data 0755\n",
			left: "data data/f", rc: 1, says: "not absolute"},
		{name: "a C line without its source did not make the target",
			tree: "mine", conf: "C$ @/mine - - - - @/nosuch\n",
			left: "mine", says: "skipped"},
		{name: "a C line with its source purges the copy",
			tree: "copy src", conf: "C$ @/copy - - - - @/src\n",
			left: "src"},
		{name: "a bad line refuses the whole purge",
			tree: "q/k/f r/f", conf: "d$ @/r\nd$ @/q\nx \"@/q/k\n",
			left: "q q/k q/k/f r r/f", rc: 1, says: "not purging"},
		{name: "a bad line in another named file too",
			tree:  "q/k/f",
			files: map[string]string{"a.conf": "d$ @/q\n", "b.conf": "x @/q/k 0x\n"},
			args:  "--purge --create a.conf b.conf",
			left:  "q q/k q/k/f", rc: 1, says: "not purging"},
		{name: "a named file that is not there too",
			tree: "q/f", conf: "d$ @/q\n", args: "--purge a.conf @/nosuch",
			left: "q q/f", rc: 1, says: "not purging"},
		{name: "a bad line in a file not named does not matter",
			tree:  "q/f",
			files: map[string]string{"a.conf": "d$ @/q\n", "b.conf": "x \"@/q\n"},
			left:  ""},
		{name: "a .. component is refused",
			tree: "v/f v/w/", conf: "d$ @/v/w/..\n",
			left: "v v/f v/w", rc: 1, says: "not purging"},
		{name: "a ! line waits for --boot",
			tree: "b/f", conf: "d$! @/b\n",
			left: "b b/f"},
		{name: "a ! line with --boot",
			tree: "b/f", conf: "d!$ @/b\n", args: "--purge --boot a.conf",
			left: ""},
		{name: "a configuration file must be named",
			tree: "b/f", conf: "d$ @/b\n", args: "--purge",
			left: "b b/f", rc: 2, says: "needs a configuration file"},
		{name: "an excluded prefix",
			tree: "b/f", conf: "d$ @/b\n", args: "--exclude-prefix=@/b --purge a.conf",
			left: "b b/f"},
		{name: "a dry run lists everything and removes nothing",
			tree: "b/sub/f b/keep", conf: "d$ @/b\nx @/b/keep\n", args: "--dry-run --purge a.conf",
			left: "b b/keep b/sub b/sub/f", says: "would remove @/b/sub/f\nwould remove directory @/b/sub\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			mktree(t, root, strings.Fields(tc.tree)...)
			if tc.files == nil {
				tc.files = map[string]string{"a.conf": tc.conf}
			}
			if tc.args == "" {
				tc.args = "--purge a.conf"
			}
			out, rc := runPurge(t, root, tc.files, strings.Fields(tc.args)...)
			if got := left(t, root); got != tc.left {
				t.Errorf("left %q, want %q", got, tc.left)
			}
			if says := strings.ReplaceAll(tc.says, "@", root); rc != tc.rc || !strings.Contains(out, says) {
				t.Errorf("exit %d, want %d and %q in:\n%s", rc, tc.rc, says, out)
			}
			if strings.Contains(out, "/keep\n") {
				t.Errorf("the dry run names a path it would keep:\n%s", out)
			}
		})
	}
}

// --remove and --clean go on past a line that does not parse, and leave
// its path, as far as it can be told.
func TestRemovalLeavesABadLinesPath(t *testing.T) {
	const tree = "q/k/f q/k-2/f q/f"
	for _, tc := range []struct{ bad, left string }{
		{"x \"@/q/k", "q q/k q/k/f"},
		{"x \"@/q/k - - -", "q q/k q/k/f"},
		{"x '@/q/k", "q q/k q/k/f"},
		{"x\t@/q/k\tmode", "q q/k q/k/f"},
		{"x \"@/q/k-?\" mode", "q q/k-2 q/k-2/f"},
		{"d @/q/k 0755 no-such-user", "q q/k q/k/f"},
		{"x q/k", "q"},
		{"x", "q"},
	} {
		for _, args := range []string{"--remove", "--clean"} {
			root := t.TempDir()
			mktree(t, root, strings.Fields(tree)...)
			out, _ := runPurge(t, root, map[string]string{"a.conf": "D @/q - - - 0\n" + tc.bad + "\n"}, args)
			if got := left(t, root); got != tc.left {
				t.Errorf("%s with %q: left %q, want %q:\n%s", args, tc.bad, got, tc.left, out)
			}
		}
	}
}

// --purge runs before every other pass, as systemd's PHASE_PURGE: what
// --create makes in the same run stays.
func TestPurgeRunsFirst(t *testing.T) {
	if got := passes(true, true, true, true); !reflect.DeepEqual(got, []pass{passPurge, passRemove, passClean, passCreate}) {
		t.Errorf("passes: %v", got)
	}
}

// '-' tolerates a failure to create, never one to purge.
func TestPurgeFailureCounts(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may remove from a 0555 directory")
	}
	root := t.TempDir()
	mktree(t, root, "ro/d/")
	os.Chmod(filepath.Join(root, "ro"), 0o555)
	t.Cleanup(func() { os.Chmod(filepath.Join(root, "ro"), 0o755) })
	out, rc := runPurge(t, root, map[string]string{"a.conf": "d-$ @/ro/d\n"}, "--purge", "a.conf")
	if rc != 1 || strings.Contains(out, "ignored") {
		t.Errorf("exit %d, want 1:\n%s", rc, out)
	}
}

// A specifier that expands to nothing leaves the parent as the path:
// /var/lib/%W without a VARIANT_ID is all of /var/lib.
func TestPurgeRefusesEmptySpecifier(t *testing.T) {
	root := t.TempDir()
	mktree(t, root, "lib/x")
	rel := filepath.Join(t.TempDir(), "os-release")
	os.WriteFile(rel, []byte("ID=sunlight\n"), 0o644)
	old := osReleasePath
	osReleasePath = []string{rel}
	t.Cleanup(func() { osReleasePath = old })
	for _, p := range []string{"/lib/%W", "/%W/lib", "/lib/%W/"} {
		e, err := parseLine("d$ " + root + p)
		if err != nil {
			t.Fatal(err)
		}
		e, _ = forPass(e, passPurge)
		if err := apply(e); err == nil || !strings.Contains(err.Error(), "expands to nothing") {
			t.Errorf("%s: %v, want it refused", p, err)
		}
	}
	if got := left(t, root); got != "lib lib/x" {
		t.Errorf("left %q", got)
	}
	// One that has a value, and an escaped percent, purge.
	mktree(t, root, "lib/sunlight%W/f")
	e, err := parseLine("d$ " + root + "/lib/%o%%W")
	if err != nil {
		t.Fatal(err)
	}
	e, _ = forPass(e, passPurge)
	if err := apply(e); err != nil {
		t.Error(err)
	}
	if got := left(t, root); got != "lib lib/x" {
		t.Errorf("left %q", got)
	}
}

// No pass removes anything by such a path, and the lines that only
// create still do.
func TestRemovalRefusesEmptySpecifier(t *testing.T) {
	rel := filepath.Join(t.TempDir(), "os-release")
	os.WriteFile(rel, []byte("ID=sunlight\n"), 0o644)
	old := osReleasePath
	osReleasePath = []string{rel}
	t.Cleanup(func() { osReleasePath = old })
	own := fmt.Sprintf(" %d %d", os.Getuid(), os.Getgid())
	for _, tc := range []struct {
		line    string // @ is the root
		pass    pass
		refused bool
		left    string
	}{
		{"R @/lib/%W", passAll, true, "lib lib/x"},
		{"R @/lib/%W", passRemove, true, "lib lib/x"},
		{"r @/lib/x%W", passAll, true, "lib lib/x"},
		{"r @/lib/x%W", passRemove, true, "lib lib/x"},
		{"D @/lib/%W 0755" + own, passAll, true, "lib lib/x"},
		{"D @/lib/%W 0755" + own, passRemove, true, "lib lib/x"},
		{"D @/lib/%W 0755" + own, passCreate, false, "lib lib/x"},
		{"d @/lib/%W - - - 0", passClean, true, "lib lib/x"},
		{"D @/lib/%W - - - 0", passClean, true, "lib lib/x"},
		{"e @/l*/%W - - - 0", passClean, true, "lib lib/x"},
		{"d @/lib/%W - - - infinity", passClean, false, "lib lib/x"},
		{"d @/lib/new%W 0755" + own, passAll, false, "lib lib/new lib/x"},
		// With a value nothing changes.
		{"R @/lib%%%W", passAll, true, "lib lib/x"},
		{"R @/lib/%%", passAll, false, "lib lib/x"},
		{"r @/lib/x", passAll, false, "lib"},
	} {
		root := t.TempDir()
		mktree(t, root, "lib/x")
		e, err := parseLine(strings.ReplaceAll(tc.line, "@", root))
		if err != nil {
			t.Fatalf("%s: %v", tc.line, err)
		}
		e, ok := forPass(e, tc.pass)
		if !ok {
			t.Fatalf("%s: not in pass %d", tc.line, tc.pass)
		}
		err = apply(e)
		if errors.Is(err, errEmptySpec) != tc.refused || !tc.refused && err != nil {
			t.Errorf("%s in pass %d: %v, want refused %v", tc.line, tc.pass, err, tc.refused)
		}
		if got := left(t, root); got != tc.left {
			t.Errorf("%s in pass %d: left %q, want %q", tc.line, tc.pass, got, tc.left)
		}
	}
}

func TestPurgeRefusesRoot(t *testing.T) {
	for _, p := range []string{"/", "//", "/."} {
		// Through purgePath's checks only: the empty C source stops it
		// even were the check for "/" gone.
		err := purgePath(entry{kind: "C", path: p, arg: filepath.Join(t.TempDir(), "nosuch")})
		if err == nil || !strings.Contains(err.Error(), "root directory") {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// /var/run is /run: a line for one protects the other, and a socket
// bound as /run/x is alive when it is walked as /var/run/x.
func TestVarRunIsRun(t *testing.T) {
	a, _ := parseLine("d /run/a 0700")
	b, _ := parseLine("d$ /var/run/a 0755")
	x, _ := parseLine("x /run/b/*")
	if dup := duplicateLines([]entry{a, b}); dup[1] != 0 {
		t.Error("/var/run/a is not seen as a duplicate of /run/a")
	}
	keep := otherLines([]entry{a, b, x})
	if !keep("/var/run/a") || !keep("/var/run/b/c") || keep("/var/run/c") {
		t.Error("lines for /run do not protect /var/run, or protect too much")
	}
	f := filepath.Join(t.TempDir(), "unix")
	os.WriteFile(f, []byte("Num RefCount Protocol Flags Type St Inode Path\n"+
		"0: 2 0 10000 1 1 1 /run/a/s\n"), 0o644)
	c := &cleanup{loaded: true, sockets: readUnixSockets(f)}
	if !c.socketAlive("/var/run/a/s") || c.socketAlive("/var/run/a/t") {
		t.Error("a live socket in /run is not alive under /var/run")
	}
}
