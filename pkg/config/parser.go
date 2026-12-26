package config

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/pkg/bpfbind"
	"github.com/sunlightlinux/slinit/pkg/bpfdev"
	"github.com/sunlightlinux/slinit/pkg/bpfiface"
	"github.com/sunlightlinux/slinit/pkg/bpfip"
	"github.com/sunlightlinux/slinit/pkg/features"
	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/posixglob"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/seccomp"
	"github.com/sunlightlinux/slinit/pkg/service"
	"golang.org/x/sys/unix"
)

// maxIncludeDepth limits the nesting depth of @include directives to prevent
// infinite recursion from circular includes.
const maxIncludeDepth = 10

// maxIncludes caps the @include files one description reads in total.
// The depth cap alone still let each file include the next several
// times, which grows as k^depth.
const maxIncludes = 256

// IDMapping represents a user/group ID mapping for user namespaces.
// Format: ContainerID:HostID:Size (e.g., "0:1000:65536").
type IDMapping struct {
	ContainerID int
	HostID      int
	Size        int
}

// maxID is the highest user or group ID; 4294967295 is no ID (-1).
const maxID = 1<<32 - 2

// ParseIDMapping parses a "container:host:size" string into an IDMapping.
func ParseIDMapping(s string) (IDMapping, error) {
	parts := strings.SplitN(s, ":", 3)
	if len(parts) != 3 {
		return IDMapping{}, fmt.Errorf("invalid id mapping %q: expected container:host:size", s)
	}
	cid, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil {
		return IDMapping{}, fmt.Errorf("invalid container id in %q: %w", s, err)
	}
	hid, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil {
		return IDMapping{}, fmt.Errorf("invalid host id in %q: %w", s, err)
	}
	size, err := strconv.Atoi(strings.TrimSpace(parts[2]))
	if err != nil {
		return IDMapping{}, fmt.Errorf("invalid size in %q: %w", s, err)
	}
	if cid < 0 || hid < 0 || size <= 0 {
		return IDMapping{}, fmt.Errorf("invalid id mapping %q: ids must be >= 0, size must be > 0", s)
	}
	// The kernel cuts an ID to 32 bits and takes what is left: 2^32 was
	// the host's root.
	for _, start := range []int{cid, hid} {
		if int64(start) > maxID || int64(size) > maxID+1-int64(start) {
			return IDMapping{}, fmt.Errorf("invalid id mapping %q: no id can be above %d", s, int64(maxID))
		}
	}
	return IDMapping{ContainerID: cid, HostID: hid, Size: size}, nil
}

// CgroupSetting is a cgroup v2 controller knob: the filename within the
// cgroup directory and the value to write. For example, {"memory.max", "512M"}.
type CgroupSetting struct {
	File  string
	Value string
	// Device: a path or MAJ:MIN the line is for, resolved when the
	// service starts (the per-device io settings, iodevice.go).
	Device string
}

