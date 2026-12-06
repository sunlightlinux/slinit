package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// An argument that starts with '-' and is not an option of the verb was
// taken as a service name (`status --help` looked for a service called
// --help), sent to the daemon as something else (`status --lines=5`
// answered "unexpected reply: 52") or dropped (`list --json` exited 0).
// It is a usage error now, found before anything is sent.
func TestCheckOptions(t *testing.T) {
	for _, c := range []struct {
		verb string
		args []string
		bad  string   // the option reported, "" when the call is fine
		rest []string // the arguments passed on, when fine (nil: unchanged)
	}{
		{"status", []string{"-n", "5", "web"}, "-n", nil},
		{"status", []string{"--lines=5", "web"}, "--lines=5", nil},
		{"list", []string{"--json"}, "--json", nil},
		{"is-enabled", []string{"-d", "/x", "web"}, "-d", nil},
		{"try-restart", []string{"--pin", "web"}, "--pin", nil},
		{"signal", []string{"-9", "web"}, "-9", nil},

		{"list", []string{"--failed"}, "", nil},
		{"status", []string{"-l", "web"}, "", nil},
		{"start", []string{"--no-wait", "a", "--pin", "-f", "--ignore-unstarted"}, "", nil},
		{"is-active", []string{"--quiet", "a"}, "", nil},
		{"is-system-running", []string{"--wait", "-q"}, "", nil},
		{"show", []string{"-p", "State", "-PMainPID", "--property=Type", "--value", "a"}, "", nil},
		{"show", []string{"-p", "-weird", "a"}, "", nil}, // a value, not an option
		{"clean", []string{"--what", "state", "--what=cache", "a"}, "", nil},
		{"list-dependencies", []string{"--reverse", "--depth", "2", "-r", "--level=1", "a"}, "", nil},
		{"shutdown", []string{"reboot", "+5", "-m", "-- back soon", "--fast"}, "", nil},
		{"reboot", []string{"--boot-loader-entry=x", "--firmware-setup", "--reboot-argument=y", "--boot-loader-menu=5"}, "", nil},
		{"suspend", []string{"--no-coordination", "--using=/bin/true", "-i", "mem"}, "", nil},
		{"run", []string{"--unit=x", "-p", "a=b", "--nice", "-5", "sleep", "--bogus"}, "", nil},
		{"run", []string{"--", "sleep", "-x"}, "", nil},
		{"activate-profile", []string{"-"}, "", nil},
		{"signal", []string{"-l"}, "", nil},
		{"catlog", []string{"--clear", "a"}, "", nil},
		{"edit", []string{"--overlay", "a"}, "", nil},
		{"mask", []string{"--now", "a"}, "", nil}, // refused later, with its own message
		{"reset-failed", []string{"--all"}, "", nil},
		{"set-property", []string{"--runtime", "a", "MemoryMax=1G"}, "", nil},

		// -- ends the options and is not passed on, except to run, whose
		// own parser takes it as the start of the command.
		{"stop", []string{"--", "-odd"}, "", []string{"-odd"}},
		{"stop", []string{"--pin", "--", "-odd"}, "", []string{"--pin", "-odd"}},
		{"run", []string{"--wait", "--", "sh"}, "", []string{"--wait", "--", "sh"}},
		{"run", []string{"--bogus", "sh"}, "--bogus", nil},
	} {
		rest, help, err := checkOptions(c.verb, c.verb, c.args)
		if help {
			t.Errorf("%s %q: asked for help", c.verb, c.args)
			continue
		}
		if c.bad == "" {
			if err != nil {
				t.Errorf("%s %q: %v", c.verb, c.args, err)
			} else if want := c.rest; want != nil && !slices.Equal(rest, want) {
				t.Errorf("%s %q: passed on %q, want %q", c.verb, c.args, rest, want)
			} else if want == nil && !slices.Equal(rest, c.args) {
				t.Errorf("%s %q: passed on %q, want them unchanged", c.verb, c.args, rest)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s %q: accepted, want %s refused", c.verb, c.args, c.bad)
			continue
		}
		if !strings.Contains(err.Error(), c.verb+": unknown option "+c.bad) {
			t.Errorf("%s %q: %q does not name the verb and %s", c.verb, c.args, err, c.bad)
		}
	}
}

// VERB --help, and -h, ask for help; after -- or as an option's value
// they do not.
func TestCheckOptionsHelp(t *testing.T) {
	for _, c := range []struct {
		verb string
		args []string
		help bool
	}{
		{"status", []string{"--help"}, true},
		{"status", []string{"web", "-h"}, true},
		{"run", []string{"--help"}, true},
		{"run", []string{"ls", "--help"}, false}, // ls's --help
		{"stop", []string{"--", "--help"}, false},
		{"shutdown", []string{"-m", "-h"}, false},
	} {
		_, help, _ := checkOptions(c.verb, c.verb, c.args)
		if help != c.help {
			t.Errorf("%s %q: help = %v, want %v", c.verb, c.args, help, c.help)
		}
	}
}

// Every command has a synopsis and a description for VERB --help, from
// the same --help text the completions read, and every option in the
// table says what it does.
func TestEveryCommandHasHelp(t *testing.T) {
	for verb, a := range commands {
		var buf bytes.Buffer
		printCommandHelp(&buf, verb)
		out := buf.String()
		if !strings.HasPrefix(out, "Usage: slinitctl ") {
			t.Errorf("%s --help: no synopsis:\n%s", verb, out)
			continue
		}
		lines := strings.Split(out, "\n")
		if len(lines) < 2 || strings.TrimSpace(lines[1]) == "" || strings.HasPrefix(lines[1], "Usage") {
			t.Errorf("%s --help: no description:\n%s", verb, out)
		}
		for _, o := range a.opts {
			if o.help == "" {
				t.Errorf("%s %s: no help text", verb, o.names)
			}
			for _, n := range strings.Split(o.names, ", ") {
				if !strings.Contains(out, n) {
					t.Errorf("%s --help does not list %s", verb, n)
				}
			}
		}
	}
}

// The verbs' options, the global -w/--wait and --dinit-compat complete;
// reset-failed and rusage complete a service name.
func TestCompletionHasVerbOptions(t *testing.T) {
	for _, sh := range []string{"bash", "zsh", "fish"} {
		s := completionScript(sh)
		for _, want := range []string{"reverse", "boot-loader-entry", "no-coordination", "dinit-compat", "wait", "failed"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s: no %s", sh, want)
			}
		}
	}
	bash := completionScript("bash")
	if !strings.Contains(bash, "list-dependencies) echo") || !strings.Contains(bash, "--dinit-compat") {
		t.Errorf("bash: list-dependencies options or --dinit-compat missing")
	}
	svc := serviceArgCommands()
	for _, c := range []string{"reset-failed", "rusage"} {
		if !slices.Contains(svc, c) {
			t.Errorf("%s does not complete a service", c)
		}
	}
}

