// Package secscore scores how exposed a service is from its hardening
// settings: systemd-analyze security's table of checks
// (src/analyze/analyze-security.c, security_assessor_table), with each
// check mapped to the slinit settings that deliver the same confinement.
//
// The weights, ranges and arithmetic are systemd's, so an exposure is
// comparable with systemd-analyze's for the same unit. A check is only
// credited when slinit enforces what systemd's check credits; where
// slinit enforces more than systemd's check sees (no-new-privs and the
// native-ABI-only rule that come with every slinit seccomp filter), the
// check says so in its description. Assess is pure: it reads a parsed
// description and returns the results.
package secscore

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/bpfip"
	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/seccomp"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// Result is one check's verdict for a service.
type Result struct {
	ID          string   // systemd-analyze's name for the check: "PrivateNetwork="
	Settings    []string // the slinit settings that deliver it
	Description string
	Weight      uint64
	Range       uint64
	Badness     uint64 // 0 (confined) to Range (exposed); 0 when NA
	NA          bool   // the check does not apply to this service
	// Exposure is the check's share of the overall exposure, in tenths,
	// rounded up as systemd rounds it; 0 when good or NA.
	Exposure uint64
}

// Assessment is a service's checks and its overall exposure.
type Assessment struct {
	Checks   []Result
	Exposure uint64 // tenths: 0..100 is 0.0..10.0
	Level    string
}

// na is the badness of a check that does not apply, as systemd's
// UINT64_MAX.
const na = ^uint64(0)

// check is one row of the table: systemd's id, weight, range and
// wording, the slinit settings that deliver it, and how a service is
// judged (assess returns the badness, na, and a description that
// replaces good/bad when not empty).
type check struct {
	id        string
	settings  []string
	weight    uint64
	rng       uint64
	good, bad string
	assess    func(f *facts) (uint64, string)
}

// levels are systemd's names for an exposure, from the top.
var levels = []struct {
	min  uint64
	name string
}{
	{100, "DANGEROUS"}, {90, "UNSAFE"}, {75, "EXPOSED"}, {50, "MEDIUM"},
	{10, "OK"}, {1, "SAFE"}, {0, "PERFECT"},
}

// Level is systemd-analyze security's word for an exposure in tenths.
func Level(exposure uint64) string {
	for _, l := range levels {
		if exposure >= l.min {
			return l.name
		}
	}
	return "PERFECT"
}

func divUp(a, b uint64) uint64 { return (a + b - 1) / b }

// Assess scores desc. userScope says the service is a user instance's,
// as systemd's --user: it runs as the calling user.
func Assess(desc *config.ServiceDescription, userScope bool) Assessment {
	f := newFacts(desc, userScope)
	var a Assessment
	var badSum, weightSum uint64
	for _, c := range table {
		b, d := c.assess(f)
		r := Result{ID: c.id, Settings: c.settings, Weight: c.weight, Range: c.rng}
		switch {
		case b == na:
			r.NA = true
		case b == 0:
			r.Description = c.good
		default:
			r.Badness = b
			r.Description = c.bad
		}
		if d != "" {
			r.Description = d
		}
		if !r.NA {
			badSum += divUp(r.Badness*c.weight, c.rng)
			weightSum += c.weight
		}
		a.Checks = append(a.Checks, r)
	}
	for i := range a.Checks {
		if r := &a.Checks[i]; !r.NA && r.Badness > 0 {
			r.Exposure = divUp(divUp(r.Badness*r.Weight*100, r.Range), weightSum)
		}
	}
	a.Exposure = divUp(badSum*100, weightSum)
	a.Level = Level(a.Exposure)
	return a
}

// facts are the settings the checks read, as slinit applies them.
type facts struct {
	d         *config.ServiceDescription
	userScope bool
	user      string // run-as's user part
	bounding  uint64 // the effective capability bounding set
	nnp       bool   // no-new-privs is set, asked for or implied
	// seccompKnob: a hardening setting that installs a seccomp filter;
	// userSeccomp: the system-call-* settings install one.
	seccompKnob, userSeccomp bool
	filter                   *seccomp.Filter // system-call-filter, resolved; nil without one
}

