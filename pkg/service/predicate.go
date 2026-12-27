package service

import (
	"context"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/pkg/fstab"
	"github.com/sunlightlinux/slinit/pkg/posixglob"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// PredicateKind identifies one of the systemd-style start preconditions.
type PredicateKind uint8

const (
	PredPathExists        PredicateKind = iota // path exists (any kind)
	PredPathExistsGlob                         // glob has at least one match
	PredPathIsDirectory                        // path exists and is a directory
	PredPathIsMountPoint                       // path is a mount root (statx STATX_ATTR_MOUNT_ROOT)
	PredFileNotEmpty                           // regular file, size > 0
	PredDirectoryNotEmpty                      // directory with an entry not hidden or a backup
	PredKernelCommandLine                      // /proc/cmdline contains the token
	PredVirtualization                         // running under (or not) a given virt
	PredFirstBoot                              // OS first-boot marker present
	PredHost                                   // host matches
	PredSecurity                               // a security framework is active
	PredNeedsUpdate                            // distro update marker present
	PredACPower                                // on AC power (not battery)
	PredNetworkOnline                          // a non-loopback iface is up with an IP
	PredPathIsSocket                           // path exists and is a socket (S_ISSOCK)
	PredFraction                               // fleet rollout: machine-id⊕tag hash < percent
	// Bucket A1: cheap-win predicates — all self-contained, all read a
	// single /proc or /etc source and compare a value the operator
	// declared. Systemd equivalents in parentheses.
	PredArchitecture       // Architecture= — GOARCH under systemd's name (x86-64, arm64, ...)
	PredCPUFeature         // CPUFeature= — /proc/cpuinfo flags (x86) or Features (arm64)
	PredCPUs               // CPUs= — runtime.NumCPU vs OP-value
	PredMemory             // Memory= — /proc/meminfo MemTotal vs OP-value
	PredKernelVersion      // KernelVersion= — uname().Release vs OP-value
	PredKernelModuleLoaded // KernelModuleLoaded= — /sys/module/NAME, initstate live
	PredOSRelease          // OSRelease= — /etc/os-release KEY=VALUE
	PredUser               // User= — os.Getuid() vs uid or username
	PredGroup              // Group= — os.Getgid()+groups vs gid or groupname
	PredEnvironment        // Environment= — daemon env KEY=VALUE
	// Bucket A2: mid-complexity predicates. Each reads a specific
	// sysfs/procfs/etc source and interprets a small format.
	PredFileIsExecutable       // FileIsExecutable= — regular file with any exec bit set
	PredPathIsSymbolicLink     // PathIsSymbolicLink= — lstat + S_ISLNK
	PredPathIsReadWrite        // PathIsReadWrite= — statfs, MS_RDONLY not set
	PredFirmware               // Firmware= — uefi | bios | device-tree | smbios | DMI keys
	PredMachineTag             // MachineTag= — TAGS= line from /etc/machine-info
	PredCredential             // Credential= — file present under $CREDENTIALS_DIRECTORY
	PredControlGroupController // ControlGroupController= — cgroup v2 controller enabled
	// Bucket A3: PSI-based instantaneous conditions. Sibling of the
	// v261 pressure watches — those subscribe to threshold events at
	// runtime; these are one-shot checks at service start.
	PredMemoryPressure // MemoryPressure= — /proc/pressure/memory some avg10
	PredCPUPressure    // CPUPressure=    — /proc/pressure/cpu    some avg10
	PredIOPressure     // IOPressure=     — /proc/pressure/io     some avg10
	// systemd ExecCondition= — run a command; exit 0 proceeds with the
	// start, non-zero exit skips the service silently. Runs the parameter
	// through /bin/sh -c so operators can pass a full command line
	// (`test -f /foo && grep -q bar /etc/foo` etc.). Bounded 10s timeout
	// so a hung check does not stall boot.
	PredExecCondition

	// PredFileValue reads a file, trims trailing whitespace, and
	// compares the content to a parameter value. Param format is
	// "PATH:VALUE" (last ':' separates); the file is opened
	// O_RDONLY, its full content read (capped at 4KB so a bad
	// path can't stall boot on a growing log), CRLF and trailing
	// whitespace stripped, then compared string-equal to VALUE.
	// Combined with the leading-! negation this covers both
	// "content equals X" and "content does NOT equal X" without
	// forking a shell:
	//   condition-file-value = /sys/class/tty/ttyS0/type:0
	//     → skip service unless /type reads exactly "0"
	//   condition-file-value = !/sys/class/tty/ttyS0/type:0
	//     → skip service unless /type reads anything OTHER than "0"
	// Motivation: sysfs one-shot boolean/enum reads (uart type,
	// backlight/actual_brightness, thermal_zone/mode, ...) are the
	// classic gating case; `condition-path-exists` is too coarse
	// (kernel drivers create the sysfs entry unconditionally) and
	// `condition-file-not-empty` is too coarse (content is "0"
	// which is a non-empty file). The fork-a-shell workaround
	// costs 5-120ms per boot with high variance on cache-cold
	// systems; this native predicate is ~5µs. Missing file /
	// EACCES / no colon in the param → predicate fails with a
	// descriptive reason.
	PredFileValue

	// finit-parity: PredBootCond matches a value from the
	// comma-separated `slinit.cond=` kernel-cmdline argument. Used to
	// select factory / upgrade / provisioning modes without editing
	// service files — a service with `condition-boot-cond = factory`
	// only starts when the operator boots with `slinit.cond=factory`
	// (or any comma-list including `factory`). Distinct from
	// PredKernelCommandLine (which matches whole tokens on
	// /proc/cmdline) so an operator can layer both: a token-level
	// check plus a comma-list mode selector.
	PredBootCond

	// PredServiceStarted is the one predicate that asks about slinit's
	// own state rather than the machine's: the named service must
	// already be STARTED. It is how `Requisite=` is expressed — "the
	// dependency must already be running, do not start it, fail if it
	// is not" — which no dependency type says, because every one of
	// them either starts the target or merely orders against it.
	//
	// Evaluated in ServiceRecord.CheckPredicates, not in
	// Predicate.Evaluate, because it needs the service set and
	// Evaluate stays a pure function of the machine.
	PredServiceStarted

	// PredCapability holds when the named capability is in slinit's own
	// bounding set, as systemd's ConditionCapability= checks the
	// manager's: a service that needs CAP_SYS_ADMIN is skipped in a
	// container that took it away.
	PredCapability
	// PredMountsFor holds when every /etc/fstab mount point on the way
	// to the path (the path itself or a directory above it) is mounted:
	// systemd's RequiresMountsFor=, as a check (mountsfor.go).
	PredMountsFor
	// PredPathIsEncrypted holds when the file system the path is on is
	// encrypted by dm-crypt (systemd's ConditionPathIsEncrypted=).
	PredPathIsEncrypted
)

// execConditionTimeout caps how long the pre-flight command may run
// before slinit gives up and skips the service.
const execConditionTimeout = 10 * time.Second

// Predicate is one declarative start precondition. A failing condition
// (IsAssert=false) skips the service silently — it transitions to
// STARTED with a "skipped" marker but no process runs and the service
// stays in STARTED so dependents proceed. A failing assertion
// (IsAssert=true) fails the start and cascades to dependents like any
// other start failure.
//
// Negate flips the truth value: a negated predicate succeeds when the
// underlying check fails (matching systemd's leading-! syntax).
type Predicate struct {
	Kind     PredicateKind
	Param    string
	Negate   bool
	IsAssert bool
	// Trigger: systemd's "|". When a list (conditions, assertions) has
	// triggering checks, at least one of them must hold, besides every
	// plain one (combinePredicates).
	Trigger bool
	// Privileged: an exec-condition with systemd's "+" prefix, run as
	// root rather than as the service's run-as user.
	Privileged bool
}

// String returns the user-facing config name for diagnostics. The
// kebab-case form mirrors what the parser accepts.
func (p Predicate) String() string {
	var prefix string
	if p.IsAssert {
		prefix = "assert-"
	} else {
		prefix = "condition-"
	}
	var name string
	switch p.Kind {
	case PredPathExists:
		name = "path-exists"
	case PredPathExistsGlob:
		name = "path-exists-glob"
	case PredPathIsDirectory:
		name = "path-is-directory"
	case PredPathIsMountPoint:
		name = "path-is-mount-point"
	case PredFileNotEmpty:
		name = "file-not-empty"
	case PredDirectoryNotEmpty:
		name = "directory-not-empty"
	case PredKernelCommandLine:
		name = "kernel-command-line"
	case PredVirtualization:
		name = "virtualization"
	case PredFirstBoot:
		name = "first-boot"
	case PredHost:
		name = "host"
	case PredSecurity:
		name = "security"
	case PredNeedsUpdate:
		name = "needs-update"
	case PredACPower:
		name = "ac-power"
	case PredNetworkOnline:
		name = "network-online"
	case PredPathIsSocket:
		name = "path-is-socket"
	case PredFraction:
		name = "fraction"
	case PredArchitecture:
		name = "architecture"
	case PredCPUFeature:
		name = "cpu-feature"
	case PredCPUs:
		name = "cpus"
	case PredMemory:
		name = "memory"
	case PredKernelVersion:
		name = "kernel-version"
	case PredKernelModuleLoaded:
		name = "kernel-module-loaded"
	case PredOSRelease:
		name = "os-release"
	case PredUser:
		name = "user"
	case PredGroup:
		name = "group"
	case PredEnvironment:
		name = "environment"
	case PredFileIsExecutable:
		name = "file-is-executable"
	case PredPathIsSymbolicLink:
		name = "path-is-symbolic-link"
	case PredPathIsReadWrite:
		name = "path-is-read-write"
	case PredFirmware:
		name = "firmware"
	case PredMachineTag:
		name = "machine-tag"
	case PredCredential:
		name = "credential"
	case PredControlGroupController:
		name = "control-group-controller"
	case PredMemoryPressure:
		name = "memory-pressure"
	case PredCPUPressure:
		name = "cpu-pressure"
	case PredIOPressure:
		name = "io-pressure"
	case PredBootCond:
		name = "boot-cond"
	case PredServiceStarted:
		name = "service-started"
	case PredCapability:
		name = "capability"
	case PredMountsFor:
		name = "mounts-for"
	case PredPathIsEncrypted:
		name = "path-is-encrypted"
	case PredFileValue:
		name = "file-value"
	case PredExecCondition:
		// Rendered as `exec-condition` (not `condition-exec-*`) because
		// systemd exposes this as its own directive, not as a member
		// of the Condition* family. The parser accepts it as such and
		// synthesises a Predicate at parse time.
		param := p.Param
		if p.Privileged {
			param = "+" + param
		}
		if p.IsAssert {
			return "assert-exec-condition=" + param
		}
		return "exec-condition=" + param
	default:
		name = fmt.Sprintf("kind-%d", p.Kind)
	}
	param := p.Param
	if p.Negate {
		param = "!" + param
	}
	if p.Trigger {
		param = "|" + param
	}
	return prefix + name + "=" + param
}

// Evaluate runs the predicate and returns ok plus a human-readable
// reason when ok is false. Negation is applied last — a failing
// underlying check on a negated predicate is OK; a succeeding check on
// a negated predicate is the failure path.
func (p Predicate) Evaluate() (bool, string) {
	return p.evaluateWith(nil)
}

// evaluateWith is Evaluate with prep applied to an exec-condition's
// command before it runs: the service's run-as, working directory and
// environment (see prepareExecCondition). Nil runs it as slinit.
func (p Predicate) evaluateWith(prep func(*exec.Cmd)) (bool, string) {
	return p.evaluateCtx(context.Background(), prep)
}

// evaluateCtx is evaluateWith with an exec-condition that ctx can end
// early. With a ctx that can end, the command gets a process group of
// its own, which ending it kills (setHookProcessGroup), as the state
// hooks' commands do.
func (p Predicate) evaluateCtx(ctx context.Context, prep func(*exec.Cmd)) (bool, string) {
	raw, reason := evalRaw(ctx, p, prep)
	if (p.Kind == PredUser || p.Kind == PredGroup) && !raw && strings.HasPrefix(reason, noTelling) {
		return false, reason // not "another user"
	}
	if p.Negate {
		if raw {
			return false, fmt.Sprintf("%s is true (negated)", p.String())
		}
		return true, ""
	}
	if !raw {
		return false, reason
	}
	return true, ""
}

func evalRaw(ctx context.Context, p Predicate, prep func(*exec.Cmd)) (bool, string) {
	switch p.Kind {
	case PredPathExists:
		if _, err := os.Stat(p.Param); err != nil {
			return false, fmt.Sprintf("path %q does not exist", p.Param)
		}
		return true, ""
	case PredPathExistsGlob:
		if len(posixglob.GlobBrace(p.Param)) == 0 {
			return false, fmt.Sprintf("glob %q matched nothing", p.Param)
		}
		return true, ""
	case PredPathIsDirectory:
		st, err := os.Stat(p.Param)
		if err != nil || !st.IsDir() {
			return false, fmt.Sprintf("%q is not a directory", p.Param)
		}
		return true, ""
	case PredPathIsMountPoint:
		ok, why := pathIsMountPoint(p.Param)
		return ok, why
	case PredFileNotEmpty:
		st, err := os.Stat(p.Param)
		if err != nil {
			return false, fmt.Sprintf("file %q: %v", p.Param, err)
		}
		if st.IsDir() {
			return false, fmt.Sprintf("%q is a directory", p.Param)
		}
		if st.Size() == 0 {
			return false, fmt.Sprintf("file %q is empty", p.Param)
		}
		return true, ""
	case PredDirectoryNotEmpty:
		return checkDirectoryNotEmpty(p.Param)
	case PredKernelCommandLine:
		return kernelCmdlineContains(p.Param)
	case PredVirtualization:
		return checkVirtualization(p.Param)
	case PredFirstBoot:
		return checkFirstBoot(p.Param)
	case PredHost:
		return checkHostMatch(p.Param)
	case PredSecurity:
		return checkSecurity(p.Param)
	case PredNeedsUpdate:
		return checkNeedsUpdate(p.Param)
	case PredACPower:
		return checkACPower(p.Param)
	case PredNetworkOnline:
		return checkNetworkOnline(p.Param)
	case PredPathIsSocket:
		return pathIsSocket(p.Param)
	case PredPathIsEncrypted:
		on, err := process.PathIsEncrypted(p.Param)
		if err != nil {
			return false, fmt.Sprintf("path-is-encrypted: %v", err)
		}
		if !on {
			return false, fmt.Sprintf("%q is not on an encrypted device", p.Param)
		}
		return true, ""
	case PredFraction:
		return checkFraction(p.Param)
	case PredArchitecture:
		return checkArchitecture(p.Param)
	case PredCPUFeature:
		return checkCPUFeature(p.Param)
	case PredCPUs:
		return checkCPUs(p.Param)
	case PredMemory:
		return checkMemory(p.Param)
	case PredKernelVersion:
		return checkKernelVersion(p.Param)
	case PredKernelModuleLoaded:
		return checkKernelModuleLoaded(p.Param)
	case PredOSRelease:
		return checkOSRelease(p.Param)
	case PredUser:
		return checkUser(ctx, p)
	case PredGroup:
		return checkGroup(ctx, p)
	case PredEnvironment:
		return checkEnvironment(p.Param)
	case PredFileIsExecutable:
		return checkFileIsExecutable(p.Param)
	case PredPathIsSymbolicLink:
		return checkPathIsSymbolicLink(p.Param)
	case PredPathIsReadWrite:
		return checkPathIsReadWrite(p.Param)
	case PredFirmware:
		return checkFirmware(p.Param)
	case PredMachineTag:
		return checkMachineTag(p.Param)
	case PredCredential:
		return checkCredential(p.Param)
	case PredControlGroupController:
		return checkControlGroupController(p.Param)
	case PredMemoryPressure:
		return checkPSIPressure("/proc/pressure/memory", p.Param)
	case PredCPUPressure:
		return checkPSIPressure("/proc/pressure/cpu", p.Param)
	case PredIOPressure:
		return checkPSIPressure("/proc/pressure/io", p.Param)
	case PredExecCondition:
		if p.Privileged && prep != nil {
			// The service's working directory and environment, but
			// not its run-as user.
			prep = withoutCredential(prep)
		}
		return checkExecConditionCtx(ctx, p.Param, prep)
	case PredBootCond:
		return checkBootCond(p.Param)
	case PredFileValue:
		return checkFileValue(p.Param)
	case PredCapability:
		return checkCapability(p.Param)
	case PredMountsFor:
		return checkMountsFor(p.Param, fstab.DefaultPath, pathIsMountPoint)
	case PredServiceStarted:
		// Unreachable in practice: CheckPredicates handles this kind
		// before it gets here, because the answer lives in the service
		// set. Saying so beats reporting it as an unknown kind if some
		// future caller evaluates a predicate list on its own.
		return false, "service-started must be evaluated against the service set"
	}
	return false, fmt.Sprintf("unknown predicate kind %d", p.Kind)
}

// checkFileValue reads the file at PATH (from Param="PATH:VALUE",
// splitting on the LAST ':' so a path segment containing ':' — rare
// on Linux but not impossible on FUSE-exposed weirdness — is still
// unambiguous). Returns true when the file's content (after trimming
// trailing whitespace, including CR/LF) equals VALUE, false otherwise.
//
// Bounded 4KB read cap: sysfs enum/bool files are always tiny (usually
// 1-8 bytes), and capping keeps a mistaken path pointed at a growing
// log from blocking boot on a huge read. Missing file / EACCES /
// malformed param → false with a descriptive reason so the operator
// sees why the service was skipped in the journal.
func checkFileValue(param string) (bool, string) {
	i := strings.LastIndexByte(param, ':')
	if i < 0 {
		return false, fmt.Sprintf("file-value: missing ':' in %q (want PATH:VALUE)", param)
	}
	path := param[:i]
	want := param[i+1:]
	if path == "" {
		return false, "file-value: empty path"
	}
	// O_NONBLOCK: this runs under the service set's lock, and a FIFO
	// or a terminal at the path would block the open or the read.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, fmt.Sprintf("file-value: %v", err)
	}
	defer f.Close()
	// 4KB cap — sysfs bools/enums are 1-8 bytes; anything bigger is
	// operator error. ReadFull-style not needed: we truncate.
	buf := make([]byte, 4096)
	n, _ := f.Read(buf)
	got := strings.TrimRight(string(buf[:n]), " \t\r\n")
	if got != want {
		return false, fmt.Sprintf("file-value: %s reads %q, want %q", path, got, want)
	}
	return true, ""
}