// End to end, with no daemon: an unknown option exits 2 before any
// connection is tried, and VERB --help exits 0 with the verb's help on
// stdout.
func TestUnknownOptionExitStatus(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain")
	}
	bin := filepath.Join(t.TempDir(), "slinitctl")
	if out, err := exec.Command(gobin, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	sock := filepath.Join(t.TempDir(), "no-daemon.sock")
	for _, c := range []struct {
		args   []string
		want   int
		stdout string
		stderr string
	}{
		{[]string{"-p", sock, "status", "-n", "5", "web"}, 2, "", "status: unknown option -n"},
		{[]string{"-p", sock, "list", "--json"}, 2, "", "list: unknown option --json"},
		{[]string{"-p", sock, "is-enabled", "-d", "/x", "web"}, 2, "", "is-enabled: unknown option -d"},
		{[]string{"-p", sock, "kill", "--kill-whom=main", "web"}, 2, "", "kill: unknown option --kill-whom=main"},
		{[]string{"-p", sock, "status", "--help"}, 0, "Usage: slinitctl status", ""},
		{[]string{"-p", sock, "list-dependencies", "-h"}, 0, "--reverse", ""},
		{[]string{"-p", sock, "stop", "--", "-odd"}, 1, "", "Failed to connect"},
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
