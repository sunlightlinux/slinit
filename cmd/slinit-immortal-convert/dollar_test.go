package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// slinit expands $VAR in command settings when it loads the file ($$ is a
// literal dollar; slinit-service(5), "Variable substitution"). immortal
// does not: it splits cmd into words and executes them, so a `$HOME` in
// `cmd: sh -c '...$HOME...'` reaches the shell as is. The converter wrote
// the text through unescaped, so the converted service had the variable
// replaced at load time (by slinit's own environment, or by nothing).
func TestDollarInImmortalCommandStaysLiteral(t *testing.T) {
	t.Setenv("IMMORTAL_TEST_VAR", "EXPANDED-BY-SLINIT")
	out, _ := convert(t, "cmd: /bin/sh -c 'echo $IMMORTAL_TEST_VAR'\npost_exit: /bin/echo $1\n")
	desc, err := config.Parse(bytes.NewReader([]byte(out)), "svc", "converted")
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	got := strings.Join(desc.Command, " ")
	if strings.Contains(got, "EXPANDED-BY-SLINIT") || !strings.Contains(got, "$IMMORTAL_TEST_VAR") {
		t.Errorf("command = %q; the shell variable was expanded at load time, want it literal", got)
	}
	fin := strings.Join(desc.FinishCommand, " ")
	if !strings.Contains(fin, "$1") {
		t.Errorf("finish-command = %q; $1 was replaced at load time, want it literal", fin)
	}
}

// absoluteCommand rejoined the words with single spaces, which also
// squeezed the spaces inside a quoted argument.
func TestAbsoluteCommandKeepsQuotedSpaces(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	out, _ := convert(t, "cmd: sh -c 'echo \"a  b\"'\n")
	if !strings.Contains(out, `"a  b"`) {
		t.Errorf("two spaces inside the quoted argument were squeezed:\n%s", out)
	}
}
