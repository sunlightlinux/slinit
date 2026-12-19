package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

func parseOut(t *testing.T, body string) *config.ServiceDescription {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x")
	os.WriteFile(path, []byte(body), 0o644)
	f, _ := os.Open(path)
	defer f.Close()
	desc, err := config.Parse(f, "x", "x")
	if err != nil {
		t.Fatalf("does not parse: %v\n%s", err, body)
	}
	return desc
}

// A "+" in front of the process field tells sysvinit not to do utmp
// accounting for it; it is not part of the command. Kept, the command
// was "+/sbin/agetty", which cannot run.
func TestPlusPrefixIsNotPartOfTheCommand(t *testing.T) {
	entries, _ := parseInittab(strings.NewReader("2:2345:respawn:+/sbin/agetty 38400 tty2\n"))
	res := convert(entries, dialectSysv)
	if len(res.services) != 1 {
		t.Fatalf("services: %v", keys(res.services))
	}
	for name, body := range res.services {
		desc := parseOut(t, body)
		if len(desc.Command) == 0 || desc.Command[0] != "/sbin/agetty" {
			t.Errorf("%s: command = %q\n%s", name, desc.Command, body)
		}
		if strings.Contains(body, "\ninittab-id") || strings.Contains(body, "\ninittab-line") {
			t.Errorf("%s: utmp accounting written for a + entry:\n%s", name, body)
		}
	}
	if !strings.Contains(strings.Join(res.notes, "\n"), "no utmp/wtmp accounting") {
		t.Errorf("no note: %v", res.notes)
	}
	// busybox has no such prefix: the command is what is written.
	res = convert(entries, dialectBusybox)
	for _, body := range res.services {
		if !strings.Contains(body, "command = +/sbin/agetty") {
			t.Errorf("busybox entry was changed:\n%s", body)
		}
	}
}

// An entry in no runlevel slinit wires is reported, not left silent.
func TestEntryInNoRunlevelIsReported(t *testing.T) {
	for _, line := range []string{"r6:6:wait:/etc/init.d/rc 6", "e::respawn:/bin/true", "z:06:once:/bin/true"} {
		entries, _ := parseInittab(strings.NewReader(line + "\n"))
		res := convert(entries, dialectSysv)
		if len(res.enableCmds) != 0 {
			t.Fatalf("%s: wired %v", line, res.enableCmds)
		}
		if !strings.Contains(strings.Join(res.notes, "\n"), "name no runlevel") {
			t.Errorf("%s: no note: %v", line, res.notes)
		}
	}
}
