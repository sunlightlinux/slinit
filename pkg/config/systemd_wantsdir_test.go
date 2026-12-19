package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Links in a unit's .wants/ and .requires/ are dependencies to systemd.
func TestDependencyDirsAreWarnedAbout(t *testing.T) {
	units := filepath.Join(t.TempDir(), "system")
	link := func(dir, name, target string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"a", "wanted", "required", "both", "masked"} {
		unit := "[Service]\nExecStart=/bin/true\n"
		if n == "a" {
			unit = "[Unit]\nWants=both.service\n" + unit
		}
		writeUnit(t, units, n+".service", unit)
	}
	link(units+"/a.service.wants", "wanted.service", "../wanted.service")
	link(units+"/a.service.wants", "both.service", "../both.service")
	link(units+"/a.service.wants", "some.target", "../some.target")
	link(units+"/a.service.wants", "masked.service", "/dev/null")
	link(units+"-lower/a.service.wants", "masked.service", "../masked.service")
	link(units+"-lower/a.service.requires", "required.service", "../required.service")

	_, warned := loadWarned(t, t.TempDir(), units, "a")
	for _, want := range []string{"`waits-for: wanted`", "`depends-on: required`"} {
		if !strings.Contains(warned, want) {
			t.Errorf("no %s in %q", want, warned)
		}
	}
	if n := strings.Count(warned, "\n"); n != 2 {
		t.Errorf("%d warnings, want 2:\n%s", n, warned)
	}
}