func newFacts(d *config.ServiceDescription, userScope bool) *facts {
	f := &facts{d: d, userScope: userScope}
	f.user, _, _ = strings.Cut(d.RunAs, ":")

	f.bounding = 1<<(process.CapCheckpointRestore+1) - 1
	if d.CapabilityBoundingSet != "" {
		caps, _ := process.ParseCapabilities(d.CapabilityBoundingSet)
		f.bounding = 0
		for _, c := range caps {
			f.bounding |= 1 << c
		}
	}
	if d.CapabilityBoundingNone {
		f.bounding = 0 // capability-bounding-set = none
	}
	// What slinit-runner takes out of the bounding set with them, as
	// systemd's unit_patch_contexts does.
	drop := func(on bool, caps ...uintptr) {
		for _, c := range caps {
			if on {
				f.bounding &^= 1 << c
			}
		}
	}
	drop(d.PrivateDevices, process.CapMknod, process.CapSysRawio)
	drop(d.ProtectKernelModules, process.CapSysModule)
	drop(d.ProtectKernelLogs, process.CapSyslog)
	drop(d.ProtectClock, process.CapSysTime, process.CapWakeAlarm)

	// The knobs slinit-runner enforces with a seccomp filter of their
	// own (all but protect-control-groups and
	// memory-deny-write-execute), and the system-call-* settings,
	// which install the main filter.
	f.seccompKnob = d.ProtectKernelTunables || d.ProtectKernelModules || d.ProtectKernelLogs ||
		d.ProtectClock || d.ProtectHostname || d.LockPersonality || d.RestrictRealtime ||
		d.RestrictNamespaces || d.RestrictSUIDSGID || d.RestrictFileSystems || d.RestrictAFEnabled
	f.userSeccomp = len(d.SystemCallFilter) > 0 || len(d.SystemCallLog) > 0 ||
		d.SystemCallErrorNumber != "" || len(d.SystemCallArchitectures) > 0
	// The loader sets no-new-privs for every seccomp and hardening
	// setting (ServiceRecord.ApplyProcessAttrs).
	f.nnp = d.NoNewPrivs || f.seccompKnob || f.userSeccomp || len(d.IOUringFilter) > 0 ||
		d.ProtectControlGroups || d.MemoryDenyWriteExecute
	if len(d.SystemCallFilter) > 0 {
		// The parser has already accepted these items.
		f.filter, _ = seccomp.Build(d.SystemCallFilter, seccomp.ModeAllow, nil, 0, nil)
	}
	return f
}

// runsPrivileged is systemd's security_info_runs_privileged.
func (f *facts) runsPrivileged() bool {
	switch {
	case f.userScope:
		return false
	case f.user == "0" || f.user == "root":
		return true
	case f.d.DynamicUser:
		return false
	}
	return f.user == ""
}

// nsRestricted says the service cannot create namespaces of the type.
func (f *facts) nsRestricted(cloneFlag uintptr) bool {
	// A list form allows the types in RestrictNamespacesAllow.
	return f.d.RestrictNamespaces && f.d.RestrictNamespacesAllow&uint32(cloneFlag) == 0
}

// afAllowed says restrict-address-families leaves the service a family
// of the class: inet, unix, netlink, packet or other.
func (f *facts) afAllowed(class string) bool {
	if !f.d.RestrictAFEnabled {
		return true
	}
	for _, tok := range f.d.RestrictAddressFamilies {
		if afClass(tok) == class {
			return true
		}
	}
	return false
}

// afClass is the class of an address family as slinit-runner reads the
// token (AF_ optional, any case, or a number).
func afClass(tok string) string {
	switch strings.TrimPrefix(strings.ToUpper(tok), "AF_") {
	case "INET", "INET6", "2", "10":
		return "inet"
	case "UNIX", "LOCAL", "1":
		return "unix"
	case "NETLINK", "16":
		return "netlink"
	case "PACKET", "17":
		return "packet"
	}
	return "other"
}

func boolCheck(id, setting string, weight uint64, good, bad string, on func(*config.ServiceDescription) bool) check {
	return check{id: id, settings: []string{setting}, weight: weight, rng: 1, good: good, bad: bad,
		assess: func(f *facts) (uint64, string) { return badIf(!on(f.d)), "" }}
}