// checkExecCondition runs the pre-flight command line through /bin/sh -c
// with a bounded timeout. Exit 0 = OK; any non-zero exit or timeout
// causes the predicate to fail (service is skipped, or fails if used as
// assert-exec-condition), as slinit itself.
func checkExecCondition(cmdline string) (bool, string) {
	return checkExecConditionWith(cmdline, nil)
}

// checkExecConditionWith is checkExecCondition with prep, which, when
// set, gives the command the service's run-as user and groups, working
// directory and environment: systemd runs ExecCondition= as User=, and
// this ran as root. A service without run-as still runs it as root.
// withoutCredential is prep with the credential it sets taken off again.
func withoutCredential(prep func(*exec.Cmd)) func(*exec.Cmd) {
	return func(cmd *exec.Cmd) {
		prep(cmd)
		if cmd.SysProcAttr != nil {
			cmd.SysProcAttr.Credential = nil
		}
	}
}

func checkExecConditionWith(cmdline string, prep func(*exec.Cmd)) (bool, string) {
	return checkExecConditionCtx(context.Background(), cmdline, prep)
}

// checkExecConditionCtx is checkExecConditionWith ended early by parent.
// A parent that can end (one a state hook runs it with) puts the command
// in a process group of its own, so ending it ends what it started.
func checkExecConditionCtx(parent context.Context, cmdline string, prep func(*exec.Cmd)) (bool, string) {
	if strings.TrimSpace(cmdline) == "" {
		return false, "exec-condition: empty command"
	}
	ctx, cancel := context.WithTimeout(parent, execConditionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", cmdline)
	if prep != nil {
		prep(cmd)
	}
	if parent.Done() != nil {
		setHookProcessGroup(cmd)
	}
	if err := runHook(ctx, leftHookOf(ctx, "exec-condition", cmdline), cmd); err != nil {
		if parent.Err() != nil {
			return false, fmt.Sprintf("exec-condition %q: ended: %v", cmdline, parent.Err())
		}
		if ctx.Err() == context.DeadlineExceeded {
			return false, fmt.Sprintf("exec-condition %q timed out after %s", cmdline, execConditionTimeout)
		}
		// ExitCodeOf, not a type assertion on *exec.ExitError: when the
		// PID-1 reaper took the child, the status comes back from the
		// exit router instead and cannot be an *exec.ExitError, since
		// that type can only be built from an os.ProcessState.
		if code, ok := process.ExitCodeOf(err); ok {
			return false, fmt.Sprintf("exec-condition %q exited %d", cmdline, code)
		}
		return false, fmt.Sprintf("exec-condition %q: %v", cmdline, err)
	}
	return true, ""
}

// pathIsSocket returns true iff path exists and is a Unix domain
// socket (matches systemd's ConditionPathIsSocket=). A path that
// exists but is not a socket, or that is missing entirely, fails.
func pathIsSocket(path string) (bool, string) {
	st, err := os.Stat(path)
	if err != nil {
		return false, fmt.Sprintf("path %q: %v", path, err)
	}
	if st.Mode()&os.ModeSocket == 0 {
		return false, fmt.Sprintf("%q is not a socket", path)
	}
	return true, ""
}

// checkFraction implements systemd's ConditionFraction=. Value shape
// is "<tag>:<percent>" — the tag is hashed together with the host's
// machine-id via FNV-1a to derive a stable 32-bit value; the condition
// succeeds iff that value modulo 100 < percent. Percent accepts an
// integer or one decimal place (0.5% granularity is enough for staged
// rollouts). The tag lets multiple independent rollouts on the same
// host resolve to independent bucket assignments.
//
// A missing /etc/machine-id fails the condition (opt-in only on hosts
// with a stable identifier) rather than falling back to hostname —
// that would make the roll-out non-stable across renames.
func checkFraction(param string) (bool, string) {
	spec := strings.TrimSpace(param)
	tag, pctStr, ok := strings.Cut(spec, ":")
	if !ok {
		return false, fmt.Sprintf("fraction: expected TAG:PERCENT, got %q", spec)
	}
	tag = strings.TrimSpace(tag)
	pctStr = strings.TrimSpace(pctStr)
	pct, err := strconv.ParseFloat(pctStr, 64)
	if err != nil {
		return false, fmt.Sprintf("fraction: percent %q: %v", pctStr, err)
	}
	if pct < 0 || pct > 100 {
		return false, fmt.Sprintf("fraction: percent %v out of [0,100]", pct)
	}
	mid, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		return false, fmt.Sprintf("fraction: /etc/machine-id: %v", err)
	}
	h := fnv.New32a()
	h.Write([]byte(strings.TrimSpace(string(mid))))
	h.Write([]byte{0}) // separator so "abcTAG" and "abc"+"TAG" differ
	h.Write([]byte(tag))
	bucket := float64(h.Sum32()%10000) / 100.0 // two-decimal precision
	if bucket < pct {
		return true, ""
	}
	return false, fmt.Sprintf("fraction: bucket %.2f%% >= %.2f%%", bucket, pct)
}

