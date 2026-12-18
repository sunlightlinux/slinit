package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/seccomp"
	"golang.org/x/sys/unix"
)

// parseAFList converts operator-facing AF_* tokens ("AF_INET",
// "AF_UNIX", "AF_INET6", or bare numbers) into the numeric values the
// BPF compiler expects. Case-insensitive, tolerant of an "AF_" prefix
// or its absence. Empty or all-whitespace input yields the empty
// allow-list — the operator asked for "no families", which is what
// gets enforced.
func parseAFList(toks []string) ([]int, error) {
	names := map[string]int{
		"UNIX": 1, "LOCAL": 1,
		"INET":      2,
		"AX25":      3,
		"IPX":       4,
		"APPLETALK": 5,
		"NETLINK":   16,
		"PACKET":    17,
		"INET6":     10,
		"BLUETOOTH": 31,
		"VSOCK":     40,
	}
	var out []int
	for _, raw := range toks {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		v = strings.ToUpper(strings.TrimPrefix(strings.ToUpper(v), "AF_"))
		if n, ok := names[v]; ok {
			out = append(out, n)
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("restrict-address-families: unknown family %q", raw)
		}
		out = append(out, n)
	}
	return out, nil
}

// hardeningSpec is the parsed set of Restrict*/Protect* flags from
// main(). Each is yes/no in slinit's config; the runner translates the
// active ones into seccomp filters (installed alongside the user's
// main system-call-filter) and a small set of mount operations.
//
// Two seccomp filter families are used:
//  1. A single deny-mode filter with the union of all "block-outright"
//     syscall lists (protect-kernel-*, protect-clock, protect-hostname,
//     lock-personality). Cheapest to build; one filter, many syscalls.
//  2. Per-restriction arg-checking BPF programs (restrict-realtime,
//     restrict-namespaces, restrict-suidsgid, restrict-address-families,
//     restrict-file-systems). Each is its own tiny filter; the kernel
//     stacks them and applies the most-restrictive result.
//
// memory-deny-write-execute is a prctl and a filter for shmat(2), which
// the prctl does not cover.
type hardeningSpec struct {
	protectKernelTunables bool
	protectKernelModules  bool
	protectKernelLogs     bool
	protectClock          bool
	protectControlGroups  bool
	protectHostname       bool
	lockPersonality       bool
	// Arg-checking variants — see pkg/seccomp/restrict_linux.go for the
	// per-directive BPF programs.
	restrictRealtime        bool
	restrictNamespaces      bool
	restrictNamespacesAllow uint32 // CLONE_NEW* types still allowed; 0 = none
	restrictSUIDSGID        bool
	restrictFileSystems     bool
	restrictAddressFamilies []int // empty when the directive is not set; explicit "no families" is len == 0 sentinel below
	restrictAFEnabled       bool  // true when the directive appeared, distinguishes "unset" from "empty allow-list"
	memoryDenyWriteExecute  bool

	// pressurePaths are the service's PSI files: protect-control-groups
	// leaves them writable, for the trigger the service writes.
	pressurePaths []string
}

func (h hardeningSpec) active() bool {
	return h.protectKernelTunables || h.protectKernelModules ||
		h.protectKernelLogs || h.protectClock ||
		h.protectControlGroups || h.protectHostname ||
		h.lockPersonality ||
		h.restrictRealtime || h.restrictNamespaces ||
		h.restrictSUIDSGID || h.restrictFileSystems ||
		h.restrictAFEnabled || h.memoryDenyWriteExecute
}

// needsMountNS reports whether any active knob requires a private
// mount namespace to apply its mount operation.
func (h hardeningSpec) needsMountNS() bool {
	return h.protectKernelTunables || h.protectControlGroups ||
		h.protectKernelLogs || h.protectKernelModules || h.protectHostname
}

// The paths systemd's ProtectKernelTunables= makes read-only or hides
// (protect_kernel_tunables_proc_table and _sys_table in namespace.c).
// Missing ones are skipped.
var (
	kernelTunablesReadOnly = []string{
		"/proc/acpi", "/proc/apm", "/proc/asound", "/proc/bus", "/proc/fs",
		"/proc/irq", "/proc/latency_stats", "/proc/mtrr", "/proc/scsi",
		"/proc/sys", "/proc/sysrq-trigger", "/proc/timer_stats",
	}
	kernelTunablesHidden = []string{"/proc/kallsyms", "/proc/kcore"}
	// /sys goes read-only with every mount below it but these, which
	// keep what they have: the cgroup tree is protect-control-groups'
	// business, and SELinux userspace writes to its filesystem.
	sysKeepWritable = []string{"/sys/fs/cgroup", "/sys/fs/selinux"}
)

