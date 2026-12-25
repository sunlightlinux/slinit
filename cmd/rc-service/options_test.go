package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSlinitctl knows the service "web", in state, and no other.
func fakeSlinitctl(t *testing.T, state string) {
	t.Helper()
	word, show := "FAILED", ""
	const before, asked, after = "ActiveEnterTimestamp=2026-12-25T10:00:00+02:00 ",
		"StartRequestTimestamp=2026-12-25T10:00:05+02:00 ", "ActiveEnterTimestamp=2026-12-25T10:00:05+02:00 "
	switch state {
	case "CRASHED":
		show = asked + after + "Result=exit-code"
	case "NEVER STARTED":
		show = asked + "Result=exit-code"
	case "START FAILED": // it had run before
		show = asked + before + "Result=exit-code"
	case "DEPENDENCY FAILED": // no start was tried since
		show = asked + after + "Result=dependency"
	default:
		word = state
	}
	stub := filepath.Join(t.TempDir(), "slinitctl")
	script := `#!/bin/sh
for last; do :; done
[ "$1" = show ] && set -- show "$last"
if [ "$2" = unreachable ]; then echo "no daemon" >&2; exit 1; fi
if [ "$2" != web ]; then
	echo "not found" >&2
	[ "$1" = is-enabled ] && exit 4
	exit 1
fi
case $1 in
is-failed) echo ` + word + `; [ ` + word + ` = FAILED ];;
show) printf '%s\n' ` + show + `;;
esac
`
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	origBin, origExec := slinitctlBin, execFunc
	t.Cleanup(func() { slinitctlBin, execFunc = origBin, origExec })
	slinitctlBin = stub
}

// TestConditions: OpenRC scripts ask with these, "rc-service -i foo
// restart" after an upgrade above all. They were refused with exit 2.
func TestConditions(t *testing.T) {
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	for _, tc := range []struct {
		state string
		args  string
		runs  bool
		code  int
	}{
		{"STARTED", "-i web restart", true, 0},
		{"STARTED", "--ifexists nope restart", false, 0},
		{"STARTED", "-i unreachable restart", false, 1},
		{"STARTED", "-s web restart", true, 0},
		{"STOPPED", "--ifstarted web restart", false, 0},
		{"STARTING", "-s web restart", false, 0},
		{"STARTED", "-S web start", false, 0},
		{"STOPPED", "--ifstopped web start", true, 0},
		{"CRASHED", "-S web start", false, 0},
		{"CRASHED", "-N web start", false, 0},
		{"CRASHED", "--ifstarted web restart", true, 0},
		{"NEVER STARTED", "-S web start", true, 0},
		{"NEVER STARTED", "-N web start", true, 0},
		{"NEVER STARTED", "-s web restart", false, 0},
		{"NEVER STARTED", "-c web restart", false, 0},
		{"START FAILED", "-s web restart", false, 0},
		{"START FAILED", "-S web start", true, 0},
		{"DEPENDENCY FAILED", "-s web restart", false, 0},
		{"STARTED", "-N web start", false, 0},
		{"STARTING", "--ifnotstarted web start", true, 0},
		{"CRASHED", "-c web start", true, 0},
		{"STOPPED", "--ifcrashed web start", false, 0},
		{"STARTED", "-I web start", false, 0},
		{"STARTED", "-is web restart", true, 0},
		{"STARTED", "-i -S web restart", false, 0},
		{"STARTED", "-s nope restart", false, 1},
		{"STARTED", "-d -q -D web restart", true, 0},
		{"STARTED", "-Z web stop", false, 0},
		{"STARTED", "-x web stop", false, 2},
		{"STARTED", "-- web stop", true, 0},
		{"STARTED", "-i -- web stop", true, 0},
		{"STOPPED", "-s -- web stop", false, 0},
		{"STARTED", "-- -e web", false, 2},
		{"STARTED", "--", false, 2},
		{"STARTED", "-i", false, 2},
	} {
		fakeSlinitctl(t, tc.state)
		var ran []string
		execFunc = func(_ string, argv, _ []string) error { ran = argv[1:]; return nil }
		code := run(strings.Fields(tc.args), devnull, devnull)
		if (ran != nil) != tc.runs || code != tc.code {
			t.Errorf("%s: rc-service %s ran %q, exit %d; want it to run: %v, exit %d",
				tc.state, tc.args, ran, code, tc.runs, tc.code)
		}
	}
}

func TestDryRunPrintsTheCommand(t *testing.T) {
	fakeSlinitctl(t, "STARTED")
	execFunc = func(string, []string, []string) error { return errors.New("run") }
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	code := run([]string{"--dry-run", "web", "stop"}, w, w)
	w.Close()
	out, _ := io.ReadAll(r)
	if code != 0 || !strings.Contains(string(out), "slinitctl stop web") {
		t.Errorf("exit %d, %q", code, out)
	}
}
