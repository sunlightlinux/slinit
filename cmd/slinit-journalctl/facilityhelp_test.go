package main

import (
	"bytes"
	"strings"
	"testing"
)

// --facility=help lists the facility names, as journalctl's does: a
// heading (not with -q), then one per line, the numbers systemd has no
// name for as numbers.
func TestFacilityHelp(t *testing.T) {
	for _, args := range [][]string{{"--facility=help"}, {"--facility", "help"}, {"--facility=auth,help"}} {
		opts, err := parseArgs(args)
		if err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		if !opts.facilityHelp {
			t.Errorf("%q: facilityHelp not set", args)
		}
	}
	var out bytes.Buffer
	printFacilities(&out, false)
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 25 || lines[0] != "Available facilities:" || lines[1] != "kern" ||
		lines[11] != "authpriv" || lines[13] != "12" || lines[17] != "local0" || lines[24] != "local7" {
		t.Errorf("listing:\n%s", out.String())
	}
	out.Reset()
	printFacilities(&out, true)
	if strings.Contains(out.String(), "Available") {
		t.Error("-q printed the heading")
	}
	// Every name listed parses back to its number.
	for i, name := range lines[1:] {
		fs, err := parseFacilityList(name)
		if err != nil || len(fs) != 1 || fs[0] != i {
			t.Errorf("%q parses to %v, %v; want %d", name, fs, err, i)
		}
	}
}