// hardeningBoundingDrops are the capabilities systemd takes out of the
// bounding set for these knobs (unit_patch_contexts in unit.c): what
// the call filter refuses, a capability must not grant some other way.
func hardeningBoundingDrops(h hardeningSpec) []uintptr {
	var out []uintptr
	if h.protectKernelModules {
		out = append(out, unix.CAP_SYS_MODULE)
	}
	if h.protectKernelLogs {
		out = append(out, unix.CAP_SYSLOG)
	}
	if h.protectClock {
		out = append(out, unix.CAP_SYS_TIME, unix.CAP_WAKE_ALARM)
	}
	return out
}

// applyHardening enforces the active Restrict*/Protect* knobs:
//
//  1. Mount operations (/proc and /sys knobs, /sys/fs/cgroup, the kmsg
//     files, /usr/lib/modules, the hostname files) are applied first, and
//     the capabilities the knobs stand for leave the bounding set; the
//     mounts require the runner to be in a private mount namespace (the
//     loader auto-implies CLONE_NEWNS when any of these five knobs is
//     active).
//  2. A second seccomp filter is built containing the union of all
//     denied syscalls and installed via seccomp(2). The kernel runs
//     every loaded filter on each syscall and picks the most
//     restrictive action, so this composes cleanly with the operator's
//     own system-call-filter.
//
// Both halves fail closed: a partial application would leave the
// service running with weaker protection than the operator asked for.
func applyHardening(h hardeningSpec) error {
	if !h.active() {
		return nil
	}

	if h.needsMountNS() {
		// Ensure / is detached from host propagation. This is
		// idempotent — if applySandbox already did it, the second
		// call is a cheap no-op.
		if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
			return fmt.Errorf("hardening make / private: %w", err)
		}
	}

	if h.protectKernelTunables {
		// /proc/sys holds the kernel.* / vm.* / net.* sysctls, and
		// /sys and the rest of these the other kernel knobs. A service
		// has no business writing to them; ro-remount keeps reads
		// intact (the kernel exposes many useful read-only counters
		// there) while blocking writes.
		for _, p := range kernelTunablesReadOnly {
			if err := remountROIfMount(p); err != nil {
				return fmt.Errorf("protect-kernel-tunables: %w", err)
			}
		}
		if err := remountROIfMount("/sys", sysKeepWritable...); err != nil {
			return fmt.Errorf("protect-kernel-tunables: %w", err)
		}
		for _, p := range kernelTunablesHidden {
			if err := mountInaccessible(p); err != nil {
				return fmt.Errorf("protect-kernel-tunables: %w", err)
			}
		}
	}
	if h.protectKernelModules {
		if err := mountInaccessible("/usr/lib/modules"); err != nil {
			return fmt.Errorf("protect-kernel-modules: %w", err)
		}
	}
	if h.protectControlGroups {
		// Each PSI file is a mount of its own first, which the
		// read-only remount below keeps writable; a file the kernel
		// does not have (no PSI) is no hole to leave.
		var keep []string
		for _, p := range h.pressurePaths {
			if _, err := os.Stat(p); err != nil {
				continue
			}
			if err := unix.Mount(p, p, "", unix.MS_BIND, ""); err != nil {
				return fmt.Errorf("protect-control-groups: bind %s: %w", p, err)
			}
			keep = append(keep, p)
		}
		if err := remountROIfMount("/sys/fs/cgroup", keep...); err != nil {
			return fmt.Errorf("protect-control-groups: %w", err)
		}
	}
	if h.protectHostname {
		// The sysctl files set the hostname without sethostname(2):
		// systemd's ProtectHostname= makes both read-only
		// (protect_hostname_yes_table in namespace.c).
		for _, p := range []string{"/proc/sys/kernel/hostname", "/proc/sys/kernel/domainname"} {
			if err := remountROIfMount(p); err != nil {
				return fmt.Errorf("protect-hostname: %w", err)
			}
		}
	}
	if h.protectKernelLogs {
		// /dev/kmsg is the only writable handle the operator-facing
		// kmsg system has: bind /dev/null over it to neutralise it.
		// /proc/kmsg, the read side, is hidden below; that mount, like
		// every one the runner makes by descriptor, needs /proc.
		if _, err := os.Stat("/dev/kmsg"); err == nil {
			if err := unix.Mount("/dev/null", "/dev/kmsg", "", unix.MS_BIND, ""); err != nil {
				return fmt.Errorf("protect-kernel-logs bind /dev/null over /dev/kmsg: %w", err)
			}
		}
		if err := mountInaccessible("/proc/kmsg"); err != nil {
			return fmt.Errorf("protect-kernel-logs: %w", err)
		}
	}

	// EPERM is a runner without CAP_SETPCAP, as under a non-root slinit:
	// it cannot hand the capabilities on either, as every one of these
	// knobs sets no-new-privs below.
	for _, c := range hardeningBoundingDrops(h) {
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, c, 0, 0, 0); err != nil &&
			err != unix.EINVAL && err != unix.EPERM {
			return fmt.Errorf("hardening PR_CAPBSET_DROP cap=%d: %w", c, err)
		}
	}

	// memory-deny-write-execute is a prctl, and a filter installed last,
	// below. Runs BEFORE the seccomp install so a filter that blocks
	// prctl doesn't lock us out. PR_SET_MDWE first appeared in kernel
	// 6.3; on older kernels the prctl returns EINVAL and we surface
	// it as an error (fail-closed to match the operator's stated
	// intent).
	if h.memoryDenyWriteExecute {
		const prSetMDWE = 65
		const mdweRefuseExecGain = 1
		if err := unix.Prctl(prSetMDWE, mdweRefuseExecGain, 0, 0, 0); err != nil {
			return fmt.Errorf("memory-deny-write-execute: %w", err)
		}
	}

	// PR_SET_NO_NEW_PRIVS is the shared prerequisite for every seccomp
	// install below. Set it once; each install() is a no-op on the
	// prctl side after the first.
	seccompNeeded := len(collectDenyList(h)) > 0 || h.lockPersonality ||
		h.restrictRealtime || h.restrictNamespaces ||
		h.restrictSUIDSGID || h.restrictFileSystems || h.restrictAFEnabled
	if seccompNeeded {
		if err := seccomp.EnsureNoNewPrivs(); err != nil {
			return fmt.Errorf("hardening prerequisite: %w", err)
		}
	}

	// Build the seccomp deny filter for the block-outright cluster.
	// Constructed directly rather than via seccomp.Build because the
	// input is a curated list — no user expansion to do.
	if denyList := collectDenyList(h); len(denyList) > 0 {
		// EPERM, as systemd's ProtectKernel*/ProtectClock/
		// ProtectHostname filters answer: the call fails, the
		// service lives. These used to kill.
		filter := &seccomp.Filter{
			Mode:          seccomp.ModeDeny,
			Syscalls:      denyList,
			Archs:         []string{seccomp.NativeArch()},
			DefaultAction: seccomp.ErrnoAction(unix.EPERM),
		}
		prog, err := seccomp.Compile(filter)
		if err != nil {
			return fmt.Errorf("hardening seccomp compile: %w", err)
		}
		if err := seccomp.Install(prog); err != nil {
			return fmt.Errorf("hardening seccomp install: %w", err)
		}
	}

	// Arg-checking filters. Each is a small standalone program; the
	// kernel stacks them and takes the most-restrictive result.
	installArg := func(name string, build func() ([]unix.SockFilter, error)) error {
		prog, err := build()
		if err != nil {
			return fmt.Errorf("%s compile: %w", name, err)
		}
		if err := seccomp.Install(prog); err != nil {
			return fmt.Errorf("%s install: %w", name, err)
		}
		return nil
	}
	if h.lockPersonality {
		// The personality to lock is the one the runner has now, which
		// is what the service is about to exec with.
		cur, _, errno := unix.Syscall(unix.SYS_PERSONALITY, 0xffffffff, 0, 0)
		if errno != 0 {
			return fmt.Errorf("lock-personality: query current personality: %w", errno)
		}
		if err := installArg("lock-personality", func() ([]unix.SockFilter, error) {
			return seccomp.CompileLockPersonality(uint32(cur))
		}); err != nil {
			return err
		}
	}
	if h.restrictRealtime {
		if err := installArg("restrict-realtime", seccomp.CompileRestrictRealtime); err != nil {
			return err
		}
	}
	if h.restrictNamespaces {
		if err := installArg("restrict-namespaces", func() ([]unix.SockFilter, error) {
			return seccomp.CompileRestrictNamespaces(h.restrictNamespacesAllow)
		}); err != nil {
			return err
		}
	}
	if h.restrictSUIDSGID {
		if err := installArg("restrict-suidsgid", seccomp.CompileRestrictSUIDSGID); err != nil {
			return err
		}
	}
	if h.restrictFileSystems {
		if err := installArg("restrict-file-systems", seccomp.CompileRestrictFileSystems); err != nil {
			return err
		}
	}
	if h.restrictAFEnabled {
		afs := h.restrictAddressFamilies
		if err := installArg("restrict-address-families", func() ([]unix.SockFilter, error) {
			return seccomp.CompileRestrictAddressFamilies(afs)
		}); err != nil {
			return err
		}
	}
	if h.memoryDenyWriteExecute {
		if err := installDenyExecutableShm(seccomp.CompileDenyExecutableShm()); err != nil {
			return fmt.Errorf("memory-deny-write-execute: %w", err)
		}
	}
	return nil
}

