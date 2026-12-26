// Package process implements process execution and monitoring for slinit.
package process

import (
	"fmt"
	"os"
	"syscall"

	"github.com/sunlightlinux/slinit/pkg/bpfiface"
	"golang.org/x/sys/unix"
)

// ExecStage identifies the stage at which process setup failed.
type ExecStage uint8

const (
	StageArrangeFDs ExecStage = iota
	StageReadEnvFile
	StageSetNotifyFDVar
	StageSetupActivationSocket
	StageSetupControlSocket
	StageChdir
	StageSetupStdio
	StageEnterCgroup
	StageSetRLimits
	StageSetUIDGID
	StageOpenLogFile
	StageSetCaps
	StageSetPrio
	StageDoExec
)

func (s ExecStage) String() string {
	descriptions := []string{
		"arranging file descriptors",
		"reading environment file",
		"setting environment variable",
		"setting up activation socket",
		"setting up control socket",
		"changing directory",
		"setting up standard input/output",
		"entering cgroup",
		"setting resource limits",
		"setting user/group ID",
		"opening log file",
		"setting capabilities",
		"setting I/O priority",
		"executing command",
	}
	if int(s) < len(descriptions) {
		return descriptions[s]
	}
	return fmt.Sprintf("ExecStage(%d)", s)
}

// ExecError represents a failure during child process setup or exec.
type ExecError struct {
	Stage ExecStage
	Err   error
}

func (e *ExecError) Error() string {
	return fmt.Sprintf("failed while %s: %v", e.Stage, e.Err)
}

func (e *ExecError) Unwrap() error { return e.Err }

// ServiceDir is one auto-managed service directory (systemd's
// RuntimeDirectory= family). Path is absolute and already prefixed
// with its base (/run, /var/lib, /var/cache, /var/log, /etc). Volatile
// marks a RuntimeDirectory, removed when the service stops.
type ServiceDir struct {
	Path string
	// Base is the directory the setting's names are relative to (/var/lib
	// for a state-directory): what lies above it is the system's, what
	// lies below it is the service's own, where slinit-runner follows no
	// symlink.
	Base string
	// Mode is the mode, made with DirMode where it can have a setuid,
	// setgid or sticky bit.
	Mode     os.FileMode
	Volatile bool
	// Kind is the setting it came from: runtime, state, cache, logs or
	// configuration (slinitctl clean --what).
	Kind string
}

// DirMode is the os.FileMode of an octal directory mode up to 07777: the
// bits above 0777 have other places there.
func DirMode(m uint32) os.FileMode {
	mode := os.FileMode(m & 0o777)
	for _, b := range dirModeBits {
		if m&b.unix != 0 {
			mode |= b.file
		}
	}
	return mode
}

var dirModeBits = []struct {
	unix uint32
	file os.FileMode
}{{unix.S_ISUID, os.ModeSetuid}, {unix.S_ISGID, os.ModeSetgid}, {unix.S_ISVTX, os.ModeSticky}}

// mode is d's mode as chmod(2) takes it. A sticky bit where neither group
// nor other may write says nothing, and is left out: root:root 1700 and
// 1000 are the marks of a directory closed for a walk (walkClosedMode,
// configRestoreMode).
func (d *ServiceDir) mode() uint32 {
	m := uint32(d.Mode.Perm())
	for _, b := range dirModeBits {
		if d.Mode&b.file != 0 {
			m |= b.unix
		}
	}
	if m&0o022 == 0 {
		m &^= unix.S_ISVTX
	}
	return m
}