// parsePredicateParam strips a leading "!" and reports whether the value
// is negated. Surrounding whitespace is removed first so users can write
// "! virtualization" or "!virtualization" indifferently.
func parsePredicateParam(value string) (string, bool) {
	v := strings.TrimSpace(value)
	if strings.HasPrefix(v, "!") {
		return strings.TrimSpace(v[1:]), true
	}
	return v, false
}

// PredicateKindByName maps the kebab-case identifier used in service
// descriptions to the internal PredicateKind enum. Returns false when
// the name is unknown — the parser uses this to validate.
func PredicateKindByName(name string) (PredicateKind, bool) {
	switch name {
	case "path-exists":
		return PredPathExists, true
	case "path-exists-glob":
		return PredPathExistsGlob, true
	case "path-is-directory":
		return PredPathIsDirectory, true
	case "path-is-mount-point":
		return PredPathIsMountPoint, true
	case "file-not-empty":
		return PredFileNotEmpty, true
	case "directory-not-empty":
		return PredDirectoryNotEmpty, true
	case "kernel-command-line":
		return PredKernelCommandLine, true
	case "virtualization":
		return PredVirtualization, true
	case "first-boot":
		return PredFirstBoot, true
	case "host":
		return PredHost, true
	case "security":
		return PredSecurity, true
	case "needs-update":
		return PredNeedsUpdate, true
	case "network-online":
		return PredNetworkOnline, true
	case "ac-power":
		return PredACPower, true
	case "path-is-socket":
		return PredPathIsSocket, true
	case "path-is-encrypted":
		return PredPathIsEncrypted, true
	case "fraction":
		return PredFraction, true
	case "architecture":
		return PredArchitecture, true
	case "cpu-feature":
		return PredCPUFeature, true
	case "cpus":
		return PredCPUs, true
	case "memory":
		return PredMemory, true
	case "kernel-version":
		return PredKernelVersion, true
	case "kernel-module-loaded":
		return PredKernelModuleLoaded, true
	case "os-release":
		return PredOSRelease, true
	case "user":
		return PredUser, true
	case "group":
		return PredGroup, true
	case "environment":
		return PredEnvironment, true
	case "file-is-executable":
		return PredFileIsExecutable, true
	case "path-is-symbolic-link":
		return PredPathIsSymbolicLink, true
	case "path-is-read-write":
		return PredPathIsReadWrite, true
	case "firmware":
		return PredFirmware, true
	case "machine-tag":
		return PredMachineTag, true
	case "credential":
		return PredCredential, true
	case "control-group-controller":
		return PredControlGroupController, true
	case "memory-pressure":
		return PredMemoryPressure, true
	case "cpu-pressure":
		return PredCPUPressure, true
	case "io-pressure":
		return PredIOPressure, true
	case "boot-cond":
		return PredBootCond, true
	case "file-value":
		return PredFileValue, true
	case "service-started":
		return PredServiceStarted, true
	case "capability":
		return PredCapability, true
	case "mounts-for":
		return PredMountsFor, true
	}
	return 0, false
}
