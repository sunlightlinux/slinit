package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestSystemdManagedOOMMapping(t *testing.T) {
	const sl = "Slice=system.slice\n"
	for _, c := range []struct {
		body   string
		want   []string
		absent []string
		warn   string
	}{
		{body: sl + "ManagedOOMMemoryPressure=kill\nManagedOOMMemoryPressureLimit=50%\n" +
			"ManagedOOMMemoryPressureDurationSec=1min\nManagedOOMSwap=kill\nManagedOOMPreference=avoid\n",
			want: []string{"managed-oom-memory-pressure = kill", "managed-oom-memory-pressure-limit = 50.00%",
				"managed-oom-memory-pressure-duration = 60000000us", "managed-oom-swap = kill", "managed-oom-preference = avoid"}},
		{body: sl + "ManagedOOMMemoryPressureLimit=12.5‰\n", want: []string{"managed-oom-memory-pressure-limit = 1.25%"}},
		{body: sl + "ManagedOOMMemoryPressureLimit=7‱\n", want: []string{"managed-oom-memory-pressure-limit = 0.07%"}},
		// Defaults are left unset.
		{body: sl + "ManagedOOMMemoryPressure=auto\nManagedOOMSwap=auto\nManagedOOMPreference=none\nManagedOOMMemoryPressureLimit=0%\n",
			absent: []string{"managed-oom-memory-pressure", "managed-oom-swap", "managed-oom-preference", "managed-oom-memory-pressure-limit"}},
		// A later empty assignment resets to the default.
		{body: sl + "ManagedOOMSwap=kill\nManagedOOMSwap=\n", absent: []string{"managed-oom-swap"}},
		// Values systemd ignores with a warning.
		{body: sl + "ManagedOOMMemoryPressureLimit=101%\n", absent: []string{"managed-oom-memory-pressure-limit"}, warn: "ManagedOOMMemoryPressureLimit"},
		{body: sl + "ManagedOOMMemoryPressureLimit=60\n", absent: []string{"managed-oom-memory-pressure-limit"}, warn: "ManagedOOMMemoryPressureLimit"},
		{body: sl + "ManagedOOMMemoryPressureDurationSec=500ms\n", absent: []string{"managed-oom-memory-pressure-duration"}, warn: "at least 1s"},
		{body: sl + "ManagedOOMMemoryPressureDurationSec=infinity\n", absent: []string{"managed-oom-memory-pressure-duration"}, warn: "at least 1s"},
		{body: sl + "ManagedOOMSwap=yes\n", absent: []string{"managed-oom-swap"}, warn: "ManagedOOMSwap"},
		{body: sl + "ManagedOOMPreference=never\n", absent: []string{"managed-oom-preference"}, warn: "ManagedOOMPreference"},
		// Without a cgroup of its own the kills are dropped, the unit
		// still loads, and the operator is told.
		{body: "ManagedOOMMemoryPressure=kill\nManagedOOMSwap=kill\nManagedOOMPreference=avoid\n",
			want:   []string{"managed-oom-preference = avoid"},
			absent: []string{"managed-oom-memory-pressure", "managed-oom-swap"}, warn: "add Slice="},
	} {
		lines, warns := convertService(t, c.body)
		for _, w := range c.want {
			if !slices.Contains(lines, w) {
				t.Errorf("%q: missing %q in\n%s", c.body, w, strings.Join(lines, "\n"))
			}
		}
		for _, a := range c.absent {
			for _, l := range lines {
				if strings.HasPrefix(l, a+" ") {
					t.Errorf("%q: %q emitted", c.body, l)
				}
			}
		}
		gotWarn := slices.ContainsFunc(warns, func(w SystemdWarning) bool {
			return w.Level == "WARN" && strings.Contains(w.Msg, c.warn)
		})
		if c.warn != "" && !gotWarn {
			t.Errorf("%q: no WARN containing %q: %v", c.body, c.warn, warns)
		}
		if c.warn == "" {
			for _, w := range warns {
				if w.Level == "WARN" {
					t.Errorf("%q: unexpected %v", c.body, w)
				}
			}
		}
	}

	// The converted unit loads.
	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, nil)
	for _, body := range []string{sl + "ManagedOOMMemoryPressure=kill\n", "ManagedOOMSwap=kill\n"} {
		p := writeUnit(t, t.TempDir(), "probe.service", "[Service]\nExecStart=/bin/true\n"+body)
		desc, err := SystemdUnitToServiceDescription(p, "probe")
		if err != nil {
			t.Fatal(err)
		}
		if err := dl.validateDesc("probe", desc); err != nil {
			t.Errorf("%q: %v", body, err)
		}
	}
}