// ServiceDescription holds the parsed configuration of a service.
type ServiceDescription struct {
	Name string
	Type service.ServiceType

	// Commands
	Command              []string
	Argv0                string // override argv[0] presented to the target binary (runit chpst -b)
	ScriptBlock          bool   // command came from a script...end script block
	StopCommand          []string
	ReloadCommand        []string            // run by slinitctl reload-signal (ExecReload=)
	FinishCommand        []string            // runs after process exits (before restart)
	PreStartCommand      []string            // runs before command; non-zero exit fails the start (systemd ExecStartPre=)
	PostStartCommand     []string            // runs after Started(); non-zero exit only logs (systemd ExecStartPost=)
	ReadyCheckCommand    []string            // polls to verify service readiness
	ReadyCheckInterval   time.Duration       // polling interval for ready-check (default 1s)
	PreStopHook          []string            // runs before SIGTERM in BringDown
	ControlCommands      map[string][]string // signal→custom command (runit control/)
	ExtraCommands        map[string][]string // custom actions (available in any state)
	ExtraStartedCommands map[string][]string // custom actions (only when STARTED)
	Privileged           service.PrivilegedHooks
	WorkingDir           string
	Environment          []string // environment: KEY=VALUE, before the env-file
	EnvFiles             []string // env-file: read in order, a later one overriding an earlier
	EnvFileSystemd       bool     // env-file-format = systemd
	EnvDir               string   // runit-style: directory with one file per env var
	// EnvGenerator: executable path invoked at start-time; its stdout
	// is parsed as KEY=VALUE lines and merged into the service env.
	// systemd EnvironmentGenerator sibling.
	EnvGenerator string
	Chroot       string // chroot directory before exec
	LockFile     string // exclusive flock file path
	NewSession   bool   // setsid() before exec
	CloseStdin   bool   // close fd 0
	CloseStdout  bool   // close fd 1
	CloseStderr  bool   // close fd 2

	// Namespace isolation (Linux clone flags)
	NamespacePID    bool // CLONE_NEWPID
	NamespaceMount  bool // CLONE_NEWNS
	NamespaceNet    bool // CLONE_NEWNET
	NamespaceUTS    bool // CLONE_NEWUTS
	NamespaceIPC    bool // CLONE_NEWIPC
	NamespaceUser   bool // CLONE_NEWUSER
	NamespaceCgroup bool // CLONE_NEWCGROUP

	// NamespaceMountOff is an explicit "namespace-mount = no": a private
	// network or IPC namespace brings no mount namespace then.
	NamespaceMountOff bool

	// PrivatePIDs is private-pids, systemd's PrivatePIDs=: a PID
	// namespace and a /proc that shows only its processes.
	PrivatePIDs bool

	// PrivateUsers is private-users, systemd's PrivateUsers=: a user
	// namespace that maps IDs to themselves; "", self or identity.
	PrivateUsers string

	// User namespace UID/GID mappings (container:host:size format)
	NamespaceUidMap []IDMapping
	NamespaceGidMap []IDMapping

	// Dependencies (by name, resolved by the loader)
	DependsOn  []string // depends-on (REGULAR)
	DependsMS  []string // depends-ms (MILESTONE)
	WaitsFor   []string // waits-for (WAITS_FOR)
	Wants      []string // wants (SOFT)
	PreparedBy []string // prepared-by (PREPARED_BY)
	Before     []string // before
	After      []string // after
	PartOf     []string // part-of: stopped and restarted with these
	Conflicts  []string // conflicts: stopped when this one starts, and the reverse
	OnFailure  []string // on-failure: started when this one ends failed
	Upholds    []string // upholds: started whenever found stopped while this one is up

	// propagates-reload-to / reload-propagated-from, systemd's
	// PropagatesReloadTo= / ReloadPropagatedFrom=: reload-signal of one
	// service also reloads the other (service/reloadsignal.go).
	PropagatesReloadTo   []string
	ReloadPropagatedFrom []string
	// OnSuccess is on-success, systemd's OnSuccess=: started when this
	// one ends without failing, with no restart to come.
	OnSuccess []string
	// propagates-stop-to / stop-propagated-from, systemd's
	// PropagatesStopTo= / StopPropagatedFrom=: a stop of one service
	// also stops the other (service/stopprop.go).
	PropagatesStopTo   []string
	StopPropagatedFrom []string
	// ReloadPostCommand is reload-post-command, systemd's
	// ExecReloadPost=: run once a reload has succeeded (service/reload.go).
	ReloadPostCommand []string

	// fromSystemd marks a description read from a systemd unit; the
	// loader commits it to DirLoader.systemdLoaded when it installs it.
	fromSystemd bool
	// mountOrder is a .mount or .swap unit's default order (orderMountUnit).
	mountOrder *mountOrder
	// sliceImplied marks a slice the systemd mapping added on its own
	// (resource directives without Slice=): the cgroup is best-effort.
	sliceImplied bool
	// socketOwner: see noteSocketOwners.
	socketOwner map[string]string

	// Best-effort ordering: like Before/After but the loader treats a
	// missing target as a silently-dropped hint, not a load failure.
	// Populated by the init.d/OpenRC auto-detect path — OpenRC's
	// `after`/`before` are advisory, not existential.
	BeforeOptional []string
	AfterOptional  []string
	// initd is set for a description read from an init.d script, whose
	// dependencies the loader settles (settleInitDRefs): waits-for is
	// optional too.
	initd *initdRefs

	// Dependency directories
	DependsOnD  []string // depends-on.d
	DependsMSD  []string // depends-ms.d
	WaitsForD   []string // waits-for.d
	PreparedByD []string // prepared-by.d

	// Bundle members — s6-rc-style grouping. When non-empty the loader
	// forces `type = internal` and desugars each member into a
	// `depends-on: <member>`. The list is also stashed on the record
	// so `slinitctl status` can render a "Bundle members:" section
	// with each member's live state.
	BundleMembers []string
	// TypeExplicit tracks whether the config file wrote a `type =`
	// setting. NewServiceDescription defaults Type to TypeProcess so
	// the bare-minimum case (`command = /bin/foo`) works; the loader
	// needs to tell the difference so bundle-of can refuse an
	// obviously-incompatible explicit type without also refusing the
	// unspecified case.
	TypeExplicit bool

	// Behavior
	AutoRestart    service.AutoRestartMode
	SmoothRecovery bool
	ManualStart    bool // upstart-style "manual" — blocks auto-activation
	// systemd-style RefuseManualStart / RefuseManualStop: the control
	// socket (i.e. explicit slinitctl start/stop by an operator) rejects
	// the request with RplyManualRefused. The service can still be
	// brought up or down by the dependency graph — the flag only
	// blocks the direct control-socket path.
	RefuseManualStart bool
	RefuseManualStop  bool
	// StopWhenUnneeded (systemd): auto-stop when the last dependent falls
	// away and no explicit hold is in place. Complement of manual=yes.
	StopWhenUnneeded bool
	// NeverUnneeded is stop-when-unneeded = never: the service stays up
	// when the last dependent lets go of it.
	NeverUnneeded bool
	// upstart-style "normal exit": exit codes / signals that count as
	// success and suppress respawn even with restart=yes. Empty means
	// "use the built-in defaults" (code 0 + admin signals like SIGTERM
	// for restart=on-failure; nothing extra for restart=yes).
	NormalExitCodes []int
	// systemd RestartForceExitStatus: exit codes and signals that force a
	// restart independent of the `restart =` setting. Sibling of
	// NormalExitCodes; one in both wins the force interpretation.
	RestartForceExitCodes   []int
	RestartForceExitSignals []syscall.Signal
	NormalExitSignals       []syscall.Signal
	// success-exit-status (systemd SuccessExitStatus=): exit codes and
	// signals that count as a clean exit, as exit code 0 does.
	SuccessExitCodes   []int
	SuccessExitSignals []syscall.Signal

	Flags service.ServiceFlags

	// failure-conditions: when a stop after starting counts as failed.
	FailureConditions service.FailureConditions

	// Logging
	LogType       service.LogType
	LogFile       string
	StderrLogFile string
	// Rotation overrides for the stderr file. Zero inherits the
	// corresponding logfile-* value; see slinit-service(5).
	StderrMaxSize    int64
	StderrMaxFiles   int
	StderrRotateTime time.Duration
	LogFilePerms     int
	LogFileUID       int
	LogFileGID       int

	// logTypeExplicit records that `log-type` was written out, so a
	// deliberate choice is never second-guessed by resolveLogDestinations.
	// Unexported: a parser detail, not configuration.
	logTypeExplicit bool
	LogBufMax       int
	LogMaxSize      int64         // max logfile size before rotation (bytes)
	LogMaxFiles     int           // max number of rotated log files to keep
	LogMinFiles     int           // svlogd Nmin: minimum rotated files to keep during ENOSPC recovery (0 = disabled)
	LogRotateTime   time.Duration // rotate logfile at this interval
	LogProcessor    []string      // command to run on rotated logfile
	LogInclude      []string      // include only lines matching these patterns
	LogExclude      []string      // exclude lines matching these patterns
	// s6-log-style regex selection chain. Each token is either `+regex`
	// (include if matches) or `-regex` (exclude if matches); `+*`/`-*`
	// match every line. Tokens are evaluated in order per line and the
	// LAST-MATCHED verdict wins. No match at end of chain → include.
	// Mutually exclusive with LogInclude/LogExclude (checked at load).
	LogSelect []string

	// systemd-style log rate limiting. Drops lines exceeding
	// LogRateLimitBurst per LogRateLimitInterval (token bucket).
	// Both must be > 0 for the limiter to engage.
	LogRateLimitInterval time.Duration
	LogRateLimitBurst    int
	// systemd-style severity filter. -1 = disabled, 0..7 = drop lines
	// with priority above the threshold.
	LogLevelMax int
	// Journal metadata of the output lines (systemd's SyslogIdentifier=,
	// SyslogLevel=, SyslogLevelPrefix=, LogExtraFields=). SyslogLevel is
	// -1 when unset (info); SyslogLevelPrefix nil means yes.
	SyslogIdentifier  string
	SyslogFacility    *int // nil: the lines carry no facility
	SyslogLevel       int
	SyslogLevelPrefix *bool
	LogExtraFields    map[string]string
	// svlogd -r / -R: sanitize non-printable bytes in log output.
	// LogSanitizeChar is the single-byte replacement (0 = disabled).
	// LogSanitizeExtra lists additional bytes replaced with the same
	// char (allowed even without LogSanitizeChar being explicit — in
	// that case the default '_' is used).
	LogSanitizeChar  byte
	LogSanitizeExtra []byte
	// svlogd -l: hard cap on line length in bytes (0 = disabled).
	// Lines longer than the cap are truncated to N bytes and marked
	// with a '+' at position N+1; overflow with no newline in sight
	// switches the reader into discard mode until the next newline
	// so a runaway producer cannot balloon the mux/rotator's memory.
	LogMaxLineLength int
	// svlogd -t/-tt/-ttt: prepend a timestamp to each line before it
	// hits the sink. Empty (default) leaves lines unmodified. Valid
	// values: "tai64n" (external tai64n format), "human"
	// (YYYY-MM-DD_HH:MM:SS.µs UTC), "iso8601"
	// (YYYY-MM-DDTHH:MM:SS.µs UTC).
	LogTimestamp string
	// svlogd log/config p<prefix>: a fixed string emitted before the
	// line content (and after the timestamp, if any). Useful for
	// tagging log streams by hostname/tenant/tier before they land in
	// an aggregator.
	LogLinePrefix string
	// svlogd -b: byte count read from the producer pipe per Read()
	// call. 0 leaves LogRotator's built-in 4096 default. Bounded at
	// parse time to a sane [512..1MB] window — bigger values buy
	// nothing on line-oriented input and just tie up memory.
	LogReadBufferSize int
	// svlogd u/U: UDP syslog forwarder. When LogForwardUDP is non-
	// empty (host:port), every line that survives the filter chain
	// is also emitted as a syslog UDP packet in the chosen format
	// (rfc3164|rfc5424, default rfc3164) with the given facility
	// (default "daemon") and tag (default service name).
	LogForwardUDP      string
	LogForwardFormat   string
	LogForwardFacility string
	LogForwardTag      string
	// s6-log-style priority alert channel. When AlertFile is non-
	// empty, lines whose syslog priority is <= AlertLevel are ALSO
	// written to AlertFile (in addition to the main log). Routing is
	// independent of LogLevelMax: a line can appear in both, only in
	// the alert channel, or only in the main file depending on the
	// two thresholds. -1 disables the alert channel.
	AlertFile    string
	AlertLevel   int
	OutputLogger []string // OpenRC OUTPUT_LOGGER: pipe stdout to external command
	ErrorLogger  []string // OpenRC ERROR_LOGGER: pipe stderr to external command

	// Process management
	StopTimeout  time.Duration
	StartDelay   time.Duration
	HookTimeout  time.Duration
	StartTimeout time.Duration
	// systemd TimeoutAbortSec= — SIGABRT phase between SIGTERM and
	// SIGKILL during a stop-timeout escalation. Zero disables.
	TimeoutAbortSec time.Duration
	// systemd TimeoutStartFailureMode= — signal used when
	// start-timeout fires.
	TimeoutStartFailureMode service.TimeoutFailureMode
	// systemd RestartMode= — normal|direct.
	RestartMode service.RestartMode
	// systemd ExitType= — main|cgroup.
	ExitType         service.ExitType
	RestartDelay     time.Duration
	RestartDelayStep time.Duration // additive backoff increment per failed restart
	RestartDelayCap  time.Duration // max capped delay for progressive backoff
	RestartSteps     int           // geometric backoff to RestartDelayCap over N restarts
	// systemd StabilitySec=: how long the service must be up for its
	// consecutive restarts to be forgotten; nil when not given.
	Stability *time.Duration
	// systemd RestartMaxConsecutive=: negative for no limit.
	RestartMaxConsecutive int
	// systemd RestartRandomizedDelaySec: additive jitter added to each
	// computed restart delay to spread reconnect storms.
	RestartRandomizedDelay time.Duration
	// systemd RestartMaxDelaySec: hard cap on the sum of restart-delay
	// (+ backoff step) + restart-randomized-delay. Zero disables the
	// cap (jitter can push arbitrarily large — matches systemd default).
	RestartMaxDelay   time.Duration
	RestartInterval   time.Duration
	RestartLimitCount int
	// RestartLimitCountSet distinguishes "operator never wrote
	// restart-limit-count" from "operator wrote restart-limit-count = 0".
	// The loader treats 0 as "unlimited" (matching pkg/service's
	// maxRestartCount > 0 gate), but the plain int field can't tell
	// the two cases apart because Go zero-init also gives 0.
	RestartLimitCountSet bool
	TermSignal           syscall.Signal
	SendSIGHUP           bool           // follow the stop signal with SIGHUP
	ReloadSignal         syscall.Signal // upstart-inspired; 0 = unset
	PIDFile              string
	FollowPID            string // adopt an already-running process named by this pid file
	ReadyNotification    string
	ReadyNotifyFD        int    // parsed from pipefd:N (-1 if unset)
	ReadyNotifyVar       string // parsed from pipevar:VARNAME
	ReadyNotifySD        bool   // sd-notify: READY=1 on $NOTIFY_SOCKET (Type=notify)
	// ReloadNotify is reload-notify (Type=notify-reload): a reload-signal
	// is answered with RELOADING=1, then READY=1, and slinitctl waits.
	ReloadNotify    bool
	WatchdogTimeout time.Duration // 0 = disabled; piggybacks on ready-notification pipe

	// Credentials
	RunAs          string
	runAsUnchanged bool // the service the description is applied to had it

	// SupplementaryGroups lists group names (or numeric GIDs) to load
	// as the child's supplementary group set. Applied when run-as is
	// set; without it slinit would leave the child with an empty set
	// (Go's syscall.Credential clears supplementary groups on any
	// UID drop). Matches systemd's SupplementaryGroups=.
	SupplementaryGroups []string
	supplementaryGIDs   []uint32 // SupplementaryGroups, resolved by validateDesc
	groupsPending       bool     // not resolved: left to the start

	// DynamicUser allocates a transient UID/GID from the daemon's
	// pool at every BringUp, released in Stopped(). Conflicts with
	// run-as=: the loader rejects descriptions that set both.
	DynamicUser bool

	// FileDescriptorStoreMax enables fd-store: the daemon listens on
	// $NOTIFY_SOCKET for sd_notify FDSTORE=1 packets and keeps up to
	// N fds across restarts (replayed via LISTEN_FDS on the next
	// BringUp). 0 disables.
	FileDescriptorStoreMax int

	// FileDescriptorStorePreserve controls whether the fd-store
	// contents survive a service stop. Values: "" or "no" (default,
	// clear on stop — current behaviour); "yes" (keep across
	// stop→start); "on-success" (keep only if last exit was clean).
	// Ignored when FileDescriptorStoreMax is zero.
	FileDescriptorStorePreserve string

	// MemoryTHP is systemd v261 MemoryTHP=: per-service Transparent
	// Huge Pages policy. "never" opts the service out via
	// PR_SET_THP_DISABLE (applied child-side by slinit-runner);
	// "madvise" and "always" are accepted for parity but leave the
	// system default in place. Empty = no change.
	MemoryTHP string
	// KeyringMode is keyring-mode: "" (inherit), private or shared.
	KeyringMode string

	// StartOnMount is launchd's StartOnMount. "*" fires on every new
	// mount (launchd's boolean form); an absolute path fires when that
	// path becomes a mount point.
	StartOnMount string
	// WantsMountsFor: paths whose /etc/fstab mounts the start wants,
	// warning when one is not mounted (systemd WantsMountsFor=).
	WantsMountsFor  []string
	StartOnCalendar string // start-on-calendar: a systemd OnCalendar= expression
	// StartOnCalendarMore: the expressions `start-on-calendar +=` added
	// to it; the earliest next time of all of them counts.
	StartOnCalendarMore []string
	// StartOnCalendarPersistent: catch up a time missed while down.
	StartOnCalendarPersistent bool
	// StartOnCalendarWake: wake the machine from suspend for it.
	StartOnCalendarWake bool
	// StartOnCalendarRandomizedDelay: each start up to this much later.
	StartOnCalendarRandomizedDelay time.Duration
	// StartOnCalendarFixedRandomDelay: that delay the same every time
	// (systemd FixedRandomDelay=).
	StartOnCalendarFixedRandomDelay bool
	// StartOnCalendarRandomizedOffset: each calendar time moved by a
	// stable offset under this (systemd RandomizedOffsetSec=).
	StartOnCalendarRandomizedOffset time.Duration
	// StartOnClockChange / StartOnTimezoneChange: start when the wall
	// clock is set / the time zone changes (OnClockChange=,
	// OnTimezoneChange=).
	StartOnClockChange, StartOnTimezoneChange bool
	// StartOnBootSec / StartOnUnitActiveSec: the monotonic timers.
	StartOnBootSec, StartOnUnitActiveSec time.Duration
	// StartOnActiveSec / StartOnUnitInactiveSec: from when the timer was
	// armed, and from the service's last stop (OnActiveSec=,
	// OnUnitInactiveSec=).
	StartOnActiveSec, StartOnUnitInactiveSec time.Duration
	// StartOnBootMore / StartOnActiveMore: the later times `+=` gave
	// start-on-boot-sec and start-on-active-sec, in order.
	StartOnBootMore, StartOnActiveMore []time.Duration

	// Socket activation
	SocketPath  string   // primary socket path (first socket-listen)
	SocketPaths []string // all socket-listen paths (for multiple sockets)
	// SocketReusePort sets SO_REUSEPORT on inet listeners before bind, so
	// several services (typically instances of one template) can hold the
	// same host:port and have the kernel spread connections between them.
	SocketReusePort bool
	// SocketProtocol selects MPTCP for the tcp listeners: "mptcp"
	// (refuse to start where the kernel has none) or "mptcp-auto" (TCP
	// there), systemd's SocketProtocol= values; "" is plain TCP.
	SocketProtocol string
	// SocketAccept turns on inetd `nowait` semantics: slinit accepts
	// each connection and runs one instance of the command per
	// connection with the connected socket on stdio, instead of handing
	// the service the listener. systemd calls this Accept=yes.
	SocketAccept bool
	// SocketMulticastGroup asks a datagram listener to join a multicast
	// group after bind. A hostname is resolved; an explicit address must
	// match the listener's family.
	SocketMulticastGroup string
	SocketActivation     string // "immediate" (default) or "on-demand"
	// SocketOpts are the socket-* options applied to every listener
	// (socket-fdname and the rest; see socketopts.go).
	SocketOpts service.SocketOptions

	// Chaining
	ChainTo string

	// Profiles is the CSV / repeated list of profile tags this
	// service belongs to (runit runsvchdir analogue). Empty = global,
	// always eligible. Non-empty = eligible only when the active
	// profile matches at least one entry.
	Profiles []string

	// Alias
	Provides string

	// Enable-via: default "from" service for enable/disable commands
	EnableVia string

	// Consumer
	ConsumerOf   string
	SharedLogger string // shared-logger: multiple producers → single logger service
	// svlogd -L: when this service is a shared-logger sink, drop lines
	// instead of blocking producers if the mux queue backs up.
	SharedLoggerLossy     bool
	SharedLoggerQueueSize int // buffered channel depth for lossy mode (0 = default 1024)

	// Description
	Description string
	// Upstart-style metadata stanzas (informational only).
	Author  string
	Version string
	Usage   string

	// Process attributes
	Nice        *int    // -20..19
	OOMScoreAdj *int    // -1000..1000
	Umask       *uint32 // file-creation mask, octal 000..777

	// AppArmor confinement. AppArmorLoad is an absolute path to a
	// profile parsed before start; AppArmorSwitch is a profile name the
	// process transitions into on exec. Either may be empty.
	AppArmorLoad   string
	AppArmorSwitch string

	// Debug, when true, makes the child raise SIGSTOP before exec so a
	// developer can `gdb -p` it and then `kill -CONT` to proceed.
	Debug bool

	// systemd-style auto-managed service directories (relative names,
	// resolved by the loader against /run, /var/lib, /var/cache,
	// /var/log, /etc). Modes default to 0755 when the *Mode field is
	// nil. RuntimeDirPreserve: 0=no (remove on stop), 1=yes (never
	// remove), 2=restart (keep across restart, remove on full stop).
	RuntimeDirs, StateDirs, CacheDirs, LogsDirs, ConfigDirs                []string
	RuntimeDirMode, StateDirMode, CacheDirMode, LogsDirMode, ConfigDirMode *uint32
	RuntimeDirPreserve                                                     int

	// Path-based activation: the start-on-path-* stanzas in order,
	// Trigger 1..4 corresponding to
	// pathwatch.Trigger{Exists,Changed,Modified,DirNotEmpty}. Each
	// directive is a list: "=" replaces that directive's paths, "+="
	// adds one; the four mix.
	StartOnPaths []service.StartOnPathSpec
	// StartOnPathMkdir: the mode start-on-path-make-directory creates
	// the watched directories with (MakeDirectory=, DirectoryMode=); 0
	// creates none.
	StartOnPathMkdir uint32
	// StartOnPathLimit: start-on-path-limit, zero for the default.
	StartOnPathLimit service.PathLimit
	// StartOnPathRerun: start-on-path-rerun, the paths run a scripted
	// service's finished job again.
	StartOnPathRerun bool
	NoNewPrivs       bool
	IOPrio           string // "class:level" e.g. "be:4", "idle"
	CgroupPath       string // run-in-cgroup path
	// Slice: systemd-style hierarchical parent (e.g. "system.slice").
	// When set with no explicit CgroupPath, the effective cgroup is
	// /sys/fs/cgroup/<Slice>/<name>. Cheap way to get cumulative limits
	// across a family of services without touching each config.
	Slice string
	// MountAPIVFS is mount-api-vfs, systemd's MountAPIVFS=: with chroot,
	// /proc, /dev, /sys and a private /run in the jail.
	MountAPIVFS bool

	// DelegateSubgroup is delegate-subgroup, systemd's DelegateSubgroup=:
	// with Delegate, the child of the service's cgroup its main process
	// starts in.
	DelegateSubgroup string

	// Delegate hands the service's cgroup subtree to the service itself,
	// for payloads that manage cgroups (container runtimes, worker pools,
	// nested managers). DelegateControllers narrows it to named
	// controllers; empty with Delegate means whatever the parent can offer.
	Delegate            bool
	DelegateControllers []string
	CgroupSettings      []CgroupSetting        // cgroup v2 controller knobs
	SliceSettings       []service.SliceSetting // slice-setting: knobs of the slices above
	StartupCgroups      []CgroupSetting        // startup-* knobs: while booting and shutting down
	CPUAffinity         []uint                 // CPU numbers to pin to

	// Real-time scheduling
	SchedPolicy         uint32 // unix.SCHED_* (0 = unset / SCHED_NORMAL)
	SchedPolicySet      bool   // distinguishes "explicit SCHED_NORMAL" from unset
	SchedPriority       uint32 // 1..99 for FIFO/RR
	SchedRuntime        uint64 // nanoseconds, SCHED_DEADLINE
	SchedDeadline       uint64 // nanoseconds, SCHED_DEADLINE
	SchedPeriod         uint64 // nanoseconds, SCHED_DEADLINE
	SchedResetOnFork    bool   // SCHED_FLAG_RESET_ON_FORK (default true)
	SchedResetOnForkSet bool   // tracks whether the user gave an explicit value

	// Memory locking and NUMA — applied via the slinit-runner exec helper.
	// NB: mlockall(2)'s lock does NOT survive the runner's exec into the
	// service binary (per POSIX). What the directive actually delivers
	// is a durable RLIMIT_MEMLOCK bump to unlimited — the service can
	// then call mlockall(2)/mlock(2) itself without CAP_IPC_LOCK.
	MlockallFlags    int    // mlockall(2) bitmask (MCL_CURRENT | MCL_FUTURE | MCL_ONFAULT)
	NumaMempolicy    uint32 // unix.MPOL_*
	NumaMempolicySet bool   // distinguishes explicit MPOL_DEFAULT from unset
	NumaNodes        []uint // node list for BIND/INTERLEAVE/PREFERRED

	// Resource limits (soft:hard or just value for both)
	RlimitNofile *[2]uint64
	RlimitCore   *[2]uint64
	RlimitData   *[2]uint64
	RlimitAs     *[2]uint64
	// Rlimits holds the limits named in rlimitResources, by resource.
	Rlimits map[int][2]uint64

	// RlimitMemlock: RLIMIT_MEMLOCK. With mlockall it replaces the
	// runner's raise to unlimited.
	RlimitMemlock *[2]uint64

	// Capabilities and securebits
	Capabilities          string // comma/space-separated capability names
	CapabilityBoundingSet string // positive list kept in CapBnd; others PR_CAPBSET_DROP'd
	Securebits            string // space-separated securebits flag names

	// CapabilityBoundingNone is capability-bounding-set = none: every
	// capability is dropped. Kept apart from an empty
	// CapabilityBoundingSet, which is the directive left out.
	CapabilityBoundingNone bool

	// UTMP/WTMP
	InittabID   string // inittab-id for utmpx
	InittabLine string // inittab-line for utmpx

	// Virtual TTY
	VTTYEnabled    bool // run attached to a PTY (screen-like)
	VTTYScrollback int  // scrollback buffer size (default 64KB)

	// Cron-like periodic tasks
	CronCommand  []string      // command to run periodically while STARTED
	CronInterval time.Duration // interval between runs (default 60s)
	CronDelay    time.Duration // initial delay before first run
	CronOnError  string        // "continue" (default) or "stop"

	// Calendar-mode scheduling (systemd OnCalendar=-style). When set,
	// CronInterval/CronDelay are ignored and fire times come from the
	// CalendarSpec.
	CronCalendar *service.CalendarSpec
	// RandomizedDelay is an upper bound: each fire is offset by a value
	// drawn from [0,d). CronFixedRandomDelay draws that offset once from
	// the machine-id instead of per fire (systemd FixedRandomDelay=), so
	// a host keeps its slot while a fleet still spreads. Persistent runs
	// a catch-up when a fire was missed while the daemon was down; the
	// last-run instant is kept on disk, so it survives a reboot. All
	// three apply to interval mode as well as calendar mode.
	CronRandomizedDelay  time.Duration
	CronFixedRandomDelay bool
	CronPersistent       bool
	// systemd AccuracySec=: snap fire times to a bucket so many timers
	// coalesce onto a small set of wake-ups. 0 = no coalescing.
	CronAccuracy time.Duration

	// Continuous health checking (post-STARTED, OpenRC supervise-daemon inspired)
	HealthCheckCommand  []string      // command to run periodically (exit 0 = healthy)
	HealthCheckInterval time.Duration // interval between checks (default 30s)
	HealthCheckDelay    time.Duration // initial delay before first check
	HealthCheckMaxFail  int           // consecutive failures before restart (0 = never)
	UnhealthyCommand    []string      // command to run on each failure

	// Load options
	ExportPasswdVars  bool // export USER, LOGNAME, HOME, SHELL, UID, GID from passwd
	ExportServiceName bool // export DINIT_SERVICENAME + DINIT_SERVICEDSCDIR env vars

	// Platform keywords: services with "-docker", "-lxc", etc. are skipped
	// on matching platforms (OpenRC-compatible keyword directive)
	Keywords []string

	// Pre-start path checks (OpenRC-inspired fail-fast):
	// the service refuses to start if any required path is missing.
	RequiredFiles []string // files that must exist and be readable
	RequiredDirs  []string // directories that must exist

	// systemd-style start predicates. condition-* failures skip the
	// service silently (start is treated as successful, no process
	// runs); assert-* failures fail the start and cascade like any
	// other failed start. Negation with leading "!".
	Predicates []service.Predicate

	// systemd-style failure-action / success-action: a system-level
	// transition (reboot/poweroff/halt/exit) triggered when the service
	// reaches STOPPED in a failure (start failed, non-zero exit, etc.)
	// or clean-finish state respectively. RebootArgument is forwarded
	// to reboot(2) for kexec-style transitions.
	FailureAction service.SystemAction
	SuccessAction service.SystemAction
	// failure-action-exit-status / success-action-exit-status: slinit's
	// exit status when that action is exit; -1, the main process's.
	FailureActionExitStatus int
	SuccessActionExitStatus int
	// StartLimitAction fires when restart-limit-count is exhausted, in
	// addition to (or instead of) FailureAction. systemd names it
	// StartLimitAction=; slinit uses start-limit-action=.
	StartLimitAction service.SystemAction
	RebootArgument   string

	// RuntimeMaxSec is a hard cap on how long the service may stay in
	// STARTED. Zero means no cap. When the timer fires the service is
	// asked to stop via the same path an operator stop uses.
	RuntimeMaxSec time.Duration
	// systemd RuntimeRandomizedExtraSec: additive jitter drawn from
	// [0, N) added to RuntimeMaxSec per start-session so a fleet
	// of identical services doesn't herd onto the same tick.
	RuntimeRandomizedExtra time.Duration

	// JobTimeoutSec is systemd's JobTimeoutSec=: a hard cap on the
	// whole start job (dep-wait + own start-timeout). Fires even when
	// start-timeout=0 or the graph is stuck waiting.
	JobTimeoutSec time.Duration
	// JobRunningTimeoutSec is JobRunningTimeoutSec=: the same cap,
	// counted from when the start begins to run.
	JobRunningTimeoutSec time.Duration
	// JobTimeoutAction is systemd's JobTimeoutAction=, the system
	// action job-timeout-sec firing also takes, with its own reboot
	// argument (JobTimeoutRebootArgument=).
	JobTimeoutAction         service.SystemAction
	JobTimeoutRebootArgument string

	// OOMPolicy controls how slinit reacts when the service's cgroup v2
	// reports an OOM kill. Continue lets the kernel proceed unattended;
	// Stop asks the service to stop cleanly; Kill SIGKILLs the whole
	// cgroup. Off by default.
	OOMPolicy service.OOMPolicy

	// PSI pressure watches (cgroup v2, systemd-parity). Each *Watch bool
	// enables monitoring of the corresponding <cgroup>/{memory,cpu,io}.pressure
	// file. Threshold is the stall duration within a fixed 2-second window
	// that must be exceeded before a SERVICEEVENT is emitted; a zero value
	// means "use the default" (200 ms) — matches systemd's behaviour when
	// only the enable knob is set. Requires a cgroup path on the service.
	// StartWhenIdle waits for the other services to finish starting.
	StartWhenIdle bool

	MemoryPressureWatch     bool
	MemoryPressureThreshold time.Duration
	CPUPressureWatch        bool
	CPUPressureThreshold    time.Duration
	IOPressureWatch         bool
	IOPressureThreshold     time.Duration

	// MemoryPressureExport and the cpu and io ones are
	// memory-pressure-export & co., systemd's MemoryPressureWatch=: the
	// service is told to watch its own cgroup's pressure, with the
	// *-pressure-threshold above as the trigger.
	MemoryPressureExport service.PressureExport
	CPUPressureExport    service.PressureExport
	IOPressureExport     service.PressureExport

	// ManagedOOM is managed-oom-*, systemd's ManagedOOM*=: slinit's
	// monitor kills the service's cgroup on memory pressure or swap use.
	ManagedOOM service.ManagedOOM

	// Credentials are file/inline secrets exposed to the service via a
	// fresh tmpfs at /run/credentials/<svc>/ pointed to by
	// $CREDENTIALS_DIRECTORY. load-credential = NAME:PATH copies from a
	// file; set-credential = NAME:VALUE writes the literal.
	Credentials []process.CredentialSource

	// systemd-style filesystem sandbox. Any non-zero value implies a
	// private mount namespace (CLONE_NEWNS) — the loader OR's the flag
	// into Cloneflags automatically. Applied child-side by slinit-runner.
	//
	// PrivateTmp: replace /tmp and /var/tmp with per-service tmpfs.
	// ProtectSystem: "" (off), "yes" (ro /usr,/boot,/efi),
	//   "full" (yes + /etc), "strict" (whole / ro except
	//   ReadWritePaths, the service's own directories, and
	//   /dev,/proc,/sys,/tmp,/var/tmp; /run is ro since 4.6.0).
	// ReadOnlyPaths/ReadWritePaths: explicit per-path overrides applied
	//   after ProtectSystem. Order matters: ReadWritePaths override
	//   ProtectSystem ro; ReadOnlyPaths add further ro on top.
	PrivateTmp     bool
	PrivateDevices bool // private-devices: a /dev without physical devices
	// DevicePolicy / DeviceAllow: the cgroup device filter (pkg/bpfdev).
	DevicePolicy string
	DeviceAllow  []string
	// IPAddressAllow / IPAddressDeny: the cgroup IP filter (pkg/bpfip),
	// one value per line.
	IPAddressAllow []string
	IPAddressDeny  []string
	// SocketBindAllow / SocketBindDeny: the cgroup bind filter
	// (pkg/bpfbind), one rule per line.
	SocketBindAllow []string
	SocketBindDeny  []string
	// RestrictNetworkInterfaces: the cgroup network interface filter, its
	// lines as written, and BindNetworkInterface: the interface the
	// service's sockets are bound to (pkg/bpfiface).
	RestrictNetworkInterfaces []string
	BindNetworkInterface      string

	ProtectSystem  string
	ReadOnlyPaths  []string
	ReadWritePaths []string

	// Sandbox expansion (#3b).
	//
	// ProtectHome: "" (off), "yes" (make /home,/root,/run/user
	//   inaccessible), "read-only" (ro remount), "tmpfs" (empty tmpfs
	//   over each).
	// InaccessiblePaths: absolute paths over-mounted with an empty,
	//   restrictively-permissioned tmpfs (or /dev/null for files).
	// ProtectProc: "" (off / default), "noaccess" | "invisible" |
	//   "ptraceable" — passed as hidepid= when remounting /proc.
	// ProcSubset: "" (off / "all"), "pid" — remount /proc with
	//   subset=pid so the service sees only PID directories.
	// BindPaths / BindReadOnlyPaths: entries "src" or "src:dst" (dst
	//   defaults to src). Repeatable with '+='.
	// TemporaryFileSystem: entries "path" or "path:options" — tmpfs
	//   mounted at path; the optional comma-separated options string
	//   is forwarded to mount(2) verbatim.
	ProtectHome          string
	InaccessiblePaths    []string
	NoExecPaths          []string // files there may not be executed (systemd NoExecPaths=)
	ExecPaths            []string // files there may be, below a no-exec path (systemd ExecPaths=)
	NetworkNamespacePath string   // join this network namespace (systemd NetworkNamespacePath=)
	IPCNamespacePath     string   // join this IPC namespace (systemd IPCNamespacePath=)
	ProtectProc          string
	ProcSubset           string
	BindPaths            []string
	BindReadOnlyPaths    []string
	TemporaryFileSystem  []string

	// systemd-style seccomp-bpf filter (#4). The parser validates and
	// expands @group tokens at load time; the runner compiles the
	// resolved list into BPF and installs it before exec. Setting any
	// of these auto-implies PR_SET_NO_NEW_PRIVS in the child so the
	// seccomp install succeeds without CAP_SYS_ADMIN.
	//
	// SystemCallFilter: raw items (names, @group, leading '~' on first
	//   entry to flip into deny mode). The parser preserves them as
	//   given so '+=' across multiple lines composes naturally.
	// SystemCallArchitectures: list of canonical arch names (native,
	//   x86-64, x86, arm64, arm, riscv64). Defaults to the running arch.
	// SystemCallErrorNumber: action for non-allowed syscalls. Empty
	//   means KILL; otherwise "log" / "trap" / errno name / number.
	// SystemCallLog: syscall names / @groups that always trigger
	//   SECCOMP_RET_LOG regardless of the main filter mode.
	SystemCallFilter        []string
	SystemCallArchitectures []string
	SystemCallErrorNumber   string
	SystemCallLog           []string
	// IOUringFilter: one entry per io-uring-filter assignment, kept
	// whole, since a leading '~' applies to its own assignment and an
	// empty assignment resets the list (seccomp.ParseIOUringFilter).
	IOUringFilter []string

	// systemd-style Restrict*/Protect* hardening cluster (#7 v1). Each
	// is a bool that expands at runner-side to a small fixed deny
	// syscall list and/or a mount op.
	ProtectKernelTunables bool
	ProtectKernelModules  bool
	ProtectKernelLogs     bool
	ProtectClock          bool
	ProtectControlGroups  bool
	ProtectHostname       bool
	LockPersonality       bool
	// Arg-checking hardening variants — shipped as Bucket A follow-on
	// to Tier B. Each maps to a per-directive BPF fragment in
	// pkg/seccomp/restrict_linux.go, installed by slinit-runner.
	RestrictRealtime        bool
	RestrictNamespaces      bool
	RestrictNamespacesAllow uint32 // CLONE_NEW* types still allowed; 0 = none
	RestrictSUIDSGID        bool
	RestrictFileSystems     bool
	RestrictAddressFamilies []string // AF_* tokens or numeric; empty when directive absent
	RestrictAFEnabled       bool     // distinguishes "unset" from "empty allow-list"
	MemoryDenyWriteExecute  bool

	// Bucket B — legacy-safe niches. See settings.go docstring for
	// grouping rationale.
	CoredumpFilter string // hex mask or "" when unset; empty string means "don't touch /proc/self/coredump_filter"
	TimerSlackNsec int64  // 0 = don't touch (kernel default is 50µs, so zero is not a meaningful setting anyway)
	MemoryKSM      bool
	RemoveIPC      bool
	IgnoreSIGPIPE  *bool  // nil = default (yes, matching systemd); pointer disambiguates unset from explicit no
	Personality    string // "" = leave; "x86-64" / "x86" / native arch names
	UtmpMode       string // "" (default init) | "init" | "login" | "user"

	// Bucket C — v261/262 catch-up.
	CpusetPartition          string // "" | "root" | "isolated" | "member"
	CacheDirectoryQuota      int64  // bytes; 0 = don't set a quota
	LogsDirectoryQuota       int64
	StateDirectoryQuota      int64
	CacheDirectoryAccounting bool
	LogsDirectoryAccounting  bool
	StateDirectoryAccounting bool
	TimeoutStopFailureMode   service.TimeoutFailureMode
	WatchdogSignal           syscall.Signal // 0 = default (SIGABRT)
	FinalKillSignal          syscall.Signal // 0 = default (SIGKILL)
	SurviveFinalKillSignal   bool
	RestartKillSignal        syscall.Signal
	KillMode                 service.KillMode

	// Bucket D — env + credential pipeline.
	// PassEnvironment filters which env vars from PID 1 are forwarded
	// to the child. Unset = forward everything (dinit compat); a set
	// list restricts to just those names. `+=` extends.
	PassEnvironment []string
	PassEnvSet      bool
	// InheritEnvironment filters only what the child inherits from
	// slinit's own process environment (systemd's PassEnvironment=):
	// environment, env-file and setenv variables are not touched. Unset
	// = inherit everything. `+=` extends.
	InheritEnvironment []string
	InheritEnvSet      bool
	// UnsetEnvironment names env vars to remove after all other env-
	// building has run. `+=` extends.
	UnsetEnvironment []string
	// ExecSearchPath overrides $PATH for the child. Empty = inherit.
	ExecSearchPath string
	// StandardInput* bake stdin content: -text is a literal string,
	// -data is base64-encoded bytes. Both feed the same runner stdin
	// pipe; the parser stashes the raw bytes.
	StandardInput    []byte
	StandardInputSet bool
	// StandardInputFile is launchd's StandardInPath: fd 0 reads from
	// this file. Mutually exclusive with the two above and with
	// consumer-of; the loader refuses the combinations.
	StandardInputFile string
	// OpenFile is a v261+ knob: pre-open a path and pass the fd to
	// the child via the same LISTEN_FDS/LISTEN_FDNAMES protocol used
	// for socket-listen. Format: PATH[:FDNAME[:OPTIONS]] where
	// OPTIONS is a comma-separated subset of {read-only, append,
	// truncate, graceful}. Repeatable via `+=`.
	OpenFiles []OpenFileSpec
	// ImportCredential globs credentials from $CREDENTIALS_DIRECTORY
	// (usually /etc/credstore/*). Adds each match as an available
	// credential name; complements load-credential/set-credential.
	ImportCredentials []string
	// NotifyAccess = main|all|exec|none. See service.NotifyAccess.
	NotifyAccess    service.NotifyAccess
	NotifyAccessSet bool
	// GuessMainPID enables cgroup-scan fallback for Type=bgprocess
	// services that don't provide a pid-file. Reads cgroup.procs and
	// picks the first non-init pid.
	GuessMainPID bool
	// RemainAfterExit keeps a process or bgprocess service started once
	// its process has ended without a failure.
	RemainAfterExit bool
	// SandboxHooks runs the hooks inside the service's sandbox.
	SandboxHooks bool

	// SELinux domain transition applied at runner side via
	// /proc/self/attr/exec (mirror of apparmor-switch's write path).
	SELinuxContext string
	// SMACK label applied at runner side via /proc/self/attr/current
	// (SMACK is not exec-transition, it changes the calling task's
	// label immediately, inherited by execve).
	SMACKProcessLabel string

	// bus-name / bus-scope / bus-policy — config-parity with
	// systemd D-Bus unit files. A bus-name without a
	// ready-check-command holds the start until the name has an
	// owner on the bus (DirLoader.setReadyCheck). bus-policy was
	// removed from systemd around v242 with kdbus; accepted-warned
	// so legacy unit-file copy-paste doesn't fail parsing.
	BusName      string
	BusPolicy    string // deprecated; accepted with warning
	BusNameScope string // system (default) | session

	// TTY cluster — console-service knobs. All except TTYPath are
	// no-ops unless TTYPath is set.
	TTYPath          string
	TTYColumns       uint16
	TTYRows          uint16
	TTYVHangup       bool
	TTYVTDisallocate bool
	TTYReset         bool

	// mainFile is the service file Parse / ParseWithArg read; curFile
	// the file whose lines are being applied (an @include'd fragment,
	// a conf.d overlay, a .override). A relative depends-on.d and
	// friends resolves against curFile's directory, like dinit.
	mainFile, curFile string

	// sources, when set, notes the files the description is read from.
	sources *sourceList

	// includes counts the @include files read, against maxIncludes.
	includes int

	// lineErrs, when set, collects the error of each bad line instead
	// of parsing stopping at the first (slinit-check, through
	// DirLoader.ReportAllParseErrors).
	lineErrs *[]error
}

// lineError is the error a bad line ends the parse with, or nil, the
// error collected, when every error is wanted.
func (desc *ServiceDescription) lineError(err error) error {
	if desc.lineErrs == nil {
		return err
	}
	*desc.lineErrs = append(*desc.lineErrs, err)
	return nil
}

// OpenFileSpec captures one open-file directive's parsed form.
type OpenFileSpec struct {
	Path    string
	FDName  string
	Options string // comma-separated flags, forwarded as-is to the runner
}

// NewServiceDescription creates a ServiceDescription with default values.
func NewServiceDescription(name string) *ServiceDescription {
	return &ServiceDescription{
		Name:       name,
		Type:       service.TypeProcess,
		TermSignal: syscall.SIGTERM,
		// The timing defaults live here, not only in the service
		// constructors, so the loader can apply every one of them
		// unconditionally: "absent" is then the default and an explicit
		// 0 is 0. A `> 0` guard in the loader could tell neither apart
		// from "unset", so `start-timeout = 0` never meant "wait
		// forever" as documented, and a reload that dropped a setting
		// kept the old value.
		StopTimeout:       service.DefaultStopTimeout,
		StartTimeout:      service.DefaultStartTimeout,
		RestartDelay:      service.DefaultRestartDelay,
		RestartInterval:   service.DefaultRestartInterval,
		RestartLimitCount: service.DefaultMaxRestarts,
		AutoRestart:       service.RestartNever,
		LogFilePerms:      0600,
		LogFileUID:        -1,
		LogFileGID:        -1,
		LogLevelMax:       -1,
		SyslogLevel:       -1,
		AlertLevel:        -1,
		ReadyNotifyFD:     -1,
		// Default sched-reset-on-fork=yes is intentional: an RT
		// service that fork()s a shell or build script must NOT pass
		// FIFO priority to that child, or a runaway child can starve
		// the scheduler. The user can override by setting
		// sched-reset-on-fork=no explicitly.
		SchedResetOnFork: true,
		// The exit status an exit action gives: the main process's.
		FailureActionExitStatus: -1,
		SuccessActionExitStatus: -1,
		RestartMaxConsecutive:   -1, // no limit
	}
}

// ParseError represents an error during service description parsing.
type ParseError struct {
	ServiceName string
	FileName    string
	Line        int
	Setting     string
	Message     string
}

func (e *ParseError) Error() string {
	if e.Line > 0 {
		if e.Setting != "" {
			return fmt.Sprintf("%s:%d: setting '%s': %s (service: %s)", e.FileName, e.Line, e.Setting, e.Message, e.ServiceName)
		}
		return fmt.Sprintf("%s:%d: %s (service: %s)", e.FileName, e.Line, e.Message, e.ServiceName)
	}
	return fmt.Sprintf("service '%s': %s", e.ServiceName, e.Message)
}