// seccompInstall and ensureNoNewPrivs are the kernel calls of
// installDenyExecutableShm. Variables for the tests.
var (
	seccompInstall   = seccomp.Install
	ensureNoNewPrivs = seccomp.EnsureNoNewPrivs
)

// installDenyExecutableShm adds the shmat(SHM_EXEC) filter to
// PR_SET_MDWE. The directive was the prctl alone until 4.22, so what it
// costs a service is kept small: no_new_privs is set only where the kernel
// asks for it (EACCES: a runner without CAP_SYS_ADMIN), and a kernel built
// without seccomp filters (ENOSYS, EINVAL) leaves the prctl in force on its
// own, as systemd does.
func installDenyExecutableShm(prog []unix.SockFilter) error {
	if prog == nil {
		return nil
	}
	err := seccompInstall(prog)
	if errors.Is(err, unix.EACCES) {
		if err := ensureNoNewPrivs(); err != nil {
			return err
		}
		err = seccompInstall(prog)
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) {
		return nil
	}
	return err
}

// collectDenyList returns the syscall names blocked by each active
// knob. Order is stable and grouped per-knob so failure messages from
// the BPF compiler can be traced back to a specific protect-* setting
// when something is added or removed here.
func collectDenyList(h hardeningSpec) []string {
	var out []string
	if h.protectKernelTunables {
		// _sysctl is what systemd's ProtectKernelTunables= refuses
		// (removed from x86-64 kernels in 5.5, still in the table).
		// iopl/ioperm grant raw port I/O — a pre-cgroup era escape
		// route. swapon/swapoff aren't tunables per se but are widely
		// grouped with them as "the kernel surface a service should
		// never touch".
		out = append(out, "_sysctl", "iopl", "ioperm", "swapon", "swapoff")
	}
	if h.protectKernelModules {
		out = append(out, "init_module", "finit_module", "delete_module")
	}
	if h.protectKernelLogs {
		out = append(out, "syslog")
	}
	if h.protectClock {
		out = append(out, "clock_settime", "clock_adjtime",
			"settimeofday", "adjtimex")
	}
	if h.protectHostname {
		out = append(out, "sethostname", "setdomainname")
	}
	// lock-personality is not in this list: it arg-checks personality()
	// (seccomp.CompileLockPersonality), so the query and a no-op set
	// pass. It used to be here, which also refused the query.
	return out
}

// remountROIfMount ro-remounts target, and every mount below it but those
// at or below keep. Paths that don't exist are skipped. The first bind
// is a no-op if it's already mounted but ensures the kernel will accept
// the MS_REMOUNT flag below.
func remountROIfMount(path string, keep ...string) error {
	real, ok, err := resolveExisting(path)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if !ok {
		return nil
	}
	if err := bindOn(real, real, unix.MS_BIND|unix.MS_REC); err != nil {
		return fmt.Errorf("bind %s: %w", path, err)
	}
	return remountTreeRO(real, keep)
}
