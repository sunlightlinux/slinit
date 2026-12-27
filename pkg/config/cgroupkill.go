package config

import (
	"fmt"
	"path/filepath"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// cgroupWideSetting is the setting by which the service of desc signals its
// whole cgroup, and every one below it, or "".
func cgroupWideSetting(desc *ServiceDescription) string {
	switch desc.Type {
	case service.TypeProcess, service.TypeBGProcess, service.TypeScripted:
	default:
		return "" // runs nothing to signal
	}
	switch {
	case desc.Flags.KillAllOnStop:
		return "options = kill-all-on-stop"
	case desc.KillMode == service.KillModeControlGroup:
		return "kill-mode = control-group"
	case desc.KillMode == service.KillModeMixed:
		return "kill-mode = mixed"
	case desc.ExitType == service.ExitTypeCgroup:
		return "exit-type = cgroup"
	}
	return ""
}

// rootCgroupProblem says why an explicit cgroup = that is the root of the
// hierarchy, or a directory it is mounted below, does not go with a setting
// that signals the whole cgroup, or with delegate, which hands it to the
// service's user and clears it at the stop; "" where all is well. The root
// has every process of the machine in it, slinit's too: no stop of a service
// can mean that. Without such a setting it is only where the service runs.
func rootCgroupProblem(desc *ServiceDescription) string {
	if desc.CgroupPath == "" {
		return ""
	}
	// A relative path is one from slinit's working directory, PID 1's "/".
	if !underPath("/sys/fs/cgroup", filepath.Clean("/"+desc.CgroupPath)) && filepath.Clean("/"+desc.CgroupPath) != "/" {
		return ""
	}
	setting, does := cgroupWideSetting(desc), "signal"
	if desc.Delegate {
		setting, does = "delegate = yes", "hand over"
	}
	if setting == "" {
		return ""
	}
	return fmt.Sprintf("%s on cgroup = %s would %s every process of the machine; give the service a cgroup of "+
		"its own (slice = system.slice)", setting, desc.CgroupPath, does)
}

// warnCgroupKillsOthers reports a service whose stop signals other loaded
// services too, for it has a cgroup = theirs are, or are below, and the
// reverse: this service's cgroup is in one another service signals.
func (dl *DirLoader) warnCgroupKillsOthers(name string, desc *ServiceDescription) {
	if OnServiceWarning == nil || dl.set == nil {
		return
	}
	if setting := cgroupWideSetting(desc); setting != "" && desc.CgroupPath != "" {
		p := filepath.Clean(desc.CgroupPath)
		if d := dl.set.DefaultCgroupPath(); d != "" && underPath(filepath.Clean(d), p) {
			OnServiceWarning(name, fmt.Sprintf("%s on cgroup = %s, which is or holds the daemon's shared default cgroup: its stop "+
				"signals every service without a cgroup of its own", setting, desc.CgroupPath))
			return
		}
		if s, ep := dl.set.CgroupClaimedBy(p, name); s != nil {
			OnServiceWarning(name, fmt.Sprintf("%s on cgroup = %s: its stop signals service '%s' too, whose cgroup is %s; "+
				"give each a cgroup of its own", setting, desc.CgroupPath, s.Name(), ep))
			return
		}
	}
	own := desc.CgroupPath
	if own == "" && desc.Slice != "" {
		if root, ok := dl.set.SliceRoot(); ok {
			own = filepath.Join(root, desc.Slice, name)
		}
	}
	if own == "" {
		return
	}
	if s, sp := dl.set.CgroupSignalledBy(own, name); s != nil {
		OnServiceWarning(name, fmt.Sprintf("its cgroup %s is in that of service '%s' (cgroup = %s), whose stop signals every process "+
			"there; give each a cgroup of its own", own, s.Name(), sp))
	}
}
