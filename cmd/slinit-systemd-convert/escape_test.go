package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A warning quotes the unit's values, which are its author's: an escape
// sequence or a carriage return in one acted on the terminal of whoever
// converted a unit of doubtful origin. The warnings and notes are
// escaped as journalctl escapes a message; printable text, UTF-8
// included, is kept. (Not a \r: in a unit it ends the line, as systemd's
// read_line takes it.)
func TestConvertEscapesWhatTheUnitSays(t *testing.T) {
	unit := filepath.Join(t.TempDir(), "t.service")
	body := "[Service]\nExecStart=/bin/true\nKillMode=we\x1b]0;x\x07\x08ird ăîșț 漢字\n"
	if err := os.WriteFile(unit, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	s := runConverter(t, "--verbose", unit)
	for _, bad := range []string{"\x1b", "\x07", "\x08", "\r"} {
		if strings.Contains(s, bad) {
			t.Errorf("stderr holds %q:\n%s", bad, s)
		}
	}
	if want := `[Service] KillMode=we\x1b]0;x\x07\x08ird ăîșț 漢字 ignored`; !strings.Contains(s, want) {
		t.Errorf("stderr lacks %q:\n%s", want, s)
	}
}