// ExecParams holds the parameters for starting a child process.
type ExecParams struct {
	// Command is the program and arguments to execute.
	Command []string

	// Argv0, if non-empty, is the string presented to the exec'd target
	// as argv[0]. The actual binary loaded is still Command[0]; only the
	// name the child sees changes. Mirrors runit's chpst -b and Debian's
	// start-stop-daemon --startas. When the child needs to go through
	// slinit-runner (mlockall / sandbox / seccomp / etc.), the runner is
	// invoked with --argv0 so the override survives the intermediate exec.
	Argv0 string

	// WorkingDir is the working directory for the process.
	WorkingDir string

	// Env holds additional environment variables (key=value).
	Env []string

	// InheritEnv, when set, decides which of slinit's own environment
	// variables the child inherits (by name); Env is added after it.
	// Nil inherits all of them. pass-environment and unset-environment
	// set it, since they are documented to apply to the inherited
	// environment as well.
	InheritEnv func(name string) bool

	// Warn, when set, receives the warnings StartProcess has about a
	// start that goes ahead without something it asked for (slinit-runner
	// missing), so they reach the service's log; nil prints them on
	// slinit's stderr, which a --log-file instance does not keep.
	Warn func(msg string)
	// NotApplied, when set, receives in place of Warn what every start of
	// the service would report again: a terminal that cannot be opened, a
	// cgroup, limit or priority that could not be set.
	NotApplied func(msg string)
	// Info, when set, receives what the start did that needs no
	// attention but explains what an operator may find: a directory
	// inside a service directory that a re-own left alone.
	Info func(msg string)

	// RunAsUID/RunAsGID specify credentials to run as (0 means no change).
	RunAsUID uint32
	RunAsGID uint32

	// SupplementaryGIDs is the child's supplementary group set. Loaded
	// from the service's supplementary-groups= directive after name
	// resolution. Applied only with run-as; then nil and [] both mean
	// "no supplementary groups" (the parent's set is cleared, by Go's
	// syscall.Credential and by slinit-runner alike).
	SupplementaryGIDs []uint32

	// Signal to use for stopping the process (default SIGTERM).
	TermSignal syscall.Signal

	// OnConsole indicates the process should run on the console.
	OnConsole bool

	// UnmaskSigint, when true and OnConsole is true, sets /dev/console as the
	// controlling terminal so the child receives SIGINT from Ctrl+C.
	// When false, the child can read/write the console but terminal-generated
	// signals (SIGINT, SIGQUIT, SIGTSTP) are not delivered to it.
	UnmaskSigint bool

	// SignalProcessOnly: if true, signal only the process, not the group.
	SignalProcessOnly bool

	// OutputPipe, if non-nil, is the write end of a pipe used to capture
	// the child's stdout and stderr. The caller must close it after
	// StartProcess returns. Ignored when OnConsole is true.
	OutputPipe *os.File

	// ErrorPipe, if non-nil, is the write end of a pipe used to capture
	// the child's stderr separately from stdout. When set, OutputPipe
	// captures only stdout and ErrorPipe captures stderr. Used by the
	// error-logger feature (OpenRC ERROR_LOGGER). The caller must close
	// it after StartProcess returns.
	ErrorPipe *os.File

	// InputPipe, if non-nil, is the read end of a pipe used as the child's
	// stdin. Used for consumer-of services. The caller should NOT close it
	// after StartProcess (the pipe persists across restarts).
	InputPipe *os.File

	// SocketFD, if non-nil, is a pre-opened listening socket to pass to the
	// child process as fd 3 (systemd socket activation convention).
	// The caller should NOT close it after StartProcess (socket stays open
	// for restarts). Environment variables LISTEN_FDS=N and LISTEN_PID are
	// set automatically.
	SocketFD *os.File

	// ExtraSocketFDs holds additional listening sockets (fd 4, 5, ...).
	// Combined with SocketFD, LISTEN_FDS is set to 1+len(ExtraSocketFDs).
	ExtraSocketFDs []*os.File

	// SocketFDNames names SocketFD and ExtraSocketFDs in LISTEN_FDNAMES
	// (socket-fdname): one name for all of them, or one per socket in
	// the same order. Empty leaves them unnamed.
	SocketFDNames []string

	// ControlSocketFD, if non-nil, is the client end of a Unix socketpair
	// connected to the control server. It is passed to the child as an extra
	// fd, and the env var SLINIT_CS_FD is set to its fd number.
	// The caller must close it after StartProcess returns.
	ControlSocketFD *os.File

	// NotifyPipe, if non-nil, is the write end of a readiness notification
	// pipe. It will be passed to the child process as an extra file descriptor.
	// The caller must close it after StartProcess returns.
	NotifyPipe *os.File

	// ForceNotifyFD is the file descriptor number the child expects for
	// the notification pipe (e.g., 3 for pipefd:3). Set to -1 if unused.
	ForceNotifyFD int

	// NotifyVar is the environment variable name to set with the actual
	// notification fd number (for pipevar:VARNAME). Empty if unused.
	NotifyVar string

	// Nice is the process priority (-20 to 19). nil means don't change.
	Nice *int

	// OOMScoreAdj is the OOM killer score adjustment (-1000 to 1000). nil means don't change.
	OOMScoreAdj *int

	// Rlimits holds resource limits to apply after fork.
	Rlimits []Rlimit
	// runnerRlimits are the Rlimits StartProcess hands to slinit-runner
	// (see runnerRlimit) instead of setting them from outside.
	runnerRlimits []Rlimit
	// inetdRlimits are those slinit-inetd sets on each instance.
	inetdRlimits []Rlimit
	// raiseRlimits are those of both whose hard limit slinit raises from
	// outside, since the process that sets them may not.
	raiseRlimits []Rlimit

	// IOPrioClass is the I/O scheduling class (0=none, 1=RT, 2=BE, 3=IDLE).
	// IOPrioLevel is the priority level within the class (0-7).
	IOPrioClass int
	IOPrioLevel int

	// CgroupPath is the cgroupv2 path to join (e.g., "/sys/fs/cgroup/myservice").
	CgroupPath string

	// DevicePolicy and DeviceAllow are device-policy / device-allow:
	// the device filter attached to CgroupPath before the fork
	// (devicefilter.go). Both empty: no filter.
	DevicePolicy string
	DeviceAllow  []string
	// DeviceFilterOwnCgroup: CgroupPath is the service's own, not the
	// daemon's shared default, so the filter may go on it (the device
	// filter or the IP one).
	DeviceFilterOwnCgroup bool
	// DeviceFilterBuilt is told what the two came to when the filter is
	// built: at a start, and for a ControlProcess when they changed since.
	// DeviceFilterRun is the last it was told for the service.
	DeviceFilterBuilt func(*DeviceFilter)
	DeviceFilterRun   *DeviceFilter
	// DeviceFilterKept is told why a ControlProcess runs with
	// DeviceFilterRun although the settings changed since.
	DeviceFilterKept func(error)

	// IPAddressAllow / IPAddressDeny are ip-address-allow / -deny, one
	// value per entry: the IP filter attached to CgroupPath before the
	// fork (ipfilter.go). Both empty: no filter.
	IPAddressAllow []string
	IPAddressDeny  []string
	// SocketBindAllow / SocketBindDeny are socket-bind-allow / -deny,
	// one rule per entry: the bind filter attached to CgroupPath before
	// the fork (bindfilter.go). Both empty: no filter.
	SocketBindAllow []string
	SocketBindDeny  []string
	// RestrictNetworkInterfaces are the restrict-network-interfaces lines
	// and BindNetworkInterface is bind-network-interface: the filters
	// attached to CgroupPath before the fork (ifacefilter.go).
	RestrictNetworkInterfaces []string
	BindNetworkInterface      string
	// IfaceFilterStarted is told what they came to for the process this
	// starts, and IfaceFilterRun is that of the run a ControlProcess
	// belongs to.
	IfaceFilterStarted func(*bpfiface.Filter)
	IfaceFilterRun     *bpfiface.Filter
	// DetachDeviceFilter / DetachIPFilter / DetachBindFilter /
	// DetachIfaceFilter: none (for the last: not both of its kinds) is
	// configured, but one may be attached from an earlier start; take it
	// away.
	DetachDeviceFilter, DetachIPFilter, DetachBindFilter, DetachIfaceFilter bool

	// CgroupSettings are key-value pairs written to the cgroup directory
	// before moving the child process into it. Each entry is {file, value},
	// e.g., {"memory.max", "536870912"} or {"pids.max", "100"}.
	// The cgroup directory is created if it does not exist.
	CgroupSettings []CgroupSetting
	// SliceSettings are written before, into the cgroups of the slices
	// above.
	SliceSettings []SliceCgroup
	// CgroupWriting, when set, is called before CgroupSettings are
	// written; a start that fails earlier writes none.
	CgroupWriting func()
	// CgroupTop, CgroupInSlice, CgroupHeld and CgroupShared say which cgroups above
	// CgroupPath may be told to hand controllers down: CgroupLevels.
	CgroupTop     string
	CgroupInSlice bool
	CgroupHeld    func(dir string) string
	CgroupShared  string
	// CgroupVacate is CgroupLevels.Vacate.
	CgroupVacate func() bool

	// Pressure are the PSI watches the service is told about through
	// $MEMORY_PRESSURE_WATCH and the CPU and IO pairs (pressure.go).
	Pressure []PressureWatch
	// PressureUnset are the pressure variables unset-environment names:
	// they are not set (the filter runs before slinit adds them).
	PressureUnset []string

	// Delegate hands the service's own cgroup subtree to the service, so
	// a payload that manages cgroups itself can create children inside it.
	// DelegateControllers limits that to named controllers; empty with
	// Delegate set means every controller the parent is able to offer.
	// See DelegateCgroup for the two kernel rules this has to respect.
	Delegate            bool
	DelegateControllers []string
	// DelegateMissing, when set, receives in place of Warn which of them
	// are not to be had. It is so at every start.
	DelegateMissing func(msg string)
	// CgroupBestEffort marks a cgroup slinit gave the service on its own
	// (a systemd unit's resource directives, without Slice=), not one it
	// asked for: a delegation that cannot be made is warned about and
	// skipped, as such a unit had nothing delegated before it got one.
	CgroupBestEffort bool
	// DelegationSkipped, when set, is called when such a delegation was
	// skipped, so the service stops treating its cgroup as delegated.
	DelegationSkipped func()

	// PrivatePIDs is private-pids (PrivatePIDs=): with CLONE_NEWPID in
	// Cloneflags, the runner mounts a /proc of the new PID namespace, in
	// a mount namespace of its own (in the jail with Chroot).
	PrivatePIDs bool

	// MountAPIVFS is mount-api-vfs (MountAPIVFS=): with Chroot, the
	// runner mounts /proc, /dev, /sys and a private /run in the jail, in a
	// mount namespace of its own, before it enters it.
	MountAPIVFS bool

	// DelegateSubgroup is delegate-subgroup (DelegateSubgroup=): with
	// Delegate, the main process starts in this child of CgroupPath, so
	// the delegated cgroup holds no process and its payload can enable
	// controllers for its children (cgroup v2's "no inner processes").
	DelegateSubgroup string

	// ControlProcess marks a command run beside the service's process
	// (stop-command, reload-command). With Delegate it starts in the
	// ".control" child of CgroupPath, as systemd's control processes do:
	// by then the payload may have made the delegated cgroup an inner
	// node, where the kernel refuses a process. See SpawnCgroupPath.
	ControlProcess bool

	// NoNewPrivs sets PR_SET_NO_NEW_PRIVS on the child process.
	NoNewPrivs bool

	// AmbientCaps is the list of ambient capabilities (CAP_* numbers)
	// to set on the child process via SysProcAttr.AmbientCaps.
	AmbientCaps []uintptr

	// BoundingCaps is the positive keep-list for the child's CapBnd.
	// Every cap NOT in this list is dropped via PR_CAPBSET_DROP in
	// slinit-runner before exec. Nil means "inherit parent's bounding
	// set" (no narrowing).
	BoundingCaps []uintptr

	// BoundingCapsNone empties the child's CapBnd: every cap is dropped
	// (capability-bounding-set = none). It is a field of its own so the
	// empty set is never an empty BoundingCaps, which means "inherit";
	// BoundingCaps is empty when it is set.
	BoundingCapsNone bool

	// Securebits is a bitmask of securebits flags, set by slinit-runner
	// via prctl(PR_SET_SECUREBITS) in its own task just before exec.
	Securebits uint32

	// CPUAffinity is a set of CPU numbers to pin the child process to
	// via sched_setaffinity(). nil/empty means don't change.
	CPUAffinity []uint

	// SchedPolicy is the scheduling policy applied via sched_setattr.
	// 0 (SCHED_NORMAL/OTHER) means "do not change" — slinit only issues
	// the syscall when an explicit non-default policy was requested,
	// otherwise the child keeps whatever the parent had. Use the
	// unix.SCHED_* constants for the named policies.
	SchedPolicy uint32

	// SchedPriority is the static priority for SCHED_FIFO / SCHED_RR
	// (1..99). Ignored for the other policies.
	SchedPriority uint32

	// SchedRuntime / SchedDeadline / SchedPeriod (nanoseconds) describe
	// a SCHED_DEADLINE bandwidth reservation. Required when SchedPolicy
	// is SCHED_DEADLINE; ignored otherwise.
	SchedRuntime  uint64
	SchedDeadline uint64
	SchedPeriod   uint64

	// SchedResetOnFork sets SCHED_FLAG_RESET_ON_FORK on the policy: any
	// child fork()ed by the service drops back to SCHED_OTHER. Strongly
	// recommended for RT services so a runaway shell or build script
	// the service may exec doesn't inherit FIFO priority and starve the
	// scheduler. Defaults to true at the parser level.
	SchedResetOnFork bool

	// MlockallFlags is the bitmask passed to mlockall(2) (MCL_CURRENT |
	// MCL_FUTURE | MCL_ONFAULT). Zero means do not lock memory. The
	// syscall affects the *calling* process, so slinit applies it via
	// the slinit-runner exec helper rather than from the parent.
	// Requires CAP_IPC_LOCK or a sufficient RLIMIT_MEMLOCK.
	MlockallFlags int

	// NumaMempolicy is the NUMA memory policy applied via
	// set_mempolicy(2). Zero (MPOL_DEFAULT) means do not change. Like
	// mlockall, applied via slinit-runner.
	NumaMempolicy uint32

	// NumaMempolicySet distinguishes "explicit MPOL_DEFAULT" from
	// "field unset" — same shape as SchedPolicySet.
	NumaMempolicySet bool

	// NumaNodes is the node mask for BIND/INTERLEAVE/PREFERRED. Empty
	// for DEFAULT and LOCAL.
	NumaNodes []uint

	// MemoryTHP mirrors systemd v261 MemoryTHP= (never|madvise|always).
	// Only "never" has a per-process effect (PR_SET_THP_DISABLE);
	// the other values are accepted for parity but leave the system
	// default in place. Applied by slinit-runner. Empty = no change.
	MemoryTHP string

	// KeyringMode is keyring-mode (private | shared), applied by
	// slinit-runner; empty inherits slinit's session keyring.
	KeyringMode string

	// RunnerPath is the absolute path to slinit-runner. Empty disables
	// the wrapper even if Mlockall/NUMA fields are set (in which case
	// the syscalls are silently ignored — the operator gets a startup
	// warning). Set by the daemon at startup so service-side code does
	// not have to discover it.
	RunnerPath string

	// Running, when set, gets true once the command itself runs. That is
	// before StartProcess returns, unless slinit-runner becomes the user
	// first (runAsNeedsRunner): then the exec is still to come, and may
	// fail, which the exit reports as ExecErr. It must have room for one.
	Running chan bool

	// cgroupWritten: CgroupSettings took before the fork (StartProcess).
	cgroupWritten bool

	// bornOutside is cgroupNotOurs' answer, for StartProcess itself.
	bornOutside bool
	// noCloneInto: no process can be born in the cgroup (clone3Refused).
	noCloneInto bool

	// InetdPath is the absolute path to slinit-inetd, and SocketAccept
	// says whether to use it. With both set the helper is prepended to
	// the command: it holds the listener, accepts, and runs one
	// instance of the real program per connection with the connected
	// socket on stdio. See cmd/slinit-inetd for why this is a separate
	// process and not something slinit does itself.
	InetdPath    string
	SocketAccept bool
	// SocketMaxConnections and SocketMaxPerSource are slinit-inetd's
	// --max-concurrent and --max-per-source (socket-max-connections,
	// socket-max-connections-per-source); 0 keeps the helper's default.
	SocketMaxConnections int
	SocketMaxPerSource   int
	// SocketAcceptFDs is slinit-inetd's --fds (socket-accept-fds):
	// where an instance gets its connection, "listen-fds";
	// empty or "stdio" keeps the helper's default, stdio.
	SocketAcceptFDs string

	// AppArmorLoadProfile, if non-empty, is an absolute path to an
	// AppArmor profile loaded with `apparmor_parser -r` in the parent
	// before the child is started. A load failure fails the start
	// (security must fail closed, never silently run unconfined).
	AppArmorLoadProfile string

	// SELinuxContext, if non-empty, is a SELinux security context the
	// runner writes to /proc/self/attr/exec before execve. Fails
	// closed if selinuxfs is absent (LSM not active).
	SELinuxContext string

	// TTYPath, when non-empty, opens the given TTY device (O_RDWR|
	// O_NOCTTY) and wires it as stdin/stdout/stderr for the child.
	// Setsid + Setctty are enabled so the child becomes the session
	// leader with a controlling terminal — matches getty semantics.
	// Overrides OnConsole (they're mutually exclusive; TTYPath is
	// more specific).
	TTYPath string

	// TTYColumns / TTYRows, when > 0, set the terminal winsize via
	// TIOCSWINSZ on the opened TTY. Both must be set together to
	// take effect (single-axis winsize is ill-defined).
	TTYColumns uint16
	TTYRows    uint16

	// TTYVHangup: call vhangup(2) on the TTY before setup to force
	// any prior session off. Matches systemd TTYVHangup=yes.
	TTYVHangup bool

	// TTYVTDisallocate: for /dev/ttyN (virtual terminals), call
	// ioctl(fd, VT_DISALLOCATE, N) so the kernel wipes VT state
	// (screen buffer, escape mode) before we hand it to the child.
	// No-op on non-VT paths (serial ports, ptys).
	TTYVTDisallocate bool

	// TTYReset: write the terminal reset sequence (ESC c = RIS,
	// full reset) to the TTY before setup so a prior client's
	// escape mode / color / cursor state doesn't leak in.
	TTYReset bool

	// SMACKProcessLabel, if non-empty, is a SMACK label the runner
	// writes to /proc/self/attr/current. SMACK changes the label
	// immediately (unlike SELinux which schedules on execve) but the
	// label survives the execve and applies to the service.
	SMACKProcessLabel string

	// AppArmorProfile, if non-empty, is an AppArmor profile name the
	// child transitions into on exec (aa_change_onexec). It is applied
	// by slinit-runner because the kernel ties the transition to the
	// task that performs the execve, which only the child can do.
	AppArmorProfile string

	// ServiceDirs are runtime/state/cache/logs/configuration directories
	// created (and chowned to RunAsUID/RunAsGID) in the parent before the
	// child starts, mirroring systemd's RuntimeDirectory= family. Volatile
	// entries (RuntimeDirectory) are removed when the service stops.
	ServiceDirs []ServiceDir

	// DynamicUser is set when RunAsUID/RunAsGID came from the
	// dynamic-user pool: a service directory whose owner differs is
	// then re-owned with its contents (ensureServiceDirs).
	DynamicUser bool
	// DynamicUIDMin/Max are the pool's range: files owned by a UID in
	// it are taken over by the re-own, files of other UIDs are not.
	// Given without DynamicUser as well: a service directory that a
	// dynamic-user service left is then taken over for RunAsUID with
	// what a pool UID owns in it (reownStaticServiceDir). Zero: the
	// range is not known and no directory is looked into.
	DynamicUIDMin, DynamicUIDMax uint32
	// DynamicUIDBusy says, with DynamicUser, that processes may still
	// run under the UID: it came back to its service from a hold whose
	// cgroup still has some. A re-own then counts a hard link only in
	// a directory that is root's, not in one the UID owns already,
	// where such a process can move it (reownWalk.linksCountIn).
	DynamicUIDBusy bool
	// OtherServiceDirs, when set, lists the directories that other
	// services hold: others all of them, held those among them that a
	// stopped service holds through the dynamic UID the pool keeps for
	// it. A re-own of one of this service's directories does not enter
	// one of others lying inside it (another service's app/data under
	// this one's app): that tree stays its service's. A start without
	// DynamicUser takes over a closed directory whoever names it, but
	// not one of held: the UID it was closed for still owns what is in
	// it, and processes may still run under that UID.
	//
	// It is called at most once, and only when a directory of this
	// start shows that it has to be walked or may be another's: making
	// the list looks at every loaded service, and most starts need
	// none.
	OtherServiceDirs func() (others, held []DirID)
	// ServiceDirOpened, when set, is told what each of ServiceDirs is
	// once it is open, for the OtherServiceDirs of later starts. Called
	// from StartProcess, before it returns.
	ServiceDirOpened func(path string, id DirID)
	// ServiceDirLeftToOther, when set, is told each directory a start
	// without DynamicUser found to be another service's
	// (OtherServiceDirs) and did not take over: it gets its mode and
	// owner all the same, so it is open from then on with that
	// service's files in it.
	ServiceDirLeftToOther func(path string)
	// ServiceDirGiven, when set, is told each directory a DynamicUser
	// start gives to RunAsUID (it is the UID's from then on, and must
	// be closed before the UID goes to another service), before
	// anything of the directory changes. A directory the start is
	// refused for, or leaves as it is, is not given.
	ServiceDirGiven func(d ServiceDir)
	// ServiceDirRefused, when set, is told the directory a DynamicUser
	// start is refused for (another service's as well, under another
	// UID): nothing of it was changed, and nothing of it must be.
	ServiceDirRefused func(path string)

	// Credentials are files exposed to the service via a fresh tmpfs at
	// /run/credentials/<service>/, owned by RunAsUID/RunAsGID, files
	// mode 0400, tmpfs remounted ro after populate. ServiceName tells
	// StartProcess where to mount it. The path is written to the
	// $CREDENTIALS_DIRECTORY env var; the caller does not pre-set it.
	ServiceName string
	Credentials []CredentialSource
	// ReuseCredentials marks an auxiliary command (a stop-command) run
	// beside the service's main process: when the credentials tmpfs is
	// already mounted it is used as it is, neither remounted nor torn
	// down if this start fails. The main start owns setup and cleanup.
	ReuseCredentials bool

	// File-descriptor-store handoff (#14). StoredFDs are prepended to
	// the LISTEN_FDS sequence so a restart sees the previous run's
	// listening sockets first; their FDNAMEs become LISTEN_FDNAMES.
	// NotifySocketPath, if non-empty, is exported as $NOTIFY_SOCKET so
	// the child can send sd_notify FDSTORE=1 packets back to the
	// daemon.
	StoredFDs        []FDStoreEntry
	NotifySocketPath string

	// DebugStop, when true, makes slinit-runner raise SIGSTOP on itself
	// before exec so a developer can `gdb -p` the (pre-exec) process and
	// `kill -CONT` it to proceed. Requires the runner wrap.
	DebugStop bool

	// Umask, if non-nil, is the file-creation mask to apply to the child
	// process. slinit sets it in the parent immediately before fork (then
	// restores its own) so the child inherits it; this is safe because
	// StartProcess calls are serialized under ServiceSet.queueMu.
	Umask *uint32

	// Chroot is the directory to chroot into before exec.
	// Applied via SysProcAttr.Chroot.
	Chroot string

	// NewSession creates a new session (setsid) for the child process.
	// When true, overrides the default Setpgid behavior.
	NewSession bool

	// LockFile is the path to a file to flock(LOCK_EX|LOCK_NB) before exec.
	// If the lock cannot be acquired, the process fails to start.
	LockFile string

	// PTYSlave, if non-empty, is the path to a PTY slave device.
	// When set, the child's stdin/stdout/stderr are connected to this PTY
	// and a new session is created (setsid + TIOCSCTTY) so the PTY becomes
	// the controlling terminal. Used for virtual TTY (screen-like attach).
	PTYSlave string

	// CloseStdin closes fd 0 in the child process.
	CloseStdin bool

	// StdinBytes, when non-nil, is written to the child's stdin
	// before exec (systemd StandardInputText= / StandardInputData=).
	// Wins over CloseStdin — closing an already-fed pipe still lets
	// the child read the bytes, then see EOF, which is the expected
	// semantics for one-shot services.
	StdinBytes []byte

	// StdinFile, when non-empty, is opened read-only and becomes the
	// child's fd 0 (launchd StandardInPath). It is the counterpart of
	// the logfile/stderr-logfile pair, which stdin had no form of.
	//
	// Mutually exclusive with StdinBytes and with an InputPipe, and the
	// loader refuses those combinations rather than picking one here: a
	// silent winner among three ways to fill the same descriptor is how
	// an operator ends up debugging the wrong one.
	StdinFile string

	// OpenFiles is the systemd OpenFile= list: each entry becomes an
	// inherited fd on top of the socket-listen range, with a matching
	// LISTEN_FDNAMES token so the child can identify it by name.
	OpenFiles []OpenFileEntry
	// CloseStdout closes fd 1 in the child process.
	CloseStdout bool
	// CloseStderr closes fd 2 in the child process.
	CloseStderr bool

	// Filesystem sandbox (systemd-style), applied by slinit-runner in
	// the service's private mount namespace. The loader auto-implies
	// CLONE_NEWNS into Cloneflags whenever any of these are set.
	//
	// PrivateTmp: per-service tmpfs at /tmp and /var/tmp.
	// ProtectSystem: "" (off), "yes" (ro /usr,/boot,/efi),
	//   "full" (yes + /etc), "strict" (whole / ro except writable
	//   carve-outs and the standard mountpoints kept writable).
	// ReadOnlyPaths/ReadWritePaths: explicit per-path overrides, applied
	//   after ProtectSystem (rw first, then ro).
	PrivateTmp     bool
	PrivateDevices bool // a /dev of pseudo devices only (slinit-runner)
	ProtectSystem  string
	ReadOnlyPaths  []string
	ReadWritePaths []string

	// Sandbox expansion (#3b). Same plumbing path through slinit-runner
	// as the MVP fields above; see SandboxConfig in pkg/service for
	// per-field semantics.
	ProtectHome          string
	InaccessiblePaths    []string
	NoExecPaths          []string // systemd NoExecPaths=
	ExecPaths            []string // systemd ExecPaths=
	NetworkNamespacePath string   // join this netns (systemd NetworkNamespacePath=)
	IPCNamespacePath     string   // join this IPC namespace (systemd IPCNamespacePath=)
	ProtectProc          string
	ProcSubset           string
	BindPaths            []string // "src:dst" pairs, writable
	BindReadOnlyPaths    []string // "src:dst" pairs, read-only
	TemporaryFileSystem  []string // "path[:options]" entries

	// systemd-style seccomp-bpf filter (#4). The runner expands
	// @group tokens, compiles the resolved list into BPF via
	// pkg/seccomp, and installs it just before exec. The parent
	// auto-sets NoNewPrivs whenever any of these are set.
	//
	// SeccompFilter: syscall names / @groups (leading '~' = deny mode).
	// SeccompArchitectures: canonical arch names (defaults to current).
	// SeccompErrorAction: "" | kill | log | trap | errno-name | errno-number.
	// SeccompLogFilter: syscalls always logged independent of mode.
	SeccompFilter        []string
	SeccompArchitectures []string
	SeccompErrorAction   string
	SeccompLogFilter     []string
	// IOUringFilter: io-uring-filter assignments, passed through to the
	// runner, which registers io_uring BPF filters (or, on a kernel
	// without them, refuses io_uring_setup).
	IOUringFilter []string

	// systemd-style Restrict*/Protect* hardening cluster (#7). Each
	// active knob expands at runner-side to a small fixed deny syscall
	// list (installed as a second seccomp filter) and/or an extra
	// mount op. The parent auto-sets NoNewPrivs whenever any of these
	// are set, same as for SeccompFilter.
	ProtectKernelTunables bool
	ProtectKernelModules  bool
	ProtectKernelLogs     bool
	ProtectClock          bool
	ProtectControlGroups  bool
	ProtectHostname       bool
	LockPersonality       bool
	// Bucket A hardening extension: argument-checking BPF fragments +
	// prctl. Each maps to a --restrict-* flag on slinit-runner.
	RestrictRealtime        bool
	RestrictNamespaces      bool
	RestrictNamespacesAllow uint32 // CLONE_NEW* types still allowed; 0 = none, so a lost value is stricter
	RestrictSUIDSGID        bool
	RestrictFileSystems     bool
	RestrictAddressFamilies []string // AF_* names or numeric strings
	RestrictAFEnabled       bool     // presence marker; distinguishes unset from empty allow-list
	MemoryDenyWriteExecute  bool

	// Bucket B — legacy-safe niches. All runner-side except RemoveIPC
	// (master-side stop-time cleanup). Zero-value on each is "leave
	// untouched"; the loader sets these only when the operator opted
	// in.
	CoredumpFilter   string
	TimerSlackNsec   int64
	MemoryKSM        bool
	IgnoreSIGPIPE    bool
	IgnoreSIGPIPESet bool // distinguishes explicit "no" from unset (default is yes)
	Personality      string

	// Cloneflags specifies Linux clone flags for namespace isolation.
	// OR'd into SysProcAttr.Cloneflags (e.g. syscall.CLONE_NEWPID).
	Cloneflags uintptr

	// HostMounts is an explicit namespace-mount = no: CLONE_NEWNET and
	// CLONE_NEWIPC imply no mount namespace (ImpliesMountNS).
	HostMounts bool

	// mountNSImplied: StartProcess added CLONE_NEWNS for that reason alone,
	// so a mount that is not allowed does not fail the start.
	mountNSImplied bool

	// UidMappings and GidMappings are used when CLONE_NEWUSER is set.
	// If empty and CLONE_NEWUSER is set, a default 1:1 mapping is created.
	UidMappings []syscall.SysProcIDMap
	GidMappings []syscall.SysProcIDMap

	// PrivateUsers is private-users (PrivateUsers=): "", self or
	// identity, see setPrivateUsers. Not with CLONE_NEWUSER in
	// Cloneflags, whose maps it would replace; the loader refuses both.
	PrivateUsers string

	// credentialsDir is $CREDENTIALS_DIRECTORY of this start, "" for none
	// (StartProcess sets it).
	credentialsDir string
}

