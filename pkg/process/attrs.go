package process

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	ioprioWhoProcess = 1
	prSetNoNewPrivs  = 38
)

// applyPostForkAttrs applies process attributes after fork.
// These operate on the child PID from the parent process.
// Errors are collected and returned for logging by the caller.
// inCgroup says the child was born in params.CgroupPath (clone3 with
// CLONE_INTO_CGROUP), so it is not moved there again.
func applyPostForkAttrs(pid int, params ExecParams, inCgroup bool) []error {
	var errs []error
	if params.Nice != nil {
		if err := applyNice(pid, *params.Nice); err != nil {
			errs = append(errs, fmt.Errorf("nice(%d): %w", *params.Nice, err))
		}
	}
	if params.OOMScoreAdj != nil {
		if err := applyOOMScoreAdj(pid, *params.OOMScoreAdj); err != nil {
			errs = append(errs, fmt.Errorf("oom_score_adj(%d): %w", *params.OOMScoreAdj, err))
		}
	}
	if len(params.Rlimits) > 0 {
		keep := keepStackLimit(pid, params)
		errs = append(errs, applyRlimits(pid, params.Rlimits)...)
		keep()
	}
	for _, rl := range params.raiseRlimits {
		// Refused, the runner says so and takes the nearest.
		var cur unix.Rlimit
		if err := unix.Prlimit(pid, rl.Resource, nil, &cur); err == nil && rl.Hard > cur.Max {
			if rl.Resource == unix.RLIMIT_STACK {
				waitForGoProgram(pid) // its execve would take it back
			}
			_ = unix.Prlimit(pid, rl.Resource, &unix.Rlimit{Cur: cur.Cur, Max: rl.Hard}, nil)
		}
	}
	if params.IOPrioClass > 0 {
		if err := applyIOPrio(pid, params.IOPrioClass, params.IOPrioLevel); err != nil {
			errs = append(errs, fmt.Errorf("ioprio(%d,%d): %w", params.IOPrioClass, params.IOPrioLevel, err))
		}
	}
	if params.CgroupPath != "" {
		// Apply cgroup settings (resource limits) BEFORE moving the process
		// into the cgroup. This ensures limits are in effect from the start.
		if len(params.CgroupSettings) > 0 && !params.cgroupWritten {
			if err := applyCgroupSettings(params.CgroupPath, params.CgroupSettings, params.cgroupLevels()); err != nil {
				errs = append(errs, fmt.Errorf("cgroup-settings: %w", err))
			}
		}
		// A move into the cgroup the child is already in still takes the
		// kernel's cgroup_threadgroup_rwsem for writing, which can mean an
		// RCU grace period: 7-14ms measured on a 12-CPU VM, on every start.
		if !inCgroup {
			sp := params.SpawnCgroupPath()
			if err := applyCgroup(pid, sp); err != nil {
				errs = append(errs, fmt.Errorf("cgroup(%s): %w", sp, err))
			}
		}
	}
	if params.NoNewPrivs && params.RunnerPath == "" {
		// Runner-wrap (exec.go:69) handles NoNewPrivs end-to-end via
		// --no-new-privs whenever RunnerPath is set; only call the
		// parent-side stub when no runner is configured, so the
		// operator gets a single clear warning instead of one per start.
		if err := applyNoNewPrivs(pid); err != nil {
			errs = append(errs, fmt.Errorf("no_new_privs: %w", err))
		}
	}
	if len(params.CPUAffinity) > 0 {
		if err := applyCPUAffinity(pid, params.CPUAffinity); err != nil {
			errs = append(errs, fmt.Errorf("cpu-affinity: %w", err))
		}
	}
	// Real-time scheduling. Applied AFTER cpu-affinity / cgroup so
	// admission control sees the final placement. SchedSetAttr operates
	// on a remote PID, so the parent can configure the child's policy
	// without an extra child-side hop.
	if params.SchedPolicy != 0 {
		if err := applySched(pid, params); err != nil {
			errs = append(errs, fmt.Errorf("sched-policy: %w", err))
		}
	}
	return errs
}

func applyNice(pid, nice int) error {
	return syscall.Setpriority(syscall.PRIO_PROCESS, pid, nice)
}

