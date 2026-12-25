package config

import (
	"slices"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// warnCapsOutsideBounding reports the ambient capabilities the service does
// not get, as another of its settings takes them out of the bounding set.
// slinit-runner leaves them out at the start and says so only in the
// service's own output, which may go nowhere.
func warnCapsOutsideBounding(name string, desc *ServiceDescription) {
	if OnIgnoredSetting == nil || desc.Capabilities == "" {
		return
	}
	ambient, err := process.ParseCapabilities(desc.Capabilities)
	if err != nil {
		return // the parser has refused it
	}
	keep, _ := process.ParseCapabilities(desc.CapabilityBoundingSet)
	// As hardeningBoundingDrops and dropPrivateDevCaps in slinit-runner.
	drops := []struct {
		on      bool
		setting string
		caps    []uintptr
	}{
		{desc.PrivateDevices, "private-devices", []uintptr{process.CapMknod, process.CapSysRawio}},
		{desc.ProtectKernelModules, "protect-kernel-modules", []uintptr{process.CapSysModule}},
		{desc.ProtectKernelLogs, "protect-kernel-logs", []uintptr{process.CapSyslog}},
		{desc.ProtectClock, "protect-clock", []uintptr{process.CapSysTime, process.CapWakeAlarm}},
	}
	for i, c := range ambient {
		if slices.Contains(ambient[:i], c) {
			continue
		}
		by := ""
		if desc.CapabilityBoundingNone || (len(keep) > 0 && !slices.Contains(keep, c)) {
			by = "capability-bounding-set leaves it out"
		}
		for _, d := range drops {
			if by == "" && d.on && slices.Contains(d.caps, c) {
				by = d.setting + " takes it out of the bounding set"
			}
		}
		if by != "" {
			OnIgnoredSetting(name, "capabilities", process.CapabilityName(c), by+", so the service does not get it")
		}
	}
}
