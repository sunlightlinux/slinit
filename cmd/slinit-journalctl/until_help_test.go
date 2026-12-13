package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// The help printed "-U, --until=TIME", but -U here is --user-unit (and
// forces --user); --until has no short form. The completions, built
// from the help, therefore had no --until at all.
func TestUntilHelpAndCompletion(t *testing.T) {
	var buf bytes.Buffer
	printHelp(&buf)
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, "--until=") && strings.Contains(line, "-U,") {
			t.Errorf("help pairs -U with --until: %q", line)
		}
	}
	opts, err := parseArgs([]string{"-U", "x"})
	if err != nil || len(opts.userUnitFilters) != 1 {
		t.Fatalf("-U x: %v %+v; -U is --user-unit", err, opts.userUnitFilters)
	}
	for f, want := range map[string]string{
		"slinit-journalctl.bash": "'--until='",
		"slinit-journalctl.zsh":  "'--until=",
		"slinit-journalctl.fish": "-l until ",
	} {
		b, err := os.ReadFile("../../completions/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("%s does not complete --until", f)
		}
	}
}