func applyOOMScoreAdj(pid, adj int) error {
	path := "/proc/" + strconv.Itoa(pid) + "/oom_score_adj"
	err := os.WriteFile(path, strconv.AppendInt(nil, int64(adj), 10), 0200)
	if errors.Is(err, os.ErrNotExist) {
		return syscall.ESRCH // the process is gone
	}
	// Without the path: the pid in it makes each start's text a new one,
	// and the service's log takes a text it has had once an hour.
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// applyRlimits sets every limit, also after one the kernel refuses, and
// returns each refusal.
func applyRlimits(pid int, limits []Rlimit) (errs []error) {
	for _, rl := range limits {
		if err := unix.Prlimit(pid, rl.Resource, &unix.Rlimit{Cur: rl.Soft, Max: rl.Hard}, nil); err != nil {
			errs = append(errs, fmt.Errorf("rlimits: %s = %s:%s: %w", rlimitName(rl.Resource), rlimitText(rl.Soft), rlimitText(rl.Hard), err))
		}
	}
	return errs
}

// rlimitName is the setting a resource is named by.
func rlimitName(resource int) string {
	names := map[int]string{
		unix.RLIMIT_AS: "as", unix.RLIMIT_CORE: "core", unix.RLIMIT_CPU: "cpu", unix.RLIMIT_DATA: "data",
		unix.RLIMIT_FSIZE: "fsize", unix.RLIMIT_LOCKS: "locks", unix.RLIMIT_MEMLOCK: "memlock",
		unix.RLIMIT_MSGQUEUE: "msgqueue", unix.RLIMIT_NICE: "nice", unix.RLIMIT_NOFILE: "nofile",
		unix.RLIMIT_NPROC: "nproc", unix.RLIMIT_RSS: "rss", unix.RLIMIT_RTPRIO: "rtprio",
		unix.RLIMIT_RTTIME: "rttime", unix.RLIMIT_SIGPENDING: "sigpending", unix.RLIMIT_STACK: "stack",
	}
	if n, ok := names[resource]; ok {
		return "rlimit-" + n
	}
	return "rlimit " + strconv.Itoa(resource)
}

func rlimitText(v uint64) string {
	if v == unix.RLIM_INFINITY {
		return "unlimited"
	}
	return strconv.FormatUint(v, 10)
}

func applyIOPrio(pid, class, level int) error {
	// ioprio value = (class << 13) | level
	ioprio := uintptr((class << 13) | level)
	_, _, errno := syscall.Syscall(unix.SYS_IOPRIO_SET, ioprioWhoProcess, uintptr(pid), ioprio)
	if errno != 0 {
		return errno
	}
	return nil
}

// cgroupRoot is the base of the cgroup v2 hierarchy used to validate
// configured cgroup paths. Tests override this to point at a tmpdir.
var cgroupRoot = "/sys/fs/cgroup"

// validateCgroupPath rejects paths that aren't safely within the cgroup v2
// hierarchy. Without this, a service with `cgroup = ../../../var/run`
// would let slinit (root) write a PID into an arbitrary file via the
// auto-MkdirAll + WriteFile sequence below.
func validateCgroupPath(p string) error {
	if p == "" {
		return fmt.Errorf("empty cgroup path")
	}
	clean := filepath.Clean(p)
	if clean != cgroupRoot && !strings.HasPrefix(clean, cgroupRoot+"/") {
		return fmt.Errorf("cgroup path %q is outside %s", p, cgroupRoot)
	}
	return nil
}

// RemoveCgroup deletes a service's cgroup directory. slinit creates
// these directories itself (applyCgroup and PrepareCgroupForFD both
// MkdirAll), and nothing used to delete them, so a workload that keeps
// producing new names — `slinitctl run --slice=NAME`, whose transient
// units are called run-<rand> — left one behind per invocation. They
// survive a soft reboot, because a soft reboot does not touch cgroupfs.
//
// This is an rmdir, never a recursive delete. A cgroup that still holds
// processes or child cgroups fails with ENOTEMPTY and is left exactly
// as it was, which is the outcome worth having: the directory is only
// reclaimed once it is genuinely empty. Callers treat any error as
// "nothing to do".
//
// A directory the operator pre-created is removed too, once empty. That
// is the same directory slinit would have created had it been absent,
// and the next start recreates it and rewrites every setting from the
// service's configuration, so nothing slinit knows about is lost.
func RemoveCgroup(path string) error {
	if err := validateCgroupPath(path); err != nil {
		return err
	}
	if filepath.Clean(path) == cgroupRoot {
		return fmt.Errorf("refusing to remove the cgroup root %s", cgroupRoot)
	}
	return syscall.Rmdir(path)
}

// validateCgroupSettingFile rejects setting filenames that try to escape
// the cgroup directory or address an unrelated file. Cgroup interface
// files are all flat names (e.g. "memory.max", "cpu.weight"); a name
// containing "/" or ".." is always either a typo or an attack.
func validateCgroupSettingFile(name string) error {
	if name == "" {
		return fmt.Errorf("empty cgroup setting name")
	}
	if strings.ContainsAny(name, "/") || name == ".." || strings.Contains(name, "..") {
		return fmt.Errorf("cgroup setting name %q must be a flat filename", name)
	}
	return nil
}

func applyCgroup(pid int, cgroupPath string) error {
	if err := validateCgroupPath(cgroupPath); err != nil {
		return err
	}
	// Auto-create the cgroup directory if it does not exist.
	if err := os.MkdirAll(cgroupPath, 0755); err != nil {
		return fmt.Errorf("mkdir %s: %w", cgroupPath, err)
	}
	procsPath := cgroupPath + "/cgroup.procs"
	return os.WriteFile(procsPath, strconv.AppendInt(nil, int64(pid), 10), 0200)
}

// PrepareCgroupForFD pre-creates the cgroup directory + writes resource
// settings, then opens the directory and returns the *os.File. The fd is
// suitable as SysProcAttr.CgroupFD with UseCgroupFD=true, which routes
// fork through clone3+CLONE_INTO_CGROUP — the child enters the cgroup
// before exec, so anything it forks afterwards inherits the cgroup.
// Without this, a fast shell child could fork (e.g. setsid'd) grandchildren
// in the root cgroup during the race window between cmd.Start() and the
// post-fork cgroup.procs write.
//
// written says that every setting took. If not, applyPostForkAttrs writes
// them again and reports what fails then; writing all of them twice at
// every start would cost the kernel's cpuset and memory locks twice.
//
// Caller is responsible for closing the returned fd after Start.
// Requires Linux ≥5.7 for CLONE_INTO_CGROUP at fork time.
func PrepareCgroupForFD(cgroupPath string, settings []CgroupSetting, levels CgroupLevels) (fd *os.File, written bool, err error) {
	if err := validateCgroupPath(cgroupPath); err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(cgroupPath, 0755); err != nil {
		return nil, false, fmt.Errorf("mkdir %s: %w", cgroupPath, err)
	}
	if len(settings) > 0 {
		written = applyCgroupSettings(cgroupPath, settings, levels) == nil
	}
	fd, err = os.Open(cgroupPath)
	return fd, written, err
}

// ApplyCgroupSettings is applyCgroupSettings for callers outside the
// package: slinit-logind writes a session's limits into its scope with it,
// below user.slice and user-UID.slice, which hold no processes.
func ApplyCgroupSettings(cgroupPath string, settings []CgroupSetting) error {
	return applyCgroupSettings(cgroupPath, settings, CgroupLevels{Top: cgroupRoot})
}

// applyCgroupSettings writes resource limit values to the cgroup directory.
// It also enables the required controllers on the cgroups above
// (CgroupLevels): writing "memory.max" needs "+memory" in the
// parent's cgroup.subtree_control. The error names every value that did
// not take.
func applyCgroupSettings(cgroupPath string, settings []CgroupSetting, levels CgroupLevels) error {
	if err := validateCgroupPath(cgroupPath); err != nil {
		return err
	}
	for _, s := range settings {
		if err := validateCgroupSettingFile(s.File); err != nil {
			return err
		}
	}
	// Auto-create the cgroup directory if it does not exist.
	if err := os.MkdirAll(cgroupPath, 0755); err != nil {
		return fmt.Errorf("mkdir %s: %w", cgroupPath, err)
	}

	// Enable required controllers on the cgroups above. Extract controller names
	// from the settings (the part before the dot in the filename).
	refused := enableSubtreeControllers(cgroupPath, settings, levels)

	var failed error
	fail := func(err error) {
		if failed != nil {
			err = fmt.Errorf("%w; %w", failed, err)
		}
		failed = err
	}
	partition := false
	for _, s := range settings {
		value := s.Value
		if s.Device != "" {
			// A device that cannot be resolved leaves its line out and is
			// reported, as systemd logs and skips it.
			line, err := ioDeviceLine(s)
			if err != nil {
				fail(fmt.Errorf("%s %s: %w", s.File, s.Device, err))
				continue
			}
			value = line
		}
		if err := writeCgroupValue(cgroupPath, s.File, value); err != nil {
			fail(fmt.Errorf("write %s=%s: %w%s", s.File, value, err, levels.whyNot(cgroupPath, s.File, refused)))
		} else if s.File == "cpuset.cpus.partition" {
			partition = true
		}
		if s.File == "io.weight" && s.Device != "" {
			writeBFQWeight(cgroupPath, value)
		}
	}
	if partition {
		// The kernel takes the write of a partition it cannot make, and
		// says so only to who reads the file: "isolated invalid (why)".
		// Read last: a cpuset written after it can make it valid.
		b, err := readCgroupFile(cgroupPath + "/cpuset.cpus.partition")
		if state := strings.TrimSpace(string(b)); err == nil && strings.Contains(state, " invalid") {
			fail(fmt.Errorf("cpuset.cpus.partition is %q", state))
		}
	}
	return failed
}

// writeCgroupValue writes value to file. A cgroup with cpu.idle has no
// weight to set: the kernel refuses one with EINVAL until cpu.idle is 0,
// which is what whoever gives it a weight means (systemd's CPUWeight= writes
// both).
func writeCgroupValue(cgroupPath, file, value string) error {
	path := filepath.Join(cgroupPath, file)
	err := writeCgroupFile(path, []byte(value), 0o200)
	if file != "cpu.weight" || !errors.Is(err, syscall.EINVAL) {
		return err
	}
	idle := filepath.Join(cgroupPath, "cpu.idle")
	if b, rerr := readCgroupFile(idle); rerr != nil || strings.TrimSpace(string(b)) != "1" ||
		writeCgroupFile(idle, []byte("0"), 0o200) != nil {
		return err
	}
	return writeCgroupFile(path, []byte(value), 0o200)
}

// Variables for the tests, which have no cgroupfs.
var (
	readCgroupFile  = os.ReadFile
	writeCgroupFile = os.WriteFile
)

// AvailableControllers lists the controllers a cgroup may use, which is
// what its parent has delegated down. An empty result is the normal
// answer for a path whose parent delegated nothing, not an error.
func AvailableControllers(cgroupPath string) []string {
	b, err := os.ReadFile(cgroupPath + "/cgroup.controllers")
	if err != nil {
		return nil
	}
	return strings.Fields(string(b))
}

// SpawnCgroupPath is the cgroup the process starts in, as systemd's
// exec_params_get_cgroup_path decides it: CgroupPath, or with Delegate a
// child of it, ".control" for a control process (with a subgroup set,
// and for one run beside the main process) and DelegateSubgroup for the
// main one. Limits and filters stay on CgroupPath, which the children
// inherit.
func (p *ExecParams) SpawnCgroupPath() string {
	if !p.Delegate || p.CgroupPath == "" {
		return p.CgroupPath
	}
	switch {
	case p.ControlProcess:
		return filepath.Join(p.CgroupPath, ".control")
	case p.DelegateSubgroup != "":
		return filepath.Join(p.CgroupPath, p.DelegateSubgroup)
	}
	return p.CgroupPath
}

// cgroupControllerNames are the names a cgroup file may start with
// ("memory.max"); a subgroup named "memory.x" would shadow one.
var cgroupControllerNames = []string{"cpu", "cpuacct", "cpuset", "io", "blkio", "memory", "devices", "pids",
	"hugetlb", "rdma", "misc", "bpf-firewall", "bpf-devices", "bpf-foreign", "bpf-socket-bind",
	"bpf-restrict-network-interfaces"}

// ValidSubgroupName is systemd's cg_needs_escape, inverted: a name a
// cgroup can have without colliding with a file the kernel puts there
// (cgroup.procs, memory.max) or needing escaping (a leading '_' or '.').
func ValidSubgroupName(n string) bool {
	if n == "" || n == "." || n == ".." || len(n) > 255 || strings.ContainsAny(n, "/\x00") {
		return false
	}
	if n[0] == '_' || n[0] == '.' {
		return false
	}
	switch n {
	case "notify_on_release", "release_agent", "tasks":
		return false
	}
	if strings.HasPrefix(n, "cgroup.") {
		return false
	}
	for _, c := range cgroupControllerNames {
		if strings.HasPrefix(n, c+".") {
			return false
		}
	}
	return true
}

// chownCgroupFile is a variable so that a test can see what is given away.
var chownCgroupFile = os.Chown

// DelegateCgroup hands a service's own cgroup subtree over to the service,
// so a payload that manages cgroups itself — a container runtime, a
// per-connection worker pool, a nested service manager — can create and
// configure children inside it without being root over the whole
// hierarchy.
//
// Two kernel rules decide what this can and cannot do, both confirmed by
// probe rather than taken from documentation:
//
//  1. A controller is only usable in a cgroup if the PARENT lists it in
//     cgroup.subtree_control. Until then the child's cgroup.controllers is
//     empty and writing to its subtree_control fails with ENOENT. So the
//     controllers are enabled on the levels above, which is what makes
//     them available inside the delegated cgroup.
//
//  2. A cgroup that holds processes cannot have controllers enabled in its
//     own subtree_control — the write is refused (EOPNOTSUPP on the kernel
//     this was tested against, EBUSY on others; either way it fails). The
//     service's main process lives in this cgroup, so slinit deliberately
//     does NOT write its subtree_control. That belongs to the delegatee,
//     after it has moved its processes into a child of its own. This is
//     the "no inner processes" rule and it is the delegatee's half of the
//     contract, not something slinit can do on its behalf.
//
// Ownership is the other half. An unprivileged payload cannot create a
// child cgroup in a root-owned directory, so the directory and the few
// interface files it needs are chowned to the service's user. Everything
// else in the cgroup stays root-owned, so the payload can manage its own
// subtree without being able to rewrite the limits slinit set on it —
// which is the whole point of delegating rather than just loosening
// permissions.
//
// uid/gid of -1 means the service runs as root and nothing is chowned.
func DelegateCgroup(cgroupPath string, controllers []string, uid, gid int, levels CgroupLevels) error {
	if err := validateCgroupPath(cgroupPath); err != nil {
		return err
	}
	if err := os.MkdirAll(cgroupPath, 0755); err != nil {
		return fmt.Errorf("mkdir %s: %w", cgroupPath, err)
	}

	// Rule 1: make the controllers available by enabling them above.
	// What actually reached the child is observable in its
	// cgroup.controllers.
	for _, ctrl := range controllers {
		if err := validateControllerName(ctrl); err != nil {
			return err
		}
	}
	if refused := levels.enable(cgroupPath, controllers); len(refused) > 0 && levels.Warn != nil {
		var why []string
		for _, c := range slices.Sorted(maps.Keys(refused)) {
			why = append(why, fmt.Sprintf("%s (%v)", c, refused[c]))
		}
		levels.Warn("delegate: controllers missing in " + cgroupPath + ": " + strings.Join(why, ", "))
	}

	if uid < 0 && gid < 0 {
		return nil
	}

	// Rule 2's consequence: these are what a delegatee needs, and they are
	// all it gets. The two of memory are the kernel's word
	// (/sys/kernel/cgroup/delegate) and systemd's (cg_set_access): neither
	// raises a limit.
	if err := chownCgroupFile(cgroupPath, uid, gid); err != nil {
		return fmt.Errorf("chown %s: %w", cgroupPath, err)
	}
	for _, f := range []string{"cgroup.procs", "cgroup.subtree_control", "cgroup.threads", "memory.oom.group", "memory.reclaim"} {
		// cgroup.threads is absent on a domain cgroup in some kernels,
		// the others without the memory controller; a missing file is
		// not a failure to delegate.
		if err := chownCgroupFile(cgroupPath+"/"+f, uid, gid); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("chown %s/%s: %w", cgroupPath, f, err)
		}
	}
	return nil
}

