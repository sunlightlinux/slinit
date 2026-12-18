package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestMain lets a test run the command itself: with SLINIT_SYSUSERS_MAIN
// set, the test binary is slinit-sysusers.
func TestMain(m *testing.M) {
	if os.Getenv("SLINIT_SYSUSERS_MAIN") == "1" {
		os.Args = append([]string{"slinit-sysusers"}, os.Args[1:]...)
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// --cat-config prints the files a run would read, the overridden one
// left out, and --tldr without the comments; nothing is applied.
func TestCatConfig(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lib, etc := filepath.Join(root, "lib"), filepath.Join(root, "etc")
	for p, text := range map[string]string{
		lib + "/b.conf": "# from lib\nLINE b\n", etc + "/b.conf": "# from etc\n\nLINE b2\n",
		lib + "/a.conf": "LINE a\n", lib + "/c.conf": "LINE c\n", etc + "/c.conf": "", lib + "/README": "no\n",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runMain := func(args ...string) (string, int) {
		cmd := exec.Command(os.Args[0], append([]string{"--dirs=" + lib + "," + etc}, args...)...)
		cmd.Env = append(os.Environ(), "SLINIT_SYSUSERS_MAIN=1")
		out, _ := cmd.CombinedOutput()
		return string(out), cmd.ProcessState.ExitCode()
	}
	head, tail := "# "+lib+"/a.conf\nLINE a\n\n# "+etc+"/b.conf\n", "LINE b2\n\n# "+etc+"/c.conf is a mask.\n"
	for arg, want := range map[string]string{
		"--cat-config": head + "# from etc\n\n" + tail,
		"--tldr":       head + tail,
	} {
		if out, rc := runMain(arg); rc != 0 || out != want {
			t.Errorf("%s: exit %d:\n%s\nwant:\n%s", arg, rc, out, want)
		}
	}
	if out, rc := runMain("--cat-config", "a.conf"); rc != 2 {
		t.Errorf("--cat-config with a file: exit %d, %q; want 2", rc, out)
	}
	if err := os.Symlink("missing", etc+"/d.conf"); err != nil {
		t.Fatal(err)
	}
	if out, rc := runMain("--tldr"); rc != 1 {
		t.Errorf("a dangling link: exit %d, %q; want 1", rc, out)
	}
}
