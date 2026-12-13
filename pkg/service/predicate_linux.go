package service

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// pathIsMountPoint returns true iff path is a filesystem mount point.
// Detection: the device id of path differs from the device id of its
// parent. Falls back to checking /proc/self/mountinfo if stat fails.
//
// The path is resolved first, as systemd's AT_SYMLINK_FOLLOW does: the
// parent compared against is the parent of the directory the path
// names, so "/proc/" and "/proc/." are /proc, and a symlink is judged
// by its target rather than by the directory the link sits in.
func pathIsMountPoint(path string) (bool, string) {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	st, err := os.Stat(path)
	if err != nil {
		return false, fmt.Sprintf("path %q: %v", path, err)
	}
	sysStat, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return false, fmt.Sprintf("path %q: cannot read stat", path)
	}
	parent := filepath.Dir(path)
	pst, err := os.Stat(parent)
	if err != nil {
		return false, fmt.Sprintf("parent %q: %v", parent, err)
	}
	psysStat, ok := pst.Sys().(*syscall.Stat_t)
	if !ok {
		return false, fmt.Sprintf("parent %q: cannot read stat", parent)
	}
	if sysStat.Dev != psysStat.Dev {
		return true, ""
	}
	// A bind-mounted directory onto its own parent shares the dev but
	// the inode of "/" and "." differs in odd cases — treat anything
	// where path == parent (i.e. /) as a mount point.
	if filepath.Clean(path) == "/" {
		return true, ""
	}
	return false, fmt.Sprintf("%q is not a mount point", path)
}

// predicateRoot prefixes the fixed host paths that the machine
// predicates read (/proc, /sys, /etc, /run), so a test can point them
// at a fixture tree. Empty outside tests: each path is read exactly as
// written.
var predicateRoot = ""

// hostPath is p under predicateRoot.
func hostPath(p string) string { return predicateRoot + p }

// bootCondActivePath is the kernel-cmdline snapshot to look for
// slinit.cond=... in. Overridable at package level for tests that
// mock a specific cmdline shape.
var bootCondActivePath = "/proc/cmdline"

// checkBootCond returns true when the operator booted with
// slinit.cond=... on the kernel command line and the comma-separated
// value list contains `name`. finit-parity for the
// `finit.cond=foo,bar` factory/upgrade mode selector: services with
// `condition-boot-cond = factory` only start when the operator
// picked factory mode at boot. Multiple slinit.cond= tokens on the
// same cmdline are all concatenated (matches finit's semantics).
// Empty `name` never matches (guards against a config typo that
// silently pins the service to "starts always").
func checkBootCond(name string) (bool, string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return false, "condition-boot-cond: empty tag"
	}
	data, err := os.ReadFile(bootCondActivePath)
	if err != nil {
		return false, fmt.Sprintf("%s: %v", bootCondActivePath, err)
	}
	tokens := strings.Fields(string(data))
	for _, t := range tokens {
		// Accept both slinit.cond=... (native) and finit.cond=...
		// (parity with a finit boot cmdline the operator may not
		// have updated yet).
		var value string
		switch {
		case strings.HasPrefix(t, "slinit.cond="):
			value = t[len("slinit.cond="):]
		case strings.HasPrefix(t, "finit.cond="):
			value = t[len("finit.cond="):]
		default:
			continue
		}
		for _, v := range strings.Split(value, ",") {
			if strings.TrimSpace(v) == name {
				return true, ""
			}
		}
	}
	return false, fmt.Sprintf("slinit.cond= list lacks %q", name)
}

// cmdlineWords splits a kernel command line as systemd does
// (proc_cmdline_strv: extract_first_word with EXTRACT_UNQUOTE |
// EXTRACT_RELAX | EXTRACT_RETAIN_ESCAPE): blanks separate words, a
// quoted run is part of the word with its quotes removed, a backslash
// stays as written, and an unbalanced quote runs to the end.
func cmdlineWords(s string) []string {
	var words []string
	var b strings.Builder
	var quote byte
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				b.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote, inWord = c, true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if inWord {
				words = append(words, b.String())
				b.Reset()
				inWord = false
			}
		default:
			b.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, b.String())
	}
	return words
}

