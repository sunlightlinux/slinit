package config

import (
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func parseManagedOOMDesc(t *testing.T, body string) (*ServiceDescription, error) {
	t.Helper()
	return Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+body), "svc", "/etc/slinit.d/svc")
}

func TestParseManagedOOMSettings(t *testing.T) {
	desc, err := parseManagedOOMDesc(t, "managed-oom-memory-pressure = kill\n"+
		"managed-oom-memory-pressure-limit = 42.5%\n"+
		"managed-oom-memory-pressure-duration = 1m30s\n"+
		"managed-oom-swap = kill\n"+
		"managed-oom-preference = avoid\n")
	if err != nil {
		t.Fatal(err)
	}
	want := service.ManagedOOM{MemoryPressure: service.ManagedOOMKill, MemoryPressureLimit: 4250,
		MemoryPressureDuration: 90 * time.Second, Swap: service.ManagedOOMKill, Preference: service.ManagedOOMPreferenceAvoid}
	if desc.ManagedOOM != want {
		t.Errorf("parsed %+v, want %+v", desc.ManagedOOM, want)
	}

	// Strict: a typo in a setting that kills is an error, not a default.
	for _, line := range []string{
		"managed-oom-memory-pressure = yes", "managed-oom-memory-pressure = Kill", "managed-oom-swap = on",
		"managed-oom-memory-pressure-limit = 60", "managed-oom-memory-pressure-limit = 100.5%",
		"managed-oom-memory-pressure-limit = 12.345%", "managed-oom-memory-pressure-limit = -1%",
		"managed-oom-memory-pressure-duration = 30", "managed-oom-memory-pressure-duration = 500ms",
		"managed-oom-memory-pressure-duration = 30sec", "managed-oom-preference = never",
		"managed-oom-swap += kill",
	} {
		if _, err := parseManagedOOMDesc(t, line+"\n"); err == nil {
			t.Errorf("%q accepted", line)
		}
	}
}

// The monitor reads and kills the service's cgroup: refused at load
// without one that is the service's alone.
func TestManagedOOMNeedsOwnCgroup(t *testing.T) {
	set := service.NewServiceSet(&testConsumerLogger{})
	set.SetDefaultCgroupPath("/sys/fs/cgroup/slinit")
	other := service.NewInternalService(set, "other")
	other.Record().SetCgroupPath("/sys/fs/cgroup/apps/other")
	set.AddService(other)
	dl := NewDirLoader(set, nil)
	for _, c := range []struct {
		body, err string
	}{
		{"managed-oom-swap = kill\n", "needs a cgroup of the service's own"},
		{"managed-oom-memory-pressure = kill\n", "needs a cgroup of the service's own"},
		{"managed-oom-memory-pressure = kill\ncgroup = /sys/fs/cgroup\n", "would kill every service below it"},
		{"managed-oom-memory-pressure = kill\ncgroup = /sys/fs/cgroup/system.slice\n", "would kill every service below it"},
		{"managed-oom-memory-pressure = kill\ncgroup = /sys/fs/cgroup/slinit\n", "shared default cgroup"},
		{"managed-oom-memory-pressure = kill\ncgroup = /sys/fs/cgroup/apps\n", "would kill service 'other'"},
		{"managed-oom-memory-pressure = kill\ncgroup = /sys/fs/cgroup/apps/other\n", "would kill service 'other'"},
		{"managed-oom-memory-pressure = kill\nslice = system.slice\n", ""},
		{"managed-oom-swap = kill\ncgroup = /sys/fs/cgroup/apps/mine\n", ""},
		// Settings without a kill monitor nothing and need nothing.
		{"managed-oom-memory-pressure-limit = 50%\nmanaged-oom-preference = omit\n", ""},
	} {
		desc, err := parseManagedOOMDesc(t, c.body)
		if err != nil {
			t.Fatalf("%q: %v", c.body, err)
		}
		err = dl.validateDesc("svc", desc)
		switch {
		case c.err == "" && err != nil:
			t.Errorf("%q refused: %v", c.body, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%q: %v, want an error containing %q", c.body, err, c.err)
		}
	}
}
