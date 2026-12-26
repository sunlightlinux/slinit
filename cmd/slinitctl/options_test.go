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
		tail []string // the operands after --
	}{
		{"status", []string{"-x", "5", "web"}, "-x", nil, nil},
		{"status", []string{"--since=5", "web"}, "--since=5", nil, nil},
		{"list", []string{"--yaml"}, "--yaml", nil, nil},
		{"is-enabled", []string{"-d", "/x", "web"}, "-d", nil, nil},
		{"is-started", []string{"--pin", "web"}, "--pin", nil, nil},
		{"signal", []string{"-9", "web"}, "-9", nil, nil},

		{"list", []string{"--failed"}, "", nil, nil},
		{"status", []string{"-l", "web"}, "", nil, nil},
		{"start", []string{"--no-wait", "a", "--pin", "-f", "--ignore-unstarted"}, "", nil, nil},
		{"is-active", []string{"--quiet", "a"}, "", nil, nil},
		{"is-system-running", []string{"--wait", "-q"}, "", nil, nil},
		{"show", []string{"-p", "State", "-PMainPID", "--property=Type", "--value", "a"}, "", nil, nil},
		{"show", []string{"-p", "-weird", "a"}, "", nil, nil}, // a value, not an option
		{"clean", []string{"--what", "state", "--what=cache", "a"}, "", nil, nil},
		{"list-dependencies", []string{"--reverse", "--depth", "2", "-r", "--level=1", "a"}, "", nil, nil},
		{"shutdown", []string{"reboot", "+5", "-m", "-- back soon", "--fast"}, "", nil, nil},
		{"reboot", []string{"--boot-loader-entry=x", "--firmware-setup", "--reboot-argument=y", "--boot-loader-menu=5"}, "", nil, nil},
		{"suspend", []string{"--no-coordination", "--using=/bin/true", "-i", "mem"}, "", nil, nil},
		{"run", []string{"--unit=x", "-p", "a=b", "--nice", "-5", "sleep", "--bogus"}, "", nil, nil},
		{"run", []string{"--", "sleep", "-x"}, "", nil, nil},
		{"activate-profile", []string{"-"}, "", nil, nil},
		{"signal", []string{"-l"}, "", nil, nil},
		{"catlog", []string{"--clear", "a"}, "", nil, nil},
		{"edit", []string{"--overlay", "a"}, "", nil, nil},
		{"mask", []string{"--now", "a"}, "", nil, nil},
		{"reset-failed", []string{"--all"}, "", nil, nil},
		{"set-property", []string{"--runtime", "a", "MemoryMax=1G"}, "", nil, nil},

		// systemctl's -q and --no-block on every verb that starts or
		// stops, and restart's flags on the systemctl verbs that restart.
		{"start", []string{"-q", "--no-block", "a"}, "", nil, nil},
		{"stop", []string{"--quiet", "a"}, "", nil, nil},
		{"try-restart", []string{"--pin", "--no-wait", "-f", "a"}, "", nil, nil},
		{"try-restart", []string{"--ignore-unstarted", "a"}, "--ignore-unstarted", nil, nil},

		// systemctl's presentation options: accepted, taken out.
		{"list", []string{"--no-pager", "--no-legend", "--plain", "-a", "--all", "--full", "-l"}, "", []string{}, nil},
		{"reload-all", []string{"--system", "--no-ask-password"}, "", []string{}, nil},
		// systemd-update-helper: systemctl --no-reload disable --now --no-warn.
		{"disable", []string{"--no-reload", "--now", "--no-warn", "a"}, "", []string{"--now", "a"}, nil},
		{"reboot", []string{"--no-wall"}, "", []string{}, nil},
		{"enable", []string{"--quiet", "a"}, "", []string{"a"}, nil},
		{"reload-all", []string{"-q"}, "", []string{}, nil},
		{"start", []string{"--no-pager", "a"}, "", []string{"a"}, nil},
		{"status", []string{"--no-pager", "-l", "a"}, "", []string{"-l", "a"}, nil}, // -l is status's own
		{"edit", []string{"--full", "a"}, "", nil, nil},                             // --full is edit's own
		{"reset-failed", []string{"--all"}, "", nil, nil},                           // --all is its own
		{"signal", []string{"-l"}, "", nil, nil},
		{"status", []string{"-a", "a"}, "-a", nil, nil},                  // --all is for the lists only
		{"list-dependencies", []string{"--all", "a"}, "--all", nil, nil}, // systemctl's means more
		{"run", []string{"--no-pager", "sh"}, "--no-pager", nil, nil},    // systemd-run's options

		// systemctl's list filters are list's own since 4.15.0, and
		// --no-legend is list-unit-files'.
		{"list", []string{"--type=service"}, "", nil, nil},
		{"list", []string{"-t", "service", "--state", "failed", "web*"}, "", nil, nil},
		{"list-unit-files", []string{"--no-legend", "--legend", "no", "--state=enabled", "-tservice", "w*"}, "", nil, nil},
		{"enable", []string{"--now", "a"}, "", nil, nil},
		{"run", []string{"-u", "x", "-E", "A=1", "-G", "-q", "-r", "--service-type=oneshot", "true"}, "", nil, nil},
		{"status", []string{"--state=failed"}, "--state=failed", nil, nil},

		// What changes what systemctl selects stays refused.
		{"list", []string{"--user"}, "--user", nil, nil},
		{"enable", []string{"--no-block", "a"}, "--no-block", nil, nil},

		// -- ends the options and is not passed on, except to run, whose
		// own parser takes it as the start of the command; what follows
		// is operands, kept apart so no flag stripping sees them.
		{"stop", []string{"--", "-odd"}, "", []string{}, []string{"-odd"}},
		{"stop", []string{"--pin", "--", "--pin"}, "", []string{"--pin"}, []string{"--pin"}},
		{"run", []string{"--wait", "--", "sh"}, "", []string{"--wait", "--", "sh"}, nil},
		{"run", []string{"--bogus", "sh"}, "--bogus", nil, nil},
	} {
		v, err := checkOptions(c.verb, c.verb, c.args)
		if v.help {
			t.Errorf("%s %q: asked for help", c.verb, c.args)
			continue
		}
		if c.bad == "" {
			want := c.rest
			if want == nil {
				want = c.args
			}
			if err != nil {
				t.Errorf("%s %q: %v", c.verb, c.args, err)
			} else if !slices.Equal(v.args, want) && !(len(v.args) == 0 && len(want) == 0) {
				t.Errorf("%s %q: passed on %q, want %q", c.verb, c.args, v.args, want)
			} else if !slices.Equal(v.tail, c.tail) {
				t.Errorf("%s %q: operands after -- %q, want %q", c.verb, c.args, v.tail, c.tail)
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

// A refusal a systemctl user meets says what slinitctl spells instead.
func TestOptionHints(t *testing.T) {
	for _, c := range []struct {
		verb string
		args []string
		hint string
	}{
		{"status", []string{"--type=service"}, "leave it out"},
		{"enable", []string{"--no-block", "a"}, "--no-wait"},
		{"list", []string{"--user"}, "before the command"},
	} {
		cmd, args := systemctlAlias(c.verb, c.args)
		_, err := checkOptions(cmd, c.verb, args)
		if err == nil || !strings.Contains(err.Error(), c.hint) {
			t.Errorf("%s %q: %v, want a hint with %q", c.verb, c.args, err, c.hint)
		}
	}
}

// After --, a name that looks like a flag is a name: stop -- --pin
// stops a service called --pin and pins nothing; a verb whose own
// parser would still read it as its option refuses it.
func TestTailIsNotStripped(t *testing.T) {
	v, err := checkOptions("stop", "stop", []string{"--", "--pin"})
	if err != nil {
		t.Fatal(err)
	}
	rest, _, pin, _, _ := stripLifecycleFlags(v.args)
	if pin || len(rest) != 0 || !slices.Equal(v.tail, []string{"--pin"}) {
		t.Errorf("stop -- --pin: pin=%v rest=%q tail=%q", pin, rest, v.tail)
	}
	if msg := arityErrorN("stop", v.args, len(v.tail)); msg != "" {
		t.Errorf("stop -- --pin: %s", msg)
	}
	if c := tailConflict("stop", v.tail); c != "" {
		t.Errorf("stop: conflict %q", c)
	}
	if c := tailConflict("status", []string{"-l"}); c != "-l" {
		t.Errorf("status -- -l: conflict %q, want -l", c)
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
		v, _ := checkOptions(c.verb, c.verb, c.args)
		if help := v.help; help != c.help {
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

// The no-ops are listed, on one line, and never offered as completions.
func TestNoOpsInHelpNotInCompletions(t *testing.T) {
	var buf bytes.Buffer
	printCommandHelp(&buf, "list")
	if !strings.Contains(buf.String(), "Accepted for systemctl compatibility, no effect: --no-pager") {
		t.Errorf("list --help:\n%s", buf.String())
	}
	buf.Reset()
	printCommandHelp(&buf, "status")
	if strings.Contains(buf.String(), "--no-warn, --no-wall, -l") {
		t.Errorf("status --help lists its own -l as a no-op:\n%s", buf.String())
	}
	for _, sh := range []string{"bash", "zsh", "fish"} {
		// --no-legend is list-unit-files' own option since 4.15.0.
		for _, n := range []string{"no-pager", "no-ask-password"} {
			if strings.Contains(completionScript(sh), n) {
				t.Errorf("%s completion offers %s", sh, n)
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
		{[]string{"-p", sock, "status", "-x", "5", "web"}, 2, "", "status: unknown option -x"},
		{[]string{"-p", sock, "list", "--yaml"}, 2, "", "list: unknown option --yaml"},
		{[]string{"-p", sock, "is-enabled", "-d", "/x", "web"}, 2, "", "is-enabled: unknown option -d"},
		{[]string{"-p", sock, "kill", "--kill-whom=control", "web"}, 2, "", "--kill-whom=control is not supported"},
		{[]string{"-p", sock, "kill", "--kill-whom=main", "-s", "HUP"}, 2, "", "Usage: slinitctl signal"},
		{[]string{"-p", sock, "status", "--help"}, 0, "Usage: slinitctl status", ""},
		{[]string{"-p", sock, "list-dependencies", "-h"}, 0, "--reverse", ""},
		{[]string{"-p", sock, "stop", "--", "-odd"}, 1, "", "Failed to connect"},
		{[]string{"-p", sock, "list", "--no-pager", "-a"}, 1, "", "Failed to connect"},
		// --system after the command: fine for a socket that may be the
		// system's, refused for the user instance -u chose.
		{[]string{"-p", sock, "daemon-reload", "--system"}, 1, "", "Failed to connect"},
		{[]string{"-u", "-p", sock, "daemon-reload", "--system"}, 2, "", "put --system before the command"},
		{[]string{"-p", sock, "status", "--", "-l"}, 2, "", "would still be read as status's option"},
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