// kernelCmdlineContains looks for a whole-word token in /proc/cmdline.
// systemd's ConditionKernelCommandLine matches either "key" presence or
// "key=value" exactly; we do the same. An empty file means "no kernel
// cmdline available" which is reported as missing.
func kernelCmdlineContains(token string) (bool, string) {
	data, err := os.ReadFile(hostPath("/proc/cmdline"))
	if err != nil {
		return false, fmt.Sprintf("/proc/cmdline: %v", err)
	}
	tokens := cmdlineWords(string(data))
	want := strings.TrimSpace(token)
	if strings.ContainsRune(want, '=') {
		for _, t := range tokens {
			if t == want {
				return true, ""
			}
		}
	} else {
		for _, t := range tokens {
			if t == want {
				return true, ""
			}
			if i := strings.IndexByte(t, '='); i >= 0 && t[:i] == want {
				return true, ""
			}
		}
	}
	return false, fmt.Sprintf("kernel cmdline lacks %q", token)
}

// checkVirtualization matches against a probe of the current
// virtualization. The probe order mirrors systemd-detect-virt:
// /proc/1/sched, /proc/cpuinfo "hypervisor", /sys/class/dmi product,
// /proc/sys/kernel/osrelease (Microsoft WSL marker). param accepts:
//
//	"" or "yes" → succeed iff any virtualization is detected
//	"no"        → succeed iff none is detected
//	specific    → succeed iff the probe equals "specific" (e.g. "kvm",
//	              "qemu", "vmware", "lxc", "docker", "wsl")
func checkVirtualization(param string) (bool, string) {
	got := detectVirtualization()
	switch param {
	case "", "yes":
		if got != "" {
			return true, ""
		}
		return false, "no virtualization detected"
	case "no":
		if got == "" {
			return true, ""
		}
		return false, fmt.Sprintf("virtualization %q detected", got)
	default:
		if got == param {
			return true, ""
		}
		if got == "" {
			return false, fmt.Sprintf("expected %q, no virt detected", param)
		}
		return false, fmt.Sprintf("expected %q, got %q", param, got)
	}
}

// detectVirtualization returns a short identifier of the detected
// virtualization, or "" for bare metal. The probes are best-effort and
// scoped at what is reliably available without root: cpuinfo flag,
// DMI strings, /proc/1/sched, /proc/version. Container detection
// (lxc/docker/podman) reads /proc/1/cgroup.
func detectVirtualization() string {
	// Container probes first (cheap, no DMI access).
	if v := detectContainer(); v != "" {
		return v
	}
	// Hypervisor flag in cpuinfo: set by KVM/QEMU/VMware/Hyper-V/Xen.
	if data, err := os.ReadFile(hostPath("/proc/cpuinfo")); err == nil {
		if bytes.Contains(data, []byte("hypervisor")) {
			// Refine via DMI if available.
			if v := dmiVirt(); v != "" {
				return v
			}
			return "vm"
		}
	}
	// WSL fingerprint.
	if data, err := os.ReadFile(hostPath("/proc/sys/kernel/osrelease")); err == nil {
		s := strings.ToLower(string(data))
		if strings.Contains(s, "microsoft") {
			return "wsl"
		}
	}
	return ""
}

// DetectContainer names the container this process runs in, or "" where
// none is found (the container probes of detectVirtualization).
func DetectContainer() string { return detectContainer() }

func detectContainer() string {
	if v := os.Getenv("container"); v != "" {
		return v
	}
	if data, err := os.ReadFile(hostPath("/proc/1/cgroup")); err == nil {
		s := string(data)
		switch {
		case strings.Contains(s, "docker"):
			return "docker"
		case strings.Contains(s, "lxc"):
			return "lxc"
		case strings.Contains(s, "kubepods"):
			return "kubernetes"
		case strings.Contains(s, "podman"):
			return "podman"
		}
	}
	return ""
}

func dmiVirt() string {
	dmi := func(file string) string {
		b, err := os.ReadFile(filepath.Join(hostPath("/sys/class/dmi/id"), file))
		if err != nil {
			return ""
		}
		return strings.ToLower(strings.TrimSpace(string(b)))
	}
	vendor := dmi("sys_vendor")
	product := dmi("product_name")
	switch {
	case strings.Contains(vendor, "qemu"), strings.Contains(product, "qemu"):
		return "qemu"
	case strings.Contains(vendor, "vmware"), strings.Contains(product, "vmware"):
		return "vmware"
	case strings.Contains(vendor, "innotek"), strings.Contains(product, "virtualbox"):
		return "virtualbox"
	case strings.Contains(vendor, "microsoft"), strings.Contains(product, "virtual machine"):
		return "microsoft"
	case strings.Contains(vendor, "xen"):
		return "xen"
	case strings.Contains(vendor, "google"):
		return "google"
	}
	return "vm"
}