// validateControllerName keeps a configured controller name from being
// anything but a controller name. The value reaches a write to
// cgroup.subtree_control, where "+x -memory" would silently disable a
// controller the operator asked for.
func validateControllerName(name string) error {
	if name == "" {
		return fmt.Errorf("empty controller name")
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && r != '_' {
			return fmt.Errorf("invalid cgroup controller name %q", name)
		}
	}
	return nil
}

// RemoveCgroupTree removes a cgroup and the children left inside it,
// deepest first.
//
// RemoveCgroup is a plain rmdir on purpose, and for a service whose
// cgroup slinit alone populates that is the right thing: it cannot
// destroy anything that is still in use. But a delegated subtree is
// populated by the payload, and a payload that exits without tidying up
// leaves directories that no rmdir of the parent can ever reclaim — the
// leak compounds for every restart. So for delegated cgroups only, the
// children slinit did not create are removed with it.
//
// Still never recursive in the dangerous sense: each removal is an rmdir,
// so a cgroup that still holds processes fails and is left alone, and the
// walk is bottom-up so a parent is only attempted after its children.
// Call it after the subtree has been killed.
//
// The scheduling lock is held, and the payload decides how many there
// are: after maxRemoveCgroups it gives up with ErrCgroupsLeft, and
// RemoveWholeCgroupTree, without the lock, does the rest.
func RemoveCgroupTree(path string) error {
	n := 0
	return removeCgroupTree(path, func() bool { n++; return n > maxRemoveCgroups })
}

