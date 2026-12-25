package service

import (
	"os"
	"path/filepath"
	"testing"
)

// control-group-controller asks the cgroup PID 1 has, not the root of the
// hierarchy, which is the host's in a container without a cgroup namespace.
func TestControlGroupControllerOfTheContainer(t *testing.T) {
	proc, mount := t.TempDir(), t.TempDir()
	oldProc, oldMount := cgroupProcFS, cgroupMountPoint
	cgroupProcFS, cgroupMountPoint = proc, mount
	defer func() { cgroupProcFS, cgroupMountPoint = oldProc, oldMount }()
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(mount+"/cgroup.controllers", "cpu memory pids\n")
	write(mount+"/pod/c1/cgroup.controllers", "pids\n")
	write(mount+"/pod/c1/init.scope/cgroup.controllers", "\n")
	for _, c := range []struct {
		own          string
		pids, memory bool
	}{
		{"/", true, true},
		{"/init.scope", true, true},
		{"/pod/c1", true, false},
		{"/pod/c1/init.scope", true, false},
		{"/../elsewhere", true, true},
		{"/gone", true, true},
	} {
		write(proc+"/1/cgroup", "1:name=x:/y\n0::"+c.own+"\n")
		if got, why := checkControlGroupController("pids"); got != c.pids {
			t.Errorf("%s: pids %v (%s)", c.own, got, why)
		}
		if got, why := checkControlGroupController("memory"); got != c.memory {
			t.Errorf("%s: memory %v (%s), want %v", c.own, got, why, c.memory)
		}
	}
}
