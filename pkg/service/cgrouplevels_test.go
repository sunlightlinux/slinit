package service

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// The cgroups another service, or every service without one of its own,
// runs in are named as held; slices, and what runs nothing, are not.
func TestCgroupLevelsHeld(t *testing.T) {
	set, _ := newTestSet()
	set.SetDefaultCgroupPath("/sys/fs/cgroup/shared/")
	set.SetCgroupTop("/sys/fs/cgroup")

	upper := NewProcessService(set, "upper")
	upper.Record().SetCgroupPath("/sys/fs/cgroup/X/A/")
	set.AddService(upper)
	sliced := NewProcessService(set, "sliced")
	sliced.Record().SetSlice("system.slice")
	set.AddService(sliced)
	target := NewInternalService(set, "target")
	target.Record().SetCgroupPath("/sys/fs/cgroup/T")
	set.AddService(target)
	svc := NewProcessService(set, "svc")
	svc.Record().SetCgroupPath("/sys/fs/cgroup/X/A/svc")
	set.AddService(svc)

	var p process.ExecParams
	svc.Record().ApplyProcessAttrs(&p)
	for dir, want := range map[string]bool{
		"/sys/fs/cgroup/X/A":                 true,
		"/sys/fs/cgroup/shared":              true,
		"/sys/fs/cgroup/system.slice/sliced": true,
		"/sys/fs/cgroup/system.slice":        false,
		"/sys/fs/cgroup/X":                   false,
		"/sys/fs/cgroup/T":                   false,
		"/sys/fs/cgroup/X/A/svc":             false, // its own
	} {
		if got := p.CgroupHeld(dir); got != want {
			t.Errorf("Held(%s) = %v, want %v", dir, got, want)
		}
	}
	if p.CgroupTop != "/sys/fs/cgroup" || p.CgroupInSlice {
		t.Errorf("cgroup = : top %q, in slice %v", p.CgroupTop, p.CgroupInSlice)
	}
	p = process.ExecParams{}
	sliced.Record().ApplyProcessAttrs(&p)
	if !p.CgroupInSlice {
		t.Error("slice = : InSlice not set")
	}
}