// RemoveWholeCgroupTree is RemoveCgroupTree without a limit on the number
// of cgroups; it gives up with ErrCgroupsLeft after the time given. It may
// take that long: never call it with the scheduling lock held.
func RemoveWholeCgroupTree(path string, limit time.Duration) error {
	end := time.Now().Add(limit)
	return removeCgroupTree(path, func() bool { return time.Now().After(end) })
}

// ErrCgroupsLeft: the tree was too large to remove at once.
var ErrCgroupsLeft = errors.New("too many cgroups below it to remove at once")

// maxRemoveCgroups bounds the cgroups RemoveCgroupTree tries to remove:
// some 20 us each, so 20 ms.
const maxRemoveCgroups = 1024

// rmdirCgroup is a variable so that a test can count.
var rmdirCgroup = syscall.Rmdir

func removeCgroupTree(path string, stop func() bool) error {
	if err := validateCgroupPath(path); err != nil {
		return err
	}
	if filepath.Clean(path) == cgroupRoot {
		return fmt.Errorf("refusing to remove the cgroup root %s", cgroupRoot)
	}
	return removeCgroupAndBelow(path, stop)
}

func removeCgroupAndBelow(dir string, stop func() bool) error {
	if stop() {
		return ErrCgroupsLeft
	}
	err := rmdirCgroup(dir)
	for max := cgroupPiece; err == syscall.EBUSY || err == syscall.ENOTEMPTY; {
		names, more, lerr := childCgroups(dir, max)
		if lerr != nil || len(names) == 0 {
			break // it holds processes
		}
		gone := false
		for _, n := range names {
			switch removeCgroupAndBelow(filepath.Join(dir, n), stop) {
			case nil:
				gone = true
			case ErrCgroupsLeft:
				return ErrCgroupsLeft
			}
		}
		if err = rmdirCgroup(dir); !more {
			break
		}
		if !gone {
			max *= 2 // look past the ones that stay
		}
	}
	if err == syscall.ENOENT {
		return nil // one less to remove
	}
	return err
}