// setsCredential reports whether the process is started with a credential
// of its own: a run-as user, or supplementary groups alone, which systemd
// gives a service of root's too. The groups alone need slinit to be root,
// and are left out in a namespace-user of the service's own, whose map may
// not hold them.
func (p *ExecParams) setsCredential() bool {
	return p.RunAsUID != 0 || p.RunAsGID != 0 ||
		len(p.SupplementaryGIDs) > 0 && os.Geteuid() == 0 && p.Cloneflags&syscall.CLONE_NEWUSER == 0
}

// FullyPrivileged drops from p what systemd's "+" prefix ("run with full
// privileges") leaves out of a command: the run-as user and groups, the
// capability, securebits and no-new-privs limits, the LSM contexts, the
// namespaces and filesystem sandbox, the kernel-protection and restrict-*
// hardening, the personality and the seccomp filters. What applies to the
// service's cgroup (cgroup, resource settings) stays, as in systemd, and
// so do the scheduling, rlimit, environment and credential settings,
// which systemd applies to a "+" command too.
func (p *ExecParams) FullyPrivileged() {
	p.RunAsUID, p.RunAsGID, p.SupplementaryGIDs = 0, 0, nil
	p.NoNewPrivs = false
	p.AmbientCaps, p.BoundingCaps, p.Securebits = nil, nil, 0
	p.BoundingCapsNone = false
	p.AppArmorProfile, p.SELinuxContext, p.SMACKProcessLabel = "", "", ""
	p.Cloneflags, p.UidMappings, p.GidMappings = 0, nil, nil
	p.PrivateUsers = ""
	p.PrivatePIDs = false
	p.PrivateTmp, p.ProtectSystem, p.ProtectHome = false, "", ""
	p.PrivateDevices = false
	p.ReadOnlyPaths, p.ReadWritePaths, p.InaccessiblePaths = nil, nil, nil
	p.NoExecPaths, p.ExecPaths = nil, nil
	// NetworkNamespacePath stays: systemd joins it for a "+" command too
	// (the join is not part of the sandbox it lifts).
	p.ProtectProc, p.ProcSubset = "", ""
	p.BindPaths, p.BindReadOnlyPaths, p.TemporaryFileSystem = nil, nil, nil
	p.SeccompFilter, p.SeccompArchitectures, p.SeccompErrorAction = nil, nil, ""
	p.SeccompLogFilter, p.IOUringFilter = nil, nil
	p.ProtectKernelTunables, p.ProtectKernelModules, p.ProtectKernelLogs = false, false, false
	p.ProtectClock, p.ProtectControlGroups, p.ProtectHostname = false, false, false
	p.LockPersonality, p.RestrictRealtime, p.RestrictNamespaces = false, false, false
	p.RestrictNamespacesAllow = 0
	p.RestrictSUIDSGID, p.RestrictFileSystems = false, false
	p.RestrictAddressFamilies, p.RestrictAFEnabled = nil, false
	p.MemoryDenyWriteExecute = false
	p.Personality = ""
}