// Upper bounds on sizes that are allocated in full when the service
// starts: the log buffer's capacity and the shared logger's channel depth.
const (
	maxLogBufferSize         = 64 << 20
	maxSharedLoggerQueueSize = 1 << 20
)

// Parse reads a dinit-compatible service description file.
//
// Format:
//   - Lines starting with '#' are comments
//   - Empty lines are ignored
//   - Settings use "key = value" or "key: value" format
//   - Dependency settings use ':' operator
//   - Value settings use '=' operator
func Parse(r io.Reader, name string, fileName string) (*ServiceDescription, error) {
	desc := NewServiceDescription(name)
	desc.mainFile = fileName
	return parseImpl(r, name, fileName, desc, 0, nil)
}

// ParseWithArg parses a service description with a service argument ($1 substitution).
// Used for service templates where name@argument loads the base service
// file and substitutes $1/${1} with the argument value.
func ParseWithArg(r io.Reader, name string, fileName string, serviceArg string) (*ServiceDescription, error) {
	desc := NewServiceDescription(name)
	desc.mainFile = fileName
	return parseImpl(r, name, fileName, desc, 0, &serviceArg)
}

// ParseOverlay parses an overlay file and merges its settings into an existing
// ServiceDescription. Overlays reuse the full parser (including +=, @include,
// depends-on, and every known directive), so scalar settings in the overlay
// replace those from the main file, while += directives append.
//
// Typical use: ops-friendly overrides under /etc/slinit.conf.d/<service>
// that adjust env, arguments, or dependencies without touching the service
// file shipped by the distribution.
func ParseOverlay(r io.Reader, name string, fileName string, desc *ServiceDescription, serviceArg *string) error {
	if desc == nil {
		return fmt.Errorf("ParseOverlay: desc must not be nil")
	}
	_, err := parseImpl(r, name, fileName, desc, 0, serviceArg)
	return err
}

func parseImpl(r io.Reader, name string, fileName string, desc *ServiceDescription, depth int, serviceArg *string) (*ServiceDescription, error) {
	if depth > maxIncludeDepth {
		return nil, &ParseError{
			ServiceName: name,
			FileName:    fileName,
			Message:     fmt.Sprintf("include nesting depth exceeds %d", maxIncludeDepth),
		}
	}

	prevFile := desc.curFile
	desc.curFile = fileName
	defer func() { desc.curFile = prevFile }()

	scanner := bufio.NewScanner(r)
	lineNum := 0

	for scanner.Scan() {
		lineNum++
		line := scanner.Text()

		// Skip empty lines and comments
		// Fast-path: most config lines have no leading whitespace
		trimmed := line
		if len(line) == 0 {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			trimmed = strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
		}
		if trimmed[0] == '#' {
			continue
		}

		// Handle @include and @include-opt directives
		if strings.HasPrefix(trimmed, "@") {
			if err := handleInclude(trimmed, name, fileName, lineNum, desc, depth, serviceArg); err != nil {
				if err = desc.lineError(err); err != nil {
					return nil, err
				}
			}
			continue
		}

		// Handle "keyword -docker -lxc ..." (no operator required, OpenRC compat)
		// Only match the bare form (no '=' or ':' present), otherwise let
		// parseLine handle "keyword = ..." via the normal applySetting path.
		if strings.HasPrefix(trimmed, "keyword ") &&
			!strings.ContainsAny(trimmed, "=:") {
			for _, kw := range strings.Fields(trimmed[8:]) {
				desc.Keywords = append(desc.Keywords, kw)
			}
			continue
		}

		// Handle upstart-style "script ... end script" inline shell.
		// A bare `script` line opens a block; following lines are taken
		// verbatim until a bare `end script` line, then wrapped as
		// `/bin/sh -c <body>`. It is pure sugar over the `command`
		// setting, so the body undergoes the same load-time env/$1
		// substitution and the two are mutually exclusive.
		if trimmed == "script" {
			if len(desc.Command) > 0 || desc.ScriptBlock {
				return nil, &ParseError{
					ServiceName: name,
					FileName:    fileName,
					Line:        lineNum,
					Message:     "script block conflicts with command",
				}
			}
			var body []string
			closed := false
			for scanner.Scan() {
				lineNum++
				bl := scanner.Text()
				if strings.TrimSpace(bl) == "end script" {
					closed = true
					break
				}
				body = append(body, bl)
			}
			if !closed {
				return nil, &ParseError{
					ServiceName: name,
					FileName:    fileName,
					Line:        lineNum,
					Message:     "unterminated script block (missing 'end script')",
				}
			}
			script := expandEnvVarsForCommand(strings.Join(body, "\n"), serviceArg)
			desc.Command = []string{"/bin/sh", "-c", script}
			desc.ScriptBlock = true
			continue
		}

		// Parse setting
		setting, value, op, err := parseLine(trimmed)
		if err != nil {
			if err := desc.lineError(&ParseError{
				ServiceName: name,
				FileName:    fileName,
				Line:        lineNum,
				Message:     err.Error(),
			}); err != nil {
				return nil, err
			}
			continue
		}

		if !IsKnownSetting(setting) {
			if err := desc.lineError(&ParseError{
				ServiceName: name,
				FileName:    fileName,
				Line:        lineNum,
				Setting:     setting,
				Message:     "unknown setting",
			}); err != nil {
				return nil, err
			}
			continue
		}

		op = AssignOperator(setting, op)
		if !ValidOperator(setting, op) {
			expectedOp := "="
			if KnownSettings[setting]&OpColon != 0 {
				expectedOp = ":"
			}
			if err := desc.lineError(&ParseError{
				ServiceName: name,
				FileName:    fileName,
				Line:        lineNum,
				Setting:     setting,
				Message:     fmt.Sprintf("invalid operator, expected '%s'", expectedOp),
			}); err != nil {
				return nil, err
			}
			continue
		}

		if err := applySetting(desc, setting, value, op, serviceArg); err != nil {
			if err := desc.lineError(&ParseError{
				ServiceName: name,
				FileName:    fileName,
				Line:        lineNum,
				Setting:     setting,
				Message:     err.Error(),
			}); err != nil {
				return nil, err
			}
		}
	}

	if err := scanner.Err(); err != nil {
		// Reported like any other error in the file, with its name and
		// the line it stopped at: "bufio.Scanner: token too long" alone
		// did not say which of the service directories held the file,
		// nor where in it the problem was.
		msg := err.Error()
		if errors.Is(err, bufio.ErrTooLong) {
			msg = fmt.Sprintf("line too long (over %d bytes)", bufio.MaxScanTokenSize)
		}
		return nil, &ParseError{
			ServiceName: name,
			FileName:    fileName,
			Line:        lineNum + 1,
			Message:     msg,
		}
	}

	resolveLogDestinations(desc)

	return desc, nil
}

// dirDepPath resolves a relative depends-on.d / depends-ms.d /
// waits-for.d / prepared-by.d against the directory of the file the
// setting came from, as dinit does. A setting in the main service file
// stays as written — the loader and enable resolve it against that
// file's directory, as before. One from another file (@include
// fragment, conf.d overlay, .override) used to be resolved against the
// main file's directory too, so its directory was silently not read.
func (desc *ServiceDescription) dirDepPath(dir string) string {
	if dir == "" || filepath.IsAbs(dir) || desc.curFile == "" || desc.curFile == desc.mainFile {
		return dir
	}
	p := filepath.Join(filepath.Dir(desc.curFile), dir)
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return p
}

// resolveLogDestinations settles what happens when a service names both
// a logfile and an output-logger.
//
// `logfile` and `output-logger` each used to claim log-type only while
// it was still unset, so whichever appeared FIRST in the file won and
// the other was parsed, stored and then silently never used. The same
// two directives in the other order produced the opposite destination.
// Nothing reported the discarded one.
//
// Both are now honoured: log-type becomes `file`, which is the pipeline
// that can carry a second destination (the rotator already feeds the
// UDP forwarder the same way), and setupLogging attaches the logger
// command to it as a sink. An explicit `log-type` is left alone — an
// operator who wrote `log-type = command` next to a stale logfile line
// meant the command.
func resolveLogDestinations(desc *ServiceDescription) {
	if desc.logTypeExplicit {
		return
	}
	if desc.LogFile != "" && len(desc.OutputLogger) > 0 {
		desc.LogType = service.LogToFile
	}
}

// handleInclude processes @include and @include-opt directives.
func handleInclude(line, name, fileName string, lineNum int, desc *ServiceDescription, depth int, serviceArg *string) error {
	var optional bool
	var incPath string

	switch {
	case strings.HasPrefix(line, "@meta "), line == "@meta":
		// @meta directives: most are metadata for external tools; some are
		// meaningful to the daemon (e.g. enable-via).
		if strings.HasPrefix(line, "@meta enable-via ") {
			desc.EnableVia = strings.TrimSpace(line[len("@meta enable-via "):])
		}
		return nil
	case strings.HasPrefix(line, "@include-opt "):
		optional = true
		incPath = strings.TrimSpace(line[len("@include-opt "):])
	case strings.HasPrefix(line, "@include "):
		incPath = strings.TrimSpace(line[len("@include "):])
	default:
		return &ParseError{
			ServiceName: name,
			FileName:    fileName,
			Line:        lineNum,
			Message:     fmt.Sprintf("unknown directive: %s", line),
		}
	}

	if incPath == "" {
		return &ParseError{
			ServiceName: name,
			FileName:    fileName,
			Line:        lineNum,
			Message:     "include path is empty",
		}
	}

	// Perform environment variable substitution on the path
	incPath = os.ExpandEnv(incPath)

	// Resolve relative paths against the directory of the current file
	if !filepath.IsAbs(incPath) {
		dir := filepath.Dir(fileName)
		incPath = filepath.Join(dir, incPath)
	}

	desc.includes++
	if desc.includes > maxIncludes {
		return &ParseError{
			ServiceName: name,
			FileName:    fileName,
			Line:        lineNum,
			Message:     fmt.Sprintf("more than %d includes", maxIncludes),
		}
	}

	desc.sources.file(incPath)
	f, err := openConfigFile(incPath)
	if err != nil {
		if optional && os.IsNotExist(err) {
			return nil
		}
		return &ParseError{
			ServiceName: name,
			FileName:    fileName,
			Line:        lineNum,
			Message:     fmt.Sprintf("cannot open include %q: %v", incPath, err),
		}
	}
	defer f.Close()

	_, err = parseImpl(f, name, incPath, desc, depth+1, serviceArg)
	return err
}

// parseLine splits a config line into setting, value, and operator.
func parseLine(line string) (setting string, value string, op OperatorType, err error) {
	// Find = and : positions in a single scan approach
	eqIdx := strings.IndexByte(line, '=')
	colonIdx := strings.IndexByte(line, ':')

	// Check for += (eqIdx > 0 and previous char is '+')
	if eqIdx > 0 && line[eqIdx-1] == '+' {
		setting = strings.TrimSpace(line[:eqIdx-1])
		value = strings.TrimSpace(line[eqIdx+1:])
		op = OpPlusEqual
		return
	}

	if colonIdx >= 0 && (eqIdx < 0 || colonIdx < eqIdx) {
		// Colon comes first
		setting = strings.TrimSpace(line[:colonIdx])
		value = strings.TrimSpace(line[colonIdx+1:])
		op = OpColon
		return
	}

	if eqIdx >= 0 {
		setting = strings.TrimSpace(line[:eqIdx])
		value = strings.TrimSpace(line[eqIdx+1:])
		op = OpEquals
		return
	}

	err = fmt.Errorf("missing operator ('=' or ':')")
	return
}

// parseServiceDirNames splits a space-separated list of relative
// directory names for the *-directory settings, expanding $1/$VAR and
// rejecting absolute paths or '.'/'..' components (the loader prefixes
// a trusted base; a name must not escape it).
func parseServiceDirNames(setting, value string, serviceArg *string) ([]string, error) {
	var out []string
	for _, raw := range strings.Fields(value) {
		n := expandEnvVars(raw, serviceArg)
		if n == "" {
			continue
		}
		if strings.HasPrefix(n, "/") {
			return nil, fmt.Errorf("%s: name must be relative: %q", setting, n)
		}
		for _, comp := range strings.Split(n, "/") {
			if comp == "." || comp == ".." {
				return nil, fmt.Errorf("%s: '.'/'..' not allowed: %q", setting, n)
			}
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no directory name given", setting)
	}
	return out, nil
}

// parseSandboxPaths splits a space-separated list of absolute paths for
// the sandbox path settings (read-only-paths, read-write-paths and
// peers), expanding $1/$VAR. Each path must be absolute and free of '.'
// or '..' components — the runner applies them as bind mounts in the
// service's private mount namespace, so escapes via traversal must be
// rejected at parse time.
func parseSandboxPaths(setting, value string, serviceArg *string) ([]string, error) {
	var out []string
	for _, raw := range strings.Fields(value) {
		p := expandEnvVars(raw, serviceArg)
		if p == "" {
			continue
		}
		// "-": skipped when the service starts if it is not there.
		dash := ""
		if setting != "inaccessible-paths" && strings.HasPrefix(p, "-") {
			dash, p = "-", p[1:]
		}
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("%s: path must be absolute: %q", setting, p)
		}
		// Refuse '..' on the raw path: filepath.Clean would collapse
		// "/etc/../root" → "/root" before we could reject the escape
		// attempt, silently widening the sandbox.
		for _, comp := range strings.Split(p, "/") {
			if comp == ".." {
				return nil, fmt.Errorf("%s: '..' not allowed: %q", setting, p)
			}
		}
		out = append(out, dash+filepath.Clean(p))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no path given", setting)
	}
	return out, nil
}

// parseBindEntries splits a space-separated list of bind-mount entries
// of the form "src" or "src:dst" (where dst defaults to src), with "-"
// before an entry that is skipped when src does not exist. Both sides
// must be absolute and free of '..'. The runner consumes the joined
// "src:dst" form directly, so this helper normalises every entry into
// that shape.
func parseBindEntries(setting, value string, serviceArg *string) ([]string, error) {
	var out []string
	for _, raw := range strings.Fields(value) {
		entry := expandEnvVars(raw, serviceArg)
		if entry == "" {
			continue
		}
		entry, optional := strings.CutPrefix(entry, "-")
		src, dst, hasDst := strings.Cut(entry, ":")
		if !hasDst {
			dst = src
		}
		for _, p := range []string{src, dst} {
			if !filepath.IsAbs(p) {
				return nil, fmt.Errorf("%s: path must be absolute: %q", setting, entry)
			}
			for _, comp := range strings.Split(p, "/") {
				if comp == ".." {
					return nil, fmt.Errorf("%s: '..' not allowed: %q", setting, entry)
				}
			}
		}
		if filepath.Clean(dst) == "/" {
			return nil, fmt.Errorf("%s: %q: %s", setting, entry, mountOnRootRefused)
		}
		e := filepath.Clean(src) + ":" + filepath.Clean(dst)
		if optional {
			e = "-" + e
		}
		out = append(out, e)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no entry given", setting)
	}
	return out, nil
}

// parseTmpfsEntries splits a space-separated list of "path" or
// "path:options" entries. options is forwarded verbatim to mount(2) so
// no parsing or validation happens here beyond rejecting an absent path.
func parseTmpfsEntries(setting, value string, serviceArg *string) ([]string, error) {
	var out []string
	for _, raw := range strings.Fields(value) {
		entry := expandEnvVars(raw, serviceArg)
		if entry == "" {
			continue
		}
		path, _, _ := strings.Cut(entry, ":")
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("%s: path must be absolute: %q", setting, entry)
		}
		for _, comp := range strings.Split(path, "/") {
			if comp == ".." {
				return nil, fmt.Errorf("%s: '..' not allowed: %q", setting, entry)
			}
		}
		if filepath.Clean(path) == "/" {
			return nil, fmt.Errorf("%s: %q: %s", setting, entry, mountOnRootRefused)
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no entry given", setting)
	}
	return out, nil
}

// mountOnRootRefused is why a bind destination or a temporary-filesystem
// of "/" does not load. slinit-runner mounts in place, without a pivot
// into a root built aside: a mount on "/" is passed under by every
// absolute path and reached through ".." (cmd/slinit-runner,
// errRootTarget), which under protect-system = strict left a writable
// copy of the root at "/..". systemd's TemporaryFileSystem=/ with
// BindReadOnlyPaths= for what the service needs has no equivalent yet.
const mountOnRootRefused = "a mount on the root directory is not supported " +
	"(it would not replace the service's root; chroot gives a service another root)"

// validateSeccompItems checks that every system-call-filter /
// system-call-log entry is one of: a syscall name (of any architecture
// slinit has a table for), a recognised @group, or — only as the very first item across the
// merged list — the '~' deny-mode prefix. A system-call-filter entry may
// have an action of its own (uname:EPERM). Errors here surface at parse
// time so a typo can never produce a silently-empty filter at boot.
func validateSeccompItems(setting string, items []string) error {
	for i, it := range items {
		it = strings.TrimSpace(it)
		if it == "" {
			continue
		}
		if strings.HasPrefix(it, "~") {
			if i != 0 {
				return fmt.Errorf("%s: '~' prefix only allowed on the first item, got %q", setting, it)
			}
			it = strings.TrimPrefix(it, "~")
			if it == "" {
				continue
			}
		}
		if setting == "system-call-filter" {
			name, _, _, err := seccomp.SplitItemAction(it)
			if err != nil {
				return fmt.Errorf("%s: %w", setting, err)
			}
			it = name
		}
		if strings.HasPrefix(it, "@") {
			if _, ok := seccomp.ExpandGroup(it); !ok {
				return fmt.Errorf("%s: unknown group %q", setting, it)
			}
			continue
		}
		if !seccomp.KnownSyscall(it) {
			return fmt.Errorf("%s: unknown syscall %q", setting, it)
		}
	}
	return nil
}

// parsePredicate decodes a setting named "condition-XXX" or "assert-XXX"
// into a service.Predicate. Returns (predicate, true, nil) on a match,
// (zero, false, nil) when the setting does not start with one of the
// recognised prefixes, and (zero, true, err) on a malformed value.
//
// The "!" prefix on the value flips Negate; whitespace around it is
// stripped. Environment substitution applies to the parameter so a
// description can reference $1 or ${VAR}.
func parsePredicate(setting, value string, serviceArg *string) (service.Predicate, bool, error) {
	// systemd's ExecCondition= is spelled `exec-condition = <shell cmd>`
	// in slinit. It sits outside the Condition* family (the value is a
	// full command line, no leading-! negation), so short-circuit here
	// and synthesise the predicate directly.
	if setting == "exec-condition" || setting == "assert-exec-condition" {
		// systemd's "+": run as root, not as the run-as user.
		v, priv, err := cutPrivilegedPrefix(setting, value)
		if err != nil {
			return service.Predicate{}, true, err
		}
		return service.Predicate{
			Kind:       service.PredExecCondition,
			Param:      expandEnvVars(v, serviceArg),
			IsAssert:   setting == "assert-exec-condition",
			Privileged: priv,
		}, true, nil
	}
	var (
		name     string
		isAssert bool
	)
	switch {
	case strings.HasPrefix(setting, "condition-"):
		name = setting[len("condition-"):]
	case strings.HasPrefix(setting, "assert-"):
		name = setting[len("assert-"):]
		isAssert = true
	default:
		return service.Predicate{}, false, nil
	}

	kind, ok := service.PredicateKindByName(name)
	if !ok {
		return service.Predicate{}, false, nil
	}

	// "|" first, then "!", as systemd reads them: a triggering check,
	// of which at least one must hold (see combinePredicates).
	v := expandEnvVars(value, serviceArg)
	trigger := strings.HasPrefix(v, "|")
	if trigger {
		v = v[1:]
	}
	param, negate := splitPredicateNegation(v)
	return service.Predicate{
		Kind:     kind,
		Param:    param,
		Negate:   negate,
		IsAssert: isAssert,
		Trigger:  trigger,
	}, true, nil
}

// splitNameValue parses a "NAME:VALUE" form used by load-credential
// and set-credential. Returns (name, value, true) on success and
// (empty, empty, false) when the colon is missing or the name is
// empty. Whitespace around the colon is trimmed; the value is taken
// verbatim from the first non-space character (so trailing whitespace
// in literals is preserved).
func splitNameValue(s string) (string, string, bool) {
	i := strings.IndexByte(s, ':')
	if i < 0 {
		return "", "", false
	}
	name := strings.TrimSpace(s[:i])
	if name == "" {
		return "", "", false
	}
	rest := s[i+1:]
	// Trim only leading whitespace; trailing whitespace may be part
	// of a credential literal the operator deliberately included.
	rest = strings.TrimLeft(rest, " \t")
	return name, rest, true
}

// splitPredicateNegation strips a single leading "!" from a predicate
// value. Whitespace around the bang and the value is trimmed so users
// can write either "! kvm" or "!kvm".
func splitPredicateNegation(value string) (string, bool) {
	v := strings.TrimSpace(value)
	if strings.HasPrefix(v, "!") {
		return strings.TrimSpace(v[1:]), true
	}
	return v, false
}

// parseDirMode parses an octal directory mode (0000..7777) for the
// *-directory-mode settings.
func parseDirMode(setting, value string) (*uint32, error) {
	m, err := strconv.ParseUint(value, 8, 32)
	if err != nil || m > 0o7777 {
		return nil, fmt.Errorf("invalid %s: %s (expected octal 0000..7777)", setting, value)
	}
	u := uint32(m)
	return &u, nil
}

// applySetting applies a parsed setting to the service description.
// OnDeprecatedDirective is called once per use of a deprecated
// directive in a service file. It is how STABILITY.md's deprecation
// rule — "using it produces a warning from slinit-check and in the
// daemon log" — actually reaches an operator.
//
// A hook rather than a logger on the parser, because the two consumers
// want different destinations: cmd/slinit writes to the daemon log at
// warning level, slinit-check to its own WARNING channel on stderr.
// nil (the default) is silent, which is what tests and library callers
// want.
//
// It fires at parse time, so a service that is never started still
// warns on `slinit-check` — the point being to hear about a removal
// before it happens rather than at it.
var OnDeprecatedDirective func(service, directive, since, replacedBy string)

// OnIgnoredSetting is called when a setting's value cannot be used and
// the setting is left out instead of failing the load: the cases where
// refusing would break a description that loaded before. Wired like
// OnDeprecatedDirective (daemon log, slinit-check's WARNING channel);
// nil is silent.
var OnIgnoredSetting func(service, setting, value, reason string)

// OnServiceWarning is called for a description that loads and that
// will not do what it seems to say. Wired like OnIgnoredSetting (daemon
// log, slinit-check's WARNING channel); nil is silent.
var OnServiceWarning func(service, message string)

// deprecationLookup is features.Deprecation, indirected so a test can
// supply a deprecated directive. Nothing in the shipped table is
// deprecated yet, so without this the wiring below would have no way
// to be exercised.
var deprecationLookup = features.Deprecation