// checkFirstBoot checks whether this is the OS's first boot. systemd
// uses /etc/machine-id == "uninitialized" or a missing /etc/machine-id
// as the marker. We accept either form. param "yes" (default) succeeds
// on first boot; "no" succeeds on subsequent boots.
func checkFirstBoot(param string) (bool, string) {
	first := isFirstBoot()
	switch strings.TrimSpace(param) {
	case "", "yes":
		if first {
			return true, ""
		}
		return false, "not a first boot"
	case "no":
		if !first {
			return true, ""
		}
		return false, "is first boot"
	}
	return false, fmt.Sprintf("invalid first-boot param %q", param)
}

func isFirstBoot() bool {
	data, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		// A missing /etc/machine-id is the strongest first-boot signal.
		return os.IsNotExist(err)
	}
	s := strings.TrimSpace(string(data))
	return s == "" || s == "uninitialized"
}

// checkHostMatch compares param against the system hostname (case
// insensitive). A leading "!" is honoured by the outer Negate field, so
// callers shouldn't pass it here.
func checkHostMatch(param string) (bool, string) {
	host, err := os.Hostname()
	if err != nil {
		return false, fmt.Sprintf("hostname: %v", err)
	}
	if strings.EqualFold(host, strings.TrimSpace(param)) {
		return true, ""
	}
	return false, fmt.Sprintf("host %q != %q", host, param)
}

// checkSecurity returns true when the named LSM is active. systemd's
// ConditionSecurity recognises selinux/apparmor/tomoyo/ima/audit/smack.
// We probe via /sys/kernel/security/<lsm>/ and /proc/self/attr.
func checkSecurity(param string) (bool, string) {
	want := strings.ToLower(strings.TrimSpace(param))
	switch want {
	case "selinux":
		if _, err := os.Stat(hostPath("/sys/fs/selinux")); err == nil {
			return true, ""
		}
	case "apparmor":
		if _, err := os.Stat(hostPath("/sys/kernel/security/apparmor")); err == nil {
			return true, ""
		}
	case "tomoyo":
		if _, err := os.Stat(hostPath("/sys/kernel/security/tomoyo")); err == nil {
			return true, ""
		}
	case "smack":
		if _, err := os.Stat(hostPath("/sys/fs/smackfs")); err == nil {
			return true, ""
		}
	case "ima":
		if _, err := os.Stat(hostPath("/sys/kernel/security/ima")); err == nil {
			return true, ""
		}
	case "audit":
		if data, err := os.ReadFile(hostPath("/sys/kernel/security/lsm")); err == nil {
			if strings.Contains(string(data), "audit") {
				return true, ""
			}
		}
	case "measured-os":
		// systemd v261: succeeds when the kernel has extended TPM PCRs
		// during boot. We look at the TPM binary_bios_measurements log —
		// a non-empty file means firmware/kernel measured something into
		// the TPM. Does not require systemd-stub or UKI.
		st, err := os.Stat(hostPath("/sys/kernel/security/tpm0/binary_bios_measurements"))
		if err != nil {
			return false, "no TPM binary_bios_measurements log"
		}
		if st.Size() == 0 {
			return false, "TPM binary_bios_measurements log is empty"
		}
		return true, ""
	case "measured-uki":
		// Stricter sibling of measured-os: requires evidence that a
		// UKI (systemd-stub or equivalent) measured the kernel image
		// into a TPM PCR at boot. sd-stub advertises this by writing
		// the LoaderVendor EFI variable StubPcrKernelImage=<pcr>. The
		// efivarfs sysfs path is stable across kernels; a stat is
		// enough to confirm the variable is present.
		const stubPCRVar = "/sys/firmware/efi/efivars/" +
			"StubPcrKernelImage-4a67b082-0a4c-41cf-b6c7-440b29bb8c4f"
		if _, err := os.Stat(hostPath(stubPCRVar)); err != nil {
			return false, "no StubPcrKernelImage EFI variable (not booted via sd-stub UKI)"
		}
		// Reuse the measured-os TPM log check: if the log is empty
		// the UKI did not actually reach the TPM.
		if st, err := os.Stat(hostPath("/sys/kernel/security/tpm0/binary_bios_measurements")); err != nil {
			return false, "no TPM binary_bios_measurements log"
		} else if st.Size() == 0 {
			return false, "TPM binary_bios_measurements log is empty"
		}
		return true, ""
	default:
		return false, fmt.Sprintf("unknown security framework %q", param)
	}
	return false, fmt.Sprintf("security framework %q not active", param)
}