func badIf(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

func capCheck(id string, weight uint64, good, bad string, caps ...uintptr) check {
	return check{id: id, settings: []string{"capability-bounding-set"}, weight: weight, rng: 1, good: good, bad: bad,
		assess: func(f *facts) (uint64, string) {
			for _, c := range caps {
				if f.bounding&(1<<c) != 0 {
					return 1, ""
				}
			}
			return 0, ""
		}}
}

func nsCheck(id string, weight uint64, good, bad string, cloneFlag uintptr) check {
	return check{id: id, settings: []string{"restrict-namespaces"}, weight: weight, rng: 1, good: good, bad: bad,
		assess: func(f *facts) (uint64, string) { return badIf(!f.nsRestricted(cloneFlag)), "" }}
}

func afCheck(id, class string, weight uint64, good, bad string) check {
	return check{id: id, settings: []string{"restrict-address-families"}, weight: weight, rng: 1, good: good, bad: bad,
		assess: func(f *facts) (uint64, string) { return badIf(f.afAllowed(class)), "" }}
}

// syscallCheck is systemd's assess_system_call_filter for a group.
func syscallCheck(group string, weight uint64) check {
	return check{id: "SystemCallFilter=~" + group, settings: []string{"system-call-filter"}, weight: weight, rng: 10,
		assess: func(f *facts) (uint64, string) {
			if f.filter == nil {
				return 10, "Service does not filter system calls"
			}
			allow := f.filter.Mode == seccomp.ModeAllow
			listed := map[string]bool{}
			for _, s := range f.filter.Syscalls {
				listed[s] = true
			}
			members, _ := seccomp.ExpandGroup(group)
			offender := ""
			for _, s := range members {
				if _, ok := seccomp.SyscallNumber(s); ok && listed[s] == allow {
					offender = s
					break
				}
			}
			switch {
			case allow && offender != "":
				return 9, fmt.Sprintf("System call allow list defined for service, and %s is included (e.g. %s is allowed)", group, offender)
			case allow:
				return 0, fmt.Sprintf("System call allow list defined for service, and %s is not included", group)
			case offender != "":
				return 10, fmt.Sprintf("System call deny list defined for service, and %s is not included (e.g. %s is allowed)", group, offender)
			}
			return 0, fmt.Sprintf("System call deny list defined for service, and %s is included", group)
		}}
}

// Linux clone flags, for the namespace checks.
const (
	cloneNewNS     = 0x00020000
	cloneNewCgroup = 0x02000000
	cloneNewUTS    = 0x04000000
	cloneNewIPC    = 0x08000000
	cloneNewUser   = 0x10000000
	cloneNewPID    = 0x20000000
	cloneNewNet    = 0x40000000
)

// table is systemd's security_assessor_table, in its order.
var table = []check{
	{id: "User=/DynamicUser=", settings: []string{"run-as", "dynamic-user"}, weight: 2000, rng: 10,
		bad: "Service runs as root user",
		assess: func(f *facts) (uint64, string) {
			switch {
			case f.d.DynamicUser:
				// slinit's transient UID wins over run-as.
				return 0, "Service runs under a transient non-root user identity"
			case f.user == "nobody":
				return 9, "Service runs under as 'nobody' user, which should not be used for services"
			case f.user != "" && f.user != "0" && f.user != "root":
				return 0, "Service runs under a static non-root user identity"
			case f.userScope:
				return 0, "Service runs under the calling user's identity"
			}
			return 10, ""
		}},
	{id: "SupplementaryGroups=", settings: []string{"supplementary-groups"}, weight: 200, rng: 1,
		good: "Service has no supplementary groups", bad: "Service runs with supplementary groups",
		assess: func(f *facts) (uint64, string) {
			if f.runsPrivileged() {
				return na, "Service runs as root, option does not matter"
			}
			return badIf(len(f.d.SupplementaryGroups) > 0), ""
		}},
	boolCheck("PrivateDevices=", "private-devices", 1000,
		"Service has no access to hardware devices", "Service potentially has access to hardware devices",
		func(d *config.ServiceDescription) bool { return d.PrivateDevices }),
	// Only an explicit namespace-mount: the mount namespace slinit makes
	// for the sandbox settings keeps the host's propagation, so on a
	// host whose / is shared the service's mounts reach the host.
	boolCheck("PrivateMounts=", "namespace-mount", 1000,
		"Service cannot install system mounts", "Service may install system mounts",
		func(d *config.ServiceDescription) bool { return d.NamespaceMount }),
	boolCheck("PrivateNetwork=", "namespace-net", 2500,
		"Service has no access to the host's network", "Service has access to the host's network",
		func(d *config.ServiceDescription) bool { return d.NamespaceNet }),
	boolCheck("PrivateTmp=", "private-tmp", 1000,
		"Service has no access to other software's temporary files", "Service has access to other software's temporary files",
		func(d *config.ServiceDescription) bool { return d.PrivateTmp }),
	{id: "PrivateUsers=", settings: []string{"private-users", "namespace-user", "namespace-uid-map", "namespace-gid-map"}, weight: 1000, rng: 1,
		good: "Service does not have access to other users", bad: "Service has access to other users",
		assess: func(f *facts) (uint64, string) {
			// systemd's PrivateUsers= maps single IDs to themselves; a
			// mapping of a range lets the service become other users.
			switch f.d.PrivateUsers {
			case "self":
				return 0, ""
			case "identity":
				return 1, "Service has access to other users (private-users = identity maps a range of IDs)"
			}
			if !f.d.NamespaceUser {
				return 1, ""
			}
			for _, m := range append(append([]config.IDMapping{}, f.d.NamespaceUidMap...), f.d.NamespaceGidMap...) {
				if m.Size != 1 {
					return 1, "Service has access to other users (namespace-user maps a range of IDs)"
				}
			}
			return 0, ""
		}},
	boolCheck("ProtectControlGroups=", "protect-control-groups", 1000,
		"Service cannot modify the control group file system", "Service may modify the control group file system",
		func(d *config.ServiceDescription) bool { return d.ProtectControlGroups }),
	boolCheck("ProtectKernelModules=", "protect-kernel-modules", 1000,
		"Service cannot load or read kernel modules", "Service may load or read kernel modules",
		func(d *config.ServiceDescription) bool { return d.ProtectKernelModules }),
	boolCheck("ProtectKernelTunables=", "protect-kernel-tunables", 1000,
		"Service cannot alter kernel tunables (/proc/sys, …)", "Service may alter kernel tunables",
		func(d *config.ServiceDescription) bool { return d.ProtectKernelTunables }),
	boolCheck("ProtectKernelLogs=", "protect-kernel-logs", 1000,
		"Service cannot read from or write to the kernel log ring buffer", "Service may read from or write to the kernel log ring buffer",
		func(d *config.ServiceDescription) bool { return d.ProtectKernelLogs }),
	boolCheck("ProtectClock=", "protect-clock", 1000,
		"Service cannot write to the hardware clock or system clock", "Service may write to the hardware clock or system clock",
		func(d *config.ServiceDescription) bool { return d.ProtectClock }),
	{id: "ProtectHome=", settings: []string{"protect-home"}, weight: 1000, rng: 10,
		assess: func(f *facts) (uint64, string) {
			switch f.d.ProtectHome {
			case "yes":
				return 0, "Service has no access to home directories"
			case "read-only":
				return 5, "Service has read-only access to home directories"
			case "tmpfs":
				return 1, "Service has access to fake empty home directories"
			}
			return 10, "Service has full access to home directories"
		}},
	boolCheck("ProtectHostname=", "protect-hostname", 50,
		"Service cannot change system host/domainname", "Service may change system host/domainname",
		func(d *config.ServiceDescription) bool { return d.ProtectHostname }),
	{id: "ProtectSystem=", settings: []string{"protect-system"}, weight: 1000, rng: 10,
		assess: func(f *facts) (uint64, string) {
			switch f.d.ProtectSystem {
			case "strict":
				return 0, "Service has strict read-only access to the OS file hierarchy"
			case "full":
				return 3, "Service has very limited write access to the OS file hierarchy"
			case "yes":
				return 5, "Service has limited write access to the OS file hierarchy"
			}
			return 10, "Service has full access to the OS file hierarchy"
		}},
	boolCheck("RootDirectory=/RootImage=", "chroot", 200,
		"Service has its own root directory/image", "Service runs within the host's root directory",
		func(d *config.ServiceDescription) bool { return d.Chroot != "" && d.Chroot != "/" }),
	boolCheck("LockPersonality=", "lock-personality", 100,
		"Service cannot change ABI personality", "Service may change ABI personality",
		func(d *config.ServiceDescription) bool { return d.LockPersonality }),
	boolCheck("MemoryDenyWriteExecute=", "memory-deny-write-execute", 100,
		"Service cannot create writable executable memory mappings", "Service may create writable executable memory mappings",
		func(d *config.ServiceDescription) bool { return d.MemoryDenyWriteExecute }),
	{id: "NoNewPrivileges=", settings: []string{"options=no-new-privs"}, weight: 1000, rng: 1,
		good: "Service processes cannot acquire new privileges", bad: "Service processes may acquire new privileges",
		assess: func(f *facts) (uint64, string) {
			if f.nnp && !f.d.NoNewPrivs {
				return 0, "Service processes cannot acquire new privileges (no-new-privs comes with its seccomp and hardening settings)"
			}
			return badIf(!f.nnp), ""
		}},
	capCheck("CapabilityBoundingSet=~CAP_SYS_ADMIN", 1500,
		"Service has no administrator privileges", "Service has administrator privileges", process.CapSysAdmin),
	capCheck("CapabilityBoundingSet=~CAP_SET(UID|GID|PCAP)", 1500,
		"Service cannot change UID/GID identities/capabilities", "Service may change UID/GID identities/capabilities",
		process.CapSetuid, process.CapSetgid, process.CapSetpcap),
	capCheck("CapabilityBoundingSet=~CAP_SYS_PTRACE", 1500,
		"Service has no ptrace() debugging abilities", "Service has ptrace() debugging abilities", process.CapSysPtrace),
	capCheck("CapabilityBoundingSet=~CAP_SYS_TIME", 1000,
		"Service processes cannot change the system clock", "Service processes may change the system clock", process.CapSysTime),
	capCheck("CapabilityBoundingSet=~CAP_NET_ADMIN", 1000,
		"Service has no network configuration privileges", "Service has network configuration privileges", process.CapNetAdmin),
	capCheck("CapabilityBoundingSet=~CAP_SYS_RAWIO", 1000,
		"Service has no raw I/O access", "Service has raw I/O access", process.CapSysRawio),
	capCheck("CapabilityBoundingSet=~CAP_SYS_MODULE", 1000,
		"Service cannot load kernel modules", "Service may load kernel modules", process.CapSysModule),
	capCheck("CapabilityBoundingSet=~CAP_AUDIT_*", 500,
		"Service has no audit subsystem access", "Service has audit subsystem access",
		process.CapAuditControl, process.CapAuditRead, process.CapAuditWrite),
	capCheck("CapabilityBoundingSet=~CAP_SYSLOG", 500,
		"Service has no access to kernel logging", "Service has access to kernel logging", process.CapSyslog),
	capCheck("CapabilityBoundingSet=~CAP_SYS_(NICE|RESOURCE)", 500,
		"Service has no privileges to change resource use parameters", "Service has privileges to change resource use parameters",
		process.CapSysNice, process.CapSysResource),
	capCheck("CapabilityBoundingSet=~CAP_MKNOD", 500,
		"Service cannot create device nodes", "Service may create device nodes", process.CapMknod),
	capCheck("CapabilityBoundingSet=~CAP_(CHOWN|FSETID|SETFCAP)", 1000,
		"Service cannot change file ownership/access mode/capabilities", "Service may change file ownership/access mode/capabilities unrestricted",
		process.CapChown, process.CapFsetid, process.CapSetfcap),
	capCheck("CapabilityBoundingSet=~CAP_(DAC_*|FOWNER|IPC_OWNER)", 1000,
		"Service cannot override UNIX file/IPC permission checks", "Service may override UNIX file/IPC permission checks",
		process.CapDacOverride, process.CapDacReadSearch, process.CapFowner, process.CapIpcOwner),
	capCheck("CapabilityBoundingSet=~CAP_KILL", 500,
		"Service cannot send UNIX signals to arbitrary processes", "Service may send UNIX signals to arbitrary processes", process.CapKill),
	capCheck("CapabilityBoundingSet=~CAP_NET_(BIND_SERVICE|BROADCAST|RAW)", 500,
		"Service has no elevated networking privileges", "Service has elevated networking privileges",
		process.CapNetBindService, process.CapNetBroadcast, process.CapNetRaw),
	capCheck("CapabilityBoundingSet=~CAP_SYS_BOOT", 100,
		"Service cannot issue reboot()", "Service may issue reboot()", process.CapSysBoot),
	capCheck("CapabilityBoundingSet=~CAP_MAC_*", 100,
		"Service cannot adjust SMACK MAC", "Service may adjust SMACK MAC", process.CapMacAdmin, process.CapMacOverride),
	capCheck("CapabilityBoundingSet=~CAP_LINUX_IMMUTABLE", 75,
		"Service cannot mark files immutable", "Service may mark files immutable", process.CapLinuxImmutable),
	capCheck("CapabilityBoundingSet=~CAP_IPC_LOCK", 50,
		"Service cannot lock memory into RAM", "Service may lock memory into RAM", process.CapIpcLock),
	capCheck("CapabilityBoundingSet=~CAP_SYS_CHROOT", 50,
		"Service cannot issue chroot()", "Service may issue chroot()", process.CapSysChroot),
	capCheck("CapabilityBoundingSet=~CAP_BLOCK_SUSPEND", 25,
		"Service cannot establish wake locks", "Service may establish wake locks", process.CapBlockSuspend),
	capCheck("CapabilityBoundingSet=~CAP_WAKE_ALARM", 25,
		"Service cannot program timers that wake up the system", "Service may program timers that wake up the system", process.CapWakeAlarm),
	capCheck("CapabilityBoundingSet=~CAP_LEASE", 25,
		"Service cannot create file leases", "Service may create file leases", process.CapLease),
	capCheck("CapabilityBoundingSet=~CAP_SYS_TTY_CONFIG", 25,
		"Service cannot issue vhangup()", "Service may issue vhangup()", process.CapSysTtyConfig),
	capCheck("CapabilityBoundingSet=~CAP_SYS_PACCT", 25,
		"Service cannot use acct()", "Service may use acct()", process.CapSysPacct),
	capCheck("CapabilityBoundingSet=~CAP_BPF", 25,
		"Service may not load BPF programs", "Service may load BPF programs", process.CapBpf),
	{id: "UMask=", settings: []string{"umask"}, weight: 100, rng: 10,
		assess: func(f *facts) (uint64, string) {
			// Unset, the service has slinit's own umask: 022 unless the
			// daemon was started with another --umask.
			m := uint32(0o022)
			if f.d.Umask != nil {
				m = *f.d.Umask
			}
			switch {
			case m&0o002 == 0:
				return 10, "Files created by service are world-writable by default"
			case m&0o004 == 0:
				return 5, "Files created by service are world-readable by default"
			case m&0o020 == 0:
				return 2, "Files created by service are group-writable by default"
			case m&0o040 == 0:
				return 1, "Files created by service are group-readable by default"
			}
			return 0, "Files created by service are accessible only by service's own user by default"
		}},
	{id: "KeyringMode=", settings: []string{"keyring-mode"}, weight: 1000, rng: 1,
		good: "Service doesn't share key material with other services", bad: "Service shares key material with other service",
		assess: func(f *facts) (uint64, string) { return badIf(f.d.KeyringMode != "private"), "" }},
	{id: "ProtectProc=", settings: []string{"protect-proc"}, weight: 1000, rng: 3,
		good: "Service has restricted access to process tree (/proc hidepid=)", bad: "Service has full access to process tree (/proc hidepid=)",
		assess: func(f *facts) (uint64, string) {
			switch f.d.ProtectProc {
			case "noaccess":
				return 1, "Service has restricted access to process tree (/proc hidepid=noaccess), but can see its PIDs"
			case "invisible", "ptraceable":
				return 0, ""
			}
			return 3, ""
		}},
	{id: "ProcSubset=", settings: []string{"proc-subset"}, weight: 10, rng: 1,
		good: "Service has no access to non-process /proc files (/proc subset=)", bad: "Service has full access to non-process /proc files (/proc subset=)",
		assess: func(f *facts) (uint64, string) { return badIf(f.d.ProcSubset != "pid"), "" }},
	{id: "NotifyAccess=", settings: []string{"notify-access"}, weight: 1000, rng: 1,
		good: "Service child processes cannot alter service state", bad: "Service child processes may alter service state",
		assess: func(f *facts) (uint64, string) {
			// slinit cannot tell a process of another exec line from a
			// descendant of the main process: exec admits what all does.
			switch f.d.NotifyAccess {
			case service.NotifyAccessAll:
				return 1, ""
			case service.NotifyAccessExec:
				return 1, "Service child processes may alter service state (slinit's notify-access = exec admits the main process's descendants, as all does)"
			}
			return 0, ""
		}},
	{id: "RemoveIPC=", settings: []string{"remove-ipc"}, weight: 100, rng: 1,
		good: "Service user cannot leave SysV IPC objects around", bad: "Service user may leave SysV IPC objects around",
		assess: func(f *facts) (uint64, string) {
			switch {
			case f.userScope:
				return na, "RemoveIPC= has no effect on per-user services"
			case f.runsPrivileged():
				return na, "Service runs as root, option does not apply"
			case f.d.RemoveIPC && f.d.Type != service.TypeProcess:
				return 1, "Service user may leave SysV IPC objects around (remove-ipc sweeps for type = process only)"
			}
			return badIf(!f.d.RemoveIPC), ""
		}},
	{id: "Delegate=", settings: []string{"delegate"}, weight: 100, rng: 1,
		good: "Service does not maintain its own delegated control group subtree", bad: "Service maintains its own delegated control group subtree",
		assess: func(f *facts) (uint64, string) { return badIf(f.d.Delegate || len(f.d.DelegateControllers) > 0), "" }},
	boolCheck("RestrictRealtime=", "restrict-realtime", 500,
		"Service realtime scheduling access is restricted", "Service may acquire realtime scheduling",
		func(d *config.ServiceDescription) bool { return d.RestrictRealtime }),
	boolCheck("RestrictSUIDSGID=", "restrict-suidsgid", 1000,
		"SUID/SGID file creation by service is restricted", "Service may create SUID/SGID files",
		func(d *config.ServiceDescription) bool { return d.RestrictSUIDSGID }),
	nsCheck("RestrictNamespaces=~user", 1500, "Service cannot create user namespaces", "Service may create user namespaces", cloneNewUser),
	nsCheck("RestrictNamespaces=~mnt", 500, "Service cannot create file system namespaces", "Service may create file system namespaces", cloneNewNS),
	nsCheck("RestrictNamespaces=~ipc", 500, "Service cannot create IPC namespaces", "Service may create IPC namespaces", cloneNewIPC),
	nsCheck("RestrictNamespaces=~pid", 500, "Service cannot create process namespaces", "Service may create process namespaces", cloneNewPID),
	nsCheck("RestrictNamespaces=~cgroup", 500, "Service cannot create cgroup namespaces", "Service may create cgroup namespaces", cloneNewCgroup),
	nsCheck("RestrictNamespaces=~net", 500, "Service cannot create network namespaces", "Service may create network namespaces", cloneNewNet),
	nsCheck("RestrictNamespaces=~uts", 100, "Service cannot create hostname namespaces", "Service may create hostname namespaces", cloneNewUTS),
	afCheck("RestrictAddressFamilies=~AF_(INET|INET6)", "inet", 1500, "Service cannot allocate Internet sockets", "Service may allocate Internet sockets"),
	afCheck("RestrictAddressFamilies=~AF_UNIX", "unix", 25, "Service cannot allocate local sockets", "Service may allocate local sockets"),
	afCheck("RestrictAddressFamilies=~AF_NETLINK", "netlink", 200, "Service cannot allocate netlink sockets", "Service may allocate netlink sockets"),
	afCheck("RestrictAddressFamilies=~AF_PACKET", "packet", 1000, "Service cannot allocate packet sockets", "Service may allocate packet sockets"),
	afCheck("RestrictAddressFamilies=~…", "other", 1250, "Service cannot allocate exotic sockets", "Service may allocate exotic sockets"),
	{id: "SystemCallArchitectures=", settings: []string{"system-call-architectures"}, weight: 1000, rng: 10,
		assess: func(f *facts) (uint64, string) {
			// Every filter slinit installs kills a call through an arch
			// it does not list, and the main filter refuses one through
			// a listed foreign arch when it has a syscall list: only
			// system-call-architectures alone lets a foreign arch call.
			if !f.seccompKnob && !f.userSeccomp {
				return 10, "Service may execute system calls with all ABIs"
			}
			if !f.seccompKnob && len(f.d.SystemCallFilter) == 0 {
				for _, a := range f.d.SystemCallArchitectures {
					if c, err := seccomp.ResolveArch(a); err == nil && c != seccomp.NativeArch() {
						return 8, "Service may execute system calls with multiple ABIs"
					}
				}
			}
			if len(f.d.SystemCallArchitectures) == 1 && strings.EqualFold(f.d.SystemCallArchitectures[0], "native") {
				return 0, "Service may execute system calls only with native ABI"
			}
			return 0, "Service may execute system calls only with native ABI (every slinit seccomp filter refuses the others)"
		}},
	syscallCheck("@swap", 1000),
	syscallCheck("@obsolete", 250),
	syscallCheck("@clock", 1000),
	syscallCheck("@cpu-emulation", 250),
	syscallCheck("@debug", 1000),
	syscallCheck("@mount", 1000),
	syscallCheck("@module", 1000),
	syscallCheck("@raw-io", 1000),
	syscallCheck("@reboot", 1000),
	syscallCheck("@privileged", 700),
	syscallCheck("@resources", 700),
	{id: "IPAddressDeny=", settings: []string{"ip-address-deny", "ip-address-allow"}, weight: 1000, rng: 10,
		assess: func(f *facts) (uint64, string) {
			var deny4, deny6, local, other bool
			for _, p := range prefixes(f.d.IPAddressDeny) {
				deny4 = deny4 || p.Bits() == 0 && p.Addr().Is4()
				deny6 = deny6 || p.Bits() == 0 && p.Addr().Is6()
			}
			for _, p := range prefixes(f.d.IPAddressAllow) {
				a := p.Addr()
				if a.Is4() && a.As4()[0] == 127 || a == netip.IPv6Loopback() {
					local = true
				} else {
					other = true
				}
			}
			switch {
			case !deny4 || !deny6:
				return 10, "Service does not define an IP address allow list"
			case other:
				return 5, "Service defines IP address allow list with non-localhost entries"
			case local:
				return 2, "Service defines IP address allow list with only localhost entries"
			}
			return 0, "Service blocks all IP address ranges"
		}},
	{id: "DeviceAllow=", settings: []string{"device-policy", "device-allow"}, weight: 1000, rng: 10,
		assess: func(f *facts) (uint64, string) {
			// systemd judges the policy word: auto with a list filters
			// as closed does, and is still "no device ACL" there.
			switch strings.ToLower(f.d.DevicePolicy) {
			case "strict", "closed":
				if len(f.d.DeviceAllow) > 0 {
					return 5, "Service has a device ACL with some special devices: " + strings.Join(f.d.DeviceAllow, ", ")
				}
				return 0, "Service has a minimal device ACL"
			}
			return 10, "Service has no device ACL"
		}},
	{id: "AmbientCapabilities=", settings: []string{"capabilities"}, weight: 500, rng: 1,
		good: "Service process does not receive ambient capabilities", bad: "Service process receives ambient capabilities",
		assess: func(f *facts) (uint64, string) { return badIf(f.d.Capabilities != ""), "" }},
}

// prefixes are the ip-address-* lines, as the filter reads them.
func prefixes(lines []string) []netip.Prefix {
	var out []netip.Prefix
	for _, l := range lines {
		p, _ := bpfip.ParseList(l) // the parser has accepted each line
		out = append(out, p...)
	}
	return out
}