func applySetting(desc *ServiceDescription, setting, value string, op OperatorType, serviceArg *string) error {
	if OnDeprecatedDirective != nil {
		if since, replacedBy, ok := deprecationLookup(setting); ok {
			OnDeprecatedDirective(desc.Name, setting, since, replacedBy)
		}
	}
	switch setting {
	case "type":
		return applyType(desc, value)
	case "description":
		desc.Description = value
	case "author":
		desc.Author = value
	case "version":
		desc.Version = value
	case "usage":
		desc.Usage = value
	case "command":
		if desc.ScriptBlock {
			return fmt.Errorf("command conflicts with script block")
		}
		if op == OpPlusEqual {
			desc.Command = append(desc.Command, splitCommand(expandEnvVarsForCommand(value, serviceArg))...)
		} else {
			desc.Command = splitCommand(expandEnvVarsForCommand(value, serviceArg))
		}
	case "command-argv0":
		desc.Argv0 = expandEnvVars(value, serviceArg)
	case "stop-command":
		return setPrivilegedCommand(&desc.StopCommand, &desc.Privileged.Stop, setting, value, op, serviceArg)
	case "reload-command":
		return setPrivilegedCommand(&desc.ReloadCommand, &desc.Privileged.Reload, setting, value, op, serviceArg)
	case "reload-post-command":
		return setPrivilegedCommand(&desc.ReloadPostCommand, &desc.Privileged.ReloadPost, setting, value, op, serviceArg)
	case "finish-command":
		return setPrivilegedCommand(&desc.FinishCommand, &desc.Privileged.Finish, setting, value, op, serviceArg)
	case "pre-start-command":
		return setPrivilegedCommand(&desc.PreStartCommand, &desc.Privileged.PreStart, setting, value, op, serviceArg)
	case "post-start-command":
		return setPrivilegedCommand(&desc.PostStartCommand, &desc.Privileged.PostStart, setting, value, op, serviceArg)
	case "ready-check-command":
		if op == OpPlusEqual {
			desc.ReadyCheckCommand = append(desc.ReadyCheckCommand, splitCommand(expandEnvVarsForCommand(value, serviceArg))...)
		} else {
			desc.ReadyCheckCommand = splitCommand(expandEnvVarsForCommand(value, serviceArg))
		}
	case "ready-check-interval":
		d, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("invalid ready-check-interval: %w", err)
		}
		desc.ReadyCheckInterval = d
	case "working-dir":
		desc.WorkingDir = expandEnvVars(value, serviceArg)
	case "env-file":
		// = replaces the list, as it always did when there was one file;
		// += adds one file after the ones named so far.
		// An empty value names no file: "=" clears the list, as it
		// cleared the one file before 4.15.0, and "+=" adds nothing.
		file := expandEnvVars(value, serviceArg)
		switch {
		case op == OpPlusEqual && file != "":
			desc.EnvFiles = append(desc.EnvFiles, file)
		case op == OpPlusEqual:
		case file == "":
			desc.EnvFiles = nil
		default:
			desc.EnvFiles = []string{file}
		}
	case "env-file-format":
		switch value {
		case "plain":
			desc.EnvFileSystemd = false
		case "systemd":
			desc.EnvFileSystemd = true
		default:
			return fmt.Errorf("invalid env-file-format %q: expected plain or systemd", value)
		}
	case "env-dir":
		desc.EnvDir = expandEnvVars(value, serviceArg)
	case "env-generator":
		desc.EnvGenerator = expandEnvVars(value, serviceArg)
	case "pre-stop-hook":
		return setPrivilegedCommand(&desc.PreStopHook, &desc.Privileged.PreStop, setting, value, op, serviceArg)
	case "chroot":
		desc.Chroot = expandEnvVars(value, serviceArg)
	case "mount-api-vfs":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("mount-api-vfs: %w", err)
		}
		desc.MountAPIVFS = b
	case "lock-file":
		desc.LockFile = expandEnvVars(value, serviceArg)
	case "new-session":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.NewSession = b
	case "debug":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.Debug = b
	case "namespace-pid":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.NamespacePID = b
	case "private-pids":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("private-pids: %w", err)
		}
		desc.PrivatePIDs = b
	case "private-users":
		mode, err := parsePrivateUsers(value)
		if err != nil {
			return fmt.Errorf("private-users: %w", err)
		}
		desc.PrivateUsers = mode
	case "namespace-mount":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.NamespaceMount, desc.NamespaceMountOff = b, !b
	case "namespace-net":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.NamespaceNet = b
	case "namespace-uts":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.NamespaceUTS = b
	case "namespace-ipc":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.NamespaceIPC = b
	case "namespace-user":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.NamespaceUser = b
	case "namespace-cgroup":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.NamespaceCgroup = b
	case "namespace-uid-map":
		m, err := ParseIDMapping(value)
		if err != nil {
			return err
		}
		if op == OpPlusEqual {
			desc.NamespaceUidMap = append(desc.NamespaceUidMap, m)
		} else {
			desc.NamespaceUidMap = []IDMapping{m}
		}
	case "namespace-gid-map":
		m, err := ParseIDMapping(value)
		if err != nil {
			return err
		}
		if op == OpPlusEqual {
			desc.NamespaceGidMap = append(desc.NamespaceGidMap, m)
		} else {
			desc.NamespaceGidMap = []IDMapping{m}
		}
	case "close-stdin":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.CloseStdin = b
	case "close-stdout":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.CloseStdout = b
	case "close-stderr":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.CloseStderr = b

	// Virtual TTY
	case "vtty":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.VTTYEnabled = b
	case "vtty-scrollback":
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid vtty-scrollback: %s", value)
		}
		desc.VTTYScrollback = n

	// Cron-like periodic tasks
	case "cron-command":
		if op == OpPlusEqual {
			desc.CronCommand = append(desc.CronCommand, splitCommand(expandEnvVarsForCommand(value, serviceArg))...)
		} else {
			desc.CronCommand = splitCommand(expandEnvVarsForCommand(value, serviceArg))
		}
	case "cron-interval", "cron-on-unit-active":
		// cron-on-unit-active is a systemd-portability alias: matches
		// systemd's OnUnitActiveSec= (fire delay from previous fire).
		// Semantically identical to cron-interval in slinit's model.
		d, err := time.ParseDuration(value)
		if err != nil {
			// Try as plain seconds
			secs, err2 := strconv.ParseFloat(value, 64)
			if err2 != nil {
				return fmt.Errorf("invalid %s: %w", setting, err)
			}
			if d, err2 = secondsToDuration(secs); err2 != nil {
				return fmt.Errorf("invalid duration %q: %w", value, err2)
			}
		}
		desc.CronInterval = d
	case "cron-delay", "cron-on-active":
		// cron-on-active is a systemd-portability alias: matches
		// systemd's OnActiveSec= (fire delay from parent-svc STARTED).
		// Semantically identical to cron-delay in slinit's model.
		d, err := time.ParseDuration(value)
		if err != nil {
			secs, err2 := strconv.ParseFloat(value, 64)
			if err2 != nil {
				return fmt.Errorf("invalid %s: %w", setting, err)
			}
			if d, err2 = secondsToDuration(secs); err2 != nil {
				return fmt.Errorf("invalid duration %q: %w", value, err2)
			}
		}
		desc.CronDelay = d
	case "cron-on-error":
		switch value {
		case "continue", "stop":
			desc.CronOnError = value
		default:
			return fmt.Errorf("invalid cron-on-error: %q (must be 'continue' or 'stop')", value)
		}
	case "cron-calendar":
		spec, err := service.ParseCalendar(value)
		if err != nil {
			return fmt.Errorf("cron-calendar: %w", err)
		}
		desc.CronCalendar = spec
	case "cron-randomized-delay":
		d, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("cron-randomized-delay: %w", err)
		}
		if d < 0 {
			return fmt.Errorf("cron-randomized-delay must be >= 0")
		}
		desc.CronRandomizedDelay = d
	case "cron-fixed-random-delay":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.CronFixedRandomDelay = b
	case "cron-persistent":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.CronPersistent = b
	case "cron-accuracy-sec":
		d, err := time.ParseDuration(value)
		if err != nil {
			secs, err2 := strconv.ParseFloat(value, 64)
			if err2 != nil {
				return fmt.Errorf("invalid cron-accuracy-sec: %w", err)
			}
			if d, err2 = secondsToDuration(secs); err2 != nil {
				return fmt.Errorf("invalid duration %q: %w", value, err2)
			}
		}
		if d < 0 {
			return fmt.Errorf("cron-accuracy-sec must be >= 0")
		}
		desc.CronAccuracy = d

	// Continuous health checking
	case "healthcheck-command":
		if op == OpPlusEqual {
			desc.HealthCheckCommand = append(desc.HealthCheckCommand, splitCommand(expandEnvVarsForCommand(value, serviceArg))...)
		} else {
			desc.HealthCheckCommand = splitCommand(expandEnvVarsForCommand(value, serviceArg))
		}
	case "healthcheck-interval":
		d, err := time.ParseDuration(value)
		if err != nil {
			secs, err2 := strconv.ParseFloat(value, 64)
			if err2 != nil {
				return fmt.Errorf("invalid healthcheck-interval: %w", err)
			}
			if d, err2 = secondsToDuration(secs); err2 != nil {
				return fmt.Errorf("invalid duration %q: %w", value, err2)
			}
		}
		desc.HealthCheckInterval = d
	case "healthcheck-delay":
		d, err := time.ParseDuration(value)
		if err != nil {
			secs, err2 := strconv.ParseFloat(value, 64)
			if err2 != nil {
				return fmt.Errorf("invalid healthcheck-delay: %w", err)
			}
			if d, err2 = secondsToDuration(secs); err2 != nil {
				return fmt.Errorf("invalid duration %q: %w", value, err2)
			}
		}
		desc.HealthCheckDelay = d
	case "healthcheck-max-failures":
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid healthcheck-max-failures: %s (must be >= 0)", value)
		}
		desc.HealthCheckMaxFail = n
	case "unhealthy-command":
		if op == OpPlusEqual {
			desc.UnhealthyCommand = append(desc.UnhealthyCommand, splitCommand(expandEnvVarsForCommand(value, serviceArg))...)
		} else {
			desc.UnhealthyCommand = splitCommand(expandEnvVarsForCommand(value, serviceArg))
		}

	// Dependencies
	case "depends-on":
		depName := expandEnvVars(value, serviceArg)
		if err := ValidateServiceName(depName); err != nil {
			return fmt.Errorf("invalid dependency name: %w", err)
		}
		desc.DependsOn = append(desc.DependsOn, depName)
	case "depends-ms":
		depName := expandEnvVars(value, serviceArg)
		if err := ValidateServiceName(depName); err != nil {
			return fmt.Errorf("invalid dependency name: %w", err)
		}
		desc.DependsMS = append(desc.DependsMS, depName)
	case "waits-for":
		depName := expandEnvVars(value, serviceArg)
		if err := ValidateServiceName(depName); err != nil {
			return fmt.Errorf("invalid dependency name: %w", err)
		}
		desc.WaitsFor = append(desc.WaitsFor, depName)
	case "wants":
		depName := expandEnvVars(value, serviceArg)
		if err := ValidateServiceName(depName); err != nil {
			return fmt.Errorf("invalid dependency name: %w", err)
		}
		desc.Wants = append(desc.Wants, depName)
	case "prepared-by":
		depName := expandEnvVars(value, serviceArg)
		if err := ValidateServiceName(depName); err != nil {
			return fmt.Errorf("invalid dependency name: %w", err)
		}
		desc.PreparedBy = append(desc.PreparedBy, depName)
	case "bundle-of":
		// Permissive parse: allow comma-, space- or repeated-directive
		// forms so users can pick the one that reads best. Each name
		// still runs through the normal validator + env-substitution.
		for _, raw := range strings.FieldsFunc(value, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t'
		}) {
			name := expandEnvVars(raw, serviceArg)
			if err := ValidateServiceName(name); err != nil {
				return fmt.Errorf("invalid bundle member name: %w", err)
			}
			desc.BundleMembers = append(desc.BundleMembers, name)
		}
	case "before":
		depName := expandEnvVars(value, serviceArg)
		if err := ValidateServiceName(depName); err != nil {
			return fmt.Errorf("invalid dependency name: %w", err)
		}
		desc.Before = append(desc.Before, depName)
	case "after":
		depName := expandEnvVars(value, serviceArg)
		if err := ValidateServiceName(depName); err != nil {
			return fmt.Errorf("invalid dependency name: %w", err)
		}
		desc.After = append(desc.After, depName)
	case "part-of", "conflicts", "on-failure", "on-success", "upholds", "propagates-reload-to", "reload-propagated-from",
		"propagates-stop-to", "stop-propagated-from":
		name := expandEnvVars(value, serviceArg)
		if err := ValidateServiceName(name); err != nil {
			return fmt.Errorf("invalid %s name: %w", setting, err)
		}
		list := map[string]*[]string{"part-of": &desc.PartOf, "conflicts": &desc.Conflicts,
			"on-failure": &desc.OnFailure, "on-success": &desc.OnSuccess, "upholds": &desc.Upholds,
			"propagates-reload-to": &desc.PropagatesReloadTo, "reload-propagated-from": &desc.ReloadPropagatedFrom,
			"propagates-stop-to": &desc.PropagatesStopTo, "stop-propagated-from": &desc.StopPropagatedFrom}[setting]
		if !slices.Contains(*list, name) {
			*list = append(*list, name)
		}
	case "depends-on.d":
		desc.DependsOnD = append(desc.DependsOnD, desc.dirDepPath(expandEnvVars(value, serviceArg)))
	case "depends-ms.d":
		desc.DependsMSD = append(desc.DependsMSD, desc.dirDepPath(expandEnvVars(value, serviceArg)))
	case "waits-for.d":
		desc.WaitsForD = append(desc.WaitsForD, desc.dirDepPath(expandEnvVars(value, serviceArg)))
	case "prepared-by.d":
		desc.PreparedByD = append(desc.PreparedByD, desc.dirDepPath(expandEnvVars(value, serviceArg)))

	// Pre-start fail-fast path checks (OpenRC-inspired)
	case "required-files":
		// Accept both one-per-line and space-separated on a single line,
		// matching OpenRC's shell-array semantics.
		for _, p := range strings.Fields(expandEnvVars(value, serviceArg)) {
			desc.RequiredFiles = append(desc.RequiredFiles, p)
		}
	case "required-dirs":
		for _, p := range strings.Fields(expandEnvVars(value, serviceArg)) {
			desc.RequiredDirs = append(desc.RequiredDirs, p)
		}

	// systemd-style failure-action / success-action (appliance basics).
	case "failure-action":
		act, err := service.ParseSystemAction(strings.TrimSpace(value))
		if err != nil {
			return err
		}
		desc.FailureAction = act
	case "success-action":
		act, err := service.ParseSystemAction(strings.TrimSpace(value))
		if err != nil {
			return err
		}
		desc.SuccessAction = act
	case "failure-action-exit-status", "success-action-exit-status":
		n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 8)
		if err != nil {
			return fmt.Errorf("%s %q: an exit status is 0..255", setting, strings.TrimSpace(value))
		}
		if setting == "failure-action-exit-status" {
			desc.FailureActionExitStatus = int(n)
		} else {
			desc.SuccessActionExitStatus = int(n)
		}
	case "start-limit-action":
		act, err := service.ParseSystemAction(strings.TrimSpace(value))
		if err != nil {
			return err
		}
		desc.StartLimitAction = act
	case "reboot-argument":
		desc.RebootArgument = expandEnvVars(value, serviceArg)
	case "runtime-max-sec":
		d, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("runtime-max-sec: %w", err)
		}
		desc.RuntimeMaxSec = d
	case "runtime-randomized-extra":
		d, err := parseDuration(value)
		if err != nil {
			return fmt.Errorf("runtime-randomized-extra: %w", err)
		}
		if d < 0 {
			return fmt.Errorf("runtime-randomized-extra must be >= 0")
		}
		desc.RuntimeRandomizedExtra = d
	case "job-timeout-sec", "job-running-timeout-sec":
		d, err := time.ParseDuration(value)
		if err != nil {
			secs, err2 := strconv.ParseFloat(value, 64)
			if err2 != nil {
				return fmt.Errorf("invalid %s: %w", setting, err)
			}
			if d, err2 = secondsToDuration(secs); err2 != nil {
				return fmt.Errorf("invalid duration %q: %w", value, err2)
			}
		}
		if d < 0 {
			return fmt.Errorf("%s must be >= 0", setting)
		}
		if setting == "job-running-timeout-sec" {
			desc.JobRunningTimeoutSec = d
		} else {
			desc.JobTimeoutSec = d
		}
	case "job-timeout-action":
		act, err := service.ParseSystemAction(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("job-timeout-action: %w", err)
		}
		desc.JobTimeoutAction = act
	case "job-timeout-reboot-argument":
		desc.JobTimeoutRebootArgument = expandEnvVars(value, serviceArg)
	case "oom-policy":
		p, err := service.ParseOOMPolicy(strings.TrimSpace(value))
		if err != nil {
			return err
		}
		desc.OOMPolicy = p
	case "memory-pressure-watch":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("memory-pressure-watch: %w", err)
		}
		desc.MemoryPressureWatch = b
	case "memory-pressure-threshold":
		d, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("memory-pressure-threshold: %w", err)
		}
		desc.MemoryPressureThreshold = d
	case "cpu-pressure-watch":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("cpu-pressure-watch: %w", err)
		}
		desc.CPUPressureWatch = b
	case "cpu-pressure-threshold":
		d, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("cpu-pressure-threshold: %w", err)
		}
		desc.CPUPressureThreshold = d
	case "io-pressure-watch":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("io-pressure-watch: %w", err)
		}
		desc.IOPressureWatch = b
	case "io-pressure-threshold":
		d, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("io-pressure-threshold: %w", err)
		}
		desc.IOPressureThreshold = d
	case "memory-pressure-export", "cpu-pressure-export", "io-pressure-export":
		p, err := service.ParsePressureExport(value)
		if err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		switch setting {
		case "memory-pressure-export":
			desc.MemoryPressureExport = p
		case "cpu-pressure-export":
			desc.CPUPressureExport = p
		default:
			desc.IOPressureExport = p
		}
	case "managed-oom-memory-pressure", "managed-oom-swap", "managed-oom-memory-pressure-limit",
		"managed-oom-memory-pressure-duration", "managed-oom-preference":
		if err := parseManagedOOM(&desc.ManagedOOM, setting, value); err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
	case "load-credential":
		// load-credential = NAME:PATH — copy a file from disk into
		// /run/credentials/<svc>/NAME. NAME alone, or NAME:CRED with a
		// CRED without a '/', is a credential slinit received itself or
		// one of a credential store, as in systemd.
		name, src, ok := splitNameValue(value)
		if !ok {
			name = strings.TrimSpace(value)
			src = name
			if strings.Contains(value, ":") || !exCredNameValid(name) {
				return fmt.Errorf("load-credential: expected NAME:PATH, NAME:CREDENTIAL or NAME, got %q", value)
			}
		} else {
			src = expandEnvVars(src, serviceArg)
		}
		cred := process.CredentialSource{Name: name, Path: src}
		if exCredNameValid(src) {
			cred.Path, cred.Inherit = "", src
		}
		desc.Credentials = append(desc.Credentials, cred)
	case "set-credential":
		// set-credential = NAME:VALUE — write literal VALUE as
		// /run/credentials/<svc>/NAME. Value is passed verbatim; no
		// escape interpretation (use load-credential from a file for
		// values that need newlines or NULs).
		name, val, ok := splitNameValue(value)
		if !ok {
			return fmt.Errorf("set-credential: expected NAME:VALUE, got %q", value)
		}
		desc.Credentials = append(desc.Credentials, process.CredentialSource{
			Name:  name,
			Value: expandEnvVars(val, serviceArg),
		})

	// Restart
	case "restart":
		return applyRestart(desc, value)
	case "failure-conditions":
		fc, err := service.ParseFailureConditions(value)
		if err != nil {
			return err
		}
		desc.FailureConditions = fc
	case "smooth-recovery":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.SmoothRecovery = b
	case "no-boot-marker":
		// Suppress the "[ OK ] name" boot-console line when this
		// service reaches STARTED. Intended for milestone-style
		// internal services (e.g. `boot` in the demo) whose
		// completion is implied by the tree underneath — printing
		// their marker after a login prompt has already appeared
		// on the console looks cluttered. Main log stays intact.
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.Flags.NoBootMarker = b
	case "manual":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.ManualStart = b
	case "refuse-manual-start":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.RefuseManualStart = b
	case "refuse-manual-stop":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.RefuseManualStop = b
	case "stop-when-unneeded":
		if value == "never" {
			desc.StopWhenUnneeded, desc.NeverUnneeded = false, true
			break
		}
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("%w, or never", err)
		}
		desc.StopWhenUnneeded, desc.NeverUnneeded = b, false
	case "normal-exit":
		codes, sigs, err := parseNormalExit(value)
		if err != nil {
			return err
		}
		if op == OpEquals {
			desc.NormalExitCodes = codes
			desc.NormalExitSignals = sigs
		} else { // OpPlusEqual
			desc.NormalExitCodes = append(desc.NormalExitCodes, codes...)
			desc.NormalExitSignals = append(desc.NormalExitSignals, sigs...)
		}
	case "success-exit-status":
		// normal-exit's grammar: bare numbers are exit codes, signals
		// are named.
		codes, sigs, err := parseExitStatusList("success-exit-status", value)
		if err != nil {
			return err
		}
		if op == OpEquals {
			desc.SuccessExitCodes = codes
			desc.SuccessExitSignals = sigs
		} else {
			desc.SuccessExitCodes = append(desc.SuccessExitCodes, codes...)
			desc.SuccessExitSignals = append(desc.SuccessExitSignals, sigs...)
		}
	case "restart-force-exit-status":
		// normal-exit's grammar, signals included.
		codes, sigs, err := parseExitStatusList("restart-force-exit-status", value)
		if err != nil {
			return err
		}
		if op == OpEquals {
			desc.RestartForceExitCodes = codes
			desc.RestartForceExitSignals = sigs
		} else {
			desc.RestartForceExitCodes = append(desc.RestartForceExitCodes, codes...)
			desc.RestartForceExitSignals = append(desc.RestartForceExitSignals, sigs...)
		}

	// Timeouts
	case "stop-timeout":
		d, err := parseDuration(value)
		if err != nil {
			return err
		}
		desc.StopTimeout = d
	case "start-delay":
		d, err := parseDuration(value)
		if err != nil {
			return err
		}
		desc.StartDelay = d
	case "start-when-idle":
		b, err := parseBool(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("start-when-idle: %w", err)
		}
		desc.StartWhenIdle = b
	case "hook-timeout":
		d, err := parseDuration(value)
		if err != nil {
			return err
		}
		desc.HookTimeout = d
	case "start-timeout":
		d, err := parseDuration(value)
		if err != nil {
			return err
		}
		desc.StartTimeout = d
	case "timeout-sec":
		// systemd TimeoutSec= — convenience alias that sets both
		// start-timeout and stop-timeout to the same value. Explicit
		// per-direction settings still win if declared later.
		d, err := parseDuration(value)
		if err != nil {
			return fmt.Errorf("timeout-sec: %w", err)
		}
		desc.StartTimeout = d
		desc.StopTimeout = d
	case "timeout-abort-sec":
		d, err := parseDuration(value)
		if err != nil {
			return fmt.Errorf("timeout-abort-sec: %w", err)
		}
		if d < 0 {
			return fmt.Errorf("timeout-abort-sec must be >= 0")
		}
		desc.TimeoutAbortSec = d
	case "timeout-start-failure-mode":
		m, err := service.ParseTimeoutFailureMode(strings.TrimSpace(value))
		if err != nil {
			return err
		}
		desc.TimeoutStartFailureMode = m
	case "restart-mode":
		m, err := service.ParseRestartMode(strings.TrimSpace(value))
		if err != nil {
			return err
		}
		desc.RestartMode = m
	case "exit-type":
		t, err := service.ParseExitType(strings.TrimSpace(value))
		if err != nil {
			return err
		}
		desc.ExitType = t
	case "restart-delay":
		d, err := parseDuration(value)
		if err != nil {
			return err
		}
		desc.RestartDelay = d
	case "restart-delay-step":
		d, err := time.ParseDuration(value)
		if err != nil {
			secs, err2 := strconv.ParseFloat(value, 64)
			if err2 != nil {
				return fmt.Errorf("invalid restart-delay-step: %w", err)
			}
			if d, err2 = secondsToDuration(secs); err2 != nil {
				return fmt.Errorf("invalid duration %q: %w", value, err2)
			}
		}
		if d < 0 {
			return fmt.Errorf("restart-delay-step must be >= 0")
		}
		desc.RestartDelayStep = d
	case "restart-delay-cap":
		d, err := time.ParseDuration(value)
		if err != nil {
			secs, err2 := strconv.ParseFloat(value, 64)
			if err2 != nil {
				return fmt.Errorf("invalid restart-delay-cap: %w", err)
			}
			if d, err2 = secondsToDuration(secs); err2 != nil {
				return fmt.Errorf("invalid duration %q: %w", value, err2)
			}
		}
		if d < 0 {
			return fmt.Errorf("restart-delay-cap must be >= 0")
		}
		desc.RestartDelayCap = d
	case "restart-steps":
		n, err := strconv.Atoi(value)
		// systemd caps RestartSteps= at 3000.
		if err != nil || n < 0 || n > 3000 {
			return fmt.Errorf("invalid restart-steps %q: want 0 to 3000", value)
		}
		desc.RestartSteps = n
	case "stability-sec":
		d, err := time.ParseDuration(value)
		if err != nil {
			if d, err = parseDuration(value); err != nil { // seconds, or infinity
				return fmt.Errorf("invalid stability-sec %q: want a duration, seconds or infinity", value)
			}
		}
		if d < 0 {
			return fmt.Errorf("stability-sec must be >= 0")
		}
		desc.Stability = &d
	case "restart-max-consecutive":
		if value == "infinity" {
			desc.RestartMaxConsecutive = -1
			break
		}
		n, err := strconv.ParseUint(value, 10, 31)
		if err != nil {
			return fmt.Errorf("invalid restart-max-consecutive %q: want a number of restarts or infinity", value)
		}
		desc.RestartMaxConsecutive = int(n)
	case "restart-max-delay":
		d, err := parseDuration(value)
		if err != nil {
			return fmt.Errorf("restart-max-delay: %w", err)
		}
		if d < 0 {
			return fmt.Errorf("restart-max-delay must be >= 0")
		}
		desc.RestartMaxDelay = d
	case "restart-randomized-delay":
		d, err := time.ParseDuration(value)
		if err != nil {
			secs, err2 := strconv.ParseFloat(value, 64)
			if err2 != nil {
				return fmt.Errorf("invalid restart-randomized-delay: %w", err)
			}
			if d, err2 = secondsToDuration(secs); err2 != nil {
				return fmt.Errorf("invalid duration %q: %w", value, err2)
			}
		}
		if d < 0 {
			return fmt.Errorf("restart-randomized-delay must be >= 0")
		}
		desc.RestartRandomizedDelay = d
	case "restart-limit-interval":
		d, err := parseDuration(value)
		if err != nil {
			return err
		}
		desc.RestartInterval = d
	case "restart-limit-count":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid count: %w", err)
		}
		if n < 0 {
			return fmt.Errorf("restart-limit-count must be >= 0 (0 = unlimited)")
		}
		desc.RestartLimitCount = n
		desc.RestartLimitCountSet = true

	// Signal — OpenRC uses "stopsig" as the shell var name; slinit's
	// canonical form is "term-signal", with "termsignal" kept as a dinit
	// alias and "stopsig" as an OpenRC alias.
	case "term-signal", "termsignal", "stopsig":
		sig, err := parseSignal(value)
		if err != nil {
			return err
		}
		desc.TermSignal = sig
	case "send-sighup":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.SendSIGHUP = b
	case "reload-signal":
		sig, err := parseSignal(value)
		if err != nil {
			return err
		}
		desc.ReloadSignal = sig

	// Logging
	case "logfile":
		desc.LogFile = expandEnvVars(value, serviceArg)
		if desc.LogType == service.LogNone {
			desc.LogType = service.LogToFile
		}
	case "stderr-logfile":
		desc.StderrLogFile = expandEnvVars(value, serviceArg)
		if desc.LogType == service.LogNone {
			desc.LogType = service.LogToFile
		}
	case "log-type":
		return applyLogType(desc, value)
	case "log-buffer-size":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid buffer size: %w", err)
		}
		// Allocated whole when the service starts; a huge value panicked
		// PID 1 there (makeslice: cap out of range).
		if n > maxLogBufferSize {
			return fmt.Errorf("log-buffer-size: %d exceeds the maximum of %d bytes", n, maxLogBufferSize)
		}
		desc.LogBufMax = n
	case "logfile-permissions":
		perms, err := strconv.ParseInt(value, 8, 32)
		if err != nil {
			return fmt.Errorf("invalid logfile permissions: %w", err)
		}
		desc.LogFilePerms = int(perms)
	case "logfile-uid":
		uid, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid logfile uid: %w", err)
		}
		desc.LogFileUID = uid
	case "logfile-gid":
		gid, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid logfile gid: %w", err)
		}
		desc.LogFileGID = gid
	case "logfile-max-size":
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid logfile-max-size: %w", err)
		}
		desc.LogMaxSize = n
	case "logfile-max-files":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid logfile-max-files: %w", err)
		}
		desc.LogMaxFiles = n
	case "logfile-min-files":
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return fmt.Errorf("logfile-min-files: must be a positive integer (got %q)", value)
		}
		if desc.LogMaxFiles > 0 && n >= desc.LogMaxFiles {
			// svlogd rejects Nmin >= nmax at load time; matching that
			// behavior here catches the operator mistake early rather
			// than at first ENOSPC when the daemon is already stressed.
			return fmt.Errorf("logfile-min-files (%d) must be less than logfile-max-files (%d)", n, desc.LogMaxFiles)
		}
		desc.LogMinFiles = n
	case "logfile-rotate-time":
		d, err := parseDuration(value)
		if err != nil {
			return fmt.Errorf("invalid logfile-rotate-time: %w", err)
		}
		desc.LogRotateTime = d
	case "stderr-logfile-max-size":
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid stderr-logfile-max-size: %w", err)
		}
		desc.StderrMaxSize = n
	case "stderr-logfile-max-files":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid stderr-logfile-max-files: %w", err)
		}
		desc.StderrMaxFiles = n
	case "stderr-logfile-rotate-time":
		d, err := parseDuration(value)
		if err != nil {
			return fmt.Errorf("invalid stderr-logfile-rotate-time: %w", err)
		}
		desc.StderrRotateTime = d
	case "log-processor":
		if op == OpPlusEqual {
			desc.LogProcessor = append(desc.LogProcessor, splitCommand(expandEnvVarsForCommand(value, serviceArg))...)
		} else {
			desc.LogProcessor = splitCommand(expandEnvVarsForCommand(value, serviceArg))
		}
	case "log-rate-limit-interval":
		d, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("log-rate-limit-interval: %w", err)
		}
		if d < 0 {
			return fmt.Errorf("log-rate-limit-interval must be >= 0")
		}
		desc.LogRateLimitInterval = d
	case "log-rate-limit-burst":
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return fmt.Errorf("log-rate-limit-burst: must be a non-negative integer")
		}
		desc.LogRateLimitBurst = n
	case "log-level-max":
		lvl, err := service.ParseLogLevel(value)
		if err != nil {
			return err
		}
		desc.LogLevelMax = lvl
	case "syslog-identifier":
		if value == "" || strings.ContainsAny(value, "\n\r") {
			return fmt.Errorf("syslog-identifier: %q is empty or holds a line break", value)
		}
		desc.SyslogIdentifier = value
	case "syslog-facility":
		n, err := parseSyslogFacility(value)
		if err != nil {
			return err
		}
		desc.SyslogFacility = &n
	case "syslog-level":
		lvl, err := service.ParseLogLevel(value)
		if err != nil {
			return err
		}
		desc.SyslogLevel = lvl
	case "syslog-level-prefix":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.SyslogLevelPrefix = &b
	case "log-extra-fields":
		// Space-separated FIELD=VALUE words; = replaces the set, +=
		// adds to it. Field names follow the journal's rules (upper case,
		// digits, underscore, no leading underscore), so a service cannot
		// forge a trusted field.
		if op != OpPlusEqual || desc.LogExtraFields == nil {
			desc.LogExtraFields = map[string]string{}
		}
		for _, w := range strings.Fields(value) {
			k, v, ok := strings.Cut(w, "=")
			if !ok || !journal.IsValidFieldName(k) || strings.HasPrefix(k, "_") {
				return fmt.Errorf("log-extra-fields: %q is not FIELD=VALUE with a journal field name", w)
			}
			desc.LogExtraFields[k] = v
		}
	case "log-include":
		desc.LogInclude = append(desc.LogInclude, value)
	case "log-exclude":
		desc.LogExclude = append(desc.LogExclude, value)
	case "log-select":
		// Space-tokenised chain; each token is `+regex` or `-regex`.
		// Repeated directive is also supported so long regex bodies
		// don't need to fit on one line — every value's tokens are
		// appended in file order.
		for _, tok := range strings.Fields(value) {
			if len(tok) < 2 || (tok[0] != '+' && tok[0] != '-') {
				return fmt.Errorf(
					"log-select token must start with '+' or '-': %q", tok)
			}
			desc.LogSelect = append(desc.LogSelect, tok)
		}
	case "log-sanitize":
		if len(value) != 1 {
			return fmt.Errorf("log-sanitize: must be a single ASCII character (got %q)", value)
		}
		if value[0] < 0x20 || value[0] > 0x7E {
			return fmt.Errorf("log-sanitize: replacement must be printable ASCII (got 0x%02x)", value[0])
		}
		desc.LogSanitizeChar = value[0]
	case "log-sanitize-extra":
		if len(value) == 0 {
			return fmt.Errorf("log-sanitize-extra: must not be empty")
		}
		desc.LogSanitizeExtra = []byte(value)
	case "log-max-line-length":
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return fmt.Errorf("log-max-line-length: must be a positive integer (got %q)", value)
		}
		if n < 16 {
			// Sub-16 caps are almost certainly a config mistake — the
			// '+' marker alone consumes 2 bytes, leaving < 14 bytes of
			// actual content per line. Refuse rather than produce logs
			// that are essentially useless.
			return fmt.Errorf("log-max-line-length: must be >= 16 bytes (got %d)", n)
		}
		desc.LogMaxLineLength = n
	case "log-timestamp":
		switch value {
		case "", "off", "none":
			desc.LogTimestamp = ""
		case "tai64n", "human", "iso8601":
			desc.LogTimestamp = value
		default:
			return fmt.Errorf("log-timestamp: unknown mode %q (want tai64n|human|iso8601)", value)
		}
	case "log-line-prefix":
		desc.LogLinePrefix = value
	case "log-read-buffer-size":
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return fmt.Errorf("log-read-buffer-size: must be a positive integer (got %q)", value)
		}
		if n < 512 || n > 1024*1024 {
			return fmt.Errorf("log-read-buffer-size: must be between 512 and 1048576 bytes (got %d)", n)
		}
		desc.LogReadBufferSize = n
	case "log-forward-udp":
		if _, _, err := net.SplitHostPort(value); err != nil {
			return fmt.Errorf("log-forward-udp: must be host:port (got %q): %w", value, err)
		}
		desc.LogForwardUDP = value
	case "log-forward-format":
		switch value {
		case "rfc3164", "rfc5424":
			desc.LogForwardFormat = value
		default:
			return fmt.Errorf("log-forward-format: must be rfc3164 or rfc5424 (got %q)", value)
		}
	case "log-forward-facility":
		if _, ok := syslogFacilityByName[value]; !ok {
			return fmt.Errorf("log-forward-facility: unknown facility %q", value)
		}
		desc.LogForwardFacility = value
	case "log-forward-tag":
		if value == "" {
			return fmt.Errorf("log-forward-tag: must not be empty")
		}
		desc.LogForwardTag = value

	// s6-log-style priority alert channel. alert-file is a second
	// sink that mirrors high-severity lines; alert-level is the
	// threshold (0=emerg .. 7=debug). Independent of log-level-max.
	case "alert-file":
		desc.AlertFile = expandEnvVars(value, serviceArg)
	case "alert-level":
		lvl, err := service.ParseLogLevel(value)
		if err != nil {
			return err
		}
		desc.AlertLevel = lvl

	// Output/error logger (OpenRC OUTPUT_LOGGER / ERROR_LOGGER)
	case "output-logger":
		if op == OpPlusEqual {
			desc.OutputLogger = append(desc.OutputLogger, splitCommand(expandEnvVarsForCommand(value, serviceArg))...)
		} else {
			desc.OutputLogger = splitCommand(expandEnvVarsForCommand(value, serviceArg))
		}
		if desc.LogType == service.LogNone {
			desc.LogType = service.LogToCommand
		}
	case "error-logger":
		if op == OpPlusEqual {
			desc.ErrorLogger = append(desc.ErrorLogger, splitCommand(expandEnvVarsForCommand(value, serviceArg))...)
		} else {
			desc.ErrorLogger = splitCommand(expandEnvVarsForCommand(value, serviceArg))
		}
		if desc.LogType == service.LogNone {
			desc.LogType = service.LogToCommand
		}

	// Process management
	case "pid-file":
		desc.PIDFile = expandEnvVars(value, serviceArg)
	case "follow-pid":
		desc.FollowPID = expandEnvVars(value, serviceArg)
	case "ready-notification":
		desc.ReadyNotification = value
		if err := parseReadyNotification(desc, value); err != nil {
			return err
		}
	case "watchdog-timeout":
		// Accept both Go duration syntax ("30s", "2m") and bare-seconds
		// floats ("30", "0.5") to match the surrounding settings.
		d, err := time.ParseDuration(value)
		if err != nil {
			secs, err2 := strconv.ParseFloat(value, 64)
			if err2 != nil {
				return fmt.Errorf("watchdog-timeout: invalid duration %q", value)
			}
			if d, err2 = secondsToDuration(secs); err2 != nil {
				return fmt.Errorf("invalid duration %q: %w", value, err2)
			}
		}
		if d <= 0 {
			return fmt.Errorf("watchdog-timeout must be > 0 (got %s)", d)
		}
		desc.WatchdogTimeout = d
	case "run-as":
		v, err := expandRunAsArg(value, serviceArg)
		if err != nil {
			return err
		}
		desc.RunAs = v
	case "supplementary-groups":
		groups := strings.Fields(value)
		if op == OpPlusEqual {
			desc.SupplementaryGroups = append(desc.SupplementaryGroups, groups...)
		} else {
			desc.SupplementaryGroups = groups
		}
	case "dynamic-user":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.DynamicUser = b
	case "file-descriptor-store-max":
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return fmt.Errorf("file-descriptor-store-max: must be a non-negative integer")
		}
		desc.FileDescriptorStoreMax = n
	case "file-descriptor-store-preserve":
		v := strings.ToLower(strings.TrimSpace(value))
		switch v {
		case "", "no", "yes", "on-success":
			desc.FileDescriptorStorePreserve = v
		default:
			return fmt.Errorf("file-descriptor-store-preserve: expected yes|no|on-success, got %q", value)
		}
	case "keyring-mode":
		switch v := strings.TrimSpace(value); v {
		case "inherit":
			desc.KeyringMode = ""
		case "private", "shared":
			desc.KeyringMode = v
		default:
			return fmt.Errorf("keyring-mode: expected inherit|private|shared, got %q", value)
		}
	case "memory-thp":
		v := strings.ToLower(strings.TrimSpace(value))
		switch v {
		case "never", "madvise", "always":
			desc.MemoryTHP = v
		default:
			return fmt.Errorf("memory-thp: expected never|madvise|always, got %q", value)
		}

	// Socket
	case "socket-listen":
		// An empty value names no socket, as for env-file: "=" clears
		// the list and "+=" adds nothing. The primary socket, without
		// which the loader opens no listener, is the first one named.
		path := expandEnvVars(value, serviceArg)
		switch {
		case op == OpPlusEqual && path != "":
			desc.SocketPaths = append(desc.SocketPaths, path)
			if desc.SocketPath == "" {
				desc.SocketPath = desc.SocketPaths[0]
			}
		case op == OpPlusEqual:
		case path == "":
			desc.SocketPath, desc.SocketPaths = "", nil
		default:
			desc.SocketPath = path
			// Reset paths when = is used (override)
			desc.SocketPaths = []string{path}
		}
	case "socket-fdname", "socket-pass-credentials", "socket-pass-security", "socket-pass-packet-info",
		"socket-keepalive", "socket-receive-buffer", "socket-send-buffer", "socket-backlog",
		"socket-symlinks", "socket-max-connections", "socket-max-connections-per-source",
		"socket-set-environment", "socket-accept-fds", "socket-directory-mode", "socket-priority",
		"socket-timestamping", "socket-non-blocking",
		"socket-free-bind", "socket-transparent", "socket-bind-to-device", "socket-broadcast", "socket-no-delay",
		"socket-pass-pidfd", "socket-accept-file-descriptors", "socket-keepalive-time", "socket-keepalive-interval",
		"socket-keepalive-probes", "socket-defer-accept", "socket-ip-tos", "socket-ip-ttl", "socket-mark",
		"socket-tcp-congestion", "socket-pipe-size",
		"socket-pre-start-command", "socket-post-start-command", "socket-post-stop-command":
		return applySocketOption(desc, setting, value, op, serviceArg)
	case "socket-activation":
		switch value {
		case "immediate", "on-demand":
			desc.SocketActivation = value
		default:
			return fmt.Errorf("invalid socket-activation: %q (must be 'immediate' or 'on-demand')", value)
		}
	case "socket-permissions":
		perms, err := strconv.ParseInt(value, 8, 32)
		if err != nil {
			return fmt.Errorf("invalid socket permissions: %w", err)
		}
		if op == OpPlusEqual && (perms < 0 || perms > 0o7777) {
			return fmt.Errorf("invalid socket permissions: %s (expected octal 0000..7777)", value)
		}
		perListenerSetting(&desc.SocketOpts.Modes, op, uint32(perms))
	case "socket-uid":
		uid, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid socket uid: %w", err)
		}
		perListenerSetting(&desc.SocketOpts.UIDs, op, uid)
	case "socket-gid":
		gid, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid socket gid: %w", err)
		}
		perListenerSetting(&desc.SocketOpts.GIDs, op, gid)

	// Chaining
	case "chain-to":
		chainName := expandEnvVars(value, serviceArg)
		if err := ValidateServiceName(chainName); err != nil {
			return fmt.Errorf("invalid chain-to name: %w", err)
		}
		desc.ChainTo = chainName

	// Alias
	case "provides":
		desc.Provides = value

	case "profile":
		// Accept either "profile = a,b,c" or repeated "profile += X"
		// / "profile += Y". Comma-separated values in one line
		// tolerate whitespace around each entry.
		parts := strings.Split(value, ",")
		var got []string
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if err := ValidateServiceName(p); err != nil {
				return fmt.Errorf("invalid profile name %q: %w", p, err)
			}
			got = append(got, p)
		}
		if op == OpPlusEqual {
			desc.Profiles = append(desc.Profiles, got...)
		} else {
			desc.Profiles = got
		}

	// Platform keywords (OpenRC-compatible: keyword -docker -lxc ...)
	case "keyword":
		for _, kw := range strings.Fields(value) {
			desc.Keywords = append(desc.Keywords, kw)
		}

	// Consumer
	case "consumer-of":
		consName := expandEnvVars(value, serviceArg)
		if err := ValidateServiceName(consName); err != nil {
			return fmt.Errorf("invalid consumer-of name: %w", err)
		}
		desc.ConsumerOf = consName

	// Shared logger (multi-service → single logger)
	case "shared-logger":
		loggerName := expandEnvVars(value, serviceArg)
		if err := ValidateServiceName(loggerName); err != nil {
			return fmt.Errorf("invalid shared-logger name: %w", err)
		}
		desc.SharedLogger = loggerName
		// Implicitly set log-type to pipe
		desc.LogType = service.LogToPipe
	case "shared-logger-lossy":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("shared-logger-lossy: %w", err)
		}
		desc.SharedLoggerLossy = b
	case "shared-logger-queue-size":
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return fmt.Errorf("shared-logger-queue-size: must be a positive integer (got %q)", value)
		}
		if n > maxSharedLoggerQueueSize {
			return fmt.Errorf("shared-logger-queue-size: %d exceeds the maximum of %d", n, maxSharedLoggerQueueSize)
		}
		desc.SharedLoggerQueueSize = n

	// Options
	case "options":
		return applyOptions(desc, value, op == OpPlusEqual)

	// Process attributes
	case "nice":
		n, err := strconv.Atoi(value)
		if err != nil || n < -20 || n > 19 {
			return fmt.Errorf("invalid nice value: %s (expected -20..19)", value)
		}
		desc.Nice = &n

	case "oom-score-adj":
		n, err := strconv.Atoi(value)
		if err != nil || n < -1000 || n > 1000 {
			return fmt.Errorf("invalid oom-score-adj: %s (expected -1000..1000)", value)
		}
		desc.OOMScoreAdj = &n

	case "umask":
		m, err := strconv.ParseUint(value, 8, 32)
		if err != nil || m > 0o777 {
			return fmt.Errorf("invalid umask: %s (expected octal 000..777)", value)
		}
		u := uint32(m)
		desc.Umask = &u

	case "apparmor-load":
		if !filepath.IsAbs(value) {
			return fmt.Errorf("apparmor-load: path must be absolute: %q", value)
		}
		desc.AppArmorLoad = value

	case "apparmor-switch":
		if value == "" {
			return fmt.Errorf("apparmor-switch: profile name must not be empty")
		}
		desc.AppArmorSwitch = value

	case "environment":
		// systemd's Environment=: KEY=VALUE words, quoted as a command's
		// arguments are, with no $ expansion (systemd does none either).
		// An env-file overrides them, as EnvironmentFile= overrides
		// Environment=.
		var list []string
		for _, w := range splitCommand(value) {
			k, _, ok := strings.Cut(w, "=")
			if !ok || !validEnvName(k) {
				return fmt.Errorf("environment: %q is not KEY=VALUE", w)
			}
			list = append(list, w)
		}
		if op == OpPlusEqual {
			desc.Environment = append(desc.Environment, list...)
		} else {
			desc.Environment = list
		}
	case "device-policy":
		if _, err := bpfdev.ParsePolicy(value); err != nil {
			return err
		}
		desc.DevicePolicy = strings.TrimSpace(value)
	case "ip-address-allow", "ip-address-deny":
		// Each line adds, as IPAddressAllow=; an empty value clears.
		list := &desc.IPAddressAllow
		if setting == "ip-address-deny" {
			list = &desc.IPAddressDeny
		}
		v := strings.TrimSpace(value)
		if v == "" {
			*list = nil
			break
		}
		if _, err := bpfip.ParseList(v); err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		*list = append(*list, v)
	case "socket-bind-allow", "socket-bind-deny":
		// One rule per line, each adding, as SocketBindAllow=; an empty
		// value clears.
		list := &desc.SocketBindAllow
		if setting == "socket-bind-deny" {
			list = &desc.SocketBindDeny
		}
		v := strings.TrimSpace(value)
		if v == "" {
			*list = nil
			break
		}
		if _, err := bpfbind.Parse(v); err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		if len(*list) >= bpfbind.MaxRules {
			return fmt.Errorf("%s: more than %d rules", setting, bpfbind.MaxRules)
		}
		*list = append(*list, v)
	case "restrict-network-interfaces":
		// Each line adds or, of the other kind, takes away, as
		// RestrictNetworkInterfaces=; an empty value clears.
		v := strings.TrimSpace(value)
		if v == "" {
			desc.RestrictNetworkInterfaces = nil
			break
		}
		lines := append(slices.Clone(desc.RestrictNetworkInterfaces), v)
		var list bpfiface.List
		for _, l := range lines {
			if err := list.Add(l); err != nil {
				return fmt.Errorf("%s: %w", setting, err)
			}
		}
		desc.RestrictNetworkInterfaces = lines
	case "bind-network-interface":
		v := strings.TrimSpace(value)
		if v != "" {
			if err := bpfiface.ValidName(v); err != nil {
				return fmt.Errorf("%s: %w", setting, err)
			}
		}
		desc.BindNetworkInterface = v
	case "device-allow":
		// One entry per line, each adding to the list, as DeviceAllow=;
		// an empty value clears it.
		v := strings.TrimSpace(value)
		if v == "" {
			desc.DeviceAllow = nil
			break
		}
		if _, err := bpfdev.ParseAllow(v); err != nil {
			return err
		}
		desc.DeviceAllow = append(desc.DeviceAllow, v)
	case "private-devices":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("private-devices: %w", err)
		}
		desc.PrivateDevices = b
	case "private-tmp":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("private-tmp: %w", err)
		}
		desc.PrivateTmp = b

	case "protect-system":
		v := strings.ToLower(strings.TrimSpace(value))
		switch v {
		case "", "no", "off", "false", "0":
			desc.ProtectSystem = ""
		case "yes", "true", "1":
			desc.ProtectSystem = "yes"
		case "full":
			desc.ProtectSystem = "full"
		case "strict":
			desc.ProtectSystem = "strict"
		default:
			return fmt.Errorf("protect-system: expected no|yes|full|strict, got %q", value)
		}

	case "read-only-paths":
		paths, err := parseSandboxPaths(setting, value, serviceArg)
		if err != nil {
			return err
		}
		desc.ReadOnlyPaths = append(desc.ReadOnlyPaths, paths...)

	case "read-write-paths":
		paths, err := parseSandboxPaths(setting, value, serviceArg)
		if err != nil {
			return err
		}
		desc.ReadWritePaths = append(desc.ReadWritePaths, paths...)

	case "protect-home":
		v := strings.ToLower(strings.TrimSpace(value))
		switch v {
		case "", "no", "off", "false", "0":
			desc.ProtectHome = ""
		case "yes", "true", "1":
			desc.ProtectHome = "yes"
		case "read-only", "ro":
			desc.ProtectHome = "read-only"
		case "tmpfs":
			desc.ProtectHome = "tmpfs"
		default:
			return fmt.Errorf("protect-home: expected no|yes|read-only|tmpfs, got %q", value)
		}

	case "inaccessible-paths":
		paths, err := parseSandboxPaths(setting, value, serviceArg)
		if err != nil {
			return err
		}
		for _, p := range paths {
			// An empty mount on "/" hides nothing: every absolute path
			// passes under it.
			if p == "/" {
				return fmt.Errorf("%s: %q: %s", setting, p, mountOnRootRefused)
			}
		}
		desc.InaccessiblePaths = append(desc.InaccessiblePaths, paths...)

	case "no-exec-paths":
		paths, err := parseSandboxPaths(setting, value, serviceArg)
		if err != nil {
			return err
		}
		desc.NoExecPaths = append(desc.NoExecPaths, paths...)

	case "exec-paths":
		paths, err := parseSandboxPaths(setting, value, serviceArg)
		if err != nil {
			return err
		}
		desc.ExecPaths = append(desc.ExecPaths, paths...)

	case "network-namespace-path", "ipc-namespace-path":
		dst := &desc.NetworkNamespacePath
		if setting == "ipc-namespace-path" {
			dst = &desc.IPCNamespacePath
		}
		v := strings.TrimSpace(value)
		if v == "" {
			*dst = ""
			break
		}
		paths, err := parseSandboxPaths(setting, v, serviceArg)
		if err != nil {
			return err
		}
		if len(paths) != 1 {
			return fmt.Errorf("%s: one path, got %d", setting, len(paths))
		}
		*dst = paths[0]

	case "protect-proc":
		v := strings.ToLower(strings.TrimSpace(value))
		switch v {
		case "", "default":
			desc.ProtectProc = ""
		case "noaccess", "invisible", "ptraceable":
			desc.ProtectProc = v
		default:
			return fmt.Errorf("protect-proc: expected default|noaccess|invisible|ptraceable, got %q", value)
		}

	case "proc-subset":
		v := strings.ToLower(strings.TrimSpace(value))
		switch v {
		case "", "all":
			desc.ProcSubset = ""
		case "pid":
			desc.ProcSubset = "pid"
		default:
			return fmt.Errorf("proc-subset: expected all|pid, got %q", value)
		}

	case "bind-paths":
		entries, err := parseBindEntries(setting, value, serviceArg)
		if err != nil {
			return err
		}
		desc.BindPaths = append(desc.BindPaths, entries...)

	case "bind-read-only-paths":
		entries, err := parseBindEntries(setting, value, serviceArg)
		if err != nil {
			return err
		}
		desc.BindReadOnlyPaths = append(desc.BindReadOnlyPaths, entries...)

	case "temporary-filesystem":
		entries, err := parseTmpfsEntries(setting, value, serviceArg)
		if err != nil {
			return err
		}
		desc.TemporaryFileSystem = append(desc.TemporaryFileSystem, entries...)

	case "system-call-filter":
		items := strings.Fields(expandEnvVars(value, serviceArg))
		if err := validateSeccompItems(setting, items); err != nil {
			return err
		}
		desc.SystemCallFilter = append(desc.SystemCallFilter, items...)

	case "system-call-architectures":
		for _, a := range strings.Fields(expandEnvVars(value, serviceArg)) {
			if _, err := seccomp.ResolveArch(a); err != nil {
				return fmt.Errorf("system-call-architectures: %w", err)
			}
			desc.SystemCallArchitectures = append(desc.SystemCallArchitectures, a)
		}

	case "system-call-error-number":
		v := strings.TrimSpace(value)
		if _, err := seccomp.ParseAction(v); err != nil {
			return fmt.Errorf("system-call-error-number: %w", err)
		}
		desc.SystemCallErrorNumber = v

	case "system-call-log":
		items := strings.Fields(expandEnvVars(value, serviceArg))
		if err := validateSeccompItems(setting, items); err != nil {
			return err
		}
		desc.SystemCallLog = append(desc.SystemCallLog, items...)

	case "io-uring-filter":
		v := strings.TrimSpace(expandEnvVars(value, serviceArg))
		if v == "" {
			desc.IOUringFilter = nil
			break
		}
		if _, _, err := seccomp.ParseIOUringFilter(append(append([]string(nil), desc.IOUringFilter...), v)); err != nil {
			return err
		}
		desc.IOUringFilter = append(desc.IOUringFilter, v)

	case "protect-kernel-tunables", "protect-kernel-modules",
		"protect-kernel-logs", "protect-clock",
		"protect-control-groups", "protect-hostname",
		"lock-personality":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		switch setting {
		case "protect-kernel-tunables":
			desc.ProtectKernelTunables = b
		case "protect-kernel-modules":
			desc.ProtectKernelModules = b
		case "protect-kernel-logs":
			desc.ProtectKernelLogs = b
		case "protect-clock":
			desc.ProtectClock = b
		case "protect-control-groups":
			desc.ProtectControlGroups = b
		case "protect-hostname":
			desc.ProtectHostname = b
		case "lock-personality":
			desc.LockPersonality = b
		}

	case "restrict-namespaces":
		// A boolean, or systemd's list of namespace types to allow, or
		// with ~ to refuse. Every type allowed restricts nothing.
		v := strings.TrimSpace(value)
		if b, err := parseBool(v); err == nil {
			desc.RestrictNamespaces, desc.RestrictNamespacesAllow = b, 0
			break
		}
		deny := strings.HasPrefix(v, "~")
		flags, err := seccomp.ParseNamespaceTypes(strings.TrimPrefix(v, "~"))
		if err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		if deny {
			flags = seccomp.NamespaceFlagsAll &^ flags
		}
		if flags == seccomp.NamespaceFlagsAll {
			desc.RestrictNamespaces, desc.RestrictNamespacesAllow = false, 0
		} else {
			desc.RestrictNamespaces, desc.RestrictNamespacesAllow = true, flags
		}

	case "restrict-realtime", "restrict-suidsgid",
		"restrict-file-systems", "memory-deny-write-execute":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		switch setting {
		case "restrict-realtime":
			desc.RestrictRealtime = b
		case "restrict-suidsgid":
			desc.RestrictSUIDSGID = b
		case "restrict-file-systems":
			desc.RestrictFileSystems = b
		case "memory-deny-write-execute":
			desc.MemoryDenyWriteExecute = b
		}

	case "coredump-filter":
		// Read as the kernel reads /proc/PID/coredump_filter (kstrtouint,
		// base 0): 0x33 is hex, 33 decimal. A value it would refuse used
		// to load and then fail every start in slinit-runner.
		v := strings.TrimSpace(value)
		if _, err := strconv.ParseUint(v, 0, 32); err != nil {
			return fmt.Errorf("coredump-filter: expected a mask such as 0x33, got %q", value)
		}
		desc.CoredumpFilter = v
	case "timer-slack-nsec":
		n, err := strconv.ParseInt(strings.TrimSpace(value), 0, 64)
		if err != nil || n < 0 {
			return fmt.Errorf("timer-slack-nsec: expected non-negative integer, got %q", value)
		}
		desc.TimerSlackNsec = n
	case "memory-ksm":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("memory-ksm: %w", err)
		}
		desc.MemoryKSM = b
	case "remove-ipc":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("remove-ipc: %w", err)
		}
		desc.RemoveIPC = b
	case "ignore-sigpipe":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("ignore-sigpipe: %w", err)
		}
		desc.IgnoreSIGPIPE = &b
	case "personality":
		v := strings.TrimSpace(value)
		switch v {
		case "", "x86-64", "x86_64", "x86", "linux32", "arm", "arm64", "aarch64":
			desc.Personality = v
		default:
			return fmt.Errorf("personality: unknown %q (accepts x86-64|x86|arm|arm64)", v)
		}
	case "cpuset-partition":
		v := strings.TrimSpace(value)
		switch v {
		case "", "root", "isolated", "member":
			desc.CpusetPartition = v
		default:
			return fmt.Errorf("cpuset-partition: expected root|isolated|member, got %q", value)
		}
	case "cache-directory-quota":
		n, err := parseByteSize(value)
		if err != nil {
			return fmt.Errorf("cache-directory-quota: %w", err)
		}
		desc.CacheDirectoryQuota = n
	case "logs-directory-quota":
		n, err := parseByteSize(value)
		if err != nil {
			return fmt.Errorf("logs-directory-quota: %w", err)
		}
		desc.LogsDirectoryQuota = n
	case "state-directory-quota":
		n, err := parseByteSize(value)
		if err != nil {
			return fmt.Errorf("state-directory-quota: %w", err)
		}
		desc.StateDirectoryQuota = n
	case "cache-directory-accounting", "logs-directory-accounting", "state-directory-accounting":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		switch setting {
		case "cache-directory-accounting":
			desc.CacheDirectoryAccounting = b
		case "logs-directory-accounting":
			desc.LogsDirectoryAccounting = b
		case "state-directory-accounting":
			desc.StateDirectoryAccounting = b
		}
	case "startup-cpu-weight", "startup-io-weight", "startup-memory-high",
		"startup-memory-low", "startup-memory-max", "startup-swap-max",
		"startup-allowed-cpus", "startup-allowed-memory-nodes":
		file := map[string]string{
			"startup-cpu-weight": "cpu.weight", "startup-io-weight": "io.weight",
			"startup-memory-high": "memory.high", "startup-memory-low": "memory.low",
			"startup-memory-max": "memory.max", "startup-swap-max": "memory.swap.max",
			"startup-allowed-cpus": "cpuset.cpus", "startup-allowed-memory-nodes": "cpuset.mems",
		}[setting]
		v := strings.TrimSpace(value)
		if v == "" {
			return fmt.Errorf("%s needs a value", setting)
		}
		if file == "cpuset.cpus" || file == "cpuset.mems" {
			// The kernel's list form ("0-3,5"), as it prints the
			// file back: the boot's end compares the cgroup's value
			// with this one.
			var set cpuSet
			if warns := set.assign(setting, v); len(warns) != 0 {
				return fmt.Errorf("%s %q: a list of numbers and ranges, as 0-3,5", setting, v)
			}
			v = set.String()
		}
		if file == "cpu.weight" || file == "io.weight" {
			// The kernel's range, checked here: a bad weight would
			// otherwise fail only at the boot it was meant for.
			w, err := strconv.ParseUint(v, 10, 32)
			if err != nil || w < 1 || w > 10000 {
				return fmt.Errorf("%s %q: a weight is 1..10000", setting, v)
			}
			// As the kernel prints it back ("050" reads "50"): the
			// boot's end compares the cgroup's value with this one.
			v = strconv.FormatUint(w, 10)
		}
		// A later line for the same knob replaces the earlier one.
		kept := desc.StartupCgroups[:0]
		for _, cs := range desc.StartupCgroups {
			if cs.File != file {
				kept = append(kept, cs)
			}
		}
		desc.StartupCgroups = append(kept, CgroupSetting{File: file, Value: v})
	case "timeout-stop-failure-mode":
		m, err := service.ParseTimeoutFailureMode(strings.TrimSpace(value))
		if err != nil {
			return err
		}
		desc.TimeoutStopFailureMode = m
	case "watchdog-signal":
		sig, err := parseSignal(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("watchdog-signal: %w", err)
		}
		desc.WatchdogSignal = sig
	case "final-kill-signal":
		sig, err := parseSignal(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("final-kill-signal: %w", err)
		}
		desc.FinalKillSignal = sig
	case "survive-final-kill-signal":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("survive-final-kill-signal: %w", err)
		}
		desc.SurviveFinalKillSignal = b
	case "restart-kill-signal":
		sig, err := parseSignal(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("restart-kill-signal: %w", err)
		}
		desc.RestartKillSignal = sig
	case "kill-mode":
		km, err := service.ParseKillMode(strings.TrimSpace(value))
		if err != nil {
			return err
		}
		desc.KillMode = km
	case "bus-name":
		v := strings.TrimSpace(value)
		// Well-known D-Bus names are dot-separated (org.example.Foo).
		// Empty is legal (nothing is waited for); anything with an
		// obviously-invalid char rejects.
		if v != "" && !IsValidDBusName(v) {
			return fmt.Errorf("bus-name: invalid D-Bus name %q (expected e.g. org.example.MyService)", value)
		}
		desc.BusName = v
	case "bus-policy":
		// bus-policy was removed from systemd around v242 alongside
		// the kdbus abandonment. Accept for config-parity but log a
		// warning at load time via the returned description; the
		// runtime never touches this field.
		desc.BusPolicy = strings.TrimSpace(value)
	case "bus-name-scope":
		v := strings.TrimSpace(value)
		switch v {
		case "", "system", "session":
			desc.BusNameScope = v
		default:
			return fmt.Errorf("bus-name-scope: expected system|session, got %q", value)
		}
	case "tty-path":
		v := strings.TrimSpace(value)
		// "@console" is a finit-parity sentinel that resolves at start
		// time to the last (highest-priority) entry in
		// /sys/class/tty/console/active — the same tty /dev/console
		// redirects to. Lets a getty service avoid hard-coding
		// tty1 vs ttyS0 across VGA/serial installs of the same image.
		if v != "" && v != "@console" && !strings.HasPrefix(v, "/") {
			return fmt.Errorf("tty-path: must be absolute or \"@console\", got %q", value)
		}
		desc.TTYPath = v
	case "tty-columns", "tty-rows":
		n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 16)
		if err != nil {
			return fmt.Errorf("%s: expected non-negative uint16, got %q", setting, value)
		}
		if setting == "tty-columns" {
			desc.TTYColumns = uint16(n)
		} else {
			desc.TTYRows = uint16(n)
		}
	case "tty-vhangup", "tty-vt-disallocate", "tty-reset":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		switch setting {
		case "tty-vhangup":
			desc.TTYVHangup = b
		case "tty-vt-disallocate":
			desc.TTYVTDisallocate = b
		case "tty-reset":
			desc.TTYReset = b
		}
	case "selinux-context":
		v := strings.TrimSpace(value)
		if v == "" {
			return fmt.Errorf("selinux-context: context must not be empty")
		}
		desc.SELinuxContext = v
	case "smack-process-label":
		v := strings.TrimSpace(value)
		if v == "" {
			return fmt.Errorf("smack-process-label: label must not be empty")
		}
		desc.SMACKProcessLabel = v
	case "pass-environment":
		toks := strings.Fields(expandEnvVars(value, serviceArg))
		if op == OpEquals {
			desc.PassEnvironment = toks
		} else {
			desc.PassEnvironment = append(desc.PassEnvironment, toks...)
		}
		// Presence marker: "= " with an empty value still switches to
		// filter mode (forward nothing), matching systemd behaviour.
		desc.PassEnvSet = true
	case "inherit-environment":
		toks := strings.Fields(expandEnvVars(value, serviceArg))
		for _, t := range toks {
			if !isEnvName(t) {
				return fmt.Errorf("inherit-environment: %q is no variable name", t)
			}
		}
		if op == OpEquals {
			desc.InheritEnvironment = toks
		} else {
			desc.InheritEnvironment = append(desc.InheritEnvironment, toks...)
		}
		// Present, even empty: inherit nothing but PATH.
		desc.InheritEnvSet = true
	case "unset-environment":
		toks := strings.Fields(expandEnvVars(value, serviceArg))
		if op == OpEquals {
			desc.UnsetEnvironment = toks
		} else {
			desc.UnsetEnvironment = append(desc.UnsetEnvironment, toks...)
		}
	case "exec-search-path":
		desc.ExecSearchPath = strings.TrimSpace(expandEnvVars(value, serviceArg))
	case "standard-input-file":
		desc.StandardInputFile = expandEnvVars(value, serviceArg)
	case "standard-input-text":
		// Literal text; append with newline separators when += is
		// used (matches systemd's multi-line semantics). The parser
		// stashes raw bytes so the runner can inject them into the
		// child's stdin without re-encoding.
		text := expandEnvVars(value, serviceArg)
		if op == OpPlusEqual && desc.StandardInputSet {
			desc.StandardInput = append(desc.StandardInput, '\n')
			desc.StandardInput = append(desc.StandardInput, []byte(text)...)
		} else {
			desc.StandardInput = []byte(text)
		}
		desc.StandardInputSet = true
	case "standard-input-data":
		// Base64 payload; systemd allows the operator to embed
		// arbitrary bytes (including NULs) via base64 encoding. `+=`
		// concatenates the decoded bytes.
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("standard-input-data: base64 decode: %w", err)
		}
		if op == OpEquals {
			desc.StandardInput = raw
		} else {
			desc.StandardInput = append(desc.StandardInput, raw...)
		}
		desc.StandardInputSet = true
	case "open-file":
		spec, err := parseOpenFile(expandEnvVars(value, serviceArg))
		if err != nil {
			return fmt.Errorf("open-file: %w", err)
		}
		if op == OpEquals {
			desc.OpenFiles = []OpenFileSpec{spec}
		} else {
			desc.OpenFiles = append(desc.OpenFiles, spec)
		}
	case "import-credential":
		// Glob pattern (or bare name) that the loader expands against
		// $CREDENTIALS_DIRECTORY when the service starts. We stash
		// the pattern as-is; expansion happens later so the pattern
		// stays literal in the description (matches load-credential
		// where the PATH is also lazy).
		pat := strings.TrimSpace(expandEnvVars(value, serviceArg))
		if pat == "" {
			return fmt.Errorf("import-credential: empty pattern")
		}
		if glob, rename, renamed := strings.Cut(pat, ":"); renamed {
			// GLOB:NEW, as systemd's ImportCredential=GLOB:NEW: NEW
			// replaces the name, or the part of it before a trailing *.
			if glob == "" || !exCredGlobValid(glob) || !exCredNameValid(rename) {
				// Such a value loaded before, as a pattern that could match
				// only a file with a colon in its name: warned about and
				// left out, not refused (STABILITY.md).
				if OnIgnoredSetting != nil {
					OnIgnoredSetting(desc.Name, setting, value, "want a credential name or a glob with one trailing * "+
						"before the colon, and a credential name after it")
				}
				break
			}
		}
		if op == OpEquals {
			desc.ImportCredentials = []string{pat}
		} else {
			desc.ImportCredentials = append(desc.ImportCredentials, pat)
		}
	case "notify-access":
		n, err := service.ParseNotifyAccess(strings.TrimSpace(value))
		if err != nil {
			return err
		}
		desc.NotifyAccess = n
		desc.NotifyAccessSet = true
	case "socket-protocol":
		switch v := strings.TrimSpace(value); v {
		case "", "tcp":
			desc.SocketProtocol = ""
		case "mptcp", "mptcp-auto":
			desc.SocketProtocol = v
		default:
			return fmt.Errorf("socket-protocol: want mptcp or mptcp-auto, not %q (sctp and udplite are not supported)", v)
		}
	case "reload-notify":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("reload-notify: %w", err)
		}
		desc.ReloadNotify = b
	case "socket-reuseport":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("socket-reuseport: %w", err)
		}
		desc.SocketReusePort = b
	case "start-on-boot-sec", "start-on-unit-active-sec", "start-on-active-sec", "start-on-unit-inactive-sec":
		d, err := time.ParseDuration(strings.TrimSpace(value))
		if err != nil || d < 0 {
			return fmt.Errorf("%s: want a duration >= 0 (%q)", setting, value)
		}
		switch setting {
		case "start-on-boot-sec":
			desc.StartOnBootSec, desc.StartOnBootMore = addTime(op, desc.StartOnBootSec, desc.StartOnBootMore, d)
		case "start-on-active-sec":
			desc.StartOnActiveSec, desc.StartOnActiveMore = addTime(op, desc.StartOnActiveSec, desc.StartOnActiveMore, d)
		default:
			// Below a second it would start a job without pause, a
			// failing one included: refused.
			if d > 0 && d < time.Second {
				return fmt.Errorf("%s: %v is under a second", setting, d)
			}
			if setting == "start-on-unit-active-sec" {
				desc.StartOnUnitActiveSec = d
			} else {
				desc.StartOnUnitInactiveSec = d
			}
		}
	case "start-on-calendar-randomized-delay":
		d, err := time.ParseDuration(strings.TrimSpace(value))
		if err != nil || d < 0 {
			return fmt.Errorf("start-on-calendar-randomized-delay: want a duration >= 0 (%q)", value)
		}
		desc.StartOnCalendarRandomizedDelay = d
	case "start-on-calendar-randomized-offset":
		d, err := time.ParseDuration(strings.TrimSpace(value))
		if err != nil || d < 0 {
			return fmt.Errorf("start-on-calendar-randomized-offset: want a duration >= 0 (%q)", value)
		}
		desc.StartOnCalendarRandomizedOffset = d
	case "start-on-calendar-fixed-random-delay", "start-on-clock-change", "start-on-timezone-change":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		switch setting {
		case "start-on-calendar-fixed-random-delay":
			desc.StartOnCalendarFixedRandomDelay = b
		case "start-on-clock-change":
			desc.StartOnClockChange = b
		default:
			desc.StartOnTimezoneChange = b
		}
	case "start-on-calendar-persistent":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("start-on-calendar-persistent: %w", err)
		}
		desc.StartOnCalendarPersistent = b
	case "start-on-calendar-wake":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("start-on-calendar-wake: %w", err)
		}
		desc.StartOnCalendarWake = b
	case "start-on-calendar":
		v := strings.TrimSpace(value)
		if v != "" {
			if _, err := service.ParseCalendar(v); err != nil {
				return fmt.Errorf("start-on-calendar: %w", err)
			}
		}
		switch {
		case op != OpPlusEqual:
			desc.StartOnCalendar, desc.StartOnCalendarMore = v, nil
		case v == "":
		case desc.StartOnCalendar == "":
			desc.StartOnCalendar = v
		default:
			desc.StartOnCalendarMore = append(desc.StartOnCalendarMore, v)
		}
	case "start-on-mount":
		// Two forms: the launchd boolean, and a path — which is the one
		// anybody actually wants, since "every mount on the system"
		// fires for each tmpfs, bind mount and container mount too.
		switch value {
		case "yes", "true", "1", "on":
			desc.StartOnMount = "*"
		case "no", "false", "0", "off":
			desc.StartOnMount = ""
		default:
			path := expandEnvVars(value, serviceArg)
			if !strings.HasPrefix(path, "/") {
				return fmt.Errorf("start-on-mount: expected yes|no or an "+
					"absolute path, got %q", value)
			}
			// As the mount table names it, to be found there.
			desc.StartOnMount = filepath.Clean(path)
		}
	case "socket-accept":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("socket-accept: %w", err)
		}
		desc.SocketAccept = b
	case "socket-multicast-group":
		if value == "" {
			return fmt.Errorf("socket-multicast-group: empty value")
		}
		desc.SocketMulticastGroup = expandEnvVars(value, serviceArg)
	case "guess-main-pid":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("guess-main-pid: %w", err)
		}
		desc.GuessMainPID = b
	case "sandbox-hooks":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("sandbox-hooks: %w", err)
		}
		desc.SandboxHooks = b
	case "remain-after-exit":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("remain-after-exit: %w", err)
		}
		desc.RemainAfterExit = b
	case "utmp-mode":
		v := strings.ToLower(strings.TrimSpace(value))
		switch v {
		case "", "init", "login", "user":
			desc.UtmpMode = v
		default:
			return fmt.Errorf("utmp-mode: expected init|login|user, got %q", value)
		}
	case "restrict-address-families":
		// Whitespace-separated allow-list of AF_* tokens or numeric
		// values. Presence of the directive (even with an empty value)
		// enables the check; empty = deny all, non-empty = allow only
		// the listed families. Matches systemd RestrictAddressFamilies=.
		items := strings.Fields(expandEnvVars(value, serviceArg))
		if op == OpEquals {
			desc.RestrictAddressFamilies = items
		} else {
			desc.RestrictAddressFamilies = append(desc.RestrictAddressFamilies, items...)
		}
		desc.RestrictAFEnabled = true

	case "runtime-directory", "state-directory", "cache-directory",
		"logs-directory", "configuration-directory":
		names, err := parseServiceDirNames(setting, value, serviceArg)
		if err != nil {
			return err
		}
		switch setting {
		case "runtime-directory":
			desc.RuntimeDirs = names
		case "state-directory":
			desc.StateDirs = names
		case "cache-directory":
			desc.CacheDirs = names
		case "logs-directory":
			desc.LogsDirs = names
		case "configuration-directory":
			desc.ConfigDirs = names
		}

	case "runtime-directory-mode", "state-directory-mode",
		"cache-directory-mode", "logs-directory-mode",
		"configuration-directory-mode":
		m, err := parseDirMode(setting, value)
		if err != nil {
			return err
		}
		switch setting {
		case "runtime-directory-mode":
			desc.RuntimeDirMode = m
		case "state-directory-mode":
			desc.StateDirMode = m
		case "cache-directory-mode":
			desc.CacheDirMode = m
		case "logs-directory-mode":
			desc.LogsDirMode = m
		case "configuration-directory-mode":
			desc.ConfigDirMode = m
		}

	case "runtime-directory-preserve":
		switch value {
		case "no":
			desc.RuntimeDirPreserve = 0
		case "yes":
			desc.RuntimeDirPreserve = 1
		case "restart":
			desc.RuntimeDirPreserve = 2
		default:
			return fmt.Errorf("invalid runtime-directory-preserve: %q (expected no, yes, or restart)", value)
		}

	case "wants-mounts-for":
		// Each line adds its paths, as WantsMountsFor= does; an empty
		// value clears the list.
		fields := strings.Fields(value)
		if len(fields) == 0 {
			desc.WantsMountsFor = nil
			break
		}
		for _, p := range fields {
			if !filepath.IsAbs(p) {
				return fmt.Errorf("wants-mounts-for: path must be absolute: %q", p)
			}
			p = filepath.Clean(p)
			if !slices.Contains(desc.WantsMountsFor, p) {
				desc.WantsMountsFor = append(desc.WantsMountsFor, p)
			}
		}
	case "start-on-path-exists", "start-on-path-exists-glob", "start-on-path-changed",
		"start-on-path-modified", "start-on-directory-not-empty":
		if !filepath.IsAbs(value) {
			return fmt.Errorf("%s: path must be absolute: %q", setting, value)
		}
		if setting == "start-on-path-exists-glob" && len(posixglob.ExpandBraces(value)) > maxPathGlobPatterns {
			return fmt.Errorf("%s: the braces of %q make more than %d patterns", setting, value, maxPathGlobPatterns)
		}
		trigger := map[string]int{"start-on-path-exists": 1, "start-on-path-changed": 2,
			"start-on-path-modified": 3, "start-on-directory-not-empty": 4, "start-on-path-exists-glob": 5}[setting]
		if op != OpPlusEqual {
			kept := desc.StartOnPaths[:0:0]
			for _, s := range desc.StartOnPaths {
				if s.Trigger != trigger {
					kept = append(kept, s)
				}
			}
			desc.StartOnPaths = kept
		}
		desc.StartOnPaths = append(desc.StartOnPaths, service.StartOnPathSpec{Path: value, Trigger: trigger})

	case "start-on-path-rerun":
		b, err := parseBool(value)
		if err != nil {
			return err
		}
		desc.StartOnPathRerun = b

	case "start-on-path-limit":
		v := strings.TrimSpace(value)
		if b, err := parseBool(v); err == nil && !b {
			desc.StartOnPathLimit = service.PathLimit{Burst: -1}
			break
		}
		burst, interval, _ := strings.Cut(v, "/")
		n, err := strconv.ParseUint(burst, 10, 31)
		d, derr := time.ParseDuration(interval)
		if err != nil || derr != nil || n == 0 || d <= 0 {
			return fmt.Errorf("start-on-path-limit: want BURST/INTERVAL, 200/2s, or no (%q)", value)
		}
		desc.StartOnPathLimit = service.PathLimit{Burst: int(n), Interval: d}

	case "start-on-path-make-directory":
		// yes is systemd's default mode, 0755; no creates nothing; an
		// octal mode is DirectoryMode=.
		v := strings.TrimSpace(value)
		if b, err := parseBool(v); err == nil {
			desc.StartOnPathMkdir = 0
			if b {
				desc.StartOnPathMkdir = 0o755
			}
		} else if m, err := strconv.ParseUint(v, 8, 32); err == nil && m <= 0o7777 {
			desc.StartOnPathMkdir = uint32(m)
		} else {
			return fmt.Errorf("start-on-path-make-directory: want yes, no or an octal mode up to 7777 (%q)", value)
		}

	case "ioprio":
		// A value the loader cannot read is warned about and left out,
		// not refused: such a file loaded before, and a description
		// that stops loading at an update is worse than a priority not
		// set (STABILITY.md). What it must not do is what it did:
		// "be:9" ran at level 0, the highest of its class.
		if err := validateIOPrio(value); err != nil {
			if OnIgnoredSetting != nil {
				OnIgnoredSetting(desc.Name, setting, value, err.Error())
			}
			break
		}
		desc.IOPrio = value

	case "cgroup", "run-in-cgroup":
		desc.CgroupPath = value
	case "delegate":
		// yes/no, or a controller list. A list is the narrower and
		// usually better answer: delegating `memory` to a worker pool
		// says what it may do, where `yes` hands over everything the
		// parent happens to have and changes meaning when the parent does.
		if b, err := parseBool(strings.TrimSpace(value)); err == nil {
			desc.Delegate = b
			desc.DelegateControllers = nil
		} else {
			ctrls := strings.FieldsFunc(value, func(r rune) bool {
				return r == ',' || r == ' ' || r == '\t'
			})
			if len(ctrls) == 0 {
				return fmt.Errorf("delegate: expected yes/no or a controller list, got %q", value)
			}
			for _, c := range ctrls {
				for _, r := range c {
					if (r < 'a' || r > 'z') && r != '_' {
						return fmt.Errorf("delegate: %q is not a cgroup controller name", c)
					}
				}
			}
			desc.Delegate = true
			desc.DelegateControllers = ctrls
		}

	case "delegate-subgroup":
		v := strings.TrimSpace(value)
		if v != "" && !process.ValidSubgroupName(v) {
			return fmt.Errorf("delegate-subgroup: %q is not a cgroup name of its own (no '/', no leading '_' or '.', "+
				"not a kernel file such as cgroup.procs or memory.max)", v)
		}
		desc.DelegateSubgroup = v

	case "slice":
		// Systemd-style hierarchical grouping. Value is a bare name
		// (e.g. "system.slice") — no leading slash, no expansion beyond
		// trimming so operator can't accidentally embed a variable that
		// escapes the cgroup root.
		desc.Slice = strings.TrimSpace(value)

	// Cgroup v2 resource limits — dedicated settings for common controllers.
	// Values are written as-is to the corresponding cgroup v2 knob file.
	case "cgroup-memory-max":
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{File: "memory.max", Value: value})
	case "cgroup-memory-high":
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{File: "memory.high", Value: value})
	case "cgroup-memory-min":
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{File: "memory.min", Value: value})
	case "cgroup-memory-low":
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{File: "memory.low", Value: value})
	case "cgroup-swap-max":
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{File: "memory.swap.max", Value: value})
	case "cgroup-pids-max":
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{File: "pids.max", Value: value})
	case "cgroup-cpu-weight":
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{File: "cpu.weight", Value: value})
	case "cgroup-cpu-max":
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{File: "cpu.max", Value: value})
	case "cgroup-io-weight":
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{File: "io.weight", Value: value})
	case "cgroup-io-read-bandwidth-max", "cgroup-io-write-bandwidth-max",
		"cgroup-io-read-iops-max", "cgroup-io-write-iops-max",
		"cgroup-io-device-weight", "cgroup-io-device-latency-target":
		cs, err := parseIODeviceSetting(setting, expandEnvVars(value, serviceArg))
		if err != nil {
			return err
		}
		desc.CgroupSettings = append(desc.CgroupSettings, cs)
	case "cgroup-cpuset-cpus":
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{File: "cpuset.cpus", Value: value})
	case "cgroup-cpuset-mems":
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{File: "cpuset.mems", Value: value})
	case "cgroup-hugetlb":
		// Format: "size value" e.g. "2MB 8M" → hugetlb.2MB.max = 8M. The
		// kernel reads the value as bytes, not pages.
		parts := strings.SplitN(value, " ", 2)
		if len(parts) != 2 {
			return fmt.Errorf("cgroup-hugetlb requires 'size value' (e.g., '2MB 8M')")
		}
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{
			File:  "hugetlb." + strings.TrimSpace(parts[0]) + ".max",
			Value: strings.TrimSpace(parts[1]),
		})

	// Generic cgroup v2 setting: write any controller knob.
	// Format: cgroup-setting = <file> <value>
	case "cgroup-setting":
		parts := strings.SplitN(value, " ", 2)
		if len(parts) != 2 {
			return fmt.Errorf("cgroup-setting requires '<file> <value>'")
		}
		desc.CgroupSettings = append(desc.CgroupSettings, CgroupSetting{
			File:  strings.TrimSpace(parts[0]),
			Value: strings.TrimSpace(parts[1]),
		})

	case "slice-setting":
		s, err := parseSliceSetting(value)
		if err != nil {
			return err
		}
		desc.SliceSettings = append(desc.SliceSettings, s)

	case "cpu-affinity":
		cpus, err := ParseCPUAffinity(value)
		if err != nil {
			return fmt.Errorf("invalid cpu-affinity: %v", err)
		}
		desc.CPUAffinity = cpus

	case "sched-policy":
		pol, err := parseSchedPolicy(value)
		if err != nil {
			return err
		}
		desc.SchedPolicy = pol
		desc.SchedPolicySet = true

	case "sched-priority":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("sched-priority: %w", err)
		}
		if n < 1 || n > 99 {
			return fmt.Errorf("sched-priority %d out of range 1..99", n)
		}
		desc.SchedPriority = uint32(n)

	case "sched-runtime":
		ns, err := parseSchedDuration(value)
		if err != nil {
			return fmt.Errorf("sched-runtime: %w", err)
		}
		desc.SchedRuntime = ns
	case "sched-deadline":
		ns, err := parseSchedDuration(value)
		if err != nil {
			return fmt.Errorf("sched-deadline: %w", err)
		}
		desc.SchedDeadline = ns
	case "sched-period":
		ns, err := parseSchedDuration(value)
		if err != nil {
			return fmt.Errorf("sched-period: %w", err)
		}
		desc.SchedPeriod = ns

	case "sched-reset-on-fork":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("sched-reset-on-fork: %w", err)
		}
		desc.SchedResetOnFork = b
		desc.SchedResetOnForkSet = true

	case "mlockall":
		flags, err := parseMlockallFlags(value)
		if err != nil {
			return err
		}
		desc.MlockallFlags = flags

	case "numa-mempolicy":
		mode, err := parseMempolicyMode(value)
		if err != nil {
			return err
		}
		desc.NumaMempolicy = mode
		desc.NumaMempolicySet = true

	case "numa-nodes":
		nodes, err := ParseCPUAffinity(value) // same numeric-list grammar
		if err != nil {
			return fmt.Errorf("numa-nodes: %w", err)
		}
		desc.NumaNodes = nodes

	case "rlimit-nofile":
		lim, err := parseRlimit(value)
		if err != nil {
			return fmt.Errorf("invalid rlimit-nofile: %v", err)
		}
		desc.RlimitNofile = lim

	case "rlimit-core":
		lim, err := parseRlimit(value)
		if err != nil {
			return fmt.Errorf("invalid rlimit-core: %v", err)
		}
		desc.RlimitCore = lim

	case "rlimit-data":
		lim, err := parseRlimit(value)
		if err != nil {
			return fmt.Errorf("invalid rlimit-data: %v", err)
		}
		desc.RlimitData = lim

	case "rlimit-memlock":
		lim, err := parseRlimit(value)
		if err != nil {
			return fmt.Errorf("invalid rlimit-memlock: %v", err)
		}
		desc.RlimitMemlock = lim

	case "rlimit-cpu", "rlimit-fsize", "rlimit-stack", "rlimit-rss", "rlimit-nproc",
		"rlimit-locks", "rlimit-sigpending", "rlimit-msgqueue", "rlimit-nice",
		"rlimit-rtprio", "rlimit-rttime":
		lim, err := parseRlimit(value)
		if err != nil {
			return fmt.Errorf("invalid %s: %v", setting, err)
		}
		if lim[0] > lim[1] {
			// setrlimit(2) refuses it with EINVAL when the service starts;
			// said here, it is a load error naming the line.
			return fmt.Errorf("invalid %s: soft limit %d is above the hard limit %d", setting, lim[0], lim[1])
		}
		if desc.Rlimits == nil {
			desc.Rlimits = map[int][2]uint64{}
		}
		desc.Rlimits[rlimitResources[setting]] = *lim

	case "rlimit-as", "rlimit-addrspace":
		lim, err := parseRlimit(value)
		if err != nil {
			return fmt.Errorf("invalid rlimit-as: %v", err)
		}
		desc.RlimitAs = lim

	// The three below are validated here: the loader used to drop a
	// value it could not parse without a word, so one misspelt name
	// left the service without any of the confinement it declared.
	case "capabilities":
		if _, err := process.ParseCapabilities(value); err != nil {
			return err
		}
		desc.Capabilities = appendWords(desc.Capabilities, value, op)

	case "capability-bounding-set":
		// Positive list of capabilities to retain in CapBnd. Every
		// other cap is dropped via PR_CAPBSET_DROP in slinit-runner
		// before exec. systemd-style `~` drop prefix is not supported
		// in this first cut — narrow to what's named, full stop.
		// "none", alone, is the empty set; += onto it adds to the empty
		// set. It cannot be added to a list, nor share a value with a
		// name: either would say "keep these" and "keep nothing" at once.
		if strings.EqualFold(strings.TrimSpace(value), "none") {
			if op == OpPlusEqual && desc.CapabilityBoundingSet != "" {
				return fmt.Errorf("capability-bounding-set: none cannot be added to a list of capabilities")
			}
			desc.CapabilityBoundingSet, desc.CapabilityBoundingNone = "", true
			break
		}
		if _, err := process.ParseCapabilities(value); err != nil {
			return err
		}
		desc.CapabilityBoundingSet = appendWords(desc.CapabilityBoundingSet, value, op)
		desc.CapabilityBoundingNone = false

	case "securebits":
		if _, err := process.ParseSecurebits(value); err != nil {
			return err
		}
		desc.Securebits = appendWords(desc.Securebits, value, op)

	case "inittab-id":
		desc.InittabID = value
	case "inittab-line":
		desc.InittabLine = value

	case "load-options":
		for _, opt := range strings.Fields(value) {
			switch opt {
			case "export-passwd-vars":
				desc.ExportPasswdVars = true
			case "export-service-name":
				desc.ExportServiceName = true
			case "sub-vars":
				// Always on in slinit, silently accept
			}
		}

	// Extra commands (OpenRC-style custom actions)
	// Format: extra-command = <action-name> <command> [args...]
	// The first word is the action name, the rest is the command to run.
	case "extra-command":
		parts := strings.Fields(expandEnvVarsForCommand(value, serviceArg))
		if len(parts) < 2 {
			return fmt.Errorf("extra-command requires an action name and a command")
		}
		actionName := parts[0]
		cmd := splitCommand(strings.Join(parts[1:], " "))
		if desc.ExtraCommands == nil {
			desc.ExtraCommands = make(map[string][]string)
		}
		desc.ExtraCommands[actionName] = cmd
	case "extra-started-command":
		parts := strings.Fields(expandEnvVarsForCommand(value, serviceArg))
		if len(parts) < 2 {
			return fmt.Errorf("extra-started-command requires an action name and a command")
		}
		actionName := parts[0]
		cmd := splitCommand(strings.Join(parts[1:], " "))
		if desc.ExtraStartedCommands == nil {
			desc.ExtraStartedCommands = make(map[string][]string)
		}
		desc.ExtraStartedCommands[actionName] = cmd

	// Control commands (runit-style custom signal handlers)
	// Format: control-command-HUP = /path/to/script
	default:
		if strings.HasPrefix(setting, "control-command-") {
			sigName := strings.ToUpper(setting[len("control-command-"):])
			cur := desc.ControlCommands[sigName]
			priv := desc.Privileged.Control[sigName]
			if err := setPrivilegedCommand(&cur, &priv, setting, value, op, serviceArg); err != nil {
				return err
			}
			if len(cur) > 0 {
				if desc.ControlCommands == nil {
					desc.ControlCommands = make(map[string][]string)
				}
				desc.ControlCommands[sigName] = cur
				if desc.Privileged.Control == nil {
					desc.Privileged.Control = make(map[string]bool)
				}
				desc.Privileged.Control[sigName] = priv
			}
			return nil
		}
		// systemd-style start predicates: condition-* / assert-*.
		if pred, ok, perr := parsePredicate(setting, value, serviceArg); perr != nil {
			return perr
		} else if ok {
			desc.Predicates = append(desc.Predicates, pred)
			return nil
		}
		return fmt.Errorf("unknown setting: %s", setting)
	}

	return nil
}

