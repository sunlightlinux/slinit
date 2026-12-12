package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A unit with a device, IP or bind filter and no Slice= is given the
// slice systemd puts it in, for the cgroup the filter is attached to:
// app.slice in a user instance, as for the cgroup resource settings. It
// was system.slice there too.
func TestFilterImpliedSliceFollowsScope(t *testing.T) {
	p := filepath.Join(t.TempDir(), "u.service")
	if err := os.WriteFile(p, []byte("[Service]\nExecStart=/bin/true\nIPAddressDeny=any\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		scope *ManagerScope
		want  string
	}{{nil, "system.slice"}, {&ManagerScope{User: true}, "app.slice"}} {
		cfg, warns, err := ConvertSystemdUnitFor(c.scope, p, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := cfg.hasMapped("slice"); got != c.want {
			t.Errorf("user=%v: slice = %q, want %q", c.scope != nil, got, c.want)
		}
		noted := false
		for _, w := range warns {
			if w.Level == "NOTE" && strings.HasPrefix(w.Msg, "slice = "+c.want+":") {
				noted = true
			}
		}
		if !noted {
			t.Errorf("user=%v: no note names %s: %v", c.scope != nil, c.want, warns)
		}
		// Not marked as the slice for resource settings is (its
		// delegation may be skipped): unchanged.
		if cfg.res != nil && cfg.res.sliceImplied {
			t.Errorf("user=%v: the filter's slice is marked as the resource settings' is", c.scope != nil)
		}
	}
}

// Properties mapped on their own make no unit: the cgroup is the
// caller's (slinitctl run's --slice). The slice a filter implied was
// left among the lines, after the caller's own slice line, where the
// one for resource settings is taken back and warned about.
func TestSystemdPropertiesDropFilterImpliedSlice(t *testing.T) {
	for _, props := range [][]string{
		{"IPAddressDeny=any"}, {"DevicePolicy=closed"}, {"SocketBindDeny=any"},
	} {
		lines, warns, err := SystemdProperties(props)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range lines {
			if strings.HasPrefix(l, "slice") {
				t.Errorf("%v: line %q among the properties' own", props, l)
			}
		}
		warned := false
		for _, w := range warns {
			if w.Level == "WARN" && strings.Contains(w.Msg, "slice=") {
				warned = true
			}
			if w.Level == "NOTE" && strings.HasPrefix(w.Msg, "slice = ") {
				t.Errorf("%v: note %q for a slice that is not written", props, w.Msg)
			}
		}
		if !warned {
			t.Errorf("%v: no warning that the filter needs slice= or cgroup=: %v", props, warns)
		}
	}
	// A slice the properties name themselves stays.
	lines, _, err := SystemdProperties([]string{"IPAddressDeny=any", "Slice=mine.slice"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "slice = mine.slice") {
		t.Errorf("Slice= of the properties lost: %q", lines)
	}
}
