package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// deepTree makes levels directories, one in the other, below dir.
func deepTree(t *testing.T, dir string, levels int, name string) {
	t.Helper()
	fd, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	for i := 0; i < levels && err == nil; i++ {
		if err = unix.Mkdirat(fd, name, 0o755); err != nil {
			break
		}
		var next int
		next, err = unix.Openat(fd, name, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		fd = next
	}
	if err != nil {
		t.Fatal(err)
	}
	unix.Close(fd)
}

// The recursive types go down a bounded number of levels and a bounded
// length of path, both of which the owner of the tree chooses; what is
// beside the deep directory still gets the line.
func TestWalkDepthIsBounded(t *testing.T) {
	defer func(l, p int) { maxWalkLevels, maxWalkPath = l, p }(maxWalkLevels, maxWalkPath)
	uid := os.Getuid()
	for _, c := range []struct {
		name         string
		levels, path int
	}{{"levels", 40, 1 << 20}, {"path", 1 << 20, 4000}} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			maxWalkLevels, maxWalkPath = 1<<20, 1<<20
			deepTree(t, dir, 60, strings.Repeat("a", 100))
			beside := filepath.Join(dir, "z")
			if err := os.WriteFile(beside, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			lines := map[string]entry{
				"Z": {mode: 0o755, uid: uid, gid: -1},
				"A": {arg: "u:0:rwx"},
				"T": {xargs: []string{"user.slinit=1"}},
				"H": {arg: "+d"},
				"K": {arg: "cap_kill=p"},
				"C": {arg: dir, uid: -1, gid: -1, keepMode: true},
			}
			for kind, e := range lines {
				e.kind, e.path = kind, dir
				if kind == "C" {
					e.path = filepath.Join(t.TempDir(), "copy")
				}
				maxWalkLevels, maxWalkPath = 1<<20, 1<<20
				if err := applyOne(e); err != nil && strings.Contains(err.Error(), "too deep") {
					t.Fatalf("%s within the limits: %v", kind, err)
				}
				if kind == "C" {
					e.path = filepath.Join(t.TempDir(), "copy")
				}
				maxWalkLevels, maxWalkPath = c.levels, c.path
				if err := os.Chmod(beside, 0o600); err != nil {
					t.Fatal(err)
				}
				err := applyOne(e)
				if kind == "Z" {
					if st, err := os.Stat(beside); err != nil || st.Mode().Perm() != 0o755 {
						t.Errorf("the file beside the deep directory: %v, %v", st, err)
					}
				}
				// An unprivileged test may be refused an attribute first.
				if kind == "Z" || kind == "C" {
					if err == nil || !strings.Contains(err.Error(), "too deep") {
						t.Errorf("%s: %v, want it to stop at the limit", kind, err)
					}
				}
			}
		})
	}
	if err := tooDeep("/" + strings.Repeat("d/", 1000)); err != nil {
		t.Error(err)
	}
}

// A directory removed while the walk is on its way into it is nothing to
// do, not a failure of the line: in /tmp that is every day's business.
func TestWalkDirectoryGone(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, flags := range map[string]int{"O_PATH": unix.O_PATH, "open": unix.O_RDONLY} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		fd, err := unix.Open(dir, flags|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer unix.Close(fd)
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if err := newCleanup(nil).dir(fd, dir, false, maxDepth, false, noTime, noTime); err != nil {
			t.Errorf("%s: cleaning: %v", name, err)
		}
		if names, err := listDir(fd, dir); err != nil || len(names) != 0 {
			t.Errorf("%s: listing: %v, %v", name, names, err)
		}
	}
}

// otherLines asks globMatches only where a pattern can match; the answer
// is globMatches' own.
func TestOtherLinesIsGlobMatches(t *testing.T) {
	pats := []string{"/tmp/a*", "/tmp/*", "/*", "/tmp/*/b", "/tmp/[ab]c", `/tmp/a\*b*`, `/t\mp/x?`,
		"/tmp//d*/", "/var/run/x*", "/tmp/a/../b*", "/tmp/.h*", "/tmp/a*b/c", "/[t]mp/a"}
	paths := []string{"/", "/tmp", "/tmp/a", "/tmp/ab", "/tmp/a/b", "/tmp/ac", "/tmp/a*b", "/tmp/a*bc",
		"/tmp/xy", "/tmp/d1", "/run/x1", "/var/run/x1", "/tmp/b1", "/tmp/.hid", "/tmp/axb/c", "/tmp/a/b/c"}
	hits := 0
	for _, g := range pats {
		keep := otherLines([]entry{{kind: "x", path: g}})
		for _, p := range paths {
			want := globMatches(linePath(g), linePath(p))
			if keep(p) != want {
				t.Errorf("%s names %s: %v, want %v", g, p, !want, want)
			}
			if want {
				hits++
			}
		}
	}
	if hits < 20 {
		t.Errorf("only %d matches: the table tests little", hits)
	}
}

// What another process removes from the source while it is copied is left
// out; the rest is copied, and the line does not fail.
func TestCopySourceVanishes(t *testing.T) {
	defer func() { copyHook = nil }()
	for _, step := range []string{"found", "opened"} {
		src, dst := t.TempDir(), filepath.Join(t.TempDir(), "copy")
		for _, d := range []string{"gone", "stays"} {
			if err := os.Mkdir(filepath.Join(src, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(src, "file"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("x", filepath.Join(src, "link")); err != nil {
			t.Fatal(err)
		}
		copyHook = func(s, name string) {
			if s == step && (name == "gone" || name == "file" || name == "link") {
				os.Remove(filepath.Join(src, name))
			}
		}
		if err := applyOne(entry{kind: "C", path: dst, arg: src, uid: -1, gid: -1, keepMode: true}); err != nil {
			t.Errorf("%s: %v", step, err)
		}
		if st, err := os.Stat(filepath.Join(dst, "stays")); err != nil || !st.IsDir() {
			t.Errorf("%s: the rest was not copied: %v", step, err)
		}
	}
}
