package config

import (
	"slices"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A capability of capabilities= outside the bounding set does not reach the
// service, and the load says which and why.
func TestCapabilityOutsideBoundingSetTold(t *testing.T) {
	for body, want := range map[string][]string{
		"":                                      nil,
		"capability-bounding-set = none":        {"cap_net_raw: capability-bounding-set leaves it out", "cap_sys_time: capability-bounding-set leaves it out"},
		"capability-bounding-set = cap_net_raw": {"cap_sys_time: capability-bounding-set leaves it out"},
		"protect-clock = yes":                   {"cap_sys_time: protect-clock takes it out of the bounding set"},
		"private-devices = yes":                 nil,
	} {
		dir := t.TempDir()
		writeServiceFile(t, dir, "svc", "type = process\ncommand = /bin/true\ncapabilities = cap_net_raw cap_sys_time\n"+body+"\n")
		var got []string
		old := OnIgnoredSetting
		OnIgnoredSetting = func(_, setting, value, reason string) {
			if setting == "capabilities" {
				got = append(got, value+": "+reason)
			}
		}
		ss := service.NewServiceSet(&testReloadLogger{})
		loader := NewDirLoader(ss, []string{dir})
		ss.SetLoader(loader)
		_, err := loader.LoadService("svc")
		OnIgnoredSetting = old
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		for i := range want {
			want[i] += ", so the service does not get it"
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q: told %q, want %q", body, got, want)
		}
	}
}
