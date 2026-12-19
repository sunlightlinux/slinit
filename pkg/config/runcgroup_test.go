package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A service that a reload gave another cgroup runs in the old one until its
// next start: a filter or the managed-oom monitor of another service there
// would still reach it.
func TestCgroupOfARunCountsAsTaken(t *testing.T) {
	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, nil)
	top := t.TempDir()
	old := filepath.Join(top, "old")
	if err := os.Mkdir(old, 0o755); err != nil {
		t.Fatal(err)
	}
	other := service.NewScriptedService(set, "other")
	other.SetStartCommand([]string{"/bin/true"})
	other.Record().SetCgroupPath(old)
	set.AddService(other)
	set.StartService(other)
	waitFor := func(want service.ServiceState) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); other.State() != want; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("state %v, want %v", other.State(), want)
			}
		}
	}
	waitFor(service.StateStarted)
	other.Record().SetCgroupPath(filepath.Join(top, "new"))

	check := func(cgroup string, taken bool) {
		t.Helper()
		for _, setting := range []string{"ip-address-deny = any", "managed-oom-swap = kill"} {
			desc, err := parseManagedOOMDesc(t, setting+"\ncgroup = "+cgroup+"\n")
			if err != nil {
				t.Fatal(err)
			}
			err = dl.validateDesc("svc", desc)
			if taken && (err == nil || !strings.Contains(err.Error(), "service 'other'")) {
				t.Errorf("%s on %s: %v, want it refused for 'other'", setting, cgroup, err)
			} else if !taken && err != nil {
				t.Errorf("%s on %s: %v", setting, cgroup, err)
			}
		}
	}
	check(old, true)
	check(filepath.Join(top, "new"), true)
	set.StopService(other)
	waitFor(service.StateStopped)
	check(old, false)
}
