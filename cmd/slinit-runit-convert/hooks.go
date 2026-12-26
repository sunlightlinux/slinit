package main

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// svShell is read before a script that calls sv, and gives it one that
// asks slinitctl.
//
//go:embed sv.sh
var svShell string

// self is this program, for the scripts it runs with --with-sv.
func self() string {
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return "/usr/bin/slinit-runit-convert"
}

// runWithSV is --with-sv SCRIPT [ARG...]: the script run by the shell its
// "#!" line names, with an sv that works under slinit. It does not return.
func runWithSV(args []string) {
	if len(args) == 0 || !filepath.IsAbs(args[0]) {
		fmt.Fprintln(os.Stderr, "usage: slinit-runit-convert --with-sv /path/to/script [argument...]")
		os.Exit(1)
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-runit-convert: %v\n", err)
		os.Exit(1)
	}
	argv := shellOf(string(b))
	if argv == nil {
		argv = []string{"/bin/sh"}
	}
	argv = append(append(argv, "-c", svShell), args...)
	err = syscall.Exec(argv[0], argv, os.Environ())
	fmt.Fprintf(os.Stderr, "slinit-runit-convert: %s: %v\n", argv[0], err)
	os.Exit(1)
}

// isShell reports whether the script is one sv.sh can be read before.
func isShell(script string) bool { return shellOf(script) != nil }

// callsSV reports whether a line of the script calls sv.
func callsSV(script string) bool {
	for _, line := range strings.Split(script, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") && svWordRe.MatchString(line) {
			return true
		}
	}
	return false
}

// svWarnings says where a script calls sv in a way that --with-sv does not
// answer: from an interpreter that is no shell, or as a program, by its
// path or through exec, where a shell function is not looked for.
func svWarnings(name, script string) []warning {
	if isBinary(script) {
		return nil
	}
	for _, line := range strings.Split(script, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") || !svWordRe.MatchString(line) {
			continue
		}
		if !isShell(script) || svProgramRe.MatchString(line) {
			return []warning{{"WARN", fmt.Sprintf(
				"%s calls sv in %q, which nothing answers under slinit — edit the script (in a shell script, a plain `sv` works)",
				name, line)}}
		}
	}
	return nil
}

// stateRe is a path of the state files runsv keeps: supervise/pid, or
// the /run/runit/supervise.NAME the directory links to.
var stateRe = regexp.MustCompile(`supervise/|runit/supervise\.`)

// superviseWarnings says when a script reads them.
func superviseWarnings(name, script string) []warning {
	for _, line := range strings.Split(script, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") && stateRe.MatchString(line) {
			return []warning{{"WARN", name +
				" reads supervise/, which runsv keeps and slinit does not — edit the script"}}
		}
	}
	return nil
}

// control is a control-command-SIGNAL setting.
type control struct{ signal, command string }

// controlSignals are the letters runsv takes, control/LETTER, for which it
// sends a signal.
var controlSignals = map[string]string{
	"t": "TERM", "h": "HUP", "a": "ALRM", "i": "INT", "q": "QUIT", "k": "KILL",
	"1": "USR1", "2": "USR2", "p": "STOP", "c": "CONT",
}

// controlScripts maps the scripts in control/. runsv runs one before it
// sends the signal, and sends none when the script exits 0; slinit's
// control-command takes the signal's place, so the command written sends
// it when the script fails. The process id is its last argument.
func controlScripts(dir string) (out []control, warns []warning) {
	entries, _ := os.ReadDir(filepath.Join(dir, "control")) // sorted
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(dir, "control", name)
		fi, err := os.Stat(path)
		if err != nil || !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 {
			continue // runsv runs executable files
		}
		sig, ok := controlSignals[name]
		if !ok {
			warns = append(warns, warning{"WARN", fmt.Sprintf(
				"control/%s not mapped: slinit runs a command in place of a signal only", name)})
			continue
		}
		b, _ := os.ReadFile(path)
		warns = append(warns, superviseWarnings("control/"+name, string(b))...)
		warns = append(warns, svWarnings("control/"+name, string(b))...)
		run := `"$0"`
		if callsSV(string(b)) && isShell(string(b)) {
			run = `'` + strings.ReplaceAll(self(), `'`, `'\''`) + `' --with-sv "$0"`
		}
		out = append(out, control{sig, joinCommand([]string{"/bin/sh", "-c",
			run + ` || kill -` + sig + ` "$1"`, path})})
		warns = append(warns, warning{"NOTE", fmt.Sprintf("control/%s → control-command-%s", name, sig)})
	}
	return out, warns
}