func applyType(desc *ServiceDescription, value string) error {
	switch strings.ToLower(value) {
	case "process":
		desc.Type = service.TypeProcess
	case "bgprocess":
		desc.Type = service.TypeBGProcess
	case "scripted":
		desc.Type = service.TypeScripted
	case "internal":
		desc.Type = service.TypeInternal
	case "triggered":
		desc.Type = service.TypeTriggered
	default:
		return fmt.Errorf("unknown service type: %s", value)
	}
	desc.TypeExplicit = true
	return nil
}

func applyRestart(desc *ServiceDescription, value string) error {
	switch strings.ToLower(value) {
	case "yes", "true":
		desc.AutoRestart = service.RestartAlways
	case "no", "false":
		desc.AutoRestart = service.RestartNever
	case "on-failure":
		desc.AutoRestart = service.RestartOnFailure
	case "on-success":
		desc.AutoRestart = service.RestartOnSuccess
	default:
		return fmt.Errorf("invalid restart value: %s (expected yes/no/on-failure/on-success)", value)
	}
	return nil
}

func applyLogType(desc *ServiceDescription, value string) error {
	desc.logTypeExplicit = true
	switch strings.ToLower(value) {
	case "none":
		desc.LogType = service.LogNone
	case "file":
		desc.LogType = service.LogToFile
	case "buffer":
		desc.LogType = service.LogToBuffer
	case "pipe":
		desc.LogType = service.LogToPipe
	case "command":
		desc.LogType = service.LogToCommand
	case "journal":
		desc.LogType = service.LogToJournal
	default:
		return fmt.Errorf("unknown log type: %s", value)
	}
	return nil
}

