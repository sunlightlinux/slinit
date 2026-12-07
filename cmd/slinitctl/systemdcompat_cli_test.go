package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// What systemctl and systemd-run users type is taken (since 4.15.0)
// rather than refused: with no daemon, an accepted call fails to
// connect (exit 1) where it used to be a usage error (exit 2); what has
// no slinit meaning is still refused, with the reason. list-unit-files
// and help need no daemon at all.
func TestSystemctlCompatInvocations(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain")
	}
	bin := filepath.Join(t.TempDir(), "slinitctl")
	if out, err := exec.Command(gobin, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	sock := filepath.Join(t.TempDir(), "no-daemon.sock")
	dir := t.TempDir()
	for _, n := range []string{"web1", "web2", "db"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("type = process\ncommand = /bin/true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const noDaemon = "Failed to connect"
	for _, c := range []struct {
		args   []string
		want   int
		stdout string
		stderr string
	}{
		// item 2: --now
		{[]string{"-p", sock, "enable", "--now", "web"}, 1, "", noDaemon},
		{[]string{"-p", sock, "disable", "--now", "web"}, 1, "", noDaemon},
		{[]string{"-o", "-d", dir, "enable", "--now", "web1"}, 2, "", "needs the daemon"},
		// item 4/5: list filters
		{[]string{"-p", sock, "list", "-t", "service", "web*"}, 1, "", noDaemon},
		{[]string{"-p", sock, "list-units", "--type=service", "--state=failed,running"}, 1, "", noDaemon},
		{[]string{"-p", sock, "list", "--type=bogus"}, 2, "", "unknown unit type"},
		{[]string{"-d", dir, "list-unit-files", "web*"}, 0, "web1", ""},
		{[]string{"-d", dir, "list-unit-files", "--no-legend", "db"}, 0, "db  disabled\n", ""},
		{[]string{"-d", dir, "list-unit-files", "--legend=no", "--state=enabled"}, 0, "", ""},
		{[]string{"-d", dir, "list-unit-files", "-t", "socket"}, 0, "0 service files listed.", ""},
		// help lists the words; no value is a usage error, as it was.
		{[]string{"-p", sock, "list", "--state=help"}, 0, "running\n", ""},
		{[]string{"-p", sock, "list-units", "-t", "help"}, 0, "service\nmount\n", ""},
		{[]string{"-d", dir, "list-unit-files", "--state", "help"}, 0, "enabled\ndisabled\nmasked\nbad\n", ""},
		{[]string{"-d", dir, "list-unit-files", "--type=help"}, 0, "timer\n", ""},
		{[]string{"-p", sock, "list", "--state"}, 2, "", "requires an argument"},
		{[]string{"-p", sock, "list", "-t"}, 2, "", "requires an argument"},
		{[]string{"-d", dir, "list-unit-files", "--state"}, 2, "", "requires an argument"},
		// An option after the first service is ignored, as it was.
		{[]string{"-p", sock, "signal", "CONT", "web", "-l"}, 1, "", noDaemon},
		{[]string{"-p", sock, "kill", "-s", "CONT", "web", "--list"}, 1, "", noDaemon},
		// item 6: reset-failed with no name
		{[]string{"-p", sock, "reset-failed"}, 1, "", noDaemon},
		// item 7: aliases
		{[]string{"-p", sock, "check", "web"}, 1, "", noDaemon},
		{[]string{"-p", sock, "condreload", "web"}, 1, "", noDaemon},
		{[]string{"-p", sock, "reload-or-try-restart", "web"}, 1, "", noDaemon},
		{[]string{"help"}, 0, "Commands:", ""},
		{[]string{"help", "list-units"}, 0, "Usage: slinitctl list", ""},
		{[]string{"help", "bogus"}, 2, "", "not a command"},
		// item 8: systemd-run's short forms
		{[]string{"-p", sock, "run", "-u", "x", "-E", "A=1", "-G", "-q", "--service-type=oneshot", "-r", "true"}, 1, "", noDaemon},
		// item 9: reload says what it is
		{[]string{"reload", "--help"}, 0, "not told (systemctl's reload is reload-signal", ""},
		// item 10: kill --kill-whom
		{[]string{"-p", sock, "kill", "--kill-whom", "all", "web"}, 1, "", noDaemon},
		{[]string{"-p", sock, "kill", "--kill-whom", "main", "web"}, 2, "", "signal-process-only"},
		{[]string{"-p", sock, "kill", "--kill-whom=control", "web"}, 2, "", "control process"},
	} {
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(bin, c.args...)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		got := 0
		if ee, ok := err.(*exec.ExitError); ok {
			got = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		if got != c.want || !strings.Contains(stdout.String(), c.stdout) || !strings.Contains(stderr.String(), c.stderr) {
			t.Errorf("slinitctl %q: exit %d, stdout %q, stderr %q; want exit %d, %q, %q",
				c.args, got, stdout.String(), stderr.String(), c.want, c.stdout, c.stderr)
		}
	}
}
