package config

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// parseManagedOOM parses one managed-oom-* setting into m. Values are
// taken strictly: a typo in a setting that kills processes must not
// fall back to a default.
func parseManagedOOM(m *service.ManagedOOM, setting, value string) error {
	switch setting {
	case "managed-oom-memory-pressure", "managed-oom-swap":
		v, err := service.ParseManagedOOMMode(value)
		if err != nil {
			return err
		}
		if setting == "managed-oom-swap" {
			m.Swap = v
		} else {
			m.MemoryPressure = v
		}
	case "managed-oom-memory-pressure-limit":
		v, err := service.ParsePercentPermyriad(value)
		if err != nil {
			return err
		}
		m.MemoryPressureLimit = v
	case "managed-oom-memory-pressure-duration":
		v, err := service.ParseManagedOOMDuration(value)
		if err != nil {
			return err
		}
		m.MemoryPressureDuration = v
	case "managed-oom-preference":
		v, err := service.ParseManagedOOMPreference(value)
		if err != nil {
			return err
		}
		m.Preference = v
	default:
		return fmt.Errorf("unknown managed-oom setting")
	}
	return nil
}

// managedOOMCgroupProblem says why the managed-oom monitor cannot watch
// desc's cgroup, or "". It reads and kills the service's cgroup: that
// must hold the service alone, or the pressure measured would be other
// services' too and the kill would take them with it. A slice-derived
// cgroup (slice/<service>) is the service's own; an explicit cgroup =
// must not be the root, a slice, the daemon's shared default cgroup or
// hold a loaded service's cgroup. A service loaded later under it is
// not seen here; the monitor checks again at each start.
func (dl *DirLoader) managedOOMCgroupProblem(name string, desc *ServiceDescription) string {
	if !desc.ManagedOOM.Monitored() {
		return ""
	}
	const what = "managed-oom-memory-pressure / managed-oom-swap = kill"
	if desc.CgroupPath == "" && desc.Slice == "" {
		return what + " needs a cgroup of the service's own (slice or cgroup): the monitor reads and kills it"
	}
	if desc.CgroupPath == "" {
		return ""
	}
	p := filepath.Clean(desc.CgroupPath)
	if p == "/sys/fs/cgroup" || strings.HasSuffix(filepath.Base(p), ".slice") {
		return fmt.Sprintf("%s on cgroup = %s would kill every service below it; give the service a cgroup of "+
			"its own (slice = %s puts it in %s/<service>)", what, desc.CgroupPath, filepath.Base(p), p)
	}
	holds := func(other string) bool {
		other = filepath.Clean(other)
		return other != "." && (other == p || strings.HasPrefix(other, p+"/"))
	}
	if dl.set == nil {
		return ""
	}
	if holds(dl.set.DefaultCgroupPath()) {
		return fmt.Sprintf("%s on cgroup = %s, which is or holds the daemon's shared default cgroup, would kill "+
			"every service without a cgroup of its own", what, desc.CgroupPath)
	}
	for _, s := range dl.set.ListServices() {
		if s.Name() == name {
			continue
		}
		for _, ep := range s.Record().CgroupPaths() {
			if holds(ep) {
				return fmt.Sprintf("%s on cgroup = %s would kill service '%s' too, whose cgroup is %s; "+
					"give this service a cgroup of its own", what, desc.CgroupPath, s.Name(), filepath.Clean(ep))
			}
		}
	}
	return ""
}
