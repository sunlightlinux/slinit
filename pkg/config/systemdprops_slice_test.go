package config

import (
	"strings"
	"testing"
)

// SystemdProperties maps properties for slinitctl run and set-property,
// not a unit: the slice a unit with resource directives is given (4.15.0)
// is not one of them. It made set-property refuse every resource
// property ("slice is not a resource setting set-property can change"),
// so a weight set during the boot was never written (functional case
// 362), and gave slinitctl run a slice it was not asked for. The caller
// decides the cgroup (run's --slice; set-property's service), and is
// told, as before, that the settings need one of the service's own.
func TestSystemdPropertiesAddNoSlice(t *testing.T) {
	lines, warns, err := SystemdProperties([]string{"CPUWeight=700"})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if k, _, _ := strings.Cut(l, "="); strings.TrimSpace(k) == "slice" {
			t.Errorf("lines %q carry a slice no property asked for", lines)
		}
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "cgroup-cpu-weight") {
		t.Errorf("lines = %q; want the weight alone", lines)
	}
	var noted bool
	for _, w := range warns {
		noted = noted || strings.Contains(w.Msg, "slice=")
	}
	if !noted {
		t.Errorf("warnings %v; want the note that the settings need slice= or cgroup=", warns)
	}
	// Slice= given as a property is the caller's own and stays.
	lines, _, err = SystemdProperties([]string{"CPUWeight=700", "Slice=apps.slice"})
	if err != nil || !strings.Contains(strings.Join(lines, "\n"), "slice = apps.slice") {
		t.Errorf("Slice= property: %q %v", lines, err)
	}
}