// CgroupSetting is a key-value pair for a cgroup v2 controller knob.
// File is the filename within the cgroup directory (e.g., "memory.max").
// Value is the string to write (e.g., "536870912", "max", "100").
type CgroupSetting struct {
	File  string
	Value string
	// Device, when set, is a path (or MAJ:MIN) resolved to the device's
	// MAJ:MIN when the setting is written, the line being "MAJ:MIN Value"
	// (io.max, io.weight, io.latency; iodevice.go).
	Device string
}

// SliceCgroup is what a start writes into the cgroup of a slice. Written
// is told how it went; the start goes on either way.
type SliceCgroup struct {
	Path     string
	Settings []CgroupSetting
	Written  func(error)
}

// OpenFileEntry is one systemd OpenFile= directive resolved to the
// exec path. Options is the raw comma-separated flags string from
// the config; parsed at open time in pkg/process/openfile.go.
type OpenFileEntry struct {
	Path    string
	FDName  string
	Options string
}

// Rlimit holds a resource limit (soft, hard) for a given resource.
// runnerRlimit reports whether resource must be set by slinit-runner
// itself rather than from outside. The runner is a Go program, and the Go
// runtime cannot start or run under a modest address-space or data
// limit: prlimit'ed onto the runner, rlimit-as or rlimit-data made it
// die in runtime init before the service ever ran. RLIMIT_NPROC counts
// threads against the user: once the runner drops to the service's user,
// a limit below the threads it has (rlimit-nproc = 1, a service that
// must not fork) refuses the next thread the runtime makes. Set just
// before the runner's exec, it binds the single-threaded service alone,
// as it does under systemd. RLIMIT_STACK set from outside is undone by the
// execve under way (stacklimit.go).
func runnerRlimit(resource int) bool {
	return resource == unix.RLIMIT_AS || resource == unix.RLIMIT_DATA || resource == unix.RLIMIT_NPROC ||
		resource == unix.RLIMIT_STACK
}

