package main

import (
	"testing"
)

// TestAdjustRoot: systemd's own tmpfiles.d/root.conf is "z / 555 - - -";
// systemd-tmpfiles opens "/" itself. slinit-tmpfiles asked for the
// parent of "/" and failed the line ("open parent /: invalid
// argument"). With no mode, owner or group to set it changes nothing,
// which is what an unprivileged test can check: the line resolves "/"
// and succeeds.
func TestAdjustRoot(t *testing.T) {
	for _, line := range []string{"z / - - -", "z /// - - -"} {
		e, err := parseLine(line)
		if err != nil {
			t.Fatal(err)
		}
		if err := apply(e); err != nil {
			t.Errorf("%s: %v", line, err)
		}
	}
}