// KillCgroup sends a signal to every process in a cgroup v2 subtree.
// For SIGKILL it first tries the kernel's cgroup.kill interface
// (available on Linux ≥ 5.14), which is inherently recursive. When
// cgroup.kill is not available or the caller is sending a different
// signal, KillCgroup walks the cgroup subtree and signals every PID
// listed in each cgroup.procs file it encounters.
//
// The recursive walk matters when a service creates its own sub-cgroups
// (worker pools, container runtimes, etc.). A non-recursive kill would
// only reach processes in the leaf cgroup, leaving orphans behind that
// the service manager has no other handle on.
//
// The walk stops after maxSignalCgroups and returns ErrCgroupsNotSignalled:
// the service's payload decides how many there are, and the scheduling
// lock is held. The caller sees to the others before the service is
// STOPPED. A SIGKILL on a kernel without cgroup.kill has no limit.
func KillCgroup(cgroupPath string, sig syscall.Signal) error {
	limit := maxSignalCgroups
	if sig == syscall.SIGKILL {
		limit = math.MaxInt
	}
	return killCgroup(cgroupPath, sig, limit)
}

// KillWholeCgroup is KillCgroup without a limit: never call it with the
// scheduling lock held.
func KillWholeCgroup(cgroupPath string, sig syscall.Signal) error {
	return killCgroup(cgroupPath, sig, math.MaxInt)
}

