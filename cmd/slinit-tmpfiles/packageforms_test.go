package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const noSuch = "no-such-account-n18"

// runTool runs the tool's main with args and stdin, and returns its
// output and exit status.
func runTool(t *testing.T, stdin string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "SLINIT_TMPFILES_MAIN=1")
	cmd.Stdin = strings.NewReader(stdin)
	out, _ := cmd.CombinedOutput()
	return string(out), cmd.ProcessState.ExitCode()
}

// --inline takes the lines from the arguments, and --replace puts what is
// given in the place of one file of the configuration, as
// systemd-tmpfiles' package macros use it.
func TestInlineAndReplace(t *testing.T) {
	root := t.TempDir()
	lib, etc := filepath.Join(root, "lib"), filepath.Join(root, "etc")
	for p, text := range map[string]string{
		lib + "/a.conf": "r /a\n", lib + "/b.conf": "r /old\n", lib + "/c.conf": "r /lib-c\n", etc + "/c.conf": "r /etc-c\n",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dirs := "--dirs=" + lib + "," + etc
	for _, c := range []struct {
		args string // | between arguments
		want string // what --remove would do, or the error
		rc   int
	}{
		{"--inline|r /x|r /y", "/x /y", 0},
		{"--replace=" + lib + "/b.conf|-", "/a /new /etc-c", 0},
		{"--replace=" + lib + "/b.conf|--inline|r /x|r /y", "/a /x /y /etc-c", 0},
		{"--replace=" + lib + "/bb.conf|-", "/a /old /new /etc-c", 0},
		{"--replace=" + lib + "/c.conf|-", "/a /old /etc-c", 0}, // the one in etc counts
		{"--inline|r /x|q", "(argument):2: ", 1},
		{"--inline", "need configuration after them", 2},
		{"--replace=" + lib + "/b.conf", "need configuration after them", 2},
		{"--replace=b.conf|-", "want an absolute path", 2},
		{"--replace=" + lib + "/b|-", "want an absolute path", 2},
		{"--purge|--replace=" + lib + "/b.conf|-", "does not go with --replace", 2},
		{"--cat-config|--inline|r /x", "take no --inline", 2},
	} {
		args := append([]string{dirs, "-n", "--remove"}, strings.Split(c.args, "|")...)
		out, rc := runTool(t, "r /new\n", args...)
		got := strings.Join(strings.Fields(strings.ReplaceAll(out, "would r ", "")), " ")
		if rc != c.rc || rc == 0 && got != c.want || !strings.Contains(strings.Join(strings.Fields(out), " ")+got, c.want) {
			t.Errorf("%s: exit %d, %q; want %d, %q", c.args, rc, out, c.rc, c.want)
		}
	}
}

// -E leaves out the kernel's and the volatile file systems.
func TestExcludeAPI(t *testing.T) {
	out, rc := runTool(t, "", "-n", "--remove", "-E", "--exclude-prefix=/var", "--inline",
		"r /dev/x", "r /proc/x", "r /run/x", "r /sys/x", "r /var/x", "r /runner", "r /etc/x")
	if rc != 0 || out != "would r /runner\nwould r /etc/x\n" {
		t.Errorf("-E: exit %d, %q", rc, out)
	}
}

// --graceful: an unknown owner counts as "-", and the special bits that
// were meant for it go. Without it the line fails.
func TestGraceful(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mode := func() os.FileMode {
		st, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		return st.Mode() & (os.ModePerm | os.ModeSetgid | os.ModeSticky)
	}
	line := fmt.Sprintf("d %s 2750 %s %s", dir, noSuch, noSuch)
	if out, rc := runTool(t, "", "--create", "--inline", line); rc != 1 || mode() != 0o700 {
		t.Errorf("without --graceful: exit %d, mode %v, %q", rc, mode(), out)
	}
	out, rc := runTool(t, "", "--create", "--graceful", "--inline", line)
	if rc != 0 || mode() != 0o750 || !strings.Contains(out, "using mode 0750 without the special bits") {
		t.Errorf("--graceful: exit %d, mode %v, %q; want the directory 0750", rc, mode(), out)
	}
	// Only an unknown name is excused.
	if out, rc := runTool(t, "", "--create", "--graceful", "--inline", "d "+dir+" 08 - -"); rc != 1 {
		t.Errorf("--graceful with a bad mode: exit %d, %q", rc, out)
	}
	// A purge is not refused for it.
	if out, rc := runTool(t, "d$ "+dir+" - "+noSuch+"\n", "--purge", "--graceful", "-"); rc != 0 {
		t.Errorf("--purge --graceful: exit %d, %q", rc, out)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("--purge --graceful left %s: %v", dir, err)
	}
}

func TestGracefulColumns(t *testing.T) {
	graceful = true
	t.Cleanup(func() { graceful = false })
	e, err := parseLine("f /x 4755 :" + noSuch + " 0")
	if err != nil || !e.uidDefault || e.uidOnCreate || e.uid != 0 || e.gidDefault || e.mode != 0o755 || !e.modeReduced {
		t.Errorf("unknown user: %+v, %v", e, err)
	}
	e, err = parseLine("z /x 1777 0 " + noSuch)
	if err != nil || e.uidDefault || !e.gidDefault || e.gid != -1 || e.mode != 0o777 || !e.modeReduced {
		t.Errorf("unknown group: %+v, %v", e, err)
	}
	e, err = parseLine("f /x 4755 0 0")
	if err != nil || e.mode != 0o4755 || e.modeReduced {
		t.Errorf("known owners: %+v, %v", e, err)
	}
	err = applyACL(entry{kind: "a", path: filepath.Join(t.TempDir(), "x"), arg: "u:" + noSuch + ":r"}, false)
	if !errors.As(err, new(errSkipped)) {
		t.Errorf("ACL of an unknown user: %v, want the line skipped", err)
	}
	graceful = false
	err = applyACL(entry{kind: "a", path: "/x", arg: "u:" + noSuch + ":r"}, false)
	if err == nil || errors.As(err, new(errSkipped)) {
		t.Errorf("ACL of an unknown user without --graceful: %v, want a failure", err)
	}
}