func applyOptions(desc *ServiceDescription, value string, append bool) error {
	if !append {
		// = replaces the flags options sets, not those of other
		// settings: no-boot-marker before an options line was lost.
		keep := desc.Flags.NoBootMarker
		desc.Flags = service.ServiceFlags{}
		desc.Flags.NoBootMarker = keep
	}
	for _, opt := range strings.Fields(value) {
		switch opt {
		case "runs-on-console":
			desc.Flags.RunsOnConsole = true
		case "starts-on-console":
			desc.Flags.StartsOnConsole = true
		case "shares-console":
			desc.Flags.SharesConsole = true
		case "pass-cs-fd":
			desc.Flags.PassCSFD = true
		case "start-interruptible":
			desc.Flags.StartInterruptible = true
		case "skippable":
			desc.Flags.Skippable = true
		case "signal-process-only":
			desc.Flags.SignalProcessOnly = true
		case "always-chain":
			desc.Flags.AlwaysChain = true
		case "stops-last":
			desc.Flags.StopsLast = true
		case "kill-all-on-stop":
			desc.Flags.KillAllOnStop = true
		case "unmask-intr":
			desc.Flags.UnmaskIntr = true
		case "starts-rwfs":
			desc.Flags.RWReady = true
		case "starts-log":
			desc.Flags.LogReady = true
		case "no-new-privs":
			desc.NoNewPrivs = true
		default:
			return fmt.Errorf("unknown option: %s", opt)
		}
	}
	return nil
}

