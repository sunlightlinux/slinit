package main

import (
	"slices"
	"testing"
)

// systemd-run's --uid/--gid, --working-directory and --on-calendar become
// run's settings; the combinations systemd-run refuses are usage errors.
func TestRunExtraLines(t *testing.T) {
	runAs := ""
	lines, err := runExtraLines(&runAs, "builder", "users", "/srv/build", "Mon *-*-* 03:00", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if runAs != "builder:users" {
		t.Errorf("run-as = %q, want builder:users", runAs)
	}
	for _, want := range []string{"working-dir = /srv/build", "start-on-calendar = Mon *-*-* 03:00"} {
		if !slices.Contains(lines, want) {
			t.Errorf("missing %q in %q", want, lines)
		}
	}

	for name, c := range map[string]struct {
		runAs, uid, gid, dir, cal, active string
		wait                              bool
	}{
		"run-as and uid":       {runAs: "a", uid: "b"},
		"gid alone":            {gid: "users"},
		"relative dir":         {dir: "build"},
		"calendar and active":  {cal: "daily", active: "5s"},
		"calendar and wait":    {cal: "daily", wait: true},
		"bad calendar":         {cal: "every blue moon"},
		"newline in directory": {dir: "/srv\nx"},
	} {
		ra := c.runAs
		if _, err := runExtraLines(&ra, c.uid, c.gid, c.dir, c.cal, c.active, c.wait); err == nil {
			t.Errorf("%s: accepted", name)
		} else if _, ok := err.(usageError); !ok {
			t.Errorf("%s: %v is not a usage error", name, err)
		}
	}
}
