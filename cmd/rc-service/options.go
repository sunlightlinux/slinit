package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// options are what rc-service takes before the service, as OpenRC's does.
type options struct {
	ifExists     bool
	ifCrashed    bool
	ifInactive   bool
	ifStarted    bool
	ifNotStarted bool
	ifStopped    bool
	noDeps       bool
	dryRun       bool
	ended        bool // "--" was given: the service comes next
}

// longOptions gives the letter of each long one.
var longOptions = map[string]byte{
	"--debug": 'd', "--nodeps": 'D', "--ifcrashed": 'c', "--ifexists": 'i',
	"--ifinactive": 'I', "--ifnotstarted": 'N', "--ifstarted": 's',
	"--ifstopped": 'S', "--dry-run": 'Z',
	"--quiet": 'q', "--verbose": 'v', "--nocolor": 'C',
}

// splitOptions takes the options off argv. It leaves what it does not
// know, which is for translate to judge: -e, -l, -r, -h.
func splitOptions(argv []string) (o options, rest []string) {
	for len(argv) > 0 {
		a := argv[0]
		if a == "--" {
			o.ended = true
			return o, argv[1:]
		}
		letters := ""
		if c, ok := longOptions[a]; ok {
			letters = string(c)
		} else if len(a) > 1 && a[0] == '-' && strings.Trim(a[1:], "dDciINsSZqvC") == "" {
			letters = a[1:]
		} else {
			break
		}
		for _, c := range letters {
			switch c {
			case 'c':
				o.ifCrashed = true
			case 'D':
				o.noDeps = true
			case 'i':
				o.ifExists = true
			case 'I':
				o.ifInactive = true
			case 'N':
				o.ifNotStarted = true
			case 's':
				o.ifStarted = true
			case 'S':
				o.ifStopped = true
			case 'Z':
				o.dryRun = true
			}
			// d, q, v and C are for the output of an init script.
		}
		argv = argv[1:]
	}
	return o, argv
}

// needsState reports whether a condition on the service's state is given.
func (o options) needsState() bool {
	return o.ifCrashed || o.ifInactive || o.ifStarted || o.ifNotStarted || o.ifStopped
}

// met reports whether every condition holds in the state is-failed prints.
// slinit has no "inactive". One that crashed, which failed after it had
// started, counts as started, as in OpenRC: a restart after an upgrade is
// for it as well. One whose start failed is stopped.
func (o options) met(state string, crashed bool) bool {
	started := state == "STARTED" || crashed
	return !(o.ifCrashed && !crashed ||
		o.ifInactive ||
		o.ifStarted && !started ||
		o.ifNotStarted && started ||
		o.ifStopped && (crashed || state != "STOPPED" && state != "FAILED"))
}

// hadStarted reports whether the last start of a service that failed
// succeeded. FAILED is also the word for one whose start failed, or never
// began because a dependency did not start.
func hadStarted(bin, service string) bool {
	out, err := exec.Command(bin, "show", "-p", "Result", "-p", "StartRequestTimestamp",
		"-p", "ActiveEnterTimestamp", service).Output()
	if err != nil {
		return false
	}
	keys := map[string]string{}
	for line := range strings.Lines(string(out)) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		keys[k] = v
	}
	// Both to the second; the last is missing if it never was started.
	asked, err1 := time.Parse(time.RFC3339, keys["StartRequestTimestamp"])
	active, err2 := time.Parse(time.RFC3339, keys["ActiveEnterTimestamp"])
	return err1 == nil && err2 == nil && !active.Before(asked) && keys["Result"] != "dependency"
}

// check decides whether the action is to run. If not, code is the exit
// status: 0 where a condition is not met, as in OpenRC.
func (o options) check(bin, service string, stderr *os.File) (code int, run bool) {
	if o.ifExists {
		cmd := exec.Command(bin, "query-name", service)
		out, err := cmd.CombinedOutput()
		if err != nil {
			if isMissing(bin, service) {
				return 0, false
			}
			stderr.Write(out)
			return exitCode(err), false
		}
	}
	if !o.needsState() {
		return 0, true
	}
	cmd := exec.Command(bin, "is-failed", service)
	cmd.Stderr = stderr
	out, err := cmd.Output()
	state := strings.TrimSpace(string(out))
	if state == "" { // no such service, no daemon: said on stderr
		if code := exitCode(err); code != 0 {
			return code, false
		}
		return 1, false
	}
	return 0, o.met(state, state == "FAILED" && hadStarted(bin, service))
}

// isMissing reports whether there is no description of service. A daemon
// that cannot be asked does not make it missing: is-enabled reads the
// service directories, and exits 4 for one that they do not have.
func isMissing(bin, service string) bool {
	return exitCode(exec.Command(bin, "is-enabled", service).Run()) == 4
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && ee.ExitCode() > 0 {
		return ee.ExitCode()
	}
	return 1
}

// dryRunLine is what --dry-run prints.
func dryRunLine(args []string) string {
	return fmt.Sprintf("would run: slinitctl %s", strings.Join(args, " "))
}