// splitCommand splits a command string into parts, respecting quotes.
// A quoted run starts a word even when it is empty, so `""` is an empty
// argument, as in dinit's read_setting_value; it used to vanish, which
// shifted every later argument of a command such as `prog "" file`.
// validEnvName reports whether k is a name an environment variable can
// have: a letter or _ first, then letters, digits and _.
func validEnvName(k string) bool {
	if k == "" {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || i > 0 && c >= '0' && c <= '9' {
			continue
		}
		return false
	}
	return true
}

func splitCommand(cmd string) []string {
	// Fast-path: no quotes, escapes, or NUL separators → use strings.Fields
	if strings.IndexByte(cmd, '"') < 0 &&
		strings.IndexByte(cmd, '\'') < 0 &&
		strings.IndexByte(cmd, '\\') < 0 &&
		strings.IndexByte(cmd, wordSplitSep) < 0 {
		return strings.Fields(cmd)
	}

	// Slow path: handle quotes and escapes
	parts := make([]string, 0, 8)
	var current strings.Builder
	current.Grow(len(cmd) / 4) // estimate average arg length
	inQuote := false
	quoteChar := byte(0)
	escaped := false
	inWord := false // a word has started, perhaps with an empty quote

	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]

		if escaped {
			current.WriteByte(ch)
			escaped = false
			inWord = true
			continue
		}

		if ch == '\\' {
			escaped = true
			continue
		}

		if inQuote {
			if ch == quoteChar {
				inQuote = false
			} else {
				current.WriteByte(ch)
			}
			continue
		}

		if ch == '"' || ch == '\'' {
			inQuote = true
			quoteChar = ch
			inWord = true
			continue
		}

		// A blank, or a NUL: the word-split boundary from $/NAME
		// expansion.
		if ch == ' ' || ch == '\t' || ch == wordSplitSep {
			if inWord {
				parts = append(parts, current.String())
				current.Reset()
				inWord = false
			}
			continue
		}

		current.WriteByte(ch)
		inWord = true
	}

	if inWord {
		parts = append(parts, current.String())
	}

	return parts
}

// parseBool parses a boolean value (yes/true/no/false).
func parseBool(value string) (bool, error) {
	switch strings.ToLower(value) {
	case "yes", "true", "1":
		return true, nil
	case "no", "false", "0":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean value: %s (expected yes/no/true/false)", value)
	}
}

// parseDuration parses a duration value in seconds (as a decimal number).
func parseDuration(value string) (time.Duration, error) {
	f, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid duration: %w", err)
	}
	if f < 0 {
		return 0, fmt.Errorf("duration must be non-negative")
	}
	return secondsToDuration(f)
}

// secondsToDuration converts a number of seconds to a Duration.
// ParseFloat accepts "nan", "inf"/"infinity" and "1e300", and converting
// an infinity — or anything past ~292 years — gave math.MinInt64: a
// negative duration that passed every "< 0" check already made and that
// the service code then read as the opposite of what was written (a
// huge restart-limit-interval let every restart through). Such values
// now saturate at the longest Duration, which is what "infinity" means
// for a timeout or an interval; NaN means nothing and is refused.
//
// The ceiling is 1<<62 - 1 ns (about 146 years) rather than MaxInt64,
// so the service code can still add two such values (a restart delay
// and its step, or its jitter) without overflowing: 2*(1<<62 - 1) fits,
// 2*(1<<62) does not.
const maxConfigDuration = time.Duration(1<<62 - 1)

func secondsToDuration(f float64) (time.Duration, error) {
	if math.IsNaN(f) {
		return 0, fmt.Errorf("not a number of seconds")
	}
	if f < 0 {
		return 0, fmt.Errorf("duration must be non-negative")
	}
	if math.IsInf(f, 1) || f*float64(time.Second) >= float64(maxConfigDuration) {
		return maxConfigDuration, nil
	}
	return time.Duration(f * float64(time.Second)), nil
}

// parseSchedPolicy maps a config string to a Linux SCHED_* constant.
// Accepts both the kernel name (fifo, rr, batch, idle, deadline, other)
// and conventional aliases (realtime → fifo, normal → other).
func parseSchedPolicy(value string) (uint32, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "other", "normal":
		return unix.SCHED_NORMAL, nil
	case "fifo", "realtime":
		return unix.SCHED_FIFO, nil
	case "rr":
		return unix.SCHED_RR, nil
	case "batch":
		return unix.SCHED_BATCH, nil
	case "idle":
		return unix.SCHED_IDLE, nil
	case "deadline":
		return unix.SCHED_DEADLINE, nil
	default:
		return 0, fmt.Errorf("sched-policy: unknown policy %q (expected one of fifo, rr, batch, idle, deadline, other)", value)
	}
}

// parseSchedDuration accepts Go duration syntax ("500us", "10ms",
// "100ns") or a bare nanosecond integer, and returns the value in
// nanoseconds. SCHED_DEADLINE expresses everything in ns, so we
// normalise here and store ns directly in the description.
func parseSchedDuration(value string) (uint64, error) {
	if d, err := time.ParseDuration(value); err == nil {
		if d <= 0 {
			return 0, fmt.Errorf("must be > 0")
		}
		return uint64(d.Nanoseconds()), nil
	}
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q (expected Go duration like 5ms or a bare ns integer)", value)
	}
	if n == 0 {
		return 0, fmt.Errorf("must be > 0")
	}
	return n, nil
}

// parseMlockallFlags accepts the symbolic names current/future/both/onfault
// (combinable with '+' or ',') and returns the mlockall(2) bitmask.
// "both" is shorthand for current+future.
func parseMlockallFlags(value string) (int, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return 0, fmt.Errorf("mlockall: empty value")
	}
	if value == "no" || value == "off" || value == "0" {
		return 0, nil
	}
	var out int
	for _, part := range strings.FieldsFunc(value, func(r rune) bool {
		return r == '+' || r == ',' || r == ' '
	}) {
		switch part {
		case "current":
			out |= unix.MCL_CURRENT
		case "future":
			out |= unix.MCL_FUTURE
		case "both", "yes", "on":
			out |= unix.MCL_CURRENT | unix.MCL_FUTURE
		case "onfault":
			out |= unix.MCL_ONFAULT
		default:
			return 0, fmt.Errorf("mlockall: unknown flag %q (expected current|future|both|onfault)", part)
		}
	}
	if out == 0 {
		return 0, fmt.Errorf("mlockall: no valid flags in %q", value)
	}
	return out, nil
}

// golang.org/x/sys/unix names MPOL_DEFAULT through MPOL_LOCAL but stops
// there, so the two newer modes are spelled out. The values are read
// from the kernel's own enum (linux/mempolicy.h: DEFAULT, PREFERRED,
// BIND, INTERLEAVE, LOCAL, PREFERRED_MANY, WEIGHTED_INTERLEAVE, MAX),
// not guessed: unix.MPOL_MAX is 7, which is the cross-check that these
// two are 5 and 6 and that nothing sits between them.
//
// preferred-many needs Linux 5.15, weighted-interleave needs 6.9. The
// latter takes its weights from the kernel's weighted_interleave sysfs
// files, so there is nothing further to configure here.
const (
	mpolPreferredMany      uint32 = 5
	mpolWeightedInterleave uint32 = 6
)