// ErrCgroupsNotSignalled: KillCgroup did not reach every cgroup.
var ErrCgroupsNotSignalled = fmt.Errorf("more than %d cgroups below it, the others were not signalled", maxSignalCgroups)

func killCgroup(cgroupPath string, sig syscall.Signal, left int) error {
	if cgroupPath == "" {
		return nil
	}

	// Try cgroup.kill (cgroup v2, kernel ≥ 5.14) — sends SIGKILL to the
	// whole subtree in one atomic write. Only valid for SIGKILL per the
	// kernel interface contract, and never for a cgroup slinit is in.
	if sig == syscall.SIGKILL && !CgroupMayHoldSelf(cgroupPath) {
		// Opened without O_CREAT: on a path that is not a cgroup (no
		// cgroupfs mounted there, a wrong cgroup-path) WriteFile created
		// a regular file, "succeeded", and nothing was killed.
		err := WithDescriptorReserve(func() error {
			f, err := os.OpenFile(cgroupPath+"/cgroup.kill", os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			_, werr := f.Write([]byte("1"))
			return errors.Join(werr, f.Close())
		})
		if err == nil {
			return nil
		}
		// cgroup.kill not available or failed; fall through to manual walk
	}

	// Fallback: walk the subtree and signal every PID we find. Errors
	// from individual cgroups are aggregated but never abort the walk —
	// a locked sub-cgroup must not prevent cleanup of its siblings.
	err := killCgroupRecursive(cgroupPath, sig, &left)
	if left < 0 {
		err = errors.Join(err, ErrCgroupsNotSignalled)
	}
	return err
}

// maxSignalCgroups bounds the cgroups KillCgroup looks for processes in:
// some 15 us each, so 60 ms.
const maxSignalCgroups = 4096

// killCgroupRecursive walks the cgroup v2 subtree rooted at root and sends
// sig to every PID listed in each cgroup.procs file encountered. It is a
// depth-first walk: deepest cgroups are signaled first so parents do not
// re-spawn children into an already-signaled subtree.
//
// left is how many cgroups below root it may still look at; -1 once there
// were more.
func killCgroupRecursive(root string, sig syscall.Signal, left *int) error {
	var lastErr error

	// Read direct children first so we can recurse before signaling the
	// current level.
	names, more, err := childCgroups(root, max(*left, 0))
	if err != nil {
		// The cgroup itself may have been removed between our kill calls
		// (this is a benign race — the subtree is already empty).
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read cgroup %s: %w", root, err)
	}
	if *left -= len(names); more {
		*left = -1
	}
	for _, n := range names {
		// The processes of a threaded cgroup are listed only in the
		// domain cgroup above it, which is signalled below.
		if err := killCgroupRecursive(root+"/"+n, sig, left); err != nil && !errors.Is(err, syscall.EOPNOTSUPP) {
			lastErr = err
		}
	}

	// Now signal PIDs at this level.
	if err := killPIDsFromCgroupProcs(root, sig); err != nil {
		lastErr = err
	}
	return lastErr
}

// maxKillRounds bounds how often killPIDsFromCgroupProcs looks again: what
// ignores the signal and forks without end would hold the lock for good.
const maxKillRounds = 8

// readCgroupProcs is a variable so that a test can have a process fork
// between a look and the signal.
var readCgroupProcs = func(cgroupPath string) (data []byte, err error) {
	err = WithDescriptorReserve(func() (err error) {
		data, err = os.ReadFile(cgroupPath + "/cgroup.procs")
		return err
	})
	return data, err
}

// killPID is a variable so that a test signals no real process.
var killPID = syscall.Kill

// killPIDsFromCgroupProcs reads <cgroup>/cgroup.procs and sends sig to
// each PID listed, once. It looks again until no new one is there, as
// systemd's cg_kill: one forked after the list was read, by a process not
// yet signalled, would get nothing. A missing procs file is not an error —
// it simply means there are no processes left in that cgroup; ENODEV is
// the same of one removed while it was read. slinit itself is passed over.
func killPIDsFromCgroupProcs(cgroupPath string, sig syscall.Signal) error {
	var lastErr error
	seen := map[int]bool{os.Getpid(): true}
	for range maxKillRounds {
		data, err := readCgroupProcs(cgroupPath)
		if os.IsNotExist(err) || errors.Is(err, syscall.ENODEV) {
			return lastErr
		}
		if err != nil {
			return fmt.Errorf("read cgroup.procs: %w", err)
		}
		more := false
		for line := range strings.Lines(string(data)) {
			pid, err := strconv.Atoi(strings.TrimSpace(line))
			if err != nil || pid <= 0 || seen[pid] {
				continue
			}
			seen[pid], more = true, true
			// ESRCH just means the PID already exited — perfectly
			// fine during a teardown race.
			if err := killPID(pid, sig); err != nil && err != syscall.ESRCH {
				lastErr = err
			}
		}
		if !more {
			break
		}
	}
	return lastErr
}

func applyNoNewPrivs(pid int) error {
	// PR_SET_NO_NEW_PRIVS can only be set on the calling thread; the
	// parent cannot reach into a forked child. The supported path is
	// slinit-runner --no-new-privs (see cmd/slinit-runner/main.go and
	// exec.go:528 needsRunnerWrap). This parent-side function only
	// runs in the degraded path where RunnerPath is empty (runner not
	// installed) — surface that explicitly so the operator sees why
	// the prctl didn't take.
	_ = pid
	return fmt.Errorf("no_new_privs requires slinit-runner (RunnerPath unset on this ServiceSet)")
}

func applyCPUAffinity(pid int, cpus []uint) error {
	mask := cpuMask(cpus)
	_, _, errno := unix.RawSyscall(unix.SYS_SCHED_SETAFFINITY, uintptr(pid),
		uintptr(len(mask))*unsafe.Sizeof(mask[0]), uintptr(unsafe.Pointer(&mask[0])))
	switch errno {
	case 0:
		return nil
	case unix.EINVAL:
		return fmt.Errorf("%w (none of these CPUs is online and in the cpuset of the service's cgroup)", errno)
	}
	return errno
}

// cpuMask is the kernel's bit mask, as long as the highest CPU needs:
// unix.CPUSet ends at CPU 1023 and drops a higher one without a word.
func cpuMask(cpus []uint) []uintptr {
	const bits = 8 * uint(unsafe.Sizeof(uintptr(0)))
	mask := make([]uintptr, 1)
	for _, cpu := range cpus {
		for uint(len(mask)) <= cpu/bits {
			mask = append(mask, 0)
		}
		mask[cpu/bits] |= 1 << (cpu % bits)
	}
	return mask
}

// applySched programs the scheduling policy and, where applicable,
// priority / deadline-bandwidth parameters of pid via sched_setattr(2).
//
// SCHED_DEADLINE rejects any change that does not fit the system's
// available bandwidth (admission control). SCHED_FIFO/RR require
// CAP_SYS_NICE or a sufficient RLIMIT_RTPRIO. We pass these errors back
// to the caller — the operator sees them in the post-fork warning log
// and the service starts with the kernel's default policy instead.
func applySched(pid int, params ExecParams) error {
	attr := unix.SchedAttr{
		Size:   uint32(unsafe.Sizeof(unix.SchedAttr{})),
		Policy: params.SchedPolicy,
	}
	if params.SchedResetOnFork || schedKeptByRunner(params) {
		attr.Flags |= unix.SCHED_FLAG_RESET_ON_FORK
	}

	switch params.SchedPolicy {
	case unix.SCHED_FIFO, unix.SCHED_RR:
		if params.SchedPriority < 1 || params.SchedPriority > 99 {
			return fmt.Errorf("sched-priority %d out of range 1..99", params.SchedPriority)
		}
		attr.Priority = params.SchedPriority

	case unix.SCHED_DEADLINE:
		if params.SchedRuntime == 0 || params.SchedDeadline == 0 || params.SchedPeriod == 0 {
			return fmt.Errorf("SCHED_DEADLINE requires sched-runtime, sched-deadline and sched-period")
		}
		if params.SchedRuntime > params.SchedDeadline {
			return fmt.Errorf("SCHED_DEADLINE: runtime (%d) must be ≤ deadline (%d)",
				params.SchedRuntime, params.SchedDeadline)
		}
		if params.SchedDeadline > params.SchedPeriod {
			return fmt.Errorf("SCHED_DEADLINE: deadline (%d) must be ≤ period (%d)",
				params.SchedDeadline, params.SchedPeriod)
		}
		attr.Runtime = params.SchedRuntime
		attr.Deadline = params.SchedDeadline
		attr.Period = params.SchedPeriod

	case unix.SCHED_NORMAL, unix.SCHED_BATCH, unix.SCHED_IDLE:
		// No priority field, but sched_setattr(2) sets the nice value
		// of these policies too. Pass the one the process has (nice=
		// was applied just before), not 0: as root, 0 undid nice=; and
		// unprivileged, lowering it failed with EPERM.
		if prio, err := unix.Getpriority(unix.PRIO_PROCESS, pid); err == nil {
			attr.Nice = int32(20 - prio) // the raw syscall returns 20 - nice
		}

	default:
		return fmt.Errorf("unsupported sched-policy %d", params.SchedPolicy)
	}

	return schedSetAttr(pid, &attr, 0)
}

// schedSetAttr is a variable so that a test can see what is set.
var schedSetAttr = unix.SchedSetAttr

// schedKeptByRunner: under SCHED_DEADLINE without reset-on-fork the kernel
// refuses a process every fork and thread. slinit-runner may still be
// starting when slinit sets the policy from outside, and its Go runtime then
// died of the thread it could not start ("newosproc", exit 2). So it is set
// with the flag, which the runner takes off once its threads are there.
func schedKeptByRunner(p ExecParams) bool {
	return p.SchedPolicy == unix.SCHED_DEADLINE && !p.SchedResetOnFork && p.RunnerPath != ""
}