type Rlimit struct {
	Resource int // syscall.RLIMIT_* constant
	Soft     uint64
	Hard     uint64
}

// ChildExit represents the result of a child process termination.
type ChildExit struct {
	// PID of the terminated process.
	PID int

	// Status is the wait status from the OS.
	Status syscall.WaitStatus

	// ExecErr is set if the process failed during setup (before exec).
	// If nil, the process was exec'd successfully and later terminated.
	ExecErr *ExecError

	// Vanished is set when the process is known to have terminated but
	// no wait status could be had for it: an adopted main process
	// (MAINPID=) that was not slinit's child to reap, and was reaped by
	// its own parent. Status is then meaningless, and Exited and
	// Signaled both report false rather than read it as "exited 0".
	Vanished bool

	// Pgrp and Sid are the process group and session the process was
	// in when it exited, read while it was a zombie not yet reaped; 0
	// when not known. Set for an adopted main process only, whose
	// groups slinit sweeps after it (KillGroupMembers).
	Pgrp, Sid int
}

// Exited returns true if the child exited normally.
func (c ChildExit) Exited() bool {
	return c.ExecErr == nil && !c.Vanished && c.Status.Exited()
}

// ExitedClean returns true if the child exited with code 0.
func (c ChildExit) ExitedClean() bool {
	return c.Exited() && c.Status.ExitStatus() == 0
}

// Signaled returns true if the child was killed by a signal.
func (c ChildExit) Signaled() bool {
	return c.ExecErr == nil && !c.Vanished && c.Status.Signaled()
}
