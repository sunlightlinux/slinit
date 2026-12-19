// detect.go — chassis + virtualization detection.
//
// Chassis follows systemd-hostnamed's DMI mapping: read the SMBIOS
// chassis type from /sys/class/dmi/id/chassis_type and translate it
// to the systemd name set {desktop, laptop, server, tablet, handset,
// convertible, watch, embedded, vm, container}.
//
// Virtualization is a best-effort scan: container hints in /proc, then
// hypervisor hints via DMI and CPUID leaves exposed by /proc/cpuinfo.
// Returns "none" when nothing matches, matching systemd's default.

package hostname

import (
	"os"
	"strconv"
	"strings"
)

// DetectChassis reads DMI chassis_type and maps SMBIOS numbers to
// systemd's chassis name set. When mapping fails, falls back to VM /
// container detection so a virtualized guest reports as "vm" or
// "container" rather than the almost-always-"other" DMI default.
func DetectChassis() string {
	if v := DetectVirt(); v != "" && v != "none" {
		if isContainer(v) {
			return "container"
		}
		return "vm"
	}
	if n, err := strconv.Atoi(ReadTrimmed(DMIChassisTypePath)); err == nil {
		if c := chassisFromSMBIOS(n); c != "" {
			return c
		}
	}
	if n, err := strconv.Atoi(ReadTrimmed(ACPIProfilePath)); err == nil {
		if c := chassisFromACPI(n); c != "" {
			return c
		}
	}
	if c := strings.TrimRight(ReadTrimmed(DTChassisPath), "\x00"); ValidChassis(c) {
		return c
	}
	return ""
}

// chassisFromACPI maps the FADT's preferred PM profile, as systemd does
// when DMI's chassis type says nothing.
func chassisFromACPI(n int) string {
	switch n {
	case 1, 3, 6: // Desktop, Workstation, Appliance PC
		return "desktop"
	case 2: // Mobile
		return "laptop"
	case 4, 5, 7: // Enterprise, SOHO and Performance Server
		return "server"
	case 8:
		return "tablet"
	}
	return ""
}

// chassisFromSMBIOS maps SMBIOS 3.4.0 chassis_type values to systemd's
// chassis vocabulary. Unknown / vague codes (Other=1, Unknown=2) yield
// an empty string so the field is omitted rather than mislabelled.
func chassisFromSMBIOS(n int) string {
	switch n {
	case 3, 4, 5, 6, 7, 13, 15, 24, 25, 35, 36:
		// Desktop, Low-Profile, Pizza Box, Mini Tower, Tower,
		// All-in-One, Space-saving, Sealed-case PC, Multi-system,
		// Mini PC, Stick PC.
		return "desktop"
	case 8, 9, 10, 14:
		// Portable, Laptop, Notebook, Sub Notebook.
		return "laptop"
	case 11:
		return "handset"
	case 17, 23, 28, 29:
		// Main Server Chassis, Rack Mount, Blade, Blade Enclosure.
		return "server"
	case 30:
		return "tablet"
	case 31, 32:
		// Convertible, Detachable.
		return "convertible"
	case 33, 34:
		// IoT Gateway, Embedded PC.
		return "embedded"
	}
	return ""
}

// DetectVirt returns a systemd-style virtualization ID or "none".
// Order matters: container tests come first because a container inside
// a VM should still be identified as a container (matches
// systemd-detect-virt --container preference).
func DetectVirt() string {
	if v := detectContainer(); v != "" {
		return v
	}
	if v := detectVM(); v != "" {
		return v
	}
	return "none"
}

// detectContainer inspects /proc/1/environ for container= and
// /proc/self/cgroup / /proc/1/cgroup for cgroup-name hints. Matches
// what systemd-detect-virt --container looks at for the common cases.
func detectContainer() string {
	if v := envValue(Proc1EnvironPath, "container"); v != "" {
		return v
	}
	if b, err := os.ReadFile(Proc1CgroupPath); err == nil {
		s := string(b)
		switch {
		case strings.Contains(s, "docker"):
			return "docker"
		case strings.Contains(s, "lxc"):
			return "lxc"
		case strings.Contains(s, "machine.slice"):
			return "systemd-nspawn"
		case strings.Contains(s, "podman"):
			return "podman"
		}
	}
	// Explicit marker files.
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return "podman"
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "docker"
	}
	return ""
}

// detectVM checks DMI and /proc/cpuinfo for hypervisor identifiers.
// The DMI table is the primary source; falling back to cpuinfo lets
// us catch minimal or DMI-less hypervisors.
func detectVM() string {
	sysVendor := strings.ToLower(ReadTrimmed(DMISysVendorPath))
	product := strings.ToLower(ReadTrimmed(DMIProductNamePath))
	bios := strings.ToLower(ReadTrimmed(DMIBiosVendorPath))
	for _, hit := range []struct{ needle, id string }{
		{"kvm", "kvm"},
		{"qemu", "qemu"},
		{"bochs", "bochs"},
		{"vmware", "vmware"},
		{"virtualbox", "oracle"},
		{"innotek", "oracle"},
		{"xen", "xen"},
		{"parallels", "parallels"},
		{"hyper-v", "microsoft"},
		{"amazon ec2", "amazon"},
		// "Alibaba Cloud ECS" is narrower than the bare "Alibaba
		// Cloud" sys_vendor which can appear on non-VM hardware —
		// keep the ECS suffix so we only tag actual VM instances.
		// Mirrors systemd's post-v261 addition (abffa868a8, 2026-08).
		{"alibaba cloud ecs", "kvm"},
	} {
		if strings.Contains(sysVendor, hit.needle) ||
			strings.Contains(product, hit.needle) ||
			strings.Contains(bios, hit.needle) {
			return hit.id
		}
	}
	// Hyper-V's vendor is "Microsoft Corporation", which is also that of a
	// Surface, a real laptop or tablet; the product or the BIOS version
	// tells them apart.
	if strings.HasPrefix(sysVendor, "microsoft corporation") && strings.Contains(product, "virtual machine") ||
		strings.HasPrefix(strings.ToLower(ReadTrimmed(DMIBiosVersionPath)), "hyper-v") {
		return "microsoft"
	}
	// /proc/cpuinfo flags contain "hypervisor" whenever the CPU is
	// exposed under one, even without DMI hints.
	if b, err := os.ReadFile(ProcCPUInfoPath); err == nil {
		if strings.Contains(string(b), "hypervisor") {
			return "unknown"
		}
	}
	return ""
}

// isContainer returns true when the given DetectVirt result names a
// container runtime rather than a hypervisor.
func isContainer(v string) bool {
	switch v {
	case "docker", "podman", "lxc", "systemd-nspawn", "openvz", "rkt", "wsl":
		return true
	}
	return false
}

// envValue returns the value of ENV_KEY in a NUL-separated /proc
// environ file, or "" if absent. Never errors; missing file → "".
func envValue(path, key string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	prefix := key + "="
	for _, e := range strings.Split(string(data), "\x00") {
		if strings.HasPrefix(e, prefix) {
			return strings.TrimPrefix(e, prefix)
		}
	}
	return ""
}

// Paths overridable in tests.
var (
	Proc1EnvironPath = "/proc/1/environ"
	Proc1CgroupPath  = "/proc/1/cgroup"
	ProcCPUInfoPath  = "/proc/cpuinfo"
)