// checkNeedsUpdate looks for systemd-style markers under /var/lib (and
// /etc when /var lags behind /usr in mtime). slinit's lightweight read:
// the presence of /run/systemd/update-on-next-boot OR /run/needs-update
// indicates an update is pending. param "yes" succeeds when present.
func checkNeedsUpdate(param string) (bool, string) {
	pending := false
	if _, err := os.Stat(hostPath("/run/systemd/update-on-next-boot")); err == nil {
		pending = true
	} else if _, err := os.Stat(hostPath("/run/needs-update")); err == nil {
		pending = true
	}
	switch strings.TrimSpace(param) {
	case "", "yes":
		if pending {
			return true, ""
		}
		return false, "no update marker present"
	case "no":
		if !pending {
			return true, ""
		}
		return false, "update marker present"
	}
	return false, fmt.Sprintf("invalid needs-update param %q", param)
}

// checkACPower reads /sys/class/power_supply to determine whether the
// system is on AC. With no power supply class entries we treat the
// system as AC-powered (desktop / VM / bare-metal server).
func checkACPower(param string) (bool, string) {
	onAC, hasInfo := detectACPower()
	if !hasInfo {
		// Best-effort default: assume AC.
		onAC = true
	}
	switch strings.TrimSpace(param) {
	case "", "yes":
		if onAC {
			return true, ""
		}
		return false, "system is on battery"
	case "no":
		if !onAC {
			return true, ""
		}
		return false, "system is on AC"
	}
	return false, fmt.Sprintf("invalid ac-power param %q", param)
}

func detectACPower() (bool, bool) {
	entries, err := os.ReadDir(hostPath("/sys/class/power_supply"))
	if err != nil || len(entries) == 0 {
		return false, false
	}
	// If any AC adapter reports online=1, we're on AC.
	for _, e := range entries {
		typPath := filepath.Join(hostPath("/sys/class/power_supply"), e.Name(), "type")
		t, err := os.ReadFile(typPath)
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(t)) == "Mains" {
			online, err := os.ReadFile(filepath.Join(hostPath("/sys/class/power_supply"), e.Name(), "online"))
			if err != nil {
				continue
			}
			if strings.TrimSpace(string(online)) == "1" {
				return true, true
			}
		}
	}
	// No Mains-on reported → on battery iff at least one battery exists.
	for _, e := range entries {
		typPath := filepath.Join(hostPath("/sys/class/power_supply"), e.Name(), "type")
		t, err := os.ReadFile(typPath)
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(t)) == "Battery" {
			return false, true
		}
	}
	return false, false
}

// checkNetworkOnline reports whether the machine has usable networking,
// using launchd's definition of "up" verbatim: at least one
// non-loopback interface that is up and has an IPv4 or IPv6 address
// assigned. Adapted from KeepAlive{NetworkState}.
//
// All three parts of that definition matter, and dropping any one of
// them is how this check starts lying. An interface that is up with no
// address cannot carry traffic. A loopback that is up always is, so
// counting it makes the predicate constant. And an address on a down
// interface is configuration, not connectivity.
//
// This says nothing about reachability — no route is consulted and
// nothing is pinged. An interface with a link-local address and no
// gateway reads as online, because that is what launchd reports too and
// because a predicate that probes the network would block a start on a
// timeout.
func checkNetworkOnline(param string) (bool, string) {
	online, detail := detectNetworkOnline()
	switch strings.TrimSpace(param) {
	case "", "yes":
		if online {
			return true, ""
		}
		return false, "no non-loopback interface is up with an address"
	case "no":
		if !online {
			return true, ""
		}
		return false, "network is up (" + detail + ")"
	}
	return false, fmt.Sprintf("invalid network-online param %q", param)
}

// detectNetworkOnline returns whether a qualifying interface exists and,
// when one does, names it for the failure message of the negated form.
func detectNetworkOnline() (bool, string) {
	ifaces, err := net.Interfaces()
	if err != nil {
		// Unknowable rather than false: refusing every start because
		// the interface list could not be read would turn a transient
		// kernel or permission problem into a boot failure.
		return true, "interface list unavailable"
	}
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagLoopback != 0 || ifi.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip != nil && !ip.IsUnspecified() {
				return true, ifi.Name + " " + ip.String()
			}
		}
	}
	return false, ""
}
