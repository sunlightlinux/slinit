package main

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// danglingLinks returns the symbolic links git tracks under root whose
// target it does not track, as "link -> target". A target that is only on
// this disk counts as missing: a fresh copy does not have it.
func danglingLinks(root string) ([]string, error) {
	// safe.directory: the tree may belong to another user, as in a container.
	cmd := exec.Command("git", "-c", "safe.directory=*", "ls-files", "-s", "-z")
	cmd.Dir = root
	cmd.Env = envWithoutGit()
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	tracked := map[string]bool{".": true} // files, and the directories they are in
	var links []string
	for _, e := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		meta, name, ok := strings.Cut(e, "\t")
		if !ok {
			continue
		}
		if strings.HasPrefix(meta, "120000 ") {
			links = append(links, name)
		}
		for p := name; !tracked[p]; p = path.Dir(p) {
			tracked[p] = true
		}
	}
	var bad []string
	for _, l := range links {
		target, err := os.Readlink(filepath.Join(root, l))
		if err != nil {
			return nil, err
		}
		if path.IsAbs(target) || !tracked[path.Join(path.Dir(l), target)] {
			bad = append(bad, l+" -> "+target)
		}
	}
	return bad, nil
}

// A workflow that uses an action of this repository has GitHub unpack all of
// it, and that stops at a link whose target is no file: the release notes
// check of v4.22.0 failed so, here and for every repository that shares the
// action. A test that needs such a link makes it when it runs.
func TestNoDanglingSymlinks(t *testing.T) {
	const root = "../.."
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		t.Skip("not a git checkout")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	bad, err := danglingLinks(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range bad {
		t.Errorf("symbolic link to nothing in the repository: %s", l)
	}
}

func TestDanglingLinks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"d/file", "untracked"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"to-file": "d/file", "to-dir": "d", "d/up": "../to-file", "d/root": "..",
		"d/bad": "nothing", "bad-abs": "/etc/passwd", "bad-disk": "untracked",
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range [][]string{{"init", "-q"}, {"add", "d", "to-file", "to-dir", "bad-abs", "bad-disk"}} {
		cmd := exec.Command("git", a...)
		cmd.Dir = root
		cmd.Env = envWithoutGit()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", a, err, out)
		}
	}
	bad, err := danglingLinks(root)
	if err != nil {
		t.Fatal(err)
	}
	const want = "bad-abs -> /etc/passwd, bad-disk -> untracked, d/bad -> nothing"
	if got := strings.Join(bad, ", "); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// envWithoutGit is the environment without git's own variables: GIT_DIR,
// which `git rebase -x` exports, would make the commands above write to the
// repository being rebased and not to the temporary one.
func envWithoutGit() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	return env
}