// parseMempolicyMode maps a config string to a Linux MPOL_* constant.
func parseMempolicyMode(value string) (uint32, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "default":
		return unix.MPOL_DEFAULT, nil
	case "bind":
		return unix.MPOL_BIND, nil
	case "preferred":
		return unix.MPOL_PREFERRED, nil
	case "interleave":
		return unix.MPOL_INTERLEAVE, nil
	case "local":
		return unix.MPOL_LOCAL, nil
	case "preferred-many":
		return mpolPreferredMany, nil
	case "weighted-interleave":
		return mpolWeightedInterleave, nil
	default:
		return 0, fmt.Errorf("numa-mempolicy: unknown mode %q (expected bind|preferred|preferred-many|interleave|weighted-interleave|local|default)", value)
	}
}

// parseReadyNotification parses a ready-notification value.
// Supported formats: "pipefd:N" or "pipevar:VARNAME".
func parseReadyNotification(desc *ServiceDescription, value string) error {
	// Each form replaces an earlier one.
	desc.ReadyNotifyFD, desc.ReadyNotifyVar, desc.ReadyNotifySD = -1, "", false
	if value == "sd-notify" {
		desc.ReadyNotifySD = true
		return nil
	}
	if strings.HasPrefix(value, "pipefd:") {
		fdStr := value[7:]
		fd, err := strconv.Atoi(fdStr)
		if err != nil || fd < 0 {
			return fmt.Errorf("invalid pipefd value: %s", fdStr)
		}
		desc.ReadyNotifyFD = fd
		return nil
	}
	if strings.HasPrefix(value, "pipevar:") {
		varName := value[8:]
		if varName == "" {
			return fmt.Errorf("empty pipevar variable name")
		}
		desc.ReadyNotifyVar = varName
		return nil
	}
	return fmt.Errorf("unrecognised ready-notification setting: %s (expected pipefd:N, pipevar:VARNAME or sd-notify)", value)
}

// parseRlimit parses an rlimit value. Formats: "N" (both soft and hard),
// "soft:hard", or "unlimited".
// rlimitResources are the resource limits beyond the five with settings
// of their own (nofile, core, data, as, memlock), each taking the same
// spec in the kernel's own unit: seconds for cpu, microseconds for
// rttime, the raw 0..40 value for nice (20 - the lowest nice level
// allowed), counts or bytes for the rest.
var rlimitResources = map[string]int{
	"rlimit-cpu":        unix.RLIMIT_CPU,
	"rlimit-fsize":      unix.RLIMIT_FSIZE,
	"rlimit-stack":      unix.RLIMIT_STACK,
	"rlimit-rss":        unix.RLIMIT_RSS,
	"rlimit-nproc":      unix.RLIMIT_NPROC,
	"rlimit-locks":      unix.RLIMIT_LOCKS,
	"rlimit-sigpending": unix.RLIMIT_SIGPENDING,
	"rlimit-msgqueue":   unix.RLIMIT_MSGQUEUE,
	"rlimit-nice":       unix.RLIMIT_NICE,
	"rlimit-rtprio":     unix.RLIMIT_RTPRIO,
	"rlimit-rttime":     unix.RLIMIT_RTTIME,
}

func parseRlimit(value string) (*[2]uint64, error) {
	const unlimited = ^uint64(0) // RLIM_INFINITY

	parseOne := func(s string) (uint64, error) {
		s = strings.TrimSpace(s)
		if strings.ToLower(s) == "unlimited" {
			return unlimited, nil
		}
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid rlimit value: %s", s)
		}
		return n, nil
	}

	if idx := strings.IndexByte(value, ':'); idx >= 0 {
		soft, err := parseOne(value[:idx])
		if err != nil {
			return nil, err
		}
		hard, err := parseOne(value[idx+1:])
		if err != nil {
			return nil, err
		}
		return &[2]uint64{soft, hard}, nil
	}
	v, err := parseOne(value)
	if err != nil {
		return nil, err
	}
	return &[2]uint64{v, v}, nil
}

// wordSplitSep is a NUL byte used as internal marker for word-split
// boundaries introduced by the $/NAME expansion syntax.
const wordSplitSep = '\x00'

// expandEnvVarsForCommand expands environment variables with word-splitting
// support. The $/NAME and $/{NAME} syntax splits the expanded value on
// whitespace, inserting NUL byte markers at word boundaries. The caller
// (splitCommand) treats NUL as a word-split boundary.
func expandEnvVarsForCommand(s string, serviceArg *string) string {
	return expandEnvVarsImpl(s, true, serviceArg)
}

// expandRunAsArg puts a templated service's argument into run-as: $1
// and ${1}, so a template such as user-manager runs each instance as the
// user its name gives (user-manager@1000 as uid 1000), as systemd's
// User=%i does. Nothing else is expanded, and $$ stays as written: the
// user a service runs as is not the environment's to choose. Where the
// argument lands it may be neither empty, which would leave run-as unset
// and the instance running as slinit itself, root under PID 1, nor hold
// a ':', which would name the group (user-manager@1000:0, root's). One
// written into a template that has no argument is left as it is, and
// does not resolve at start. dinit reads run-as literally; this is
// slinit's.
func expandRunAsArg(v string, serviceArg *string) (string, error) {
	if serviceArg == nil {
		return v, nil
	}
	var b strings.Builder
	used := false
	for i := 0; i < len(v); i++ {
		switch {
		case strings.HasPrefix(v[i:], "$$"):
			b.WriteString("$$")
			i++
		case strings.HasPrefix(v[i:], "${1}"):
			b.WriteString(*serviceArg)
			used = true
			i += 3
		case strings.HasPrefix(v[i:], "$1"):
			b.WriteString(*serviceArg)
			used = true
			i++
		default:
			b.WriteByte(v[i])
		}
	}
	if !used {
		return v, nil
	}
	if strings.TrimSpace(*serviceArg) == "" {
		return "", fmt.Errorf("run-as: the service argument is empty, which would leave the service running as slinit itself")
	}
	if strings.Contains(*serviceArg, ":") {
		return "", fmt.Errorf("run-as: the service argument %q would choose the group", *serviceArg)
	}
	return b.String(), nil
}

// expandEnvVars expands environment variable references in a string.
// Supported syntax: $VAR, ${VAR}, $1/${1} (service arg), and $$ (literal dollar sign).
// Unset variables expand to an empty string.
func expandEnvVars(s string, serviceArg *string) string {
	return expandEnvVarsImpl(s, false, serviceArg)
}

func expandEnvVarsImpl(s string, allowWordSplit bool, serviceArg *string) string {
	// Fast path: no dollar signs means no expansion needed
	if strings.IndexByte(s, '$') < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))

	i := 0
	for i < len(s) {
		if s[i] != '$' {
			b.WriteByte(s[i])
			i++
			continue
		}

		// We have a '$'
		i++ // skip '$'
		if i >= len(s) {
			// Trailing '$' — keep it literal
			b.WriteByte('$')
			break
		}

		// $$ → literal '$'
		if s[i] == '$' {
			b.WriteByte('$')
			i++
			continue
		}

		// $1 — service argument substitution (only $1 is valid, not $2+)
		// Note: $1 is always treated as a service argument, even if followed
		// by alphanumeric chars (unlike env vars which are greedy).
		if s[i] == '1' {
			i++ // skip '1'
			if serviceArg == nil {
				// $1 without argument: silently expand to empty
				continue
			}
			b.WriteString(*serviceArg)
			continue
		}

		// $/NAME or $/{NAME} — word-splitting expansion
		wsplit := allowWordSplit && s[i] == '/'
		if wsplit {
			i++ // skip '/'
			if i >= len(s) {
				b.WriteString("$/")
				break
			}
			// $/1 — word-split service argument
			if s[i] == '1' && (i+1 >= len(s) || !isVarChar(s[i+1], false)) {
				i++ // skip '1'
				if serviceArg != nil {
					writeWordSplit(&b, *serviceArg)
				}
				continue
			}
		}

		// ${VAR}, ${VAR:-default}, ${VAR:+alt}, ${VAR-default}, ${VAR+alt},
		// $/{VAR}, $/{1} syntax
		if s[i] == '{' {
			i++ // skip '{'
			end := strings.IndexByte(s[i:], '}')
			if end < 0 {
				// No closing brace — keep literal
				if wsplit {
					b.WriteString("$/{")
				} else {
					b.WriteString("${")
				}
				continue
			}
			expr := s[i : i+end]
			i += end + 1 // skip past '}'

			// Resolve variable or service argument ($1)
			var resolved string
			if colonIdx := strings.IndexByte(expr, ':'); colonIdx >= 0 && colonIdx+1 < len(expr) && isVarName(expr[:colonIdx]) {
				// Colon variants: ${VAR:-default}, ${VAR:+alt}
				// Check unset OR empty
				varName := expr[:colonIdx]
				op := expr[colonIdx+1]
				operand := expr[colonIdx+2:]
				var val string
				var set bool
				if varName == "1" {
					if serviceArg != nil {
						val = *serviceArg
						set = true
					}
				} else {
					val, set = os.LookupEnv(varName)
				}
				switch op {
				case '-': // ${VAR:-default} — use default if unset or empty
					if !set || val == "" {
						resolved = operand
					} else {
						resolved = val
					}
				case '+': // ${VAR:+alt} — use alt if set and non-empty
					if set && val != "" {
						resolved = operand
					}
				default:
					// Unknown operator, treat as plain var name with colon
					if varName == "1" && serviceArg != nil {
						resolved = *serviceArg
					} else {
						resolved = os.Getenv(expr)
					}
				}
			} else if varName, op, operand, ok := parseNonColonOp(expr); ok {
				// Non-colon variants: ${VAR-default}, ${VAR+alt}
				// Check unset only (empty value is considered "set")
				var val string
				var set bool
				if varName == "1" {
					if serviceArg != nil {
						val = *serviceArg
						set = true
					}
				} else {
					val, set = os.LookupEnv(varName)
				}
				switch op {
				case '-': // ${VAR-default} — use default only if unset
					if !set {
						resolved = operand
					} else {
						resolved = val
					}
				case '+': // ${VAR+alt} — use alt if set (even if empty)
					if set {
						resolved = operand
					}
				}
			} else if expr == "1" {
				// ${1} — service argument
				if serviceArg != nil {
					resolved = *serviceArg
				}
			} else {
				resolved = os.Getenv(expr)
			}

			if wsplit {
				writeWordSplit(&b, resolved)
			} else {
				b.WriteString(resolved)
			}
			continue
		}

		// $VAR or $/VAR syntax: variable name is [A-Za-z_][A-Za-z0-9_]*
		start := i
		for i < len(s) && isVarChar(s[i], i == start) {
			i++
		}
		if i == start {
			// '$' followed by non-variable char — keep literal '$'
			b.WriteByte('$')
			if wsplit {
				b.WriteByte('/')
			}
			continue
		}
		name := s[start:i]
		resolved := os.Getenv(name)
		if wsplit {
			writeWordSplit(&b, resolved)
		} else {
			b.WriteString(resolved)
		}
	}

	return b.String()
}

// writeWordSplit writes a word-split expanded value to the builder.
// Whitespace in the value is replaced with NUL byte markers that splitCommand
// interprets as forced word boundaries (even mid-token).
func writeWordSplit(b *strings.Builder, val string) {
	inWS := true // start in whitespace state to trim leading whitespace
	for _, ch := range val {
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			if !inWS {
				b.WriteByte(wordSplitSep)
				inWS = true
			}
		} else {
			b.WriteRune(ch)
			inWS = false
		}
	}
	// trailing whitespace is naturally trimmed (no trailing NUL)
}

// isVarChar returns true if ch is valid in an environment variable name.
// The first character must be a letter or underscore; subsequent chars
// may also be digits.
func isVarChar(ch byte, first bool) bool {
	if ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch == '_' {
		return true
	}
	if !first && ch >= '0' && ch <= '9' {
		return true
	}
	return false
}

// isVarName reports whether s is a variable name or "1" (the service
// argument). A ':' that follows anything else belongs to the operand of a
// ${VAR-default} / ${VAR+alt}, not to a ${VAR:-default}.
func isVarName(s string) bool {
	if s == "1" {
		return true
	}
	for k := 0; k < len(s); k++ {
		if !isVarChar(s[k], k == 0) {
			return false
		}
	}
	return true
}

// parseNonColonOp checks if expr contains a non-colon operator: ${VAR-default}
// or ${VAR+alt}. Returns the variable name, operator byte, operand, and true
// if found. The variable name must be a valid identifier (or "1" for service arg).
func parseNonColonOp(expr string) (varName string, op byte, operand string, ok bool) {
	for j := 0; j < len(expr); j++ {
		if expr[j] == '-' || expr[j] == '+' {
			name := expr[:j]
			if name == "" {
				return "", 0, "", false
			}
			// Validate that name is a valid variable name or "1"
			if name != "1" {
				for k, ch := range []byte(name) {
					if !isVarChar(ch, k == 0) {
						return "", 0, "", false
					}
				}
			}
			return name, expr[j], expr[j+1:], true
		}
		// Stop scanning if we hit a char that can't be part of a var name
		// (and isn't the operator itself)
		if expr[j] != '_' &&
			!(expr[j] >= 'A' && expr[j] <= 'Z') &&
			!(expr[j] >= 'a' && expr[j] <= 'z') &&
			!(j > 0 && expr[j] >= '0' && expr[j] <= '9') &&
			expr[j] != '1' {
			return "", 0, "", false
		}
	}
	return "", 0, "", false
}

// IsValidDBusName does a permissive syntax check for a well-known
// D-Bus bus name (dot-separated segments of letters, digits, underscore
// and dash; none starts with a digit). Colon-prefixed unique names (":1.42") are
// NOT accepted here — those are runtime-assigned and never appear as
// a config-side well-known name. Rejects any whitespace or control
// character (visible early: an operator that typoed "my service"
// gets the error at parse rather than a confusing runtime failure).
func IsValidDBusName(s string) bool {
	if len(s) == 0 || len(s) > 255 {
		return false
	}
	segStart := true
	dots := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '.' {
			if segStart { // empty segment or leading dot
				return false
			}
			dots++
			segStart = true
			continue
		}
		valid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '-'
		if !segStart {
			valid = valid || (c >= '0' && c <= '9')
		}
		if !valid {
			return false
		}
		segStart = false
	}
	// Well-known names have at least one dot per the spec.
	return dots >= 1 && !segStart
}

// parseOpenFile decodes systemd's OpenFile= grammar:
//
//	PATH[:FDNAME[:OPTIONS]]
//
// FDNAME is optional (defaults to the basename); OPTIONS is a comma-
// separated list of flags the runner honours when opening the file.
// The parser only splits on ':' — validation of unknown options is
// deferred to the runner so a future kernel option surfaces there
// without a parser update.
func parseOpenFile(value string) (OpenFileSpec, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return OpenFileSpec{}, fmt.Errorf("empty spec")
	}
	parts := strings.SplitN(v, ":", 3)
	spec := OpenFileSpec{Path: parts[0]}
	if !strings.HasPrefix(spec.Path, "/") {
		return OpenFileSpec{}, fmt.Errorf("path must be absolute: %q", spec.Path)
	}
	if len(parts) > 1 && parts[1] != "" {
		spec.FDName = parts[1]
	} else {
		spec.FDName = filepath.Base(spec.Path)
	}
	if len(parts) > 2 {
		spec.Options = parts[2]
	}
	return spec, nil
}

// parseByteSize accepts an integer + optional K/M/G/T suffix (base
// 1024). Empty suffix = bytes. Used by the *-directory-quota
// directives which mirror systemd's size format.
func parseByteSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty size")
	}
	mult := int64(1)
	last := s[len(s)-1]
	switch last {
	case 'K', 'k':
		mult = 1024
		s = s[:len(s)-1]
	case 'M', 'm':
		mult = 1024 * 1024
		s = s[:len(s)-1]
	case 'G', 'g':
		mult = 1024 * 1024 * 1024
		s = s[:len(s)-1]
	case 'T', 't':
		mult = 1024 * 1024 * 1024 * 1024
		s = s[:len(s)-1]
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("byte-size parse: %w", err)
	}
	if n < 0 {
		return 0, fmt.Errorf("byte-size negative")
	}
	if n > math.MaxInt64/mult {
		return 0, fmt.Errorf("byte-size too large")
	}
	return n * mult, nil
}

// parseSignal parses a signal name or number. Names are any the kernel
// has, with or without the SIG prefix, in any case; numbers must be
// 1..64, the range rt_sigaction takes. 0 means none, as it always has.
func parseSignal(value string) (syscall.Signal, error) {
	if strings.EqualFold(value, "none") {
		return 0, nil
	}

	name := strings.ToUpper(value)
	if !strings.HasPrefix(name, "SIG") {
		name = "SIG" + name
	}
	if sig := unix.SignalNum(name); sig != 0 {
		return sig, nil
	}

	n, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("unknown signal: %s", value)
	}
	if n < 0 || n > 64 {
		return 0, fmt.Errorf("signal number %d out of range [1,64]", n)
	}
	return syscall.Signal(n), nil
}

// parseNormalExit parses an upstart-style `normal exit` value: a
// space-separated list of decimal exit codes and/or signal names
// (or numeric signal values). Examples:
//
//	normal-exit = 0 2 SIGTERM
//	normal-exit = 0 SIGUSR1 15
//
// Returns the codes and signals as separate slices. A token that
// looks like a small decimal (0–255) is interpreted as an exit code;
// anything else is run through parseSignal. Strict bounds avoid the
// ambiguity where a signal number and an exit code share a value
// (e.g. 15 = SIGTERM but also a valid exit code) — in slinit a bare
// number is always an exit code, and a signal must be named.
//
// An empty value clears the lists (useful for `normal-exit =` to
// reset, mirroring how empty `command =` resets argv).
func parseNormalExit(value string) ([]int, []syscall.Signal, error) {
	return parseExitStatusList("normal-exit", value)
}

// parseExitStatusList is normal-exit's grammar, shared with
// success-exit-status; directive names the setting in its errors.
func parseExitStatusList(directive, value string) ([]int, []syscall.Signal, error) {
	tokens := strings.Fields(value)
	if len(tokens) == 0 {
		return nil, nil, nil
	}

	var codes []int
	var sigs []syscall.Signal

	for _, tok := range tokens {
		// Try as exit code first when the token is bare digits.
		// Signals must be named (SIGTERM, TERM) to avoid the
		// number-vs-signal ambiguity.
		if n, err := strconv.Atoi(tok); err == nil {
			if n < 0 || n > 255 {
				return nil, nil, fmt.Errorf("%s: exit code %d out of range [0,255]", directive, n)
			}
			codes = append(codes, n)
			continue
		}
		sig, err := parseSignal(tok)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", directive, err)
		}
		sigs = append(sigs, sig)
	}

	return codes, sigs, nil
}

// appendWords implements += for settings kept as a word list in one
// string: append with a separator, where = replaces.
func appendWords(cur, value string, op OperatorType) string {
	if op == OpPlusEqual && cur != "" {
		return cur + " " + value
	}
	return value
}

// ParseCPUAffinity parses a CPU affinity spec like "0 1 2 3", "0-3",
// "0,2,4", or "0-3 8-11" into a list of CPU numbers.
func ParseCPUAffinity(value string) ([]uint, error) {
	var cpus []uint
	seen := map[uint]bool{}

	// Split on spaces and commas in a single pass (avoids ReplaceAll allocation)
	tokens := strings.FieldsFunc(value, func(r rune) bool {
		return r == ' ' || r == ',' || r == '\t'
	})

	for _, tok := range tokens {
		if idx := strings.Index(tok, "-"); idx > 0 && idx < len(tok)-1 {
			// Range: "0-3"
			lo, err := strconv.ParseUint(tok[:idx], 10, 32)
			if err != nil {
				return nil, fmt.Errorf("invalid CPU number %q", tok[:idx])
			}
			hi, err := strconv.ParseUint(tok[idx+1:], 10, 32)
			if err != nil {
				return nil, fmt.Errorf("invalid CPU number %q", tok[idx+1:])
			}
			if lo > hi {
				return nil, fmt.Errorf("invalid range %s (start > end)", tok)
			}
			if hi > MaxCPUNumber {
				return nil, fmt.Errorf("CPU number %d exceeds max %d", hi, MaxCPUNumber)
			}
			for c := lo; c <= hi; c++ {
				if !seen[uint(c)] {
					cpus = append(cpus, uint(c))
					seen[uint(c)] = true
				}
			}
		} else {
			// Single CPU number
			c, err := strconv.ParseUint(tok, 10, 32)
			if err != nil {
				return nil, fmt.Errorf("invalid CPU number %q", tok)
			}
			if c > MaxCPUNumber {
				return nil, fmt.Errorf("CPU number %d exceeds max %d", c, MaxCPUNumber)
			}
			if !seen[uint(c)] {
				cpus = append(cpus, uint(c))
				seen[uint(c)] = true
			}
		}
	}

	if len(cpus) == 0 {
		return nil, fmt.Errorf("empty CPU list")
	}
	return cpus, nil
}

// syslogFacilityByName maps human-readable syslog facility names to
// their RFC 3164 codes. Used by the UDP forwarder to build the PRI
// field. Names are lowercase to match svlogd / rsyslog convention.
var syslogFacilityByName = map[string]int{
	"kern":     0,
	"user":     1,
	"mail":     2,
	"daemon":   3,
	"auth":     4,
	"syslog":   5,
	"lpr":      6,
	"news":     7,
	"uucp":     8,
	"cron":     9,
	"authpriv": 10,
	"ftp":      11,
	"local0":   16,
	"local1":   17,
	"local2":   18,
	"local3":   19,
	"local4":   20,
	"local5":   21,
	"local6":   22,
	"local7":   23,
}

// parseSyslogFacility reads a facility by its name or number, 0..23.
func parseSyslogFacility(value string) (int, error) {
	v := strings.ToLower(strings.TrimSpace(value))
	if n, ok := syslogFacilityByName[v]; ok {
		return n, nil
	}
	if n, err := strconv.ParseUint(v, 10, 8); err == nil && n <= 23 {
		return int(n), nil
	}
	return 0, fmt.Errorf("syslog-facility: %q is not a syslog facility", value)
}

// journalLineFields are the fields added to each of the service's journal
// lines: log-extra-fields, and syslog-facility unless one of those is the
// facility already.
func (d *ServiceDescription) journalLineFields() map[string]string {
	if d.SyslogFacility == nil {
		return d.LogExtraFields
	}
	out := map[string]string{"SYSLOG_FACILITY": strconv.Itoa(*d.SyslogFacility)}
	maps.Copy(out, d.LogExtraFields)
	return out
}

// SyslogFacilityCode returns the numeric facility for a name.
// Empty name → 1 (user), the default when an operator sets
// `log-forward-udp` without an explicit `log-forward-facility=`.
// Unknown name → -1 (caller-parser catches that at load time via
// syslogFacilityByName membership check; a live caller reaching
// this path with an unknown name signals a config-parser bug).
// Prior behaviour returned -1 for empty, which made
// `pri = -1*8 + severity` end up as a negative value on the
// wire ("<-2>UDPFWD_MARK" instead of "<14>UDPFWD_MARK") — no
// syslog receiver accepts that framing.
func SyslogFacilityCode(name string) int {
	if name == "" {
		return 1 // LOG_USER — RFC 3164 default for general userspace
	}
	if v, ok := syslogFacilityByName[name]; ok {
		return v
	}
	return -1
}

// validateIOPrio says why the loader could not use an ioprio value:
// a class that is none of none, realtime (rt), best-effort (be), idle
// or 0..3, or a level outside 0..7.
func validateIOPrio(v string) error {
	class, level, hasLevel := strings.Cut(v, ":")
	class = strings.ToLower(strings.TrimSpace(class))
	switch class {
	case "none", "realtime", "rt", "best-effort", "be", "idle":
	default:
		if n, err := strconv.Atoi(class); err != nil || n < 0 || n > 3 {
			return fmt.Errorf("unknown class %q (none, realtime, best-effort, idle or 0..3)", class)
		}
	}
	if hasLevel {
		if n, err := strconv.Atoi(strings.TrimSpace(level)); err != nil || n < 0 || n > 7 {
			return fmt.Errorf("level %q is not 0..7", strings.TrimSpace(level))
		}
	}
	return nil
}

// maxPathGlobPatterns bounds the braces of a start-on-path-exists-glob: PID 1
// tries each alternative on every name in the directory, at the load and for
// each new name.
const maxPathGlobPatterns = 64

// addTime is start-on-boot-sec or start-on-active-sec after a line with d:
// the earliest time and the later ones, in order. "=" replaces them all,
// "+=" adds one that is not there yet; 0 is none.
func addTime(op OperatorType, first time.Duration, more []time.Duration, d time.Duration) (time.Duration, []time.Duration) {
	if op != OpPlusEqual || first == 0 {
		return d, nil
	}
	all := append([]time.Duration{first}, more...)
	if d == 0 || slices.Contains(all, d) {
		return first, more
	}
	all = append(all, d)
	slices.Sort(all)
	return all[0], all[1:]
}
