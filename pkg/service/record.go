package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/pkg/bpfiface"
	"github.com/sunlightlinux/slinit/pkg/process"
	"golang.org/x/sys/unix"
)

// atomicServiceState is a race-free wrapper around ServiceState. State fields
// are written under queueMu.Lock (single-writer) but read from many goroutines
// (control connections, listeners, tests). Atomic ops keep the race detector
// quiet and avoid the RWMutex reentrancy deadlock that occurs when a callback
// from notifyListeners re-enters State() while the scheduler holds queueMu.
type atomicServiceState struct{ v atomic.Uint32 }

func (a *atomicServiceState) Load() ServiceState   { return ServiceState(a.v.Load()) }
func (a *atomicServiceState) Store(s ServiceState) { a.v.Store(uint32(s)) }

// Service is the core interface that all service types implement.
// It replaces the C++ virtual method pattern from dinit's service_record hierarchy.
type Service interface {
	// Identity
	Name() string
	Type() ServiceType

	// State
	State() ServiceState
	TargetState() ServiceState
	StopReason() StoppedReason

	// Lifecycle - called by the state machine
	BringUp() bool // start the service; returns false on failure
	BringDown()    // stop the service
	CanInterruptStart() bool
	InterruptStart() bool
	BecomingInactive()
	CheckRestart() bool

	// ScheduleRestartWithBackoff is called by Stopped() before it would
	// otherwise fire initiateStart() on the willRestart path. Services
	// with a configured restart-delay / restart-delay-step should
	// compute the next effective delay, and if lastStartTime is closer
	// than that delay, arm a private timer and return true. Stopped()
	// then skips initiateStart(); when the timer fires, the service
	// calls initiateStart() itself. Returning false means "no delay
	// needed, start now" — Stopped() proceeds with initiateStart().
	// Default (ServiceRecord) always returns false so services without
	// restart-delay semantics restart immediately, as they do today.
	ScheduleRestartWithBackoff() bool

	// CancelPendingRestart disarms a restart-delay timer armed by
	// ScheduleRestartWithBackoff and reports whether there was one to
	// disarm. It is the counterpart that lets the state machine call a
	// deferred restart off, since a service parked on such a timer sits
	// in STOPPED while still counted active. Default (ServiceRecord)
	// returns false — nothing to cancel.
	CancelPendingRestart() bool

	// Process info (for process-based services; defaults return -1/{})
	PID() int
	GetExitStatus() ExitStatus

	// Dependency management
	Dependencies() []*ServiceDep
	Dependents() []*ServiceDep
	RequiredBy() int

	// State machine operations
	Start()
	Stop(bringDown bool)
	Restart() bool
	ForcedStop()

	// Pinning
	PinStart()
	PinStop()
	Unpin()

	// Listeners
	AddListener(ServiceListener)
	RemoveListener(ServiceListener)

	// Log buffer access (for catlog command)
	GetLogBuffer() *LogBuffer
	GetLogType() LogType
	GetLogFile() string

	// Internal access to the record (for state machine operations)
	Record() *ServiceRecord
}

// ServiceListener is notified of service state changes.
type ServiceListener interface {
	ServiceEvent(svc Service, event ServiceEvent)
}

// ServiceRecord holds the shared state for all service types.
// Service implementations embed this struct.
type ServiceRecord struct {
	self        Service // pointer back to the implementing Service
	serviceName string
	serviceDir  string // directory where service description was found
	serviceFile string // the file it was read from ("" when not recorded)
	// waitsForDirs are the `waits-for.d:` paths declared in the
	// description (possibly zero). Kept on the record so
	// persistEnable can write a symlink into the SAME directory
	// the loader will scan on next boot, instead of guessing
	// waits-for.d/ and dropping the enable to a place the loader
	// ignores.
	waitsForDirs []string
	description  string // human-readable description for status/list output
	author       string // upstart-style metadata (informational)
	version      string
	usage        string
	recordType   ServiceType

	// State (atomic: written under queueMu.Lock, read lockless)
	state   atomicServiceState
	desired atomicServiceState

	// Flags
	autoRestart AutoRestartMode
	// onceRun: this activation was started by `once` and is not to be
	// restarted, whatever autoRestart says (runit's `sv once`). Cleared
	// by the next ordinary Start; see autoRestartThisRun.
	onceRun        bool
	smoothRecovery bool
	manualStart    bool // upstart-style: refuse all auto-activation
	// systemd-style RefuseManualStart / RefuseManualStop. Reject the
	// direct control-socket path only — dependency-driven activation
	// or teardown is still allowed. See connection.handleStartService /
	// handleStopService for the gate.
	refuseManualStart bool
	refuseManualStop  bool
	// systemd StopWhenUnneeded=: when true, the service auto-stops once
	// no dependent is holding it up AND the operator hasn't explicitly
	// started it. Checked in dependentStopped after the usual bookkeeping.
	stopWhenUnneeded bool
	// stop-when-unneeded = never: the last dependent that lets go leaves
	// the service up (stayWhenReleased).
	neverUnneeded bool

	// upstart-style "normal exit": exit codes / signals that count as
	// success, suppressing respawn even when autoRestart=RestartAlways.
	normalExitCodes []int
	// systemd RestartForceExitStatus: exit codes/signals that FORCE a
	// restart independent of the `restart =` setting. Sibling of
	// normalExitCodes (which suppresses restart); this override wins
	// even when restart=no. Applied in doStop before the per-mode
	// auto-restart branch.
	restartForceExitCodes   []int
	restartForceExitSignals []syscall.Signal
	// systemd RestartMode=. `direct` skips the cascade to hard
	// dependents on a user-initiated or auto-restart; `normal`
	// (default) preserves the historical cascade.
	restartMode       RestartMode
	normalExitSignals []syscall.Signal
	// success-exit-status: exit codes and signals that count as a clean
	// exit, as exit code 0 does, wherever slinit asks (IsCleanExit).
	successExit SuccessExitStatus
	// failedBySlinit: slinit itself judged this run failed and signalled
	// the process for it (watchdog, health check, runtime-max-sec,
	// managed-oom, a stop that overran its timeout). That verdict wins
	// over the exit status, as systemd's result does: a clean exit never
	// overwrites a failure result already set. Cleared at each start.
	failedBySlinit bool
	// failedBySlinitResult is systemd's result word for that verdict
	// ("timeout", "watchdog", "oom-kill"), the first one of the run, as
	// systemd keeps its first failure; "" when systemd has no word for
	// it (a health check). For $SERVICE_RESULT (serviceResultEnv).
	failedBySlinitResult string
	// monoNextElapse is when the monotonic timer the MonoStarter has
	// armed for the service will elapse (its randomized delay in), zero
	// with none armed, and monoLastTrigger the last start such a timer
	// made: the starter's own state, noted here for show and
	// list-timers. Under queueMu.
	monoNextElapse, monoLastTrigger time.Time
	// stopCmdKilled: a stop-timeout escalation killed the stop-command
	// (handleTimerExpired), so its exit is a failure whatever its status.
	// Set and read under queueMu; cleared as each stop-command starts.
	stopCmdKilled bool

	// failure-conditions: when a stop after starting counts as failed.
	failureConditions FailureConditions

	// monitorEnv is the $MONITOR_* of a run on-failure or on-success
	// started, or the $TRIGGER_* of one a timer or a watched path did, nil
	// for any other; the run's automatic restarts keep it.
	// Written under queueMu, read by whatever builds an environment.
	monitorEnv atomic.Pointer[[]string]
	// nextEnv becomes monitorEnv when the next start begins (tellNext);
	// nil: the next run keeps what this one was told, as a restart of
	// slinit's own does. Under queueMu.
	nextEnv *[]string

	// invocationID is the 128-bit-hex identifier minted at each
	// initiateStart. Rides on every journal event emitted during the
	// invocation lifecycle (Starting → Started → Stopping → Stopped
	// and any Failed variants), so client-side dedupe by
	// SLINIT_INVOCATION_ID gives exactly one row per start attempt.
	invocationID string

	// Pins
	pinnedStopped     bool
	pinnedStarted     bool
	deptPinnedStarted bool
	markedDown        bool // 'down' file exists — don't auto-start

	// countedActive is whether this service is in the set's active
	// count, so that it is counted once and taken off once. A start
	// pin can let a service stop with a hard dependent still holding
	// it (see Release): counted when it started, it was counted again
	// when it started anew, and the release that came once it was
	// STOPPED did not take it off at all.
	countedActive bool

	// depsStartedFrom is where checkDepsStarted resumes: every edge in
	// dependsOn[:depsStartedFrom] has WaitingOn false. Anything that
	// sets WaitingOn on one of our edges, or removes an edge, resets it
	// to 0 (appending keeps it valid). Under queueMu.
	depsStartedFrom int
	// stopBlocker is the index in dependents where stopCheckDependents
	// begins: a hint only, right or wrong. Under queueMu.
	stopBlocker int

	// Waiting flags
	waitingForDeps      bool
	waitingForConsole   bool
	haveConsole         bool
	startExplicit       bool
	waitingForStartSlot bool // waiting for start limiter slot

	// The wait above: a woken waiter checks it is still this one.
	startSlotCh <-chan struct{}

	// Propagation flags
	propRequire bool
	propRelease bool
	propFailure bool
	// startLoops makes that failure the service's own: it was started
	// too often in one go (startloop.go). startsInDrain counts, for the
	// drain drainOfStarts.
	startLoops    bool
	startsInDrain int
	drainOfStarts uint64
	propStart     bool
	propStop      bool
	// startAnew: a start asked for while the service was on its way down is
	// not a restart of its run, and needs its milestones again (requireAnew).
	startAnew bool
	// conflictStop: propStop is the stop of stopConflicting alone, which a
	// start that comes first calls off (startBeforeStop).
	conflictStop bool
	propPinDpt   bool

	// releasedStop: desired is STOPPED because its last holder let it go
	// (Release turned it from STARTED), not because a stop was asked of
	// it (an operator's stop, a stop propagated from a dependency, a
	// forced or part-of stop: wantStopped). Require takes back only the
	// former on a service still STARTING; a stop that was asked for
	// stands. Cleared when a start sets desired STARTED again.
	releasedStop bool

	// startEnded: the start under way failed, or a stop was asked for
	// before it was done; not one this service's last holder ended by
	// letting it go. ReleaseDependencies leaves what it wants: to itself
	// then. Cleared by the next start.
	startEnded bool

	// restarts counts supervisor-driven restarts of this service over
	// the daemon's lifetime. Monotonic on purpose: the set's restart
	// log is a one-hour window for the heartbeat's rate signal, which
	// is the wrong shape for a metric a fleet scrapes and rates itself.
	restarts atomic.Uint64

	// Start status
	startFailed  bool
	startSkipped bool
	// startSkipReason is why the start was skipped, kept so `status` and
	// `show` can say so. Without it a skipped service is reported as
	// STARTED and nothing anywhere names the condition that skipped it.
	startSkipReason string

	// Restart tracking
	inAutoRestart bool
	inUserRestart bool

	// notApplied: when each warning of warnNotApplied was last logged.
	notApplied map[string]time.Time

	// Loading
	isLoading bool

	// Force stop flag
	forceStop bool

	// Reference counting
	requiredBy int

	// Dependencies
	dependsOn  []*ServiceDep // services this one depends on
	dependents []*ServiceDep // services depending on this one
	depDepth   int           // max depth of transitive dependency chain

	// The set this service belongs to
	services *ServiceSet

	// Listeners (protected by listenerMu)
	listenerMu sync.Mutex
	listeners  []ServiceListener

	// Process settings (shared across service types)
	termSignal     syscall.Signal
	reloadSignal   syscall.Signal // 0 = unset; sent by `slinitctl reload-signal`
	socketPath     string         // primary socket path (for backwards compat)
	socketPaths    []string       // all socket-listen paths (for multiple sockets)
	socketProtocol string         // "", "mptcp" or "mptcp-auto" (see SetSocketProtocol)
	socketMcastGrp string         // multicast group a datagram listener joins after bind
	socketOpts     SocketOptions  // per-listener options (socketopts.go)
	startOnMount   string         // mount point whose appearance starts this service ("*" = any)
	socketPerms    int
	socketUID      int
	socketGID      int
	stopReason     StoppedReason
	chainTo        string // service to start when this one completes
	// partOf names the services whose stop or restart reaches this one
	// (part-of, systemd's PartOf=); see propagatePartOf in partof.go.
	partOf []string
	// partOfGen is the restart wave this service last took part in, so
	// a part-of loop restarts each service once; partOfRestartOnStart
	// says the coming start is a restart whose wave reaches the
	// services part of this one.
	partOfGen            uint64
	partOfRestartOnStart bool
	// conflicts and onFailure name services by name, as partOf does:
	// see conflicts.go and onfailure.go.
	conflicts []string
	onFailure []string
	onSuccess []string // onfailure.go
	upholds   []string // upholds.go
	// reloadTo / reloadFrom are propagates-reload-to and
	// reload-propagated-from (reloadsignal.go).
	reloadTo, reloadFrom []string
	// stopTo / stopFrom are propagates-stop-to and stop-propagated-from
	// (stopprop.go); stopUnexpected says the stop under way is the
	// service's own end, which reaches them from Stopped.
	stopTo, stopFrom []string
	stopUnexpected   bool
	// inlineEnv: the environment setting's KEY=VALUE words, between the
	// global environment and the env-file (BuildFullEnv).
	inlineEnv []string
	// wantsMountsFor: wants-mounts-for, checked at each start without
	// failing it (CheckPredicates, mountsfor.go).
	wantsMountsFor []string
	// startOnCalendar: when CalendarStarter starts the service
	// (calendarstart.go); nil for none.
	startOnCalendar     *CalendarSpec
	startOnCalendarExpr string
	// startOnCalendarMore: the expressions after the first, as written.
	startOnCalendarMore []string
	// startOnCalendarDelay: start-on-calendar-randomized-delay;
	// startOnCalendarFixedDelay: start-on-calendar-fixed-random-delay,
	// the delay taken from timerFixedHash rather than drawn.
	startOnCalendarDelay      time.Duration
	startOnCalendarFixedDelay bool
	// startOnCalendarOffset: start-on-calendar-randomized-offset, the
	// span the stable offset of each calendar time is taken from.
	startOnCalendarOffset time.Duration
	// startOnClockChange / startOnTimezoneChange: start-on-clock-change
	// and start-on-timezone-change, systemd's OnClockChange= and
	// OnTimezoneChange= (CalendarStarter.ClockEvent).
	startOnClockChange, startOnTimezoneChange bool
	// startOnBootSec / startOnUnitActiveSec: the monotonic timers
	// (monostart.go), a .timer's OnBootSec= / OnUnitActiveSec=.
	startOnBootSec, startOnUnitActiveSec time.Duration
	// startOnActiveSec / startOnUnitInactiveSec: OnActiveSec= (from when
	// the timer was armed) and OnUnitInactiveSec= (from the service's
	// last stop).
	startOnActiveSec, startOnUnitInactiveSec time.Duration
	// startOnBootMore / startOnActiveMore: the later times of
	// start-on-boot-sec and start-on-active-sec, in order.
	startOnBootMore, startOnActiveMore []time.Duration
	// startOnCalendarWake: start-on-calendar-wake (wakealarm.go).
	startOnCalendarWake bool
	// devicePolicy / deviceAllow: the cgroup device filter, attached at
	// each start (process.applyDeviceFilter).
	devicePolicy string
	deviceAllow  []string
	// deviceRun is what they came to when the filter was last built, for
	// the commands run beside the service.
	deviceRun *process.DeviceFilter
	// ipAddressAllow / ipAddressDeny: the cgroup IP filter, attached at
	// each start (process.applyIPFilter).
	ipAddressAllow []string
	ipAddressDeny  []string
	// socketBindAllow / socketBindDeny: the cgroup bind filter, attached
	// at each start (process.applyBindFilter).
	socketBindAllow []string
	socketBindDeny  []string
	// restrictIfaces / bindIface: restrict-network-interfaces (its lines)
	// and bind-network-interface, attached at each start
	// (process.applyIfaceFilter).
	restrictIfaces []string
	bindIface      string
	// ifaceRun is what they came to at the last start, for the commands
	// run beside the service.
	ifaceRun *bpfiface.Filter
	// hadDeviceFilter / hadIPFilter / hadBindFilter / hadIfaceFilter: a filter was
	// configured at some start, so one may be attached to the cgroup
	// still.
	hadDeviceFilter, hadIPFilter, hadBindFilter, hadIfaceFilter bool
	// onFailureStarts: when on-failure last started this service, for
	// its start limit (onfailure.go).
	onFailureStarts []time.Time
	// backoffRestarts counts the automatic restarts restart-steps has
	// walked (restartsteps.go). As systemd's n_restarts it starts over
	// on an explicit start or reset-failed only: the geometric delays
	// soon outgrow restart-limit-interval, and resetting with the
	// linear backoff's stable period kept the curve from its end.
	backoffRestarts int
	inPartOfWave    bool // this restart came from a part-of wave (partOfGen)
	// runUp: the service came up (Started, not by a false condition) and
	// has not stopped since. See keepRun.
	runUp bool
	// runAnew: a start that takes the stop back is not to keep that run
	// (wantNewRun).
	runAnew bool

	// Service alias (alternative name for lookup)
	provides string

	// Enable-via: default "from" service for enable/disable commands
	enableVia string

	// UTMP/WTMP fields
	inittabID   string
	inittabLine string

	// Output pipe for log-type=pipe / consumer-of
	outputPipeR *os.File // read end (consumer uses as stdin)
	outputPipeW *os.File // write end (producer uses as stdout/stderr)
	logConsumer Service  // which service consumes our output (set on producer)
	consumerFor Service  // which service we consume (set on consumer)

	// Shared logger: multiple producers → single logger service
	sharedLoggerName      string // name of the shared logger service (empty if not used)
	sharedLoggerQueueSize int    // (on the logger svc) buffered channel depth (0 = default)

	// profiles is the set of profile tags this service belongs to
	// (runsvchdir analogue). Empty = global (always eligible).
	profiles []string

	// bundleMembers, when non-empty, marks this service as an s6-rc-
	// style bundle. Members are also present as depends-on entries;
	// this field is kept for status output ("Bundle members:" line
	// with each member's live state).
	bundleMembers []string

	// Extra commands (OpenRC-style custom actions)
	// extraCommands are available in any service state.
	// extraStartedCommands are only available when the service is STARTED.
	extraCommands        map[string][]string
	extraStartedCommands map[string][]string

	// Runtime environment variables (set via control protocol), guarded
	// by envMu. Every control connection is served on its own goroutine
	// and CmdSetEnv reaches this map directly, without taking the
	// ServiceSet lock — so concurrent `slinitctl setenv` on one service
	// really does write it in parallel. Leaving it bare was a Go runtime
	// "concurrent map writes" fatal, which in PID 1 is a kernel panic.
	envMu    sync.Mutex
	extraEnv map[string]string
	// loadEnv is what the loader last put in extraEnv from load-options,
	// so a reload can drop what it no longer sets without touching a
	// value `slinitctl setenv` has changed since.
	loadEnv map[string]string
	// See SetLoadEnvLookup.
	loadEnvNames  []string
	loadEnvLookup func(ctx context.Context) (map[string]string, error)

	// Process attributes (applied post-fork)
	nice           *int
	oomScoreAdj    *int
	ioPrioClass    int
	ioPrioLevel    int
	cgroupPath     string
	runCgroup      atomic.Pointer[runCgroupPaths] // set by enterCgroup, nil with no run
	cgroupSettings []process.CgroupSetting        // cgroup v2 resource limits
	// startupCgroupSettings: startup-cpu-weight & co., written while the
	// system boots or shuts down (startup.go).
	startupCgroupSettings []process.CgroupSetting
	sliceSettings         atomic.Pointer[loadedSliceSettings] // slicelimits.go; nil for none
	// startupWritten: the retunable knobs (startup.go) this service's
	// cgroup got a startup value for, and the value, kept so a reload
	// that drops the startup-* line still gives the steady value back,
	// and so a weight changed since (set-property) is left alone.
	startupWritten []process.CgroupSetting
	// cgroupWritten: what the last start wrote into the cgroup
	// cgroupWrittenIn, as retuned since, and which of the set's writes
	// that was (cgrouplift.go). Under queueMu.
	cgroupWritten   []process.CgroupSetting
	cgroupWrittenIn string
	cgroupWrittenNo uint64
	// delegate: hand the service's own cgroup subtree to the service, for
	// payloads that manage cgroups themselves. delegateControllers names
	// which controllers; empty means whatever the parent can offer.
	delegate            bool
	delegateControllers []string
	// delegateMissing is the last warning about controllers that are not
	// there; SetDelegate, so a reload, forgets it.
	delegateMissing atomic.Pointer[string]

	// privateUsers is private-users: "", self or identity.
	privateUsers string

	// delegateSubgroup is delegate-subgroup: with delegate, the child of
	// the service's cgroup its main process starts in.
	delegateSubgroup string

	// slice: systemd-style hierarchical grouping (e.g. "system.slice",
	// "system.slice/database.slice"). When set with no explicit
	// cgroupPath, the effective cgroup becomes
	// /sys/fs/cgroup/<slice>/<svc-name>, letting a fleet of services
	// share cumulative limits at the slice level. Explicit cgroupPath
	// still wins for backward compatibility.
	slice string
	// cgroupImplied: slice was added by the systemd mapping, not asked
	// for, so the cgroup it brings is best-effort (CgroupBestEffort).
	cgroupImplied bool
	// delegateSkipped: the last start could not delegate the cgroup
	// (best-effort, cgroupImplied) and went on without; reset at the
	// next start. Set from the start, read by stop, show and guess-
	// main-pid on other goroutines.
	delegateSkipped atomic.Bool

	rlimits      []process.Rlimit
	ambientCaps  []uintptr
	boundingCaps []uintptr // positive keep-list for CapBnd; nil = inherit
	boundingNone bool      // capability-bounding-set = none: drop every cap
	securebits   uint32
	cpuAffinity  []uint
	umask        *uint32 // file-creation mask for the service process (nil = inherit slinit's)

	// Path-based activation: the start-on-path-* stanzas, in
	// configuration order; any one meeting its condition starts the
	// service. Wiring lives outside pkg/service (main.go +
	// pkg/pathwatch) to avoid coupling the service core to inotify;
	// this record only carries the config-time values so an external
	// watcher can read them.
	startOnPaths []StartOnPathSpec
	// startOnPathMkdir: start-on-path-make-directory's mode, 0 for none.
	startOnPathMkdir uint32
	// startOnPathLimit: start-on-path-limit, zero for the default.
	startOnPathLimit PathLimit
	// start-on-path-rerun, its last runs, and whether the stop being
	// reported is the one between two runs (pathrerun.go).
	startOnPathRerun bool
	pathRuns         []time.Time
	stoppedToRerun   bool
	// The starts for a path in the interval from pathLogFrom, and whether
	// the run under way is left out of the log (notePathStart); then
	// quietErrs are the errors of it, or of the last one left out.
	pathLogFrom  time.Time
	pathLogCount int
	quietRun     bool
	quietErrs    []string
	frozen       atomic.Bool // by Freeze

	// AppArmor confinement. appArmorLoad is an absolute path to a
	// profile parsed (apparmor_parser -r) before the service starts;
	// appArmorSwitch is a profile name the process transitions into on
	// exec (aa_change_onexec). The switch is applied by slinit-runner
	// because the kernel attaches the transition to the calling task's
	// next execve, which only the child can perform.
	appArmorLoad   string
	appArmorSwitch string

	// systemd-style auto-managed directories, already resolved to
	// absolute paths. Volatile entries (RuntimeDirectory) are removed
	// when the service stops, subject to runtimeDirPreserve
	// (0=no, 1=yes, 2=restart).
	serviceDirs        []process.ServiceDir
	runtimeDirPreserve int
	// cgroupLeft is a cgroup of an earlier run that its stop could not
	// remove, so what is in it is the service's own (removeDeadCgroup); ""
	// for none. Under queueMu.
	cgroupLeft string
	// cgroupLook waits for that cgroup to be empty (lookAgainLocked); nil
	// for no wait. Under queueMu.
	cgroupLook *cgroupLook
	// cronHeld: Stopped waits for a cron run. Under queueMu.
	cronHeld bool
	// cgroupHeld: cgroupTreeHold's goroutine is at work. Under queueMu.
	cgroupHeld bool
	// cgroupMissed is the first signal of this stop that did not reach all
	// of the service's cgroup (process.ErrCgroupsNotSignalled), or 0.
	cgroupMissed atomic.Int32

	// Real-time scheduling (telco / 5G data plane). Zero values keep
	// the kernel default; only when schedPolicySet is true does the
	// post-fork attr step issue a sched_setattr.
	schedPolicy    uint32
	schedPolicySet bool
	schedPriority  uint32
	schedRuntime   uint64 // ns
	schedDeadline  uint64 // ns
	schedPeriod    uint64 // ns

	// Memory locking + NUMA. Empty/zero = no change. Applied via the
	// slinit-runner exec helper (stored on ServiceSet.RunnerPath).
	mlockallFlags    int
	numaMempolicy    uint32
	numaMempolicySet bool
	numaNodes        []uint

	// memoryTHP is systemd v261 MemoryTHP=: per-service Transparent
	// Huge Pages policy. Empty = no change; "never" opts out via
	// PR_SET_THP_DISABLE at the runner; "madvise"/"always" are
	// accepted for parity but rely on the system default.
	memoryTHP string
	// keyringMode is keyring-mode: "", private or shared.
	keyringMode string

	cloneflags  uintptr                // namespace clone flags (CLONE_NEWPID, CLONE_NEWNS, etc.)
	uidMappings []syscall.SysProcIDMap // user namespace UID mappings
	gidMappings []syscall.SysProcIDMap // user namespace GID mappings

	// systemd-style filesystem sandbox. Any non-empty/non-false field
	// here causes the loader to OR CLONE_NEWNS into cloneflags, and
	// slinit-runner sets up the requested isolation inside that fresh
	// mount namespace before exec'ing the service.
	sandbox SandboxConfig

	// systemd-style seccomp-bpf filter (#4). Compiled and installed
	// by slinit-runner before exec; the loader auto-implies
	// PR_SET_NO_NEW_PRIVS when this is in use.
	seccomp SeccompConfig

	// systemd-style Restrict*/Protect* hardening cluster (#7). Each
	// active knob translates at runner-side to a small seccomp deny
	// filter and/or a mount op. Like seccomp, the loader auto-implies
	// PR_SET_NO_NEW_PRIVS when any knob is set.
	hardening HardeningConfig

	// Bucket B — legacy-safe niches. Each is a small runner-side apply
	// (coredumpFilter, timerSlackNsec, memoryKSM, personality,
	// ignoreSIGPIPE) plus one master-side cleanup (removeIPC) and one
	// utmp knob (utmpMode). Kept as flat fields rather than a struct
	// because they don't share cluster semantics — an operator can
	// enable memory-ksm without any other Bucket B directive.
	coredumpFilter string
	timerSlackNsec int64
	personality    string
	ignoreSIGPIPE  *bool  // nil = default (yes)
	utmpMode       string // "" (init) | "init" | "login" | "user"

	// Bucket C — v261/262 catch-up.
	cpusetPartition          string
	cacheDirectoryQuota      int64
	logsDirectoryQuota       int64
	stateDirectoryQuota      int64
	cacheDirectoryAccounting bool
	logsDirectoryAccounting  bool
	stateDirectoryAccounting bool
	timeoutStopFailureMode   TimeoutFailureMode
	watchdogSignal           syscall.Signal // 0 = default SIGABRT (systemd), or SIGTERM if the operator hasn't opted in — see fireWatchdogStop.
	finalKillSignal          syscall.Signal // 0 = default SIGKILL
	// runAsUser is who the look-up of run-as found (SetRunAsUser). Under
	// queueMu.
	runAsUser         *user.User
	restartKillSignal syscall.Signal
	killMode          KillMode

	// Bucket D — env + credential pipeline. Flat fields, none share
	// cluster semantics with each other.
	passEnvironment   []string
	inheritEnv        []string // inherit-environment: slinit's own variables passed
	unsetEnvironment  []string
	execSearchPath    string
	standardInput     []byte
	standardInputFile string
	openFiles         []OpenFileRecord
	importCredentials []string
	notifyAccess      NotifyAccess
	notifyAccessSet   bool
	guessMainPID      bool
	remainAfterExit   bool // remainafterexit.go
	sandboxHooks      bool // hooksandbox.go
	// Bucket E partial — LSM domain transition mirrors of AppArmor.
	selinuxContext    string
	smackProcessLabel string
	// TTY cluster — no-ops unless ttyPath is set.
	ttyPath          string
	ttyColumns       uint16
	ttyRows          uint16
	ttyVHangup       bool
	ttyVTDisallocate bool
	ttyReset         bool

	// Queue membership flags
	InPropQueue bool
	InStopQueue bool

	// On-start flags
	Flags ServiceFlags

	// Description source directory
	serviceDscDir string

	// Modification time of the service description file at load time.
	// Used by protocol v6 to detect stale configurations.
	loadModTime time.Time
	sourceCheck atomic.Pointer[func() (changed, known bool)] // SetSourceCheck

	// Boot timing timestamps
	startRequestTime time.Time // when doStart() was called
	startedTime      time.Time // when Started() was called (reached STARTED)
	stoppedTime      time.Time // when Stopped() was called (reached STOPPED)

	// startGen counts initiateStart calls: a PREPARED_BY dependent
	// compares it across its stop (see ServiceDep.toStartGen).
	// Atomic: AddDep reads it for the dependent's note, and add-dep
	// runs under the graph lock rather than queueMu.
	startGen atomic.Uint64

	// Pre-start fail-fast path checks (OpenRC-inspired):
	// BringUp refuses to start the service if any of these paths is missing.
	requiredFiles []string
	requiredDirs  []string

	predicates []Predicate
	// privHooks: the commands with systemd's "+" prefix (PrivilegedHooks).
	privHooks PrivilegedHooks

	failureAction SystemAction
	successAction SystemAction
	// failure-/success-action-exit-status: the status an exit action
	// gives slinit, when set (systemd's *ActionExitStatus=).
	failureActionExitStatus    int
	successActionExitStatus    int
	failureActionExitStatusSet bool
	successActionExitStatusSet bool
	// startLimitAction fires when restart-limit-count is exhausted,
	// independently of failure-action/success-action which are gated on
	// stopReason. This mirrors systemd's StartLimitAction=.
	startLimitAction SystemAction
	rebootArgument   string

	// restartLimitExhausted is set by doStop when CheckRestart denies a
	// wanted auto-restart. Stopped() reads it to override willRestart
	// and route the service into the FAILED stable state instead of
	// re-entering initiateStart.
	restartLimitExhausted bool

	// depRestartDenied says the dependency whose failure is stopping this
	// service has used up its restart limit, so this restart is refused too.
	depRestartDenied bool

	// stopRestartAsked and stopRestartOK hold the restart limit's answer
	// for the stop under way (checkRestartOnce): a stop is one failure,
	// however many places want to know whether it may restart.
	stopRestartAsked bool
	stopRestartOK    bool

	// stability-sec and restart-max-consecutive (stability.go).
	// consecutiveDenied: the latter is what refused the restart, until
	// the stop ends. gaveUp: it stopped at that limit, and has not been
	// started since. restartsOver: it stopped with no automatic restart
	// to come (newStart). upSince: when the run that is up came up; zero
	// for none.
	stability             time.Duration
	restartMaxConsecutive int
	consecutiveRestarts   int
	consecutiveDenied     bool
	gaveUp                bool
	restartsOver          bool
	upSince               time.Time

	// restarting says this stop is the first half of a client-side restart.
	restarting bool
	// restartStop: the stop to come is that half (MarkRestartingService),
	// not one that calls the restart off (restartOff, set by
	// stopNotRestart).
	restartStop bool
	restartOff  bool
	// restartOnceUp: a restart asked for during a start that cannot be
	// interrupted, made once the service is up (restartStarting).
	restartOnceUp bool
	// putOffRestart: the stop that this start, which cannot be interrupted,
	// puts off is half of a restart (that of a dependency).
	putOffRestart bool

	// reloadStop is closed when a stop is to end the reload commands
	// running; nil when none has run in this run. Guarded by queueMu.
	reloadStop chan struct{}

	// restartPending is set while Stopped() has handed a wanted restart
	// to a restart-delay timer instead of calling initiateStart itself.
	// The service then sits in STOPPED while still counted among the
	// active services, because the restart is part of the same
	// activation — so STOPPED alone no longer means "inactive", and
	// every place that keys off it has to consult this:
	//
	//   - doStart's wasActive test would otherwise take the active count
	//     a second time (one `slinitctl restart` per extra count);
	//   - Stop, Release and doStop are all guarded by `state != STOPPED`
	//     and would find nothing to do, leaving the count up for good.
	//
	// A count that never returns to zero makes the event loop wait out
	// the entire emergency timeout at shutdown with no service to blame,
	// since every record really is STOPPED.
	restartPending bool

	// A restart that failed for a shortage (shortage.go). autoStart: the
	// start under way is an automatic restart. startError is why it failed,
	// for those failures that may be a shortage.
	autoStart     bool
	startError    error
	shortageRetry bool
	shortageTimer *time.Timer

	// runtimeMax is a hard cap on total time the service may spend in
	// STARTED. A zero value disables the cap (the default). When the
	// timer fires the service is asked to stop the same way an operator
	// stop would — including running stop-command and honouring
	// stop-timeout / SIGKILL escalation.
	runtimeMax      time.Duration
	runtimeMaxTimer *time.Timer
	runtimeMaxUntil time.Time // when runtimeMaxTimer fires
	// runtimeMaxExtra: RuntimeRandomizedExtraSec sibling. Jitter added
	// to runtimeMax on each armRuntimeMaxTimer call so a fleet of
	// identical services doesn't all hit the ceiling simultaneously.
	runtimeMaxExtra time.Duration

	// jobTimeout is systemd's JobTimeoutSec=: a hard cap on the whole
	// start job (waiting-for-deps + own start-timeout). It fires even
	// when start-timeout=0 or the service is stuck waiting on a slow
	// dependency graph. Zero disables. Cancelled when the service
	// reaches STARTED or STOPPED.
	jobTimeout      time.Duration
	jobTimeoutTimer *time.Timer
	// jobRunningTimeout is JobRunningTimeoutSec=: the same cap, counted
	// from when the start begins to run (BringUp, its dependencies up)
	// rather than from when it was asked for; it only ever brings the
	// deadline forward. jobDeadline is when jobTimeoutTimer fires.
	jobRunningTimeout time.Duration
	jobDeadline       time.Time
	// jobTimeoutAction is systemd's JobTimeoutAction=: the system
	// action a job-timeout-sec that fires also takes, with
	// jobTimeoutRebootArg for a reboot.
	jobTimeoutAction    SystemAction
	jobTimeoutRebootArg string

	// oomPolicy is the action to take when the service's cgroup v2
	// reports an OOM kill. OOMContinue (default) lets the kernel's
	// OOM kill handler complete without slinit intervention; OOMStop
	// asks the service to stop cleanly; OOMKill SIGKILLs everything
	// in the cgroup tree. The watcher is set up lazily in Started().
	oomPolicy OOMPolicy
	oomWatch  *oomWatcher
	// oomNoControllerTold: that the policy cannot act was logged.
	oomNoControllerTold bool

	// managedOOM is managed-oom-* (managedoom.go), acted on by the
	// set's monitor (oomd.go). The kill count and the last kill are
	// written by the monitor under queueMu and live as long as the
	// record.
	managedOOM           ManagedOOM
	managedOOMKills      uint64
	managedOOMLast       time.Time
	managedOOMLastDetail string

	// PSI pressure watches (cgroup v2, systemd-parity). Each threshold
	// is the stall time within a fixed 2s window that must be exceeded
	// before a SERVICEEVENT is emitted. A zero threshold when the
	// matching *Watch bool is true selects the default (200ms). Watcher
	// goroutines are armed in Started(), torn down in Stopped().
	psiMemWatch bool
	psiCPUWatch bool
	psiIOWatch  bool
	psiMemThr   time.Duration
	psiCPUThr   time.Duration
	psiIOThr    time.Duration
	psiWatch    *psiWatcher

	// pressureExport is memory-, cpu- and io-pressure-export
	// (pressureexport.go).
	pressureExport [3]PressureExport

	// credentials are file/literal secrets materialised at
	// /run/credentials/<service>/ via a fresh ro tmpfs and exposed
	// through $CREDENTIALS_DIRECTORY. Set up in StartProcess (parent
	// side) and torn down in Stopped().
	credentials []process.CredentialSource

	// dynamic-user (systemd #13): allocate a transient UID/GID from
	// the set's UIDPool at BringUp, release it in Stopped(). The UID
	// exists only in-process — no /etc/passwd entry. dynamicUID == 0
	// means either disabled or "not yet allocated" (use dynamicUser
	// to disambiguate).
	dynamicUser bool
	dynamicUID  uint32
	// dynamicDirs are the service directories the current dynamic UID
	// was given (ApplyProcessAttrs): what stop and unload close, even
	// after a reload changed serviceDirs. Carried in the pool with a
	// reserved UID.
	dynamicDirs []process.ServiceDir
	// dynamicCgroups are the cgroups of earlier runs where processes were
	// left with the current dynamic UID. The stop asks them as well as
	// that of the run, which a reload may have made another one. Under
	// queueMu.
	dynamicCgroups []string
	// dirIDs is what each service directory was (device and inode)
	// when this start opened it (noteServiceDirID): what the re-own of
	// another service's directory must leave alone while this one is
	// not stopped (otherServiceDirIDs). Dropped in Stopped().
	dirIDs map[string]process.DirID
	// dirRefused is the directory this start was refused for (another
	// service's as well, under another UID): its stop leaves it as it
	// is. Dropped in Stopped().
	dirRefused string

	// run-as value that did not resolve at load; resolved at start.
	runAsSpec string
	// groupSpecs is the same for supplementary-groups.
	groupSpecs []string
	// The ids in force are of these values all the same (SetRunAsSpec).
	runAsKept, groupsKept bool
	// runAsText and groupsText are the two as written.
	runAsText  string
	groupsText []string
	// nameAnswers: the answers to the predicates of this start that took a
	// look-up, by index (bringUpNamesLocked).
	// So are those that took a look at a path that may get no answer.
	nameAnswers map[int]predResult

	// hooksLeft has the *leftBehind of each hook and command (leftHook).
	hooksLeft sync.Map

	// file-descriptor-store (systemd #14). When fdStoreMax > 0 a
	// $NOTIFY_SOCKET is created at BringUp and the parent listens for
	// sd_notify FDSTORE=1 messages. Stored fds are kept across
	// restarts inside the daemon and prepended to the child's
	// LISTEN_FDS on the next BringUp.
	fdStoreMax      int
	fdStore         *process.FDStore
	fdStorePreserve string // "" | "no" | "yes" | "on-success" (systemd v261)
	// fdCloser closes what the service sent with sd_notify, stored or not.
	fdCloser   unixsock.FDCloser
	notifySock *process.NotifySocketListener
	// notifyStatus is the last STATUS= the service sent (OnNotify), a
	// string; shown as StatusText, and read without queueMu, as the
	// notify listener writes it without.
	notifyStatus atomic.Value
	// notifyErrno and notifyBusError are the last ERRNO= and BUSERROR=
	// (StatusErrno, StatusBusError), kept like notifyStatus.
	notifyErrno    atomic.Int32
	notifyBusError atomic.Value
	// notifyAccessOverride is NOTIFYACCESS=: the notify-access the
	// service set for itself, plus one; 0 for none. Cleared on start.
	notifyAccessOverride atomic.Int32

	// reloadNotify is reload-notify (Type=notify-reload). reloadBegin is
	// the CLOCK_MONOTONIC time (µs) the last reload-signal went out, and
	// reloadState where that reload is (reload* constants); both are
	// shared with the notify listener.
	reloadNotify atomic.Bool
	reloadBegin  atomic.Int64
	reloadState  atomic.Int32
	// reloadMu orders a reload-notify reload's end against the
	// reload-command that asked for it (reloadsignal.go): while
	// reloadCmdRunning, a READY=1 that ends the reload only sets
	// reloadPostPending, and the reload-post-command waits for the
	// command's result.
	reloadMu          sync.Mutex
	reloadCmdRunning  bool
	reloadPostPending bool

	// notifyClosing: the notify listener is being stopped (lockForNotify).
	notifyClosing atomic.Bool

	// Flags that stood each alone between wider fields, with seven bytes of
	// padding: side by side they take one byte each. A record is allocated in
	// steps of some hundred bytes (TestRecordPadding).

	// sendSIGHUP: send-sighup, SIGHUP right after the stop signal
	sendSIGHUP bool
	// socketReusePort: SO_REUSEPORT on inet listeners (see SetSocketReusePort)
	socketReusePort bool
	// socketAccept: inetd nowait, one instance per accepted connection
	socketAccept bool
	// envFileSystemd: env-file-format = systemd.
	envFileSystemd bool
	// startOnCalendarPersistent: catch up a time missed while slinit
	// was down (calendarstart.go).
	startOnCalendarPersistent bool
	// broughtUp: this attempt reached BringUp, so the service left
	// systemd's "inactive"; a start cancelled or refused before it did
	// not, and fires no on-success. Cleared by initiateStart.
	broughtUp bool
	// rerunJob marks the stop of a scripted job the calendar runs
	// again: not a restart, so its dependents, the services part of it
	// and its prepared-by dependencies are left alone, and it is not
	// counted as one (calendarFire).
	rerunJob bool
	// sharedLoggerLossy: (on the logger svc) drop instead of block on backpressure
	sharedLoggerLossy bool
	// noNewPrivs: no-new-privs.
	noNewPrivs bool
	// privatePIDs is private-pids: the runner mounts a /proc of the
	// service's PID namespace.
	privatePIDs bool
	// mountAPIVFS is mount-api-vfs: with a chroot, the API file systems
	// in the jail (slinit-runner's mountAPIVFS).
	mountAPIVFS bool
	// debug raises SIGSTOP in the child before exec so a developer can
	// attach a debugger; the operator resumes it with SIGCONT.
	debug bool
	// cgroupTreeDone: cgroupTreeHold has removed the cgroup already, so
	// the Stopped under way does not. Under queueMu.
	cgroupTreeDone bool
	// schedResetOnFork: sched-reset-on-fork, with schedPolicy.
	schedResetOnFork bool
	// hostMounts: namespace-mount = no, written out
	hostMounts bool
	// memoryKSM: memory-ksm.
	memoryKSM bool
	// removeIPC: remove-ipc.
	removeIPC bool
	// surviveFinalKillSignal: survive-final-kill-signal.
	surviveFinalKillSignal bool
	// passEnvSet: passEnvironment was given.
	passEnvSet bool
	// inheritEnvSet: inheritEnv was given.
	inheritEnvSet bool
	// standardInputSet: standardInput was given.
	standardInputSet bool
	// stabilitySet: stability was given.
	stabilitySet bool
	// restartMaxConsecutiveSet: restartMaxConsecutive was given.
	restartMaxConsecutiveSet bool
	// startedEmitted collapses redundant Started() calls within one
	// session so the boot console shows exactly one "[ OK ] name"
	// per successful start, even when multiple readiness paths race
	// (ready-notification arrives right before the fallback fires,
	// auto-restart flow re-enters, etc.). Cleared in initiateStart()
	// so the next session's Started() emits again.
	startedEmitted bool
	// runtimeMaxSuspended: the running process has the cap taken off
	// (suspendRuntimeMax).
	runtimeMaxSuspended bool
	// jobTimeoutActed: this attempt's job timeout took
	// job-timeout-action, which stands in for failure-action (systemd
	// runs no FailureAction= for a job timeout). Cleared by a new start.
	jobTimeoutActed bool
	// credentialsLeft: a reload took them out; the stop still cleans up.
	credentialsLeft bool
	// dynamicUIDBusy: the UID came back to this service with processes
	// still in its cgroup, which run under it
	// (ExecParams.DynamicUIDBusy).
	dynamicUIDBusy bool
}

// NewServiceRecord creates a new ServiceRecord with default values.
func NewServiceRecord(self Service, set *ServiceSet, name string, recordType ServiceType) *ServiceRecord {
	sr := &ServiceRecord{
		self:        self,
		serviceName: name,
		recordType:  recordType,
		autoRestart: RestartNever,
		termSignal:  syscall.SIGTERM,
		services:    set,
	}
	sr.state.Store(StateStopped)
	sr.desired.Store(StateStopped)
	return sr
}

// --- Interface implementation methods ---

func (sr *ServiceRecord) Name() string             { return sr.serviceName }
func (sr *ServiceRecord) ServiceDir() string       { return sr.serviceDir }
func (sr *ServiceRecord) SetServiceDir(dir string) { sr.serviceDir = dir }

// SetSourceCheck records how to tell whether the files the description was
// read from are still the same (config's sourceList).
func (sr *ServiceRecord) SetSourceCheck(f func() (changed, known bool)) { sr.sourceCheck.Store(&f) }

// NeedsReload reports whether a reload would read something else than was
// loaded; known is false when that cannot be told. It looks at the files, so
// it is not for a caller that holds the scheduling lock.
func (sr *ServiceRecord) NeedsReload() (changed, known bool) {
	if f := sr.sourceCheck.Load(); f != nil {
		return (*f)()
	}
	return false, sr.serviceFile == "" && sr.serviceDir == ""
}

// SetServiceFile records the file the description was read from, which
// is not always the directory and the name: a systemd unit is in
// NAME.service, an instance in its template's file.
func (sr *ServiceRecord) SetServiceFile(path string) { sr.serviceFile = path }

// WaitsForDirs returns the resolved `waits-for.d:` paths from the
// service description (relative or absolute, in declaration order).
// Consumers: persistEnable / persistDisable use the first entry to
// write / remove the enable-symlink into the directory the loader
// will actually scan.
func (sr *ServiceRecord) WaitsForDirs() []string { return sr.waitsForDirs }

// SetWaitsForDirs is called by the config loader with the parsed
// list. Mirrors SetServiceDir's shape.
func (sr *ServiceRecord) SetWaitsForDirs(dirs []string) { sr.waitsForDirs = dirs }
func (sr *ServiceRecord) Description() string           { return sr.description }
func (sr *ServiceRecord) SetDescription(d string)       { sr.description = d }
func (sr *ServiceRecord) Author() string                { return sr.author }
func (sr *ServiceRecord) SetAuthor(s string)            { sr.author = s }
func (sr *ServiceRecord) Version() string               { return sr.version }
func (sr *ServiceRecord) SetVersion(s string)           { sr.version = s }
func (sr *ServiceRecord) Usage() string                 { return sr.usage }
func (sr *ServiceRecord) SetUsage(s string)             { sr.usage = s }

// SetRequiredPaths records files and directories that must exist before
// the service can start. Copies the slices so the caller may reuse them.
func (sr *ServiceRecord) SetRequiredPaths(files, dirs []string) {
	if len(files) > 0 {
		sr.requiredFiles = append(sr.requiredFiles[:0], files...)
	} else {
		sr.requiredFiles = nil
	}
	if len(dirs) > 0 {
		sr.requiredDirs = append(sr.requiredDirs[:0], dirs...)
	} else {
		sr.requiredDirs = nil
	}
}

// RequiredFiles returns the configured list of required files (for tests/introspection).
func (sr *ServiceRecord) RequiredFiles() []string { return sr.requiredFiles }

// RequiredDirs returns the configured list of required directories.
func (sr *ServiceRecord) RequiredDirs() []string { return sr.requiredDirs }

// SetPredicates records the systemd-style start preconditions for this
// service. Copies the slice so the caller may reuse it.
func (sr *ServiceRecord) SetPredicates(preds []Predicate) {
	if len(preds) > 0 {
		sr.predicates = append(sr.predicates[:0], preds...)
	} else {
		sr.predicates = nil
	}
}

// Predicates returns the configured start preconditions for
// introspection/tests.
func (sr *ServiceRecord) Predicates() []Predicate { return sr.predicates }

// SetFailureAction records the system-level action to trigger when this
// service stops in a failure state (failed start, non-zero exit without
// auto-restart, or restart-limit exhausted).
func (sr *ServiceRecord) SetFailureAction(a SystemAction) { sr.failureAction = a }

// SetSuccessAction records the system-level action to trigger when this
// service finishes successfully (clean exit 0, no restart configured).
func (sr *ServiceRecord) SetSuccessAction(a SystemAction) { sr.successAction = a }

// SetActionExitStatus records failure-action-exit-status (failure) or
// success-action-exit-status: the exit status of slinit when that
// action is exit. A negative status unsets it: the main process's.
func (sr *ServiceRecord) SetActionExitStatus(failure bool, status int) {
	if failure {
		sr.failureActionExitStatus, sr.failureActionExitStatusSet = status, status >= 0
	} else {
		sr.successActionExitStatus, sr.successActionExitStatusSet = status, status >= 0
	}
}

// ExitStatusNoneOnFailure is the exit status OnSystemAction gets for a
// failure with no status to pass on: slinit must not report success
// then, so main turns it into 255 unless a status is already set, as
// systemd's emergency_action does for EMERGENCY_ACTION_IS_FAILURE.
const ExitStatusNoneOnFailure = -2

// actionExitStatus is the exit status an exit failure-action
// (failure) or success-action gives slinit, as systemd's
// unit_failure_action_exit_status: the configured one, else the main
// process's exit code, 255 for one killed by a signal, or, with none,
// -1 on success and ExitStatusNoneOnFailure on a failure.
func (sr *ServiceRecord) actionExitStatus(failure bool) int {
	if failure && sr.failureActionExitStatusSet {
		return sr.failureActionExitStatus
	}
	if !failure && sr.successActionExitStatusSet {
		return sr.successActionExitStatus
	}
	none := -1
	if failure {
		none = ExitStatusNoneOnFailure
	}
	// A start that failed on a dependency never ran: the status there
	// is a previous run's (only BringUp clears it).
	if sr.stopReason == ReasonDepFailed {
		return none
	}
	es := sr.self.GetExitStatus()
	switch {
	case es.Exited():
		return es.ExitCode()
	case es.Signaled():
		return 255 // systemd's EXIT_EXCEPTION
	}
	return none
}

// SetStartLimitAction records the action fired when restart-limit-count
// is exhausted. Independent of failure-action which is gated on stopReason;
// this hooks the specific "we asked for a restart but rate-limit denied it"
// path.
func (sr *ServiceRecord) SetStartLimitAction(a SystemAction) { sr.startLimitAction = a }

// StartLimitAction returns the configured restart-limit exhaustion action.
func (sr *ServiceRecord) StartLimitAction() SystemAction { return sr.startLimitAction }

// SetRebootArgument records the optional kernel-command-line passed to
// reboot(2) when failure-action / success-action triggers a reboot.
func (sr *ServiceRecord) SetRebootArgument(s string) { sr.rebootArgument = s }

// FailureAction returns the configured failure action.
func (sr *ServiceRecord) FailureAction() SystemAction { return sr.failureAction }

// SuccessAction returns the configured success action.
func (sr *ServiceRecord) SuccessAction() SystemAction { return sr.successAction }

// RebootArgument returns the configured reboot argument.
func (sr *ServiceRecord) RebootArgument() string { return sr.rebootArgument }

// SetJobTimeout configures JobTimeoutSec=: the whole start job
// (dep-wait + own start-timeout) is aborted when this elapses.
// Zero disables. Cancelled at Started() / Stopped().
func (sr *ServiceRecord) SetJobTimeout(d time.Duration) { sr.jobTimeout = d }

// SetJobRunningTimeout sets job-running-timeout-sec (JobRunningTimeoutSec=).
func (sr *ServiceRecord) SetJobRunningTimeout(d time.Duration) { sr.jobRunningTimeout = d }

// JobTimeout returns the configured job-timeout duration.
func (sr *ServiceRecord) JobTimeout() time.Duration { return sr.jobTimeout }

// SetJobTimeoutAction records job-timeout-action and
// job-timeout-reboot-argument.
func (sr *ServiceRecord) SetJobTimeoutAction(a SystemAction, rebootArg string) {
	sr.jobTimeoutAction, sr.jobTimeoutRebootArg = a, rebootArg
}

// SetRuntimeMax records the maximum total time the service may stay in
// STARTED. A zero or negative duration disables the cap.
func (sr *ServiceRecord) SetRuntimeMax(d time.Duration) { sr.runtimeMax = d }

// SetRuntimeMaxExtra configures the additive jitter drawn from [0, N)
// and added to runtimeMax at armRuntimeMaxTimer time. Zero disables.
func (sr *ServiceRecord) SetRuntimeMaxExtra(d time.Duration) { sr.runtimeMaxExtra = d }

// RuntimeMax returns the configured runtime cap.
func (sr *ServiceRecord) RuntimeMax() time.Duration { return sr.runtimeMax }

// SetOOMPolicy records the cgroup v2 OOM-kill response policy.
func (sr *ServiceRecord) SetOOMPolicy(p OOMPolicy) { sr.oomPolicy = p }

// SetPSIMemoryWatch enables cgroup v2 memory.pressure monitoring. A zero
// threshold selects the default (200ms within a 2s window).
func (sr *ServiceRecord) SetPSIMemoryWatch(enabled bool, threshold time.Duration) {
	sr.psiMemWatch = enabled
	sr.psiMemThr = threshold
}

// SetPSICPUWatch enables cgroup v2 cpu.pressure monitoring.
func (sr *ServiceRecord) SetPSICPUWatch(enabled bool, threshold time.Duration) {
	sr.psiCPUWatch = enabled
	sr.psiCPUThr = threshold
}

// SetPSIIOWatch enables cgroup v2 io.pressure monitoring.
func (sr *ServiceRecord) SetPSIIOWatch(enabled bool, threshold time.Duration) {
	sr.psiIOWatch = enabled
	sr.psiIOThr = threshold
}

// OOMPolicy returns the configured OOM policy.
func (sr *ServiceRecord) OOMPolicy() OOMPolicy { return sr.oomPolicy }

// SetCredentials records the per-service credential sources. Copies
// the slice so the caller may reuse it.
func (sr *ServiceRecord) SetCredentials(c []process.CredentialSource) {
	if len(c) > 0 {
		sr.credentials = append(sr.credentials[:0], c...)
	} else {
		// The process of a running service still has the old ones; its
		// stop removes them.
		sr.credentialsLeft = sr.credentialsLeft || len(sr.credentials) > 0
		sr.credentials = nil
	}
}

// Credentials returns the configured credential sources for
// introspection / tests.
func (sr *ServiceRecord) Credentials() []process.CredentialSource { return sr.credentials }

// SetDynamicUser enables/disables the dynamic-user feature for this
// service. When enabled, BringUp allocates a transient UID from the
// set's pool and Stopped() releases it.
func (sr *ServiceRecord) SetDynamicUser(v bool) { sr.dynamicUser = v }

// DynamicUser reports whether dynamic-user is enabled.
func (sr *ServiceRecord) DynamicUser() bool { return sr.dynamicUser }

// DynamicUID returns the currently allocated transient UID, or 0 if
// none. Concrete services check this in BringUp; the record exposes it
// for introspection and tests.
func (sr *ServiceRecord) DynamicUID() uint32 { return sr.dynamicUID }

// SetRunAsSpec records a run-as value that did not resolve when the
// service was loaded; "" clears it. See bringUpNamesLocked.
//
// keep says that the ids the service has are those of this value, as far as
// anybody can tell (a reload that does not change it and gets no answer): a
// process launched again within the run has them still, and the next start
// looks the value up all the same.
func (sr *ServiceRecord) SetRunAsSpec(spec string, keep bool) {
	sr.runAsSpec, sr.runAsKept = spec, keep
}

// SetGroupSpecs is SetRunAsSpec for the supplementary-groups entries; nil
// clears them.
func (sr *ServiceRecord) SetGroupSpecs(specs []string, keep bool) {
	sr.groupSpecs, sr.groupsKept = specs, keep
}

// RunAsInForce and GroupsInForce report whether the ids the service has are
// those of its configuration.
func (sr *ServiceRecord) RunAsInForce() bool  { return sr.runAsSpec == "" || sr.runAsKept }
func (sr *ServiceRecord) GroupsInForce() bool { return sr.groupSpecs == nil || sr.groupsKept }

// SetRunAsText and SetGroupsText record run-as and supplementary-groups as
// written, for a reload to tell whether it changes them.
func (sr *ServiceRecord) SetRunAsText(spec string)      { sr.runAsText = spec }
func (sr *ServiceRecord) SetGroupsText(groups []string) { sr.groupsText = groups }
func (sr *ServiceRecord) RunAsText() string             { return sr.runAsText }
func (sr *ServiceRecord) GroupsText() []string          { return sr.groupsText }

// allocateDynamicUID reserves a UID from the set's pool and records it
// on the record. No-op when dynamic-user is disabled or a UID is
// already allocated (idempotent across restart attempts within the
// same start cycle).
func (sr *ServiceRecord) allocateDynamicUID() error {
	if !sr.dynamicUser || sr.dynamicUID != 0 {
		return nil
	}
	pool := sr.services.UIDPool()
	// This service has opened none of its directories yet and uses
	// nothing: one it names that an unloaded service's UID is still
	// kept for is closed, and that UID given back, before its start
	// gets there, instead of the start being refused for it.
	sr.services.releaseOrphanUIDs(sr)
	reserved, dirs, wasReserved := pool.ReservedFor(sr.serviceName)
	left := pool.Cgroups(reserved)
	uid, err := pool.Allocate(sr.serviceName)
	if err != nil {
		return err
	}
	sr.dynamicUID = uid
	sr.dynamicDirs = nil
	sr.dynamicCgroups = nil
	sr.dynamicUIDBusy = false
	if wasReserved && reserved == uid {
		sr.dynamicDirs = dirs
		// The UID was kept for this service, for its cgroup or for a
		// directory: what an earlier run left in its cgroup still
		// runs under it. A read of each, and only on this path; a
		// cgroup that cannot be read counts as populated.
		sr.dynamicCgroups, _ = populatedCgroups(left)
		sr.dynamicUIDBusy = len(sr.dynamicCgroups) > 0
		if cg := sr.OwnCgroupPath(); cg != "" && !sr.dynamicUIDBusy {
			sr.dynamicUIDBusy, _ = cgroupProcesses(cg)
		}
	}
	return nil
}

// noteDynamicDir adds d to the set the dynamic UID was given. The start
// says so itself, as it gets to each directory
// (ExecParams.ServiceDirGiven): a directory it was refused for, or
// never reached, is not the UID's, and a UID with no directory goes
// straight back to the pool at the stop. Listing every configured
// directory before the start had a refused one keep a UID "for a
// directory that could not be closed" without ever having run, one per
// service name, until the pool was empty.
func (sr *ServiceRecord) noteDynamicDir(d process.ServiceDir) {
	for _, k := range sr.dynamicDirs {
		if k.Path == d.Path {
			return
		}
	}
	sr.dynamicDirs = append(sr.dynamicDirs, d)
}

// noteServiceDirRefused records that this start was refused for the
// directory at path (ExecParams.ServiceDirRefused). The directory is
// not one of this service's while the refusal stands: it is not listed
// to other starts, and the stop that follows does not close it, even
// when the UID was kept for it since an earlier run.
func (sr *ServiceRecord) noteServiceDirRefused(path string) {
	delete(sr.dirIDs, path)
	sr.dirRefused = path
}

// lockDynamicServiceDirs closes dirs, the directories uid was given, so
// the next service the pool gives uid to cannot enter them
// (process.LockDynamicServiceDir). A directory another running service
// also names is left open: closing it would cut that service off. So is
// one this service still names after a reload turned dynamic-user off:
// it is the static service's now. It reports whether every directory
// was closed; when one was not (left open, or the lock-down failed) the
// caller must not give uid back to the pool.
//
// refused is the directory the start now ending was refused for, if
// any: it is another service's, the refusal said so, and what is asked
// here must not answer otherwise and close it. It is among dirs only
// when the UID was kept for it since an earlier run, and then it stays
// kept, as it was.
func (sr *ServiceRecord) lockDynamicServiceDirs(uid uint32, dirs []process.ServiceDir, refused string) bool {
	all := true
	for _, d := range dirs {
		// The configuration directory was never the UID's: there is
		// nothing to close, whoever else names it, and it is no
		// reason to keep the UID.
		if !process.DynamicOwnsDir(d) {
			continue
		}
		if d.Path == refused || sr.serviceDirInUseElsewhere(d.Path) || (!sr.dynamicUser && sr.namesServiceDir(d.Path)) {
			all = false
			continue
		}
		if err := process.LockDynamicServiceDir(d, uid, uid); err != nil {
			sr.services.logger.Error("Service '%s': dynamic-user: closing %s at stop: %v",
				sr.serviceName, d.Path, err)
			all = false
		}
	}
	return all
}

// stopDynamicUID closes the directories and gives the UID back to the
// pool, or, when a directory could not be closed, keeps the UID
// reserved for this service: given to another service it would own
// what is in that directory. The service's next start gets it back,
// and its next stop tries again. The UID is also kept while the
// service's own cgroup has processes — one that left the process group,
// or that kill-mode = process spared, still runs under it, and the next
// service given the UID would share its identity with that process;
// such a UID goes back by itself once the cgroup is empty. Called from
// Stopped().
func (sr *ServiceRecord) stopDynamicUID() {
	uid := sr.dynamicUID
	if uid == 0 {
		return
	}
	dirs := sr.dynamicDirs
	sr.dynamicDirs = nil
	cgroups := sr.dynamicCgroups
	sr.dynamicCgroups = nil
	if cg := sr.OwnCgroupPath(); cg != "" {
		cgroups = append(cgroups, cg)
	}
	if sr.lockDynamicServiceDirs(uid, dirs, sr.dirRefused) {
		if pool := sr.services.UIDPool(); pool.HoldWhileCgroupPopulated(uid, cgroups, false, dirs) {
			sr.dynamicUID = 0
			sr.services.logger.Info("Service '%s': dynamic-user: UID %d stays reserved for it "+
				"until its cgroup %s is empty", sr.serviceName, uid, strings.Join(pool.Cgroups(uid), ", "))
			return
		}
		sr.releaseDynamicUID()
		return
	}
	sr.services.UIDPool().Reserve(uid, dirs, cgroups...)
	sr.dynamicUID = 0
	sr.services.logger.Info("Service '%s': dynamic-user: UID %d stays reserved for it: "+
		"a directory of it could not be closed", sr.serviceName, uid)
}

// unloadDynamicUID is the last chance, at unload, to give back a UID
// kept reserved at stop: the directories are closed again and, if they
// all close, the UID is released. If one still cannot be closed the
// UID stays reserved under the service's name (a later load of the
// same name gets it back) until slinit restarts: a UID that owns an
// open directory is never handed to another service. One kept for the
// processes left in the service's cgroup stays with the pool, which
// releases it once the cgroup is empty.
func (sr *ServiceRecord) unloadDynamicUID() {
	pool := sr.services.UIDPool()
	uid, dirs, ok := pool.ReservedFor(sr.serviceName)
	if !ok {
		pool.Forget(sr.serviceName)
		return
	}
	if sr.lockDynamicServiceDirs(uid, dirs, "") {
		// Where it ran, not the cgroup configured now: a reload may
		// have set another since.
		if pool.HoldWhileCgroupPopulated(uid, pool.Cgroups(uid), true, dirs) {
			// Processes of it still run under the UID: the pool
			// takes it back, and forgets the name, once they are
			// gone.
			return
		}
		pool.Release(uid)
		pool.Forget(sr.serviceName)
		return
	}
	if sr.dynamicUser {
		// Nothing of this service comes back to close the directory:
		// the set does, once nothing else uses it (releaseOrphanUIDs).
		pool.MarkUnloaded(uid)
		sr.services.logger.Error("Service '%s': dynamic-user: unloaded with a directory still open; "+
			"UID %d stays reserved until the directory can be closed and no process of the service is left",
			sr.serviceName, uid)
		return
	}
	sr.services.logger.Error("Service '%s': dynamic-user: unloaded with a directory still open; "+
		"UID %d stays reserved until slinit restarts", sr.serviceName, uid)
}

// dirInUse reports whether closing the directory at path would cut
// somebody off: a service that is not stopped, other than except, that
// names path or a directory inside it, or opened one there at its
// start; or the processes a stopped service left in its cgroup, whose
// UID is held for them, when that service's directory is path or lies
// inside it (state-directory = a/b under this a). A stopped service
// that merely keeps its UID for a directory runs nothing, is cut off
// from nothing, and is not counted: that would only keep another UID
// out of the pool for a directory that can be closed.
func (ss *ServiceSet) dirInUse(path string, except *ServiceRecord) bool {
	in := func(p string) bool { return p == path || strings.HasPrefix(p, path+"/") }
	exceptName := ""
	if except != nil {
		exceptName = except.serviceName
	}
	for _, d := range ss.UIDPool().DrainingDirs(exceptName) {
		if in(d.Path) {
			return true
		}
	}
	x := &ss.svcDirs
	x.mu.Lock()
	defer x.mu.Unlock()
	x.refresh(ss, [2]string{}, (*ServiceRecord).serviceDirPaths)
	for svc := range x.under[filepath.Clean(path)] {
		rec := svc.Record()
		if rec == except || svc.State() == StateStopped {
			continue
		}
		for _, d := range rec.serviceDirs {
			if in(d.Path) {
				return true
			}
		}
		for p := range rec.dirIDs {
			if in(p) {
				return true
			}
		}
	}
	return false
}

// releaseOrphanUIDs gives back the UIDs kept for the directories of
// services that have been unloaded (UIDPool.Orphans): a UID held for
// processes left in a cgroup whose directory a service without
// dynamic-user then opened, or one whose service was unloaded while
// another ran on its directory. Their own service has no stop or unload
// to come, so each directory is closed here as an unload closes it,
// once no service that is not stopped names it, and the UID is
// released. One whose directory is still in use, or cannot be closed,
// waits for the next call. stopping is the service whose stop or unload
// is in progress, which no longer counts as using anything.
//
// Called where a directory may have become free (a service with
// directories stopped or unloaded) and before a UID is allocated; it
// costs nothing while the pool has no such UID.
func (ss *ServiceSet) releaseOrphanUIDs(stopping *ServiceRecord) {
	pool := ss.UIDPool()
	for _, o := range pool.Orphans() {
		closed := true
		for _, d := range o.dirs {
			if process.DynamicOwnsDir(d) && ss.dirInUse(d.Path, stopping) {
				closed = false
				break
			}
		}
		if !closed {
			continue
		}
		for _, d := range o.dirs {
			if !process.DynamicOwnsDir(d) {
				continue
			}
			if err := process.LockDynamicServiceDir(d, o.uid, o.uid); err != nil {
				ss.logger.Error("dynamic-user: closing %s, left by an unloaded service: %v; UID %d stays reserved",
					d.Path, err, o.uid)
				closed = false
			}
		}
		if closed {
			pool.ReleaseOrphan(o.uid)
		}
	}
}

// namesServiceDir reports whether path is among this service's
// configured directories.
func (sr *ServiceRecord) namesServiceDir(path string) bool {
	for _, d := range sr.serviceDirs {
		if d.Path == path {
			return true
		}
	}
	return false
}

// heldDir is a directory another service holds (otherHeldDirs).
type heldDir struct {
	path string
	// id is what the directory is, when known (hasID): as that
	// service's start opened it, or as it is found now for a stopped
	// service.
	id    process.DirID
	hasID bool
	// stopped: its service is stopped, and holds the directory only
	// through the UID the pool keeps for it.
	stopped bool
}

// otherHeldDirs lists the directories that services other than this one
// hold, for the start (otherServiceDirIDs: what a re-own leaves alone,
// what a dynamic-user start is refused for). The stop asks a narrower
// question, who would be cut off (ServiceSet.dirInUse), of the same
// services: the directory a start was refused for is kept out of the
// stop's hands by the record itself (dirRefused).
//
//   - a service that is not stopped holds the directories it names, and
//     those its start opened (a reload may have changed what it names
//     since);
//   - a stopped service, or one unloaded, holds the directories its
//     dynamic UID was given for as long as the pool keeps that UID for
//     it (UIDPool.HeldDirs), for a directory that could not be closed
//     or for the processes left in its cgroup: the files in them are
//     still that UID's, and it goes to nobody else.
//
// A directory is told by what it is where that is known, not by its
// path, so one renamed inside another service's tree is still known. A
// service whose start has not reached a directory yet has no id for it:
// it takes its own when it gets there.
func (sr *ServiceRecord) otherHeldDirs() []heldDir {
	var held []heldDir
	for _, svc := range sr.services.ListServices() {
		rec := svc.Record()
		if rec == sr || svc.State() == StateStopped {
			continue
		}
		for _, d := range rec.serviceDirs {
			id, ok := rec.dirIDs[d.Path]
			held = append(held, heldDir{path: d.Path, id: id, hasID: ok})
		}
		for path, id := range rec.dirIDs {
			if !rec.namesServiceDir(path) {
				held = append(held, heldDir{path: path, id: id, hasID: true})
			}
		}
	}
	for _, d := range sr.services.UIDPool().HeldDirs(sr.serviceName) {
		if !process.DynamicOwnsDir(d) {
			continue
		}
		h := heldDir{path: d.Path, stopped: true}
		var st unix.Stat_t
		if unix.Lstat(d.Path, &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR {
			h.id, h.hasID = process.DirID{Dev: uint64(st.Dev), Ino: st.Ino}, true
		}
		held = append(held, h)
	}
	return held
}

// serviceDirInUseElsewhere reports whether closing path at this
// service's stop would cut another service off (ServiceSet.dirInUse).
// The directory a start was refused for never gets here
// (lockDynamicServiceDirs).
func (sr *ServiceRecord) serviceDirInUseElsewhere(path string) bool {
	return sr.services.dirInUse(path, sr)
}

// noteServiceDirID records what the directory at path is, as the start
// opened it (ExecParams.ServiceDirOpened).
func (sr *ServiceRecord) noteServiceDirID(path string, id process.DirID) {
	if sr.dirIDs == nil {
		sr.dirIDs = make(map[string]process.DirID, len(sr.serviceDirs))
	}
	sr.dirIDs[path] = id
	if !sr.namesServiceDir(path) {
		sr.serviceDirsChanged()
	}
}

// otherServiceDirIDs lists the directories other services hold
// (otherHeldDirs), by what they are: the counterpart, at start, of
// serviceDirInUseElsewhere at stop. Those of a stopped service whose
// dynamic UID is kept for it are among them, so that a start of a
// service sharing one does not take the files of a UID that is not
// going to anyone else.
//
// held are those of them a stopped service holds through its kept UID.
// The start calls it (ExecParams.OtherServiceDirs) only when one of
// its directories has to be walked or may be another's.
func (sr *ServiceRecord) otherServiceDirIDs() (ids, held []process.DirID) {
	for _, h := range sr.otherHeldDirs() {
		if !h.hasID {
			continue
		}
		ids = append(ids, h.id)
		if h.stopped {
			held = append(held, h.id)
		}
	}
	return ids, held
}

// releaseDynamicUID returns the transient UID to the pool (no-op when
// none was allocated). Called from Stopped().
func (sr *ServiceRecord) releaseDynamicUID() {
	if sr.dynamicUID == 0 {
		return
	}
	sr.services.UIDPool().Release(sr.dynamicUID)
	sr.dynamicUID = 0
}

// SetFDStoreMax configures the file-descriptor-store capacity for this
// service. A value > 0 enables a $NOTIFY_SOCKET listener at BringUp.
func (sr *ServiceRecord) SetFDStoreMax(n int) {
	sr.fdStoreMax = n
	switch {
	case sr.fdStore != nil:
		sr.fdStore.SetMax(n) // a reload
	case n > 0:
		sr.fdStore = process.NewFDStore(n)
		sr.fdStore.ShareCloser(&sr.fdCloser)
	}
}

// FDStoreMax reports the configured capacity.
func (sr *ServiceRecord) FDStoreMax() int { return sr.fdStoreMax }

// SetFDStorePreserve configures whether stored fds survive a service
// stop. Values match systemd's FileDescriptorStorePreserve=: ""/"no"
// clear on stop; "yes" retain until daemon exit; "on-success" retain
// only across a clean exit. No-op when the store is disabled.
func (sr *ServiceRecord) SetFDStorePreserve(mode string) { sr.fdStorePreserve = mode }

// CarryFDStore moves what from's store holds to this record, which takes
// its place at a reload.
func (sr *ServiceRecord) CarryFDStore(from *ServiceRecord) {
	if from.fdStore == nil {
		return
	}
	for _, e := range from.fdStore.Drain() {
		if sr.fdStore == nil {
			sr.fdCloser.Close(e.File)
		} else if err := sr.fdStore.Add(e); err != nil {
			sr.services.logger.Error("Service '%s': stored fd %q not kept: %v", sr.serviceName, e.Name, err)
		}
	}
}

// FDStore returns the underlying store (nil when the feature is off).
func (sr *ServiceRecord) FDStore() *process.FDStore { return sr.fdStore }

// OnNotify implements process.NotifySocketHandler — the listener
// goroutine calls it for every sd_notify packet. READY=1 and WATCHDOG=1
// go to the service's readiness pipe (ProcessService.sdNotify,
// ready-notification = sd-notify); FDSTORE=1 messages stash their
// attached fds; STATUS= is logged.
//
// The fd-store commands are taken in systemd's order of precedence:
// FDSTOREWIPE=<glob> drops every stored fd whose name matches, and
// makes the message's other fd-store commands ignored; else
// FDSTOREREMOVE=1 drops the fds named by FDNAME=, which it requires;
// else FDSTORE=1 adds. Descriptors attached to a removal are not
// stored, and are closed below with the rest.
func (sr *ServiceRecord) OnNotify(msg process.NotifyMessage, fds []*os.File) {
	// The socket is writable by anyone (NewNotifySocketListener): a
	// message counts only from the service's own processes, as
	// NotifyAccess= decides in systemd. Without the check any process of
	// any user could declare the service ready or keep its watchdog fed,
	// and a READY=1 the previous process queued before it died could
	// mark a smooth-recovery relaunch ready at once.
	//
	// The pid of a sender that is gone may be another process's by now, one
	// started during the wait or since. Looked at last: a process that was
	// given it before its pid was allowed is seen here.
	if !sr.awaitNotifyPID() || !sr.notifySenderAllowed(msg.SenderPID) ||
		msg.SenderGone && pidInUse(msg.SenderPID) {
		for _, f := range fds {
			sr.fdCloser.Close(f)
		}
		return
	}
	sr.handleNotify(msg, fds)
}

// handleNotify acts on a notify message from an allowed sender.
func (sr *ServiceRecord) handleNotify(msg process.NotifyMessage, fds []*os.File) {
	// MAINPID= first, as systemd takes it: a READY=1 in the same message
	// is then the new main process's (mainpid.go).
	if msg.HasMainPID || msg.MainPIDFD {
		if a, ok := sr.self.(interface {
			adoptMainPID(pid, sender int, same func(pid int) error)
		}); ok {
			pid, same := notifiedMainPID(msg, fds)
			a.adoptMainPID(pid, msg.SenderPID, same)
		}
		if msg.MainPIDFD && len(fds) == 1 {
			// It was for that: not for FDSTORE=1 in the same message.
			sr.fdCloser.Close(fds[0])
			fds, msg.FDStore = nil, false
		}
	}
	// NOTIFYACCESS= governs the messages after this one.
	if msg.NotifyAccess != "" {
		sr.overrideNotifyAccess(msg.NotifyAccess)
	}
	if sr.reloadNotify.Load() && (msg.Reloading || msg.Ready) {
		sr.noteReloadNotify(msg)
	}
	if msg.RestartReset {
		if r, ok := sr.self.(interface{ resetRestartBackoff() }); ok {
			r.resetRestartBackoff()
		}
	}
	if msg.HasWatchdogUSec {
		if w, ok := sr.self.(interface{ overrideWatchdog(time.Duration) }); ok {
			w.overrideWatchdog(msg.WatchdogUSec)
		}
	}
	if msg.Ready || msg.Watchdog {
		if n, ok := sr.self.(interface{ sdNotify(ready, watchdog bool) }); ok {
			n.sdNotify(msg.Ready, msg.Watchdog)
		}
	}
	// After READY=1: with it, it is the running service that asks. (systemd
	// does not look at a READY=1 that comes with a STOPPING=1.)
	if msg.Stopping {
		if n, ok := sr.self.(interface{ notifyStopping() }); ok {
			n.notifyStopping()
		}
	}
	if msg.ExtendTimeout > 0 {
		if e, ok := sr.self.(interface{ extendTimeout(time.Duration) }); ok {
			e.extendTimeout(msg.ExtendTimeout)
		}
	}
	if msg.WatchdogTrigger {
		if w, ok := sr.self.(interface{ forceWatchdog() }); ok {
			w.forceWatchdog()
		}
	}
	switch {
	case msg.HasFDStoreWipe:
		if !process.ValidFDName(msg.FDStoreWipe) {
			sr.services.logger.Error("Service '%s': FDSTOREWIPE=%q is not a valid pattern, ignoring",
				sr.serviceName, msg.FDStoreWipe)
		} else if sr.fdStore != nil {
			n := sr.fdStore.Remove(func(name string) bool { return process.MatchFDName(msg.FDStoreWipe, name) })
			sr.services.logger.Info("Service '%s': fd-store wiped %d fd(s) matching %q; store=%d/%d",
				sr.serviceName, n, msg.FDStoreWipe, sr.fdStore.Len(), sr.fdStoreMax)
		}
		msg.FDStore = false
	case msg.FDStoreRemove:
		if !process.ValidFDName(msg.FDName) {
			sr.services.logger.Error("Service '%s': FDSTOREREMOVE=1 without a valid FDNAME=, ignoring",
				sr.serviceName)
		} else if sr.fdStore != nil {
			n := sr.fdStore.Remove(func(name string) bool { return name == msg.FDName })
			sr.services.logger.Info("Service '%s': fd-store removed %d fd(s) named %q; store=%d/%d",
				sr.serviceName, n, msg.FDName, sr.fdStore.Len(), sr.fdStoreMax)
		}
		msg.FDStore = false
	}
	if msg.FDStore && sr.fdStore != nil {
		name := msg.FDName
		if name != "" && !process.ValidFDName(name) {
			// A ':' in it would shift every name after it in LISTEN_FDNAMES.
			sr.services.logger.Error("Service '%s': FDNAME=%q is not a valid name, ignoring it",
				sr.serviceName, name)
			name = ""
		}
		if name == "" {
			name = "stored"
		}
		if msg.FDsLost {
			sr.services.logger.Error("Service '%s': not all descriptors sent with FDSTORE=1 could be received",
				sr.serviceName)
		}
		for _, f := range fds {
			if err := sr.fdStore.Add(process.FDStoreEntry{Name: name, File: f, NoPoll: msg.FDNoPoll}); err != nil {
				sr.services.logger.Error(
					"Service '%s': fd-store rejected fd %s: %v",
					sr.serviceName, f.Name(), err)
			}
		}
		sr.services.logger.Info(
			"Service '%s': fd-store accepted %d fd(s); store=%d/%d",
			sr.serviceName, len(fds), sr.fdStore.Len(), sr.fdStoreMax)
		fds = nil
	}
	// Anything we were handed and did not take ownership of has to be
	// closed here. The store's Add() closes on both of its rejection
	// paths, so the leak was only this one: a datagram carrying
	// SCM_RIGHTS *without* FDSTORE=1 — a plain STATUS= line with
	// descriptors attached, say — fell through and dropped every
	// *os.File on the floor. Their only release was then the GC
	// finalizer, and PID 1 allocates little, so a service looping
	// sd_notify with descriptors attached can accumulate them faster
	// than they are reclaimed. A PID 1 at RLIMIT_NOFILE accepts no
	// control connections, opens no log files and forks nothing.
	//
	// Found by turning the CVE classes on systemdfree.com into checks
	// against slinit: this is the CVE-2021-33910 shape — unbounded
	// resource use in PID 1 driven by untrusted input — reached from a
	// service rather than from a mount path.
	for _, f := range fds {
		sr.fdCloser.Close(f)
	}

	if msg.HasErrno {
		sr.notifyErrno.Store(int32(msg.Errno))
	}
	if msg.BusError != "" {
		sr.notifyBusError.Store(msg.BusError)
	}

	// Logged when it changes: a daemon may resend the same STATUS= every
	// few seconds (php-fpm does), and each would be a line in PID 1's log.
	// An empty one clears it.
	if msg.HasStatus && msg.Status != sr.NotifyStatus() {
		if !utf8.ValidString(msg.Status) {
			sr.services.logger.Error("Service '%s': STATUS=%q is not valid UTF-8, ignoring", sr.serviceName, msg.Status)
			return
		}
		sr.notifyStatus.Store(msg.Status)
		if msg.Status != "" {
			sr.services.logger.Info("Service '%s': status %q", sr.serviceName, msg.Status)
		}
	}
}

// NotifyStatus is the last STATUS= the service sent with sd_notify, ""
// for none since its process started.
func (sr *ServiceRecord) NotifyStatus() string {
	v, _ := sr.notifyStatus.Load().(string)
	return v
}

// NotifyError is the last ERRNO= (0 for none) and BUSERROR= the service
// sent with sd_notify since its process started.
func (sr *ServiceRecord) NotifyError() (errno int, busError string) {
	b, _ := sr.notifyBusError.Load().(string)
	return int(sr.notifyErrno.Load()), b
}

// notifySenderAllowed reports whether a notify message from pid counts:
// it must come from the service's main process, or, unless
// notify-access = main is in force, from a process descended from it (a
// shell script's slinit-notify, a daemon's worker). The descent is read
// from /proc, at most 64 generations up; a process re-parented away from
// the main process (a double fork) is no longer its descendant.
// NOTIFYACCESS=none drops every message until the next start. While the
// process slinit launched runs beside a main process named with MAINPID=,
// it and its descendants count as the main process's do.
//
// Membership of the process group slinit created for the run, which a
// MAINPID= target may show instead (inLaunchGroup), does not make a
// sender: a group can be joined from anywhere in its session, which for
// a service started without one of its own is slinit's, shared with
// other services, so another service could join it and speak for this
// one. A target that joined has only put itself in reach of the
// signals the group already gets.
func (sr *ServiceRecord) notifySenderAllowed(pid int) bool {
	if pid <= 0 {
		return false
	}
	access, set := sr.effectiveNotifyAccess()
	if set && access == NotifyAccessNone && sr.notifyAccessOverride.Load() != 0 {
		return false
	}
	p, ok := sr.self.(interface{ PID() int })
	if !ok {
		return false
	}
	main := p.PID()
	if main <= 0 {
		return false
	}
	if pid == main {
		return true
	}
	if set && access == NotifyAccessMain {
		return false
	}
	if isDescendantOf(pid, main) {
		return true
	}
	// After a MAINPID= the process slinit launched is still the service's
	// own, until it exits: it can name the next main process, or itself.
	l, ok := sr.self.(interface{ launcherPID() int })
	if !ok {
		return false
	}
	launcher := l.launcherPID()
	return launcher > 0 && (pid == launcher || isDescendantOf(pid, launcher))
}

// pidInUse reports whether there is a process pid. A variable for the tests.
var pidInUse = func(pid int) bool { return pid > 0 && unix.Kill(pid, 0) != unix.ESRCH }

// awaitNotifyPID waits, when the service has no main process, for a start
// under way to be over. The listener runs before the process does, and
// startProcess publishes the pid, under queueMu, only some time after the
// fork: a service quick to send READY=1 or MAINPID= was a stranger until
// then, and the message was dropped for good. False when the listener is
// being stopped.
func (sr *ServiceRecord) awaitNotifyPID() bool {
	if p, ok := sr.self.(interface{ PID() int }); !ok || p.PID() > 0 {
		return true
	}
	if !sr.rlockForNotify() {
		return false
	}
	sr.services.queueMu.RUnlock()
	return true
}

// effectiveNotifyAccess is the notify-access in force: NOTIFYACCESS=
// when the service has sent one since it started, else the configured
// one; set is false when neither says.
func (sr *ServiceRecord) effectiveNotifyAccess() (access NotifyAccess, set bool) {
	if o := sr.notifyAccessOverride.Load(); o != 0 {
		return NotifyAccess(o - 1), true
	}
	return sr.notifyAccess, sr.notifyAccessSet
}

// overrideNotifyAccess is NOTIFYACCESS=: the service sets its own
// notify-access until its next start, as systemd's
// service_override_notify_access. Taken from any sender notify-access
// allowed, as there; *none* is then final for the run.
func (sr *ServiceRecord) overrideNotifyAccess(v string) {
	n, err := ParseNotifyAccess(v)
	if err != nil || v == "" {
		sr.services.logger.Error("Service '%s': NOTIFYACCESS=%q is not main, exec, all or none, ignoring",
			sr.serviceName, v)
		return
	}
	if old, set := sr.effectiveNotifyAccess(); set && old == n {
		return
	}
	sr.notifyAccessOverride.Store(int32(n) + 1)
	sr.services.logger.Info("Service '%s': notify-access set to %s by NOTIFYACCESS=", sr.serviceName, n)
}

// parentPID is pid's parent from /proc/PID/stat, 0 when it cannot be
// read. The fields after the command name, which may hold spaces and
// parentheses, are read from the last ')'.
func parentPID(pid int) int {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0
	}
	f := bytes.Fields(b[i+1:])
	if len(f) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(string(f[1]))
	return ppid
}

// setupNotifySocket creates the per-service $NOTIFY_SOCKET and starts
// the listener. Called from BringUp when fdStoreMax > 0. The returned
// path goes into the child's environment.
func (sr *ServiceRecord) setupNotifySocket(uid, gid uint32) (string, error) {
	if sr.notifySock != nil {
		sr.notifyClosing.Store(true)
		sr.notifySock.Stop()
	}
	sr.notifyClosing.Store(false)
	l, err := process.NewNotifySocketListener(sr.serviceName, uid, gid)
	if err != nil {
		return "", err
	}
	l.ShareCloser(&sr.fdCloser)
	sr.notifySock = l
	l.Start(sr)
	return l.Path(), nil
}

// teardownNotifySocket stops the listener if running.
//
// It runs under queueMu (Stopped, BringUp), and Stop waits for the
// listener goroutine, which may itself be waiting for queueMu in a
// handler (EXTEND_TIMEOUT_USEC=, WATCHDOG_USEC=, RESTART_RESET=,
// WATCHDOG=trigger): notifyClosing, set first, tells those handlers to
// drop the message instead (lockForNotify), so the wait ends.
func (sr *ServiceRecord) teardownNotifySocket() {
	if sr.notifySock != nil {
		sr.notifyClosing.Store(true)
		sr.notifySock.Stop()
		sr.notifySock = nil
	}
}

// lockForNotify takes queueMu for a notify handler, which runs on the
// listener goroutine: false, and no lock, once the listener is being
// stopped by someone who holds queueMu and waits for this goroutine.
func (sr *ServiceRecord) lockForNotify() bool {
	for !sr.services.queueMu.TryLock() {
		if sr.notifyClosing.Load() {
			return false
		}
		time.Sleep(time.Millisecond)
	}
	return true
}

// rlockForNotify is lockForNotify for a read lock.
func (sr *ServiceRecord) rlockForNotify() bool {
	for !sr.services.queueMu.TryRLock() {
		if sr.notifyClosing.Load() {
			return false
		}
		time.Sleep(time.Millisecond)
	}
	return true
}

// armRuntimeMaxTimer schedules a stop request runtimeMax after now.
// Called from Started(), and for a process launched in a service that is
// up when the one before had the cap taken off (newRunInPlace). The
// AfterFunc runs in its own goroutine, so it acquires queueMu before
// touching service state. A previously-armed timer (from a prior restart)
// is cancelled first.
func (sr *ServiceRecord) armRuntimeMaxTimer() {
	sr.cancelRuntimeMaxTimer()
	sr.runtimeMaxSuspended = false
	if sr.runtimeMax <= 0 {
		return
	}
	// Apply RuntimeRandomizedExtraSec jitter per-session so consecutive
	// starts of the same service, and a fleet of identical instances,
	// don't converge on a single tick.
	d := sr.runtimeMax + jitter(sr.runtimeMaxExtra)
	svc := sr.self
	set := sr.services
	name := sr.serviceName
	var t *time.Timer
	t = crashguard.AfterFunc("service.armRuntimeMaxTimer timer", d, func() {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		// Only the timer still armed is current: a callback that fired
		// while queueMu was held across a stop and a new start (Stop
		// returns false once the callback is running) belongs to the
		// previous run, and would stop the new one.
		if sr.runtimeMaxTimer != t {
			return
		}
		// Re-check: the service may have already stopped (process
		// exited on its own, operator stopped it) between the timer
		// firing and us acquiring the lock. Stopping a STOPPED service
		// is a no-op but logging is noisy.
		if svc.State() != StateStarted {
			return
		}
		// The run ends as a timeout, a failure, as systemd's
		// RuntimeMaxSec= ends it (result "timeout"): restart = yes or
		// on-failure brings the service back, as a watchdog expiry does,
		// and otherwise it is left stopped and failed. It used to be an
		// operator stop, so RuntimeMaxSec=1d with Restart=always, the
		// usual way to restart a leaky daemon daily, stopped it for good.
		set.logger.Error("Service '%s': runtime-max-sec (%s) reached, stopping",
			name, d)
		rec := svc.Record()
		withRestart := false
		switch rec.autoRestartThisRun() {
		case RestartAlways, RestartOnFailure:
			withRestart = rec.checkRestartOnce()
		}
		rec.stopReason = ReasonTimedOut
		rec.forceStop = true
		rec.markFailedBySlinitAs("timeout")
		rec.doStop(withRestart)
		set.processQueuesLocked()
	})
	sr.runtimeMaxTimer = t
	sr.runtimeMaxUntil = time.Now().Add(d)
}

// extendRuntimeMaxLocked pushes a running runtime-max timer back so it
// fires no sooner than until (EXTEND_TIMEOUT_USEC=, which systemd applies
// to RuntimeMaxSec= while the service runs). Caller holds queueMu.
func (sr *ServiceRecord) extendRuntimeMaxLocked(until time.Time) {
	t := sr.runtimeMaxTimer
	if t == nil || !until.After(sr.runtimeMaxUntil) {
		return
	}
	// Stop fails once the callback is under way; it then finds the run
	// over, or acts as it would have.
	if t.Stop() {
		t.Reset(time.Until(until))
		sr.runtimeMaxUntil = until
	}
}

// cancelRuntimeMaxTimer disarms the runtime cap timer if armed. Safe to
// call when no timer is active.
func (sr *ServiceRecord) cancelRuntimeMaxTimer() {
	if sr.runtimeMaxTimer != nil {
		sr.runtimeMaxTimer.Stop()
		sr.runtimeMaxTimer = nil
	}
}

// suspendRuntimeMax takes the runtime cap off the process that runs now; the
// next one has it again, from its launch. Caller holds queueMu.
func (sr *ServiceRecord) suspendRuntimeMax() {
	sr.runtimeMaxSuspended = sr.runtimeMaxSuspended || sr.runtimeMaxTimer != nil
	sr.cancelRuntimeMaxTimer()
}

// armJobTimeoutTimer starts a wall-clock timer that fires jobTimeout
// after initiateStart. If the service is still StateStarting when the
// timer fires (dep-wait, start-limiter, or the child's own start-
// timeout hasn't yanked it), the start is failed. Cancelled once the
// service reaches STARTED or STOPPED.
func (sr *ServiceRecord) armJobTimeoutTimer() {
	sr.cancelJobTimeoutTimer()
	if sr.jobTimeout <= 0 {
		return
	}
	sr.armJobTimer(sr.jobTimeout, "job-timeout-sec")
}

// armJobRunningTimeout applies job-running-timeout-sec once the start
// begins to run, as systemd's job_start_timer does when the job starts:
// the deadline moves only if this one comes sooner.
func (sr *ServiceRecord) armJobRunningTimeout() {
	d := sr.jobRunningTimeout
	if d <= 0 {
		return
	}
	if sr.jobTimeoutTimer != nil && !sr.jobDeadline.After(time.Now().Add(d)) {
		return
	}
	sr.cancelJobTimeoutTimer()
	sr.armJobTimer(d, "job-running-timeout-sec")
}

// armJobTimer arms the job's timer to fire d from now; what names the
// setting in the log.
func (sr *ServiceRecord) armJobTimer(d time.Duration, what string) {
	svc := sr.self
	set := sr.services
	name := sr.serviceName
	var t *time.Timer
	t = crashguard.AfterFunc("service.armJobTimer timer", d, func() {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		// A callback that fired while queueMu was held across a stop and
		// a restart belongs to the previous attempt: Stop cannot recall
		// it once it runs, and the new attempt is STARTING too, so the
		// state alone would fail it at once.
		if sr.jobTimeoutTimer != t || svc.State() != StateStarting {
			return
		}
		set.logger.Error("Service '%s': %s (%s) elapsed, failing start",
			name, what, d)
		rec := svc.Record()
		// job-timeout-action, as systemd's emergency_action for a job
		// timeout: a failure with no exit status of its own (an exit
		// gives 255). In place of failure-action, decided here so the
		// stop below cannot race it. Not for a start the operator has
		// since stopped (one that could not be interrupted is still
		// STARTING), and not once a shutdown has begun, as
		// failure-action is not.
		act := rec.jobTimeoutAction
		fire := act != ActionNone && rec.desired.Load() != StateStopped && !set.IsShuttingDown()
		rec.jobTimeoutActed = fire
		rec.stopReason = ReasonTimedOut
		rec.markFailedBySlinitAs("timeout")
		if rec.IsStartPinned() {
			// A pin refuses a stop, and the start waited on with its
			// timer gone. It fails as it does at start-timeout, and the
			// pin, a waiting dependent's too, goes with it.
			rec.failStart(false)
		} else {
			rec.startFailed = true
			rec.UnrecoverableStop()
		}
		set.processQueuesLocked()
		if fire {
			set.logger.Error("Service '%s': job-timeout-action %s", name, act)
			set.fireSystemAction(act, rec.jobTimeoutRebootArg, ExitStatusNoneOnFailure)
		}
	})
	sr.jobTimeoutTimer = t
	sr.jobDeadline = time.Now().Add(d)
}

// cancelJobTimeoutTimer disarms the job-timeout timer if armed.
func (sr *ServiceRecord) cancelJobTimeoutTimer() {
	if sr.jobTimeoutTimer != nil {
		sr.jobTimeoutTimer.Stop()
		sr.jobTimeoutTimer = nil
	}
}

// chooseStoppedAction picks the system-level action to apply now that
// the service has reached STOPPED. Returns ActionNone when the daemon
// is already shutting down (we don't second-guess shutdown ordering),
// when the service is about to restart (the failure is recoverable),
// or when neither action is configured.
// failure reports which of the two it is: the actions may be the same.
func (sr *ServiceRecord) chooseStoppedAction(willRestart bool) (action SystemAction, failure bool) {
	if willRestart || sr.services.IsShuttingDown() || sr.jobTimeoutActed {
		return ActionNone, false
	}
	switch sr.stoppedAs() {
	case endFailed:
		return sr.failureAction, true
	case endClean:
		return sr.successAction, false
	}
	return ActionNone, false
}

// How a stop that does not restart ended, for failure-action /
// success-action and on-failure.
const (
	endOther = iota
	endFailed
	endClean
)

func (sr *ServiceRecord) stoppedAs() int {
	// Failure path: start never succeeded, or post-start failure
	// surfaced (signal/non-zero exit/timeout) — anything other than a
	// clean operator-issued stop or a clean post-run finish.
	exitStatus := sr.self.GetExitStatus()
	cleanFinish := sr.stopReason == ReasonTerminated && sr.cleanEnd(exitStatus)
	if sr.startFailed ||
		sr.stopReason == ReasonFailed ||
		sr.stopReason == ReasonExecFailed ||
		sr.stopReason == ReasonTimedOut ||
		(sr.stopReason == ReasonTerminated && sr.processEndIsFailure(exitStatus, !cleanFinish)) ||
		(sr.stopReason == ReasonDepFailed && sr.failureConditions.Dependency) {
		return endFailed
	}
	// failure-conditions = none can leave a non-clean end that is
	// neither: it is not a failure, and it is not a success either.
	// Success path: only fire for a service that finished on its own
	// with a clean exit. Operator-issued stops (ReasonNormal without a
	// terminated process) do not count.
	if cleanFinish {
		return endClean
	}
	return endOther
}

// processEndIsFailure applies failure-conditions to the end of a process
// that had started. legacy is the caller's own long-standing answer, which
// "process-fails" (the default) keeps: on-failure and failure-action have
// always disagreed about the admin signals, and the directive is not the
// place to settle that.
func (sr *ServiceRecord) processEndIsFailure(es ExitStatus, legacy bool) bool {
	switch sr.failureConditions.Primary {
	case FailOnProcessStop:
		return es.Exited() || es.Signaled() || es.Vanished
	case FailNever:
		return false
	}
	return legacy
}

// restartableFailure is the process-fails reading that restart =
// on-failure has always used: a non-zero exit, a signal other than the
// administrative ones (matching dinit), or a vanished bgprocess daemon —
// and never a clean exit (IsCleanExit), which a status listed in
// success-exit-status is.
func (sr *ServiceRecord) restartableFailure(es ExitStatus) bool {
	if sr.failedBySlinit {
		return true
	}
	if sr.IsCleanExit(es) {
		return false
	}
	if es.Signaled() {
		switch es.Signal() {
		case syscall.SIGHUP, syscall.SIGINT, syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGTERM:
			return false
		}
		return true
	}
	if es.Exited() {
		return es.ExitCode() != 0
	}
	// A watched process that disappeared without a status we could
	// collect — a bgprocess daemon, which is not our child. It was
	// running and now it is not, which is a failure however it happened;
	// the alternative is to decline the restart on the strength of a
	// status that belongs to a different process.
	return es.Vanished
}

// stopIsFailure reports whether the stop in progress counts as a failure,
// for the dependents that opted into dependency-fails. The rule for a
// process end is on-failure's, as dinit's is: its FAILED reason comes from
// the same test.
func (sr *ServiceRecord) stopIsFailure() bool {
	switch sr.stopReason {
	case ReasonFailed, ReasonExecFailed, ReasonTimedOut, ReasonDepFailed:
		return true
	case ReasonTerminated:
		es := sr.self.GetExitStatus()
		return sr.processEndIsFailure(es, sr.restartableFailure(es))
	}
	return sr.startFailed
}

// IsFailed is the daemon's verdict for `slinitctl is-failed`: a stopped
// service whose start failed, or whose stop counts as a failure under
// its failure-conditions. A service stopped on request has not failed.
func (sr *ServiceRecord) IsFailed() bool {
	if sr.startFailed {
		return true
	}
	if sr.state.Load() != StateStopped {
		return false
	}
	switch sr.stopReason {
	case ReasonFailed, ReasonExecFailed, ReasonTimedOut, ReasonDepFailed:
		return true
	case ReasonTerminated:
		es := sr.self.GetExitStatus()
		return sr.processEndIsFailure(es, !sr.cleanEnd(es))
	}
	return false
}

// markSkippedStart short-circuits the start path when a condition-*
// predicate fails: the service transitions straight to STARTED with
// no process so dependents proceed as if the start succeeded, and
// WasStartSkipped() returns true for introspection. Mirrors
// systemd's "ConditionXxx=" silent-skip semantics.
func (sr *ServiceRecord) markSkippedStart() {
	sr.startSkipped = true
	sr.Started()
}

// markSkippedStartReason is markSkippedStart with the predicate's own
// words kept for reporting.
func (sr *ServiceRecord) markSkippedStartReason(reason string) {
	sr.startSkipReason = reason
	sr.markSkippedStart()
}

// StartSkipReason returns why the last start was skipped, or "".
func (sr *ServiceRecord) StartSkipReason() string { return sr.startSkipReason }

// PredicateOutcome is the result of evaluating CheckPredicates.
type PredicateOutcome uint8

const (
	PredOK     PredicateOutcome = iota // all checks passed (or none configured)
	PredSkip                           // a condition-* failed → skip silently
	PredFailed                         // an assert-* failed → fail start
)

// CheckPredicates evaluates every configured predicate in order and
// returns the strictest outcome. Within a category the FIRST failing
// predicate wins (so the reason string points at it). assert-* outranks
// condition-*: an assertion failure is still surfaced even if a prior
// condition would have caused a skip.
//
// Returns ("", "") when every predicate passes or none are configured.
func (sr *ServiceRecord) CheckPredicates() (PredicateOutcome, string) {
	// The caller (BringUp) holds queueMu, as prepareHookCmdLocked wants.
	hp, _ := sr.self.(hookCmdPreparer)
	prep := prepareExecCondition(hp)
	res := make([]predResult, len(sr.predicates))
	for i, p := range sr.predicates {
		if r, ok := sr.nameAnswers[i]; ok {
			res[i] = r
		} else if p.Kind == PredServiceStarted {
			res[i].ok, res[i].why = sr.checkServiceStarted(p)
		} else {
			res[i].ok, res[i].why = p.evaluateWith(prep)
		}
	}
	out, why := combinePredicates(sr.predicates, res)
	return out, why
}

// predResult is one predicate's answer.
type predResult struct {
	ok  bool
	why string
}

// combinePredicates is CheckPredicates' verdict from the answers res to
// preds, one for one.
//
// As systemd's condition_test_list, each list (conditions, assertions)
// needs every plain check to hold and, when it has triggering ones
// ("|"), at least one of those.
func combinePredicates(preds []Predicate, res []predResult) (PredicateOutcome, string) {
	var (
		firstSkipReason string
		failReason      string
	)
	// Per list: whether it has triggers, whether one held, and the
	// triggers that failed, for the reason.
	var trig [2]struct {
		has, held bool
		failed    []string
	}
	for i, p := range preds {
		ok, why := res[i].ok, res[i].why
		if p.Trigger {
			l := &trig[0]
			if p.IsAssert {
				l = &trig[1]
			}
			l.has = true
			if ok {
				l.held = true
			} else {
				l.failed = append(l.failed, fmt.Sprintf("%s (%s)", p.String(), why))
			}
			continue
		}
		if ok {
			continue
		}
		if p.IsAssert {
			if failReason == "" {
				failReason = fmt.Sprintf("%s failed: %s", p.String(), why)
			}
			continue
		}
		if firstSkipReason == "" {
			firstSkipReason = fmt.Sprintf("%s failed: %s", p.String(), why)
		}
	}
	if l := trig[1]; l.has && !l.held && failReason == "" {
		failReason = "no triggering assertion held: " + strings.Join(l.failed, "; ")
	}
	if l := trig[0]; l.has && !l.held && firstSkipReason == "" {
		firstSkipReason = "no triggering condition held: " + strings.Join(l.failed, "; ")
	}
	if failReason != "" {
		return PredFailed, failReason
	}
	if firstSkipReason != "" {
		return PredSkip, firstSkipReason
	}
	return PredOK, ""
}

// checkServiceStarted answers the one predicate that asks about slinit
// rather than the machine: is the named service already STARTED?
//
// This is `Requisite=`'s semantic, and it is a precondition rather than
// a dependency on purpose. A dependency type would have to either start
// the target (depends-on, depends-ms, prepared-by) or merely order
// against it (before, after) — and the point of Requisite= is that it
// does neither: the service must already be up, this one does not bring
// it up, and if it is down the start fails.
//
// Ordering is the caller's business, exactly as in systemd: pair it with
// `after:` when the two could be starting at the same moment, or the
// answer depends on who got there first.
//
// Lives here and not in Predicate.Evaluate because it needs the service
// set, and keeping Evaluate a pure function of the machine is worth more
// than putting every predicate behind one call.
func (sr *ServiceRecord) checkServiceStarted(p Predicate) (bool, string) {
	name := p.Param
	if name == "" {
		return p.Negate, "no service named"
	}
	// findPlaceholders=false: a placeholder stands for a service that
	// was referenced but never loaded, and "referenced" is not
	// "running".
	svc := sr.services.FindService(name, false)
	found := svc != nil
	started := found && svc.State() == StateStarted
	if p.Negate {
		if started {
			return false, fmt.Sprintf("service %q is started", name)
		}
		return true, ""
	}
	if started {
		return true, ""
	}
	if !found {
		return false, fmt.Sprintf("service %q is not loaded", name)
	}
	return false, fmt.Sprintf("service %q is %s, not STARTED", name, svc.State())
}

// CheckRequiredPaths verifies all configured required paths exist. Returns
// the first error encountered with a clear message suitable for logging.
// The check is deliberately read-only: it does not create or modify anything.
// Mirrors OpenRC semantics: required_dirs → stat+is-dir, required_files →
// stat+readable. Symlinks are followed (os.Stat, not os.Lstat) to match the
// shell test operators [ -d ... ] and [ -r ... ].
func (sr *ServiceRecord) CheckRequiredPaths() error {
	return checkRequiredPaths(sr.requiredDirs, sr.requiredFiles)
}

func checkRequiredPaths(dirs, files []string) error {
	for _, d := range dirs {
		st, err := os.Stat(d)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("required directory %q does not exist", d)
			}
			return fmt.Errorf("required directory %q: %w", d, err)
		}
		if !st.IsDir() {
			return fmt.Errorf("required directory %q is not a directory", d)
		}
	}
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("required file %q does not exist", f)
			}
			return fmt.Errorf("required file %q: %w", f, err)
		}
		if st.IsDir() {
			return fmt.Errorf("required file %q is a directory", f)
		}
		// Readability check: open O_RDONLY and immediately close.
		// O_NONBLOCK so a FIFO does not block PID 1 in open(2)
		// waiting for a writer.
		rf, err := os.OpenFile(f, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return fmt.Errorf("required file %q is not readable: %w", f, err)
		}
		rf.Close()
	}
	return nil
}
func (sr *ServiceRecord) LoadModTime() time.Time      { return sr.loadModTime }
func (sr *ServiceRecord) SetLoadModTime(t time.Time)  { sr.loadModTime = t }
func (sr *ServiceRecord) Type() ServiceType           { return sr.recordType }
func (sr *ServiceRecord) State() ServiceState         { return sr.state.Load() }
func (sr *ServiceRecord) TargetState() ServiceState   { return sr.desired.Load() }
func (sr *ServiceRecord) StopReason() StoppedReason   { return sr.stopReason }
func (sr *ServiceRecord) RequiredBy() int             { return sr.requiredBy }
func (sr *ServiceRecord) Dependencies() []*ServiceDep { return sr.dependsOn }
func (sr *ServiceRecord) Dependents() []*ServiceDep   { return sr.dependents }
func (sr *ServiceRecord) DepDepth() int               { return sr.depDepth }
func (sr *ServiceRecord) SetDepDepth(d int)           { sr.depDepth = d }
func (sr *ServiceRecord) Record() *ServiceRecord      { return sr }
func (sr *ServiceRecord) PID() int                    { return -1 }
func (sr *ServiceRecord) GetExitStatus() ExitStatus   { return ExitStatus{} }
func (sr *ServiceRecord) BecomingInactive()           {}
func (sr *ServiceRecord) CheckRestart() bool {
	if sr.consecutiveLimitReached() {
		return false
	}
	sr.consecutiveRestarts++
	return true
}

// CancelPendingRestart default: no restart-delay timer exists for this
// service kind, so there is never one to disarm.
func (sr *ServiceRecord) CancelPendingRestart() bool { return false }

// ScheduleRestartWithBackoff default: no delay semantics for this
// service kind. Types with a restart-delay knob (ProcessService,
// BGProcessService) override this.
func (sr *ServiceRecord) ScheduleRestartWithBackoff() bool { return false }
func (sr *ServiceRecord) GetSmoothRecovery() bool          { return sr.smoothRecovery }
func (sr *ServiceRecord) IsManualStart() bool              { return sr.manualStart }
func (sr *ServiceRecord) RefusesManualStart() bool         { return sr.refuseManualStart }
func (sr *ServiceRecord) RefusesManualStop() bool          { return sr.refuseManualStop }
func (sr *ServiceRecord) StopsWhenUnneeded() bool          { return sr.stopWhenUnneeded }

// wantStopped sets desired STOPPED for a stop asked of the service
// (see releasedStop); Release sets it itself.
func (sr *ServiceRecord) wantStopped() {
	sr.releasedStop = false
	sr.desired.Store(StateStopped)
}

// UnrecoverableStop forces the service to stop without possibility of restart.
func (sr *ServiceRecord) UnrecoverableStop() {
	sr.wantStopped()
	sr.ForcedStop()
}

func (sr *ServiceRecord) AddListener(l ServiceListener) {
	sr.listenerMu.Lock()
	defer sr.listenerMu.Unlock()
	sr.listeners = append(sr.listeners, l)
}

func (sr *ServiceRecord) RemoveListener(l ServiceListener) {
	sr.listenerMu.Lock()
	defer sr.listenerMu.Unlock()
	for i, existing := range sr.listeners {
		if existing == l {
			// Swap with last element to avoid splice copy
			last := len(sr.listeners) - 1
			sr.listeners[i] = sr.listeners[last]
			sr.listeners[last] = nil // GC hint
			sr.listeners = sr.listeners[:last]
			return
		}
	}
}

// autoRestartThisRun is the auto-restart mode in force for the current
// activation: RestartNever for one started by `once`, else autoRestart.
func (sr *ServiceRecord) autoRestartThisRun() AutoRestartMode {
	if sr.onceRun {
		return RestartNever
	}
	return sr.autoRestart
}

// --- Setters ---

func (sr *ServiceRecord) SetAutoRestart(mode AutoRestartMode) { sr.autoRestart = mode }
func (sr *ServiceRecord) SetSmoothRecovery(v bool)            { sr.smoothRecovery = v }
func (sr *ServiceRecord) SetManualStart(v bool)               { sr.manualStart = v }
func (sr *ServiceRecord) SetRefuseManualStart(v bool)         { sr.refuseManualStart = v }
func (sr *ServiceRecord) SetRefuseManualStop(v bool)          { sr.refuseManualStop = v }
func (sr *ServiceRecord) SetStopWhenUnneeded(v bool)          { sr.stopWhenUnneeded = v }
func (sr *ServiceRecord) SetNeverUnneeded(v bool)             { sr.neverUnneeded = v }

func (sr *ServiceRecord) SetNormalExitCodes(c []int) { sr.normalExitCodes = c }

// SetRestartForceExitCodes records exit codes that FORCE a restart
// regardless of the `restart =` setting. Sibling of normal-exit codes.
func (sr *ServiceRecord) SetRestartForceExitCodes(c []int) { sr.restartForceExitCodes = c }

// SetRestartForceExitSignals is SetRestartForceExitCodes for signals.
func (sr *ServiceRecord) SetRestartForceExitSignals(s []syscall.Signal) {
	sr.restartForceExitSignals = s
}

// SetRestartMode chooses the cascade behaviour on restart:
// RestartModeDirect skips the dependent-restart cascade so the
// dependents keep running through the parent's flip.
func (sr *ServiceRecord) SetRestartMode(m RestartMode) { sr.restartMode = m }

// IsForceRestartExit reports whether es is one of the exit codes or
// signals restart-force-exit-status lists. As in systemd, a process that
// exits with 128+N on a signal it caught ended with a code.
func (sr *ServiceRecord) IsForceRestartExit(es ExitStatus) bool {
	switch {
	case es.Exited():
		return slices.Contains(sr.restartForceExitCodes, es.ExitCode())
	case es.Signaled():
		return slices.Contains(sr.restartForceExitSignals, es.Signal())
	}
	return false
}
func (sr *ServiceRecord) SetNormalExitSignals(s []syscall.Signal) {
	sr.normalExitSignals = s
}

// IsNormalExit returns true if `es` matches one of the codes or
// signals declared via the `normal-exit` stanza. The state machine
// uses this to suppress respawn for exits the operator has marked
// as success.
func (sr *ServiceRecord) IsNormalExit(es ExitStatus) bool {
	if es.Exited() {
		code := es.ExitCode()
		for _, c := range sr.normalExitCodes {
			if c == code {
				return true
			}
		}
		return false
	}
	if es.Signaled() {
		sig := es.Signal()
		for _, s := range sr.normalExitSignals {
			if s == sig {
				return true
			}
		}
	}
	return false
}

// SetSuccessExitStatus records success-exit-status.
func (sr *ServiceRecord) SetSuccessExitStatus(codes []int, sigs []syscall.Signal) {
	sr.successExit = SuccessExitStatus{Codes: codes, Signals: sigs}
}

// SuccessExit returns the success-exit-status lists. A caller that judges
// an exit off queueMu takes this under the lock and uses its Clean: a
// reload replaces the lists, it does not change them in place.
func (sr *ServiceRecord) SuccessExit() SuccessExitStatus { return sr.successExit }

// IsCleanExit reports whether es is a clean exit: exit code 0, or a code
// or signal success-exit-status lists. Every "did it exit cleanly?" the
// state machine asks — of the main process and of the commands that
// stand in for systemd's control processes — goes through it (or through
// SuccessExit().Clean), as systemd's is_clean_exit takes SuccessExitStatus=
// for both. With the lists empty it is exactly Exited() && ExitCode() == 0.
func (sr *ServiceRecord) IsCleanExit(es ExitStatus) bool { return sr.successExit.Clean(es) }

// isCleanChildExit is IsCleanExit for a reaped child: a launch that
// failed, or a process whose status is unknown, never exited cleanly.
func (sr *ServiceRecord) isCleanChildExit(exit process.ChildExit) bool {
	return sr.successExit.CleanChild(exit)
}

// cleanEnd is IsCleanExit for the end of the run: false once slinit
// itself has judged the run failed (failedBySlinit), whatever the status
// the process left in answer to the signal slinit sent it.
func (sr *ServiceRecord) cleanEnd(es ExitStatus) bool {
	return !sr.failedBySlinit && sr.IsCleanExit(es)
}

// markFailedBySlinit records slinit's own failure verdict on the run in
// progress (failedBySlinit). Caller holds queueMu.
func (sr *ServiceRecord) markFailedBySlinit() { sr.failedBySlinit = true }

// newRunInPlace clears the verdict on the run that ended when a new
// process is launched without a start: a smooth recovery, or an
// on-demand launch. The service never leaves STARTED there, so
// initiateStart, which clears it for a start, does not run, and the
// verdict on a run slinit killed would be applied to every run after
// it, its word ($SERVICE_RESULT) with it. A runtime cap that process had
// taken off (suspendRuntimeMax) is armed again. Caller holds queueMu.
func (sr *ServiceRecord) newRunInPlace() {
	sr.failedBySlinit = false
	sr.failedBySlinitResult = ""
	if sr.runtimeMaxSuspended {
		sr.armRuntimeMaxTimer()
	}
}

// markFailedBySlinitAs is markFailedBySlinit with systemd's word for the
// result, kept unless the run already has one. Caller holds queueMu.
func (sr *ServiceRecord) markFailedBySlinitAs(result string) {
	sr.failedBySlinit = true
	if sr.failedBySlinitResult == "" {
		sr.failedBySlinitResult = result
	}
}

func (sr *ServiceRecord) SetChainTo(name string)      { sr.chainTo = name }
func (sr *ServiceRecord) SetPartOf(names []string)    { sr.setRelation(relPartOf, names) }
func (sr *ServiceRecord) PartOf() []string            { return sr.partOf }
func (sr *ServiceRecord) SetConflicts(names []string) { sr.setRelation(relConflicts, names) }
func (sr *ServiceRecord) SetOnFailure(names []string) { sr.onFailure = names }

// SetOnSuccess records on-success (systemd's OnSuccess=, onfailure.go).
func (sr *ServiceRecord) SetOnSuccess(names []string) { sr.onSuccess = names }

// SetStartOnCalendar sets the start-on-calendar expression (see
// calendarstart.go), and any more, of which the earliest next time
// counts; "" clears it.
func (sr *ServiceRecord) SetStartOnCalendar(expr string, more ...string) error {
	if expr == "" {
		sr.startOnCalendar, sr.startOnCalendarExpr, sr.startOnCalendarMore = nil, "", nil
		return nil
	}
	c, err := ParseCalendars(expr, more...)
	if err != nil {
		return err
	}
	sr.startOnCalendar, sr.startOnCalendarExpr = c, expr
	sr.startOnCalendarMore = append([]string(nil), more...)
	return nil
}

// StartOnCalendarExprs returns every expression as written, none for none.
func (sr *ServiceRecord) StartOnCalendarExprs() []string {
	if sr.startOnCalendarExpr == "" {
		return nil
	}
	return append([]string{sr.startOnCalendarExpr}, sr.startOnCalendarMore...)
}

// StartOnCalendar returns the parsed expression, nil for none.
func (sr *ServiceRecord) StartOnCalendar() *CalendarSpec { return sr.startOnCalendar }

// SetStartOnCalendarPersistent sets start-on-calendar-persistent.
func (sr *ServiceRecord) SetStartOnCalendarPersistent(on bool) { sr.startOnCalendarPersistent = on }

// SetStartOnCalendarRandomizedDelay sets
// start-on-calendar-randomized-delay.
func (sr *ServiceRecord) SetStartOnCalendarRandomizedDelay(d time.Duration) {
	sr.startOnCalendarDelay = d
}

// StartOnCalendarRandomizedDelay reports
// start-on-calendar-randomized-delay.
func (sr *ServiceRecord) StartOnCalendarRandomizedDelay() time.Duration {
	return sr.startOnCalendarDelay
}

// SetStartOnCalendarFixedRandomDelay sets
// start-on-calendar-fixed-random-delay.
func (sr *ServiceRecord) SetStartOnCalendarFixedRandomDelay(on bool) {
	sr.startOnCalendarFixedDelay = on
}

// StartOnCalendarFixedRandomDelay reports
// start-on-calendar-fixed-random-delay.
func (sr *ServiceRecord) StartOnCalendarFixedRandomDelay() bool { return sr.startOnCalendarFixedDelay }

// SetStartOnCalendarRandomizedOffset sets
// start-on-calendar-randomized-offset.
func (sr *ServiceRecord) SetStartOnCalendarRandomizedOffset(d time.Duration) {
	sr.startOnCalendarOffset = d
}

// StartOnCalendarRandomizedOffset reports
// start-on-calendar-randomized-offset.
func (sr *ServiceRecord) StartOnCalendarRandomizedOffset() time.Duration {
	return sr.startOnCalendarOffset
}

// SetStartOnClockChange sets start-on-clock-change and
// start-on-timezone-change.
func (sr *ServiceRecord) SetStartOnClockChange(clock, zone bool) {
	sr.startOnClockChange, sr.startOnTimezoneChange = clock, zone
}

// StartOnClockChange reports start-on-clock-change and
// start-on-timezone-change.
func (sr *ServiceRecord) StartOnClockChange() (clock, zone bool) {
	return sr.startOnClockChange, sr.startOnTimezoneChange
}

// SetStartOnMonotonic sets start-on-boot-sec and
// start-on-unit-active-sec.
func (sr *ServiceRecord) SetStartOnMonotonic(boot, active time.Duration) {
	sr.startOnBootSec, sr.startOnUnitActiveSec = boot, active
}

// StartOnMonotonic reports start-on-boot-sec and
// start-on-unit-active-sec.
func (sr *ServiceRecord) StartOnMonotonic() (boot, active time.Duration) {
	return sr.startOnBootSec, sr.startOnUnitActiveSec
}

// SetStartOnMore sets the times start-on-boot-sec and start-on-active-sec
// have after their first, in order.
func (sr *ServiceRecord) SetStartOnMore(boot, onActive []time.Duration) {
	sr.startOnBootMore, sr.startOnActiveMore = boot, onActive
}

// SetStartOnCalendarWake sets start-on-calendar-wake.
func (sr *ServiceRecord) SetStartOnCalendarWake(v bool) { sr.startOnCalendarWake = v }

// StartOnCalendarWake reports start-on-calendar-wake.
func (sr *ServiceRecord) StartOnCalendarWake() bool { return sr.startOnCalendarWake }

// StartOnMore reports what SetStartOnMore set.
func (sr *ServiceRecord) StartOnMore() (boot, onActive []time.Duration) {
	return sr.startOnBootMore, sr.startOnActiveMore
}

// SetStartOnActiveSec sets start-on-active-sec.
func (sr *ServiceRecord) SetStartOnActiveSec(d time.Duration) { sr.startOnActiveSec = d }

// StartOnActiveSec reports start-on-active-sec.
func (sr *ServiceRecord) StartOnActiveSec() time.Duration { return sr.startOnActiveSec }

// SetStartOnUnitInactiveSec sets start-on-unit-inactive-sec.
func (sr *ServiceRecord) SetStartOnUnitInactiveSec(d time.Duration) { sr.startOnUnitInactiveSec = d }

// StartOnUnitInactiveSec reports start-on-unit-inactive-sec.
func (sr *ServiceRecord) StartOnUnitInactiveSec() time.Duration { return sr.startOnUnitInactiveSec }

// StartOnCalendarPersistent reports start-on-calendar-persistent.
func (sr *ServiceRecord) StartOnCalendarPersistent() bool { return sr.startOnCalendarPersistent }

// StartOnCalendarExpr returns the expression as written.
func (sr *ServiceRecord) StartOnCalendarExpr() string        { return sr.startOnCalendarExpr }
func (sr *ServiceRecord) SetUpholds(names []string)          { sr.setRelation(relUpholds, names) }
func (sr *ServiceRecord) SetServiceDscDir(dir string)        { sr.serviceDscDir = dir }
func (sr *ServiceRecord) SetTermSignal(sig syscall.Signal)   { sr.termSignal = sig }
func (sr *ServiceRecord) SetSendSIGHUP(v bool)               { sr.sendSIGHUP = v }
func (sr *ServiceRecord) SetReloadSignal(sig syscall.Signal) { sr.reloadSignal = sig }
func (sr *ServiceRecord) ReloadSignal() syscall.Signal       { return sr.reloadSignal }

func (sr *ServiceRecord) SetFlags(flags ServiceFlags) {
	sr.Flags = flags
	sr.signalsChanged()
}
func (sr *ServiceRecord) SetProvides(name string)  { sr.provides = name }
func (sr *ServiceRecord) Provides() string         { return sr.provides }
func (sr *ServiceRecord) SetEnableVia(name string) { sr.enableVia = name }
func (sr *ServiceRecord) EnableVia() string        { return sr.enableVia }

func (sr *ServiceRecord) SetLogConsumer(svc Service)      { sr.logConsumer = svc }
func (sr *ServiceRecord) LogConsumer() Service            { return sr.logConsumer }
func (sr *ServiceRecord) SetConsumerFor(svc Service)      { sr.consumerFor = svc }
func (sr *ServiceRecord) ConsumerFor() Service            { return sr.consumerFor }
func (sr *ServiceRecord) SetSharedLoggerName(name string) { sr.sharedLoggerName = name }
func (sr *ServiceRecord) SharedLoggerName() string        { return sr.sharedLoggerName }

// SharedLoggerLossy / QueueSize are read from the *logger* service
// (the sink), not from producers. Set at load time; passed to
// GetOrCreateSharedLogMux when a producer registers with the mux.
func (sr *ServiceRecord) SetSharedLoggerLossy(b bool)    { sr.sharedLoggerLossy = b }
func (sr *ServiceRecord) SharedLoggerLossy() bool        { return sr.sharedLoggerLossy }
func (sr *ServiceRecord) SetSharedLoggerQueueSize(n int) { sr.sharedLoggerQueueSize = n }
func (sr *ServiceRecord) SharedLoggerQueueSize() int     { return sr.sharedLoggerQueueSize }

// SetBundleMembers records the s6-rc-style member list for this
// bundle. The loader has already added each member as a depends-on
// dep — this list is only kept so `slinitctl status` can render a
// "Bundle members:" section.
func (sr *ServiceRecord) SetBundleMembers(m []string) {
	sr.bundleMembers = append(sr.bundleMembers[:0], m...)
}

// BundleMembers returns the recorded member list (empty when the
// service isn't a bundle).
func (sr *ServiceRecord) BundleMembers() []string { return sr.bundleMembers }

// SetProfiles assigns the profile tags this service belongs to.
// Empty (nil / len==0) = global service.
func (sr *ServiceRecord) SetProfiles(p []string) { sr.profiles = append(sr.profiles[:0], p...) }

// Profiles returns the profile tags this service is a member of.
func (sr *ServiceRecord) Profiles() []string { return sr.profiles }

// InProfile reports whether the service is a member of profile `name`.
// A service with no profile tags is always "in" every profile — it's
// global infrastructure that must not be swapped out during profile
// activation.
func (sr *ServiceRecord) InProfile(name string) bool {
	if len(sr.profiles) == 0 {
		return true
	}
	for _, p := range sr.profiles {
		if p == name {
			return true
		}
	}
	return false
}

// SetExtraCommands sets custom actions available in any service state.
func (sr *ServiceRecord) SetExtraCommands(cmds map[string][]string) { sr.extraCommands = cmds }

// SetExtraStartedCommands sets custom actions only available when STARTED.
func (sr *ServiceRecord) SetExtraStartedCommands(cmds map[string][]string) {
	sr.extraStartedCommands = cmds
}

// ExtraCommands returns all extra commands (both always and started-only).
func (sr *ServiceRecord) ExtraCommands() map[string][]string        { return sr.extraCommands }
func (sr *ServiceRecord) ExtraStartedCommands() map[string][]string { return sr.extraStartedCommands }

// LookupExtraCommand finds an extra command by action name. Returns the command
// and whether the action was found. If the action is a started-only command and
// the service is not in STARTED state, returns nil, false.
func (sr *ServiceRecord) LookupExtraCommand(action string) ([]string, bool) {
	if cmd, ok := sr.extraCommands[action]; ok {
		return cmd, true
	}
	if cmd, ok := sr.extraStartedCommands[action]; ok {
		if sr.state.Load() == StateStarted {
			return cmd, true
		}
		return nil, false // exists but service not started
	}
	return nil, false
}

// ListExtraActions returns the names of all registered extra commands.
func (sr *ServiceRecord) ListExtraActions() []string {
	seen := make(map[string]bool)
	var actions []string
	for name := range sr.extraCommands {
		actions = append(actions, name)
		seen[name] = true
	}
	for name := range sr.extraStartedCommands {
		if !seen[name] {
			actions = append(actions, name+"*") // * suffix = started-only
		}
	}
	return actions
}
func (sr *ServiceRecord) OutputPipeW() *os.File { return sr.outputPipeW }
func (sr *ServiceRecord) OutputPipeR() *os.File { return sr.outputPipeR }

// EnsureOutputPipe lazily creates the output pipe for log-type=pipe.
func (sr *ServiceRecord) EnsureOutputPipe() error {
	if sr.outputPipeW != nil {
		return nil
	}
	r, w, err := newPipe()
	if err != nil {
		return err
	}
	sr.outputPipeR = r
	sr.outputPipeW = w
	return nil
}

// inputPipe is what the service reads on its standard input: the output of
// the service it is the consumer of, or of those it is the shared logger
// of; nil for neither. The start fails when the producer's pipe cannot be
// made: the service ran with nothing to read, and the producer, which had
// a pipe made later, stopped once that was full.
func (sr *ServiceRecord) inputPipe() (*os.File, error) {
	if sr.consumerFor != nil {
		producer := sr.consumerFor.Record()
		if err := producer.EnsureOutputPipe(); err != nil {
			return nil, fmt.Errorf("consumer-of %s: output pipe: %w", producer.serviceName, err)
		}
		return producer.OutputPipeR(), nil
	}
	if mux := sr.services.GetSharedLogMux(sr.serviceName); mux != nil {
		return mux.InputPipe(), nil
	}
	return nil, nil
}

// CloseOutputPipe closes both ends of the output pipe.
func (sr *ServiceRecord) CloseOutputPipe() {
	if sr.outputPipeR != nil {
		sr.outputPipeR.Close()
		sr.outputPipeR = nil
	}
	if sr.outputPipeW != nil {
		sr.outputPipeW.Close()
		sr.outputPipeW = nil
	}
}

// TransferOutputPipe returns both pipe fds and clears them from this record.
func (sr *ServiceRecord) TransferOutputPipe() (r *os.File, w *os.File) {
	r, w = sr.outputPipeR, sr.outputPipeW
	sr.outputPipeR = nil
	sr.outputPipeW = nil
	return
}

// SetOutputPipeFDs sets pre-existing pipe fds (from reload transfer).
func (sr *ServiceRecord) SetOutputPipeFDs(r, w *os.File) {
	sr.outputPipeR = r
	sr.outputPipeW = w
}

func (sr *ServiceRecord) SetSocketDetails(path string, perms int, uid, gid int) {
	sr.socketPath = path
	sr.socketPerms = perms
	sr.socketUID = uid
	sr.socketGID = gid
}

// SetSocketPaths sets multiple socket-listen paths.
func (sr *ServiceRecord) SetSocketPaths(paths []string) {
	sr.socketPaths = paths
}

// SetUtmpDetails sets the inittab-id and inittab-line for UTMPX logging.
func (sr *ServiceRecord) SetUtmpDetails(id, line string) {
	sr.inittabID = id
	sr.inittabLine = line
}

// HasUtmp returns true if either inittab-id or inittab-line is set.
func (sr *ServiceRecord) HasUtmp() bool {
	return sr.inittabID != "" || sr.inittabLine != ""
}

// InittabID returns the inittab-id.
func (sr *ServiceRecord) InittabID() string { return sr.inittabID }

// InittabLine returns the inittab-line.
func (sr *ServiceRecord) InittabLine() string { return sr.inittabLine }

func (sr *ServiceRecord) IsMarkedActive() bool { return sr.startExplicit }

// MarkRestarting says the coming stop is the first half of a restart.
func (sr *ServiceRecord) MarkRestarting() { sr.restarting, sr.restartOff = true, false }

// IsRestarting reports whether the current stop is the first half of a
// restart a client asked for (MarkRestarting).
func (sr *ServiceRecord) IsRestarting() bool { return sr.restarting }

func (sr *ServiceRecord) IsStartPinned() bool { return sr.pinnedStarted || sr.deptPinnedStarted }
func (sr *ServiceRecord) IsStopPinned() bool  { return sr.pinnedStopped }
func (sr *ServiceRecord) DidStartFail() bool  { return sr.startFailed }

// IsExplicitlyStartPinned reports a start pin set on this service itself,
// leaving out one inherited from a pinned dependent (deptPinnedStarted),
// which lasts only as long as that dependent's pin.
func (sr *ServiceRecord) IsExplicitlyStartPinned() bool { return sr.pinnedStarted }

// RestartCount reports how many times the supervisor has restarted this
// service since slinit started. Never decreases.
func (sr *ServiceRecord) RestartCount() uint64 { return sr.restarts.Load() }

// SetFailureConditions sets failure-conditions.
func (sr *ServiceRecord) SetFailureConditions(fc FailureConditions) { sr.failureConditions = fc }

// GetFailureConditions returns failure-conditions.
func (sr *ServiceRecord) GetFailureConditions() FailureConditions { return sr.failureConditions }

// ResetFailed clears the startFailed flag so subsequent status queries
// no longer report the service as failed. Mirrors systemd's
// `systemctl reset-failed`. No-op on a service that isn't marked failed.
func (sr *ServiceRecord) ResetFailed() {
	sr.startFailed = false
	sr.failedBySlinit = false
	sr.failedBySlinitResult = ""
	sr.gaveUp = false
	sr.resetRestartCounts()
	// IsFailed also reads the stop reason, which a failed start or a
	// failing exit leaves at Failed/ExecFailed/TimedOut/Terminated.
	// Clearing only the flag left is-failed answering "failed" after a
	// reset, for every kind of failure. A stopped service's reason goes
	// back to a normal stop; its exit status is kept for status.
	if sr.state.Load() == StateStopped && sr.stopIsFailure() {
		sr.stopReason = ReasonNormal
	}
}
func (sr *ServiceRecord) WasStartSkipped() bool   { return sr.startSkipped }
func (sr *ServiceRecord) IsLoading() bool         { return sr.isLoading }
func (sr *ServiceRecord) HasConsole() bool        { return sr.haveConsole }
func (sr *ServiceRecord) WaitingForConsole() bool { return sr.waitingForConsole }

// --- Environment variable management ---

func (sr *ServiceRecord) SetEnvVar(key, value string) {
	sr.envMu.Lock()
	defer sr.envMu.Unlock()
	if sr.extraEnv == nil {
		sr.extraEnv = make(map[string]string)
	}
	sr.extraEnv[key] = value
}

// SetLoadEnvLookup has the next start look up names, variables of load-options
// that the loader got no answer about, with f, which needs no lock; nil for
// none.
func (sr *ServiceRecord) SetLoadEnvLookup(names []string, f func(ctx context.Context) (map[string]string, error)) {
	sr.loadEnvNames, sr.loadEnvLookup = names, f
}

// LoadEnv returns the variables SetLoadEnv set, those of names alone if any
// are given.
func (sr *ServiceRecord) LoadEnv(names ...string) map[string]string {
	sr.envMu.Lock()
	defer sr.envMu.Unlock()
	if len(names) == 0 {
		names = slices.Collect(maps.Keys(sr.loadEnv))
	}
	vars := make(map[string]string)
	for _, n := range names {
		if v, ok := sr.loadEnv[n]; ok {
			vars[n] = v
		}
	}
	return vars
}

// SetLoadEnv replaces the variables derived from load-options (USER,
// HOME, DINIT_SERVICE and the rest): the ones the previous call set are
// removed first, so a reload that drops an option or changes run-as does
// not leave the old values behind. A variable whose value is no longer
// the one the loader set was changed at runtime, and is left as it is.
func (sr *ServiceRecord) SetLoadEnv(vars map[string]string) {
	sr.envMu.Lock()
	defer sr.envMu.Unlock()
	changed := make(map[string]bool)
	for k, v := range sr.loadEnv {
		if cur, ok := sr.extraEnv[k]; !ok || cur != v {
			changed[k] = true
			continue
		}
		delete(sr.extraEnv, k)
	}
	sr.loadEnv = nil
	for k, v := range vars {
		if changed[k] {
			continue
		}
		if sr.extraEnv == nil {
			sr.extraEnv = make(map[string]string)
		}
		if sr.loadEnv == nil {
			sr.loadEnv = make(map[string]string)
		}
		sr.extraEnv[k] = v
		sr.loadEnv[k] = v
	}
}

func (sr *ServiceRecord) UnsetEnvVar(key string) {
	sr.envMu.Lock()
	defer sr.envMu.Unlock()
	delete(sr.extraEnv, key)
}

// ResetEnv clears all runtime-set environment variables on this service.
// After reset, the next start sees only the daemon's global env plus
// the service's env-file (the "defaults"). Mirrors upstart's
// `initctl reset-env JOB`.
func (sr *ServiceRecord) ResetEnv() {
	sr.envMu.Lock()
	defer sr.envMu.Unlock()
	sr.extraEnv = nil
	sr.loadEnv = nil
}

func (sr *ServiceRecord) GetAllEnv() map[string]string {
	sr.envMu.Lock()
	defer sr.envMu.Unlock()
	if sr.extraEnv == nil {
		return nil
	}
	result := make(map[string]string, len(sr.extraEnv))
	for k, v := range sr.extraEnv {
		result[k] = v
	}
	return result
}

// BuildEnvSlice converts extraEnv to []string for ExecParams.Env.
// Callers that already hold envMu must not use this; BuildFullEnv and
// BuildEnvWithFile go through it rather than touching extraEnv themselves,
// which keeps the lock strictly leaf-level and deadlock-free.
func (sr *ServiceRecord) BuildEnvSlice() []string {
	sr.envMu.Lock()
	defer sr.envMu.Unlock()
	if len(sr.extraEnv) == 0 {
		return nil
	}
	result := make([]string, 0, len(sr.extraEnv))
	for k, v := range sr.extraEnv {
		result = append(result, k+"="+v)
	}
	return result
}

// BuildFullEnv returns global daemon env + per-service extraEnv combined.
// Used by service types that don't have their own env-file (e.g., scripted).
func (sr *ServiceRecord) BuildFullEnv() []string {
	globalEnv := sr.services.GlobalEnv()
	extra := sr.BuildEnvSlice()
	// exec-search-path has to reach the child even when nothing else
	// does: the early nil used to drop it, leaving PID 1's PATH.
	if len(globalEnv) == 0 && len(sr.inlineEnv) == 0 && len(extra) == 0 && sr.ExecSearchPath() == "" {
		return sr.withMonitorEnv(nil)
	}
	// Later entries win (os/exec keeps the last of a name): global, then
	// the environment setting, then what slinitctl setenv added.
	result := make([]string, 0, len(globalEnv)+len(sr.inlineEnv)+len(extra))
	result = append(result, globalEnv...)
	result = append(result, sr.inlineEnv...)
	result = append(result, extra...)
	return sr.withMonitorEnv(sr.applyBucketDEnvFilters(result))
}

// SetInlineEnv sets the environment setting's KEY=VALUE words.
func (sr *ServiceRecord) SetInlineEnv(env []string) { sr.inlineEnv = env }

// SetEnvFileSystemd has the env-files read as systemd's EnvironmentFile=.
func (sr *ServiceRecord) SetEnvFileSystemd(on bool) { sr.envFileSystemd = on }

// InlineEnv returns them.
func (sr *ServiceRecord) InlineEnv() []string { return sr.inlineEnv }

// BuildEnvWithFile returns global env + env-file vars + per-service extraEnv
// with a single pre-allocated slice. Used by ProcessService and BGProcessService.
// The files are read in order, a later one overriding an earlier; one that
// cannot be read is logged and skipped, as the only file always was.
func (sr *ServiceRecord) BuildEnvWithFile(envFiles ...string) []string {
	globalEnv := sr.services.GlobalEnv()
	extra := sr.BuildEnvSlice()

	var fileEnv map[string]string
	for _, envFile := range envFiles {
		if envFile == "" {
			continue
		}
		read := process.ReadEnvFile
		if sr.envFileSystemd {
			read = process.ReadSystemdEnvFile
		}
		envFile, optional := process.OptionalEnvFile(envFile)
		m, err := read(envFile)
		if optional && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			sr.services.logger.Error("Service '%s': failed to read env-file '%s': %v",
				sr.serviceName, envFile, err)
			continue
		}
		if fileEnv == nil {
			fileEnv = m
			continue
		}
		for k, v := range m {
			fileEnv[k] = v
		}
	}

	totalCap := len(globalEnv) + len(sr.inlineEnv) + len(fileEnv) + len(extra)
	if totalCap == 0 && sr.ExecSearchPath() == "" {
		return sr.withMonitorEnv(nil)
	}
	// Later entries win: global, the environment setting, the env-file
	// (as systemd's EnvironmentFile= overrides Environment=), setenv.
	env := make([]string, 0, totalCap)
	env = append(env, globalEnv...)
	env = append(env, sr.inlineEnv...)
	for k, v := range fileEnv {
		env = append(env, k+"="+v)
	}
	env = append(env, extra...)
	return sr.withMonitorEnv(sr.applyBucketDEnvFilters(env))
}

// inheritedEnvFilter applies pass-environment, inherit-environment and
// unset-environment to the environment the child inherits from slinit
// itself, which slinit-service(5) says they filter too: the variables
// the kernel or a login session gave slinit reached every service
// whatever its allow-list said. A name must pass both allow-lists that
// are set. Nil when none is set, so the child inherits as before.
func (sr *ServiceRecord) inheritedEnvFilter() func(string) bool {
	pass, passSet := sr.PassEnvironment()
	inherit, inheritSet := sr.InheritEnvironment()
	unset := sr.UnsetEnvironment()
	if !passSet && !inheritSet && len(unset) == 0 {
		return nil
	}
	allow := make(map[string]struct{}, len(pass))
	for _, n := range pass {
		allow[n] = struct{}{}
	}
	inh := make(map[string]struct{}, len(inherit))
	for _, n := range inherit {
		inh[n] = struct{}{}
	}
	drop := make(map[string]struct{}, len(unset))
	for _, n := range unset {
		drop[n] = struct{}{}
	}
	return func(name string) bool {
		_, dropped := drop[name]
		if dropped {
			return false
		}
		// PATH stays unless unset by name: services relied on the
		// manager's PATH with a narrow allow-list, and without it a
		// shell falls back to a built-in default that may include ".".
		// systemd's PassEnvironment= leaves the manager's PATH alone too.
		if passSet && name != "PATH" {
			if _, ok := allow[name]; !ok {
				return false
			}
		}
		if inheritSet && name != "PATH" {
			if _, ok := inh[name]; !ok {
				return false
			}
		}
		return true
	}
}

// applyBucketDEnvFilters is the tail of every env-build path. Applies
// systemd's PassEnvironment= / UnsetEnvironment= / ExecSearchPath=
// semantics in that order:
//
//  1. If PassEnvironment was set explicitly, drop every var whose
//     NAME is not in the allow-list. Empty list = drop everything.
//  2. Remove every var whose NAME appears in UnsetEnvironment.
//  3. If ExecSearchPath is set, override PATH= (or append if not
//     present).
//
// The dinit-compatible default (nothing set) is a no-op so existing
// services see no behaviour change.
func (sr *ServiceRecord) applyBucketDEnvFilters(env []string) []string {
	pass, passSet := sr.PassEnvironment()
	unset := sr.UnsetEnvironment()
	path := sr.ExecSearchPath()
	if !passSet && len(unset) == 0 && path == "" {
		return env
	}
	var passSetLookup map[string]struct{}
	if passSet {
		passSetLookup = make(map[string]struct{}, len(pass))
		for _, name := range pass {
			passSetLookup[name] = struct{}{}
		}
		// SLINIT_* names are always forwarded — they're set BY slinit
		// after this filter and would be dropped by a strict filter
		// otherwise, breaking dinit-compat query env vars.
		passSetLookup["SLINIT_SERVICENAME"] = struct{}{}
		passSetLookup["SLINIT_SERVICEDSCDIR"] = struct{}{}
	}
	unsetLookup := make(map[string]struct{}, len(unset))
	for _, name := range unset {
		unsetLookup[name] = struct{}{}
	}
	out := env[:0]
	for _, kv := range env {
		eq := indexByteFast(kv, '=')
		if eq <= 0 {
			continue
		}
		name := kv[:eq]
		if passSet {
			if _, ok := passSetLookup[name]; !ok {
				continue
			}
		}
		if _, drop := unsetLookup[name]; drop {
			continue
		}
		out = append(out, kv)
	}
	if path != "" {
		out = replaceOrAppendEnv(out, "PATH", path)
	}
	return out
}

// indexByteFast is a strings.IndexByte alias kept local so record.go
// doesn't grow a strings import just for one call site.
func indexByteFast(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

// replaceOrAppendEnv sets NAME=value in env, replacing an existing
// entry or appending a new one.
func replaceOrAppendEnv(env []string, name, value string) []string {
	prefix := name + "="
	for i, kv := range env {
		if len(kv) >= len(prefix) && kv[:len(prefix)] == prefix {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

// --- Process attribute setters ---

func (sr *ServiceRecord) SetNice(n *int)             { sr.nice = n }
func (sr *ServiceRecord) SetOOMScoreAdj(n *int)      { sr.oomScoreAdj = n }
func (sr *ServiceRecord) SetNoNewPrivs(v bool)       { sr.noNewPrivs = v }
func (sr *ServiceRecord) SetIOPrio(class, level int) { sr.ioPrioClass = class; sr.ioPrioLevel = level }
func (sr *ServiceRecord) SetCgroupPath(p string) {
	if p != sr.cgroupPath {
		sr.cgroupPath = p
		sr.cgroupChanged()
	}
}

// CarryFilterState takes over from the record a type-change reload
// replaced whether a device or IP filter was ever configured, so one
// left on the cgroup is detached at the next start, and the cgroup values
// it wrote, so that one no longer configured is lifted.
func (sr *ServiceRecord) CarryFilterState(from *ServiceRecord) {
	sr.hadDeviceFilter = sr.hadDeviceFilter || from.hadDeviceFilter
	sr.hadIPFilter = sr.hadIPFilter || from.hadIPFilter
	sr.hadBindFilter = sr.hadBindFilter || from.hadBindFilter
	sr.hadIfaceFilter = sr.hadIfaceFilter || from.hadIfaceFilter
	sr.ifaceRun, sr.deviceRun = from.ifaceRun, from.deviceRun
	sr.setCgroupWritten(from.cgroupWritten, from.cgroupWrittenIn, from.cgroupWrittenNo)
}

// SetIPFilter sets ip-address-allow and ip-address-deny.
func (sr *ServiceRecord) SetIPFilter(allow, deny []string) {
	sr.ipAddressAllow, sr.ipAddressDeny = allow, deny
}

// SetBindFilter sets socket-bind-allow and socket-bind-deny.
func (sr *ServiceRecord) SetBindFilter(allow, deny []string) {
	sr.socketBindAllow, sr.socketBindDeny = allow, deny
}

// SetIfaceFilter sets restrict-network-interfaces, one value per line, and
// bind-network-interface.
func (sr *ServiceRecord) SetIfaceFilter(restrict []string, bind string) {
	sr.restrictIfaces, sr.bindIface = restrict, bind
}

// SetDeviceFilter sets device-policy and device-allow.
func (sr *ServiceRecord) SetDeviceFilter(policy string, allow []string) {
	sr.devicePolicy, sr.deviceAllow = policy, allow
}
func (sr *ServiceRecord) SetSlice(s string) {
	if s != sr.slice {
		sr.slice = s
		sr.cgroupChanged()
	}
}

// SetCgroupImplied marks the slice as one slinit added on its own.
func (sr *ServiceRecord) SetCgroupImplied(b bool) { sr.cgroupImplied = b }
func (sr *ServiceRecord) Slice() string           { return sr.slice }

func (sr *ServiceRecord) SetDelegate(on bool, controllers []string) {
	sr.delegate = on
	sr.delegateControllers = controllers
	sr.delegateMissing.Store(nil)
}

// warnDelegateMissing logs msg unless it was the last one: a controller the
// kernel does not have is missing at every start of the service.
func (sr *ServiceRecord) warnDelegateMissing(msg string) {
	if last := sr.delegateMissing.Swap(&msg); last == nil || *last != msg {
		logWarn(sr.services.logger, "Service '%s': %s", sr.serviceName, msg)
	}
}

// SetPrivatePIDs sets private-pids (PrivatePIDs=).
func (sr *ServiceRecord) SetPrivatePIDs(on bool) { sr.privatePIDs = on }

// SetPrivateUsers sets private-users (PrivateUsers=): "", self or identity.
func (sr *ServiceRecord) SetPrivateUsers(mode string) { sr.privateUsers = mode }

// SetMountAPIVFS sets mount-api-vfs (MountAPIVFS=).
func (sr *ServiceRecord) SetMountAPIVFS(on bool) { sr.mountAPIVFS = on }

// SetDelegateSubgroup sets delegate-subgroup (DelegateSubgroup=).
func (sr *ServiceRecord) SetDelegateSubgroup(name string) { sr.delegateSubgroup = name }

func (sr *ServiceRecord) Delegate() bool                              { return sr.delegate }
func (sr *ServiceRecord) DelegateControllers() []string               { return sr.delegateControllers }
func (sr *ServiceRecord) SetCgroupSettings(s []process.CgroupSetting) { sr.cgroupSettings = s }
func (sr *ServiceRecord) SetRlimits(rl []process.Rlimit)              { sr.rlimits = rl }
func (sr *ServiceRecord) AddRlimit(rl process.Rlimit)                 { sr.rlimits = append(sr.rlimits, rl) }
func (sr *ServiceRecord) SetAmbientCaps(caps []uintptr)               { sr.ambientCaps = caps }
func (sr *ServiceRecord) SetBoundingCaps(caps []uintptr)              { sr.boundingCaps = caps }
func (sr *ServiceRecord) SetBoundingCapsNone(none bool)               { sr.boundingNone = none }
func (sr *ServiceRecord) SetSecurebits(bits uint32)                   { sr.securebits = bits }
func (sr *ServiceRecord) SetCPUAffinity(cpus []uint)                  { sr.cpuAffinity = cpus }
func (sr *ServiceRecord) SetUmask(m *uint32)                          { sr.umask = m }

// SetAppArmor records AppArmor confinement: load is an absolute path to
// a profile parsed before start (empty = none); profile is the name the
// service transitions into on exec (empty = no switch).
func (sr *ServiceRecord) SetAppArmor(load, profile string) {
	sr.appArmorLoad = load
	sr.appArmorSwitch = profile
}

// AppArmor returns the configured load-profile path and switch profile.
func (sr *ServiceRecord) AppArmor() (load, profile string) {
	return sr.appArmorLoad, sr.appArmorSwitch
}

// SandboxConfig captures the full systemd-style filesystem-sandbox
// configuration. ServiceRecord stores one of these by value; the loader
// populates it from ServiceDescription and ApplyProcessAttrs forwards
// every field onto ExecParams. Any non-zero field causes the loader to
// auto-imply CLONE_NEWNS into the clone flags.
//
// Field semantics mirror their systemd counterparts; see slinit-service(5)
// for the user-facing description.
type SandboxConfig struct {
	PrivateTmp           bool
	PrivateDevices       bool
	ProtectSystem        string // "" | "yes" | "full" | "strict"
	ReadOnlyPaths        []string
	ReadWritePaths       []string
	ProtectHome          string // "" | "yes" | "read-only" | "tmpfs"
	InaccessiblePaths    []string
	NoExecPaths          []string
	ExecPaths            []string
	NetworkNamespacePath string
	IPCNamespacePath     string
	ProtectProc          string   // "" | "noaccess" | "invisible" | "ptraceable"
	ProcSubset           string   // "" | "pid"
	BindPaths            []string // "src:dst" pairs (writable)
	BindReadOnlyPaths    []string // "src:dst" pairs (read-only)
	TemporaryFileSystem  []string // "path[:options]" tmpfs mounts
}

// Active reports whether any sandbox knob is set. Used by the loader to
// decide whether to OR CLONE_NEWNS into the clone flags and by the
// process layer to gate the runner wrap.
func (c SandboxConfig) Active() bool {
	return c.PrivateTmp || c.PrivateDevices ||
		c.ProtectSystem != "" || len(c.ReadOnlyPaths) > 0 || len(c.ReadWritePaths) > 0 ||
		c.ProtectHome != "" || len(c.InaccessiblePaths) > 0 ||
		len(c.NoExecPaths) > 0 || len(c.ExecPaths) > 0 || c.NetworkNamespacePath != "" || c.IPCNamespacePath != "" ||
		c.ProtectProc != "" || c.ProcSubset != "" ||
		len(c.BindPaths) > 0 || len(c.BindReadOnlyPaths) > 0 ||
		len(c.TemporaryFileSystem) > 0
}

// SetSandbox records the filesystem-sandbox configuration. The mount
// namespace is set up by slinit-runner; the loader is responsible for
// OR'ing CLONE_NEWNS into cloneflags when sandbox is in use.
func (sr *ServiceRecord) SetSandbox(c SandboxConfig) { sr.sandbox = c }

// SeccompConfig captures the systemd-style seccomp-bpf filter the
// service should run under. Items in Filter may include @group tokens
// and an optional leading '~' that flips into deny mode; the runner
// expands and compiles them via pkg/seccomp. Architectures defaults to
// the current arch when empty.
type SeccompConfig struct {
	Filter        []string
	Architectures []string
	ErrorAction   string // "" | "kill" | "log" | "trap" | errno name | errno number
	LogFilter     []string
	IOUringFilter []string // io-uring-filter assignments, as written
}

// Active reports whether any seccomp knob is set.
func (c SeccompConfig) Active() bool {
	return len(c.Filter) > 0 || len(c.LogFilter) > 0 ||
		c.ErrorAction != "" || len(c.Architectures) > 0 ||
		len(c.IOUringFilter) > 0
}

// SetSeccomp records the seccomp filter spec. The loader auto-implies
// PR_SET_NO_NEW_PRIVS when this is in use, since the seccomp install
// requires it for non-root callers.
func (sr *ServiceRecord) SetSeccomp(c SeccompConfig) { sr.seccomp = c }

// Seccomp returns the recorded seccomp configuration.
func (sr *ServiceRecord) Seccomp() SeccompConfig { return sr.seccomp }

// SeccompActive reports whether seccomp filtering was requested.
func (sr *ServiceRecord) SeccompActive() bool { return sr.seccomp.Active() }

// HardeningConfig captures the systemd-style Restrict*/Protect* knobs
// that ship in slinit's hardening cluster. Each is a yes/no toggle
// except RestrictAddressFamilies, which carries an allow-list. The
// runner expands actives to seccomp filters (one union deny-mode
// filter for the block-outright knobs + per-directive arg-checking
// programs for the Restrict* set) and, where needed, a mount op.
type HardeningConfig struct {
	ProtectKernelTunables bool
	ProtectKernelModules  bool
	ProtectKernelLogs     bool
	ProtectClock          bool
	ProtectControlGroups  bool
	ProtectHostname       bool
	LockPersonality       bool
	// Bucket A extension — argument-checking BPF fragments + one
	// prctl. Landed as a follow-on to Tier B once pkg/seccomp grew
	// arg-inspection support.
	RestrictRealtime        bool
	RestrictNamespaces      bool
	RestrictNamespacesAllow uint32 // CLONE_NEW* types still allowed; 0 = none
	RestrictSUIDSGID        bool
	RestrictFileSystems     bool
	RestrictAddressFamilies []string
	RestrictAFEnabled       bool
	MemoryDenyWriteExecute  bool
}

// Active reports whether any hardening knob is set.
func (c HardeningConfig) Active() bool {
	return c.ProtectKernelTunables || c.ProtectKernelModules ||
		c.ProtectKernelLogs || c.ProtectClock ||
		c.ProtectControlGroups || c.ProtectHostname ||
		c.LockPersonality ||
		c.RestrictRealtime || c.RestrictNamespaces ||
		c.RestrictSUIDSGID || c.RestrictFileSystems ||
		c.RestrictAFEnabled || c.MemoryDenyWriteExecute
}

// SetHardening records the Restrict*/Protect* knob set. The loader
// auto-implies PR_SET_NO_NEW_PRIVS when any knob is active.
func (sr *ServiceRecord) SetHardening(c HardeningConfig) { sr.hardening = c }

// Hardening returns the recorded hardening config.
func (sr *ServiceRecord) Hardening() HardeningConfig { return sr.hardening }

// HardeningActive reports whether any Restrict*/Protect* knob is set.
func (sr *ServiceRecord) HardeningActive() bool { return sr.hardening.Active() }

// Bucket B setters + accessors.
func (sr *ServiceRecord) SetCoredumpFilter(s string) { sr.coredumpFilter = s }
func (sr *ServiceRecord) SetTimerSlackNsec(n int64)  { sr.timerSlackNsec = n }
func (sr *ServiceRecord) SetMemoryKSM(b bool)        { sr.memoryKSM = b }
func (sr *ServiceRecord) SetPersonality(s string)    { sr.personality = s }
func (sr *ServiceRecord) SetIgnoreSIGPIPE(b *bool)   { sr.ignoreSIGPIPE = b }
func (sr *ServiceRecord) SetRemoveIPC(b bool)        { sr.removeIPC = b }
func (sr *ServiceRecord) SetUtmpMode(s string)       { sr.utmpMode = s }

// RemoveIPCEnabled reports whether the operator asked slinit to clean
// up SysV IPC + POSIX shm for the service's UID after each stop.
func (sr *ServiceRecord) RemoveIPCEnabled() bool { return sr.removeIPC }

// UtmpMode returns the operator-requested utmp record type: "init"
// (default), "login", or "user". Empty string is treated as "init"
// by the utmp write path.
func (sr *ServiceRecord) UtmpMode() string { return sr.utmpMode }

// Bucket C setters + accessors.
func (sr *ServiceRecord) SetCpusetPartition(s string)        { sr.cpusetPartition = s }
func (sr *ServiceRecord) SetCacheDirectoryQuota(n int64)     { sr.cacheDirectoryQuota = n }
func (sr *ServiceRecord) SetLogsDirectoryQuota(n int64)      { sr.logsDirectoryQuota = n }
func (sr *ServiceRecord) SetStateDirectoryQuota(n int64)     { sr.stateDirectoryQuota = n }
func (sr *ServiceRecord) SetCacheDirectoryAccounting(b bool) { sr.cacheDirectoryAccounting = b }
func (sr *ServiceRecord) SetLogsDirectoryAccounting(b bool)  { sr.logsDirectoryAccounting = b }
func (sr *ServiceRecord) SetStateDirectoryAccounting(b bool) { sr.stateDirectoryAccounting = b }

func (sr *ServiceRecord) SetTimeoutStopFailureMode(m TimeoutFailureMode) {
	sr.timeoutStopFailureMode = m
}
func (sr *ServiceRecord) SetWatchdogSignal(s syscall.Signal)    { sr.watchdogSignal = s }
func (sr *ServiceRecord) SetFinalKillSignal(s syscall.Signal)   { sr.finalKillSignal = s }
func (sr *ServiceRecord) SetSurviveFinalKillSignal(b bool)      { sr.surviveFinalKillSignal = b }
func (sr *ServiceRecord) SetRestartKillSignal(s syscall.Signal) { sr.restartKillSignal = s }
func (sr *ServiceRecord) SetKillMode(m KillMode)                { sr.killMode = m; sr.signalsChanged() }

// TimeoutStopFailureMode returns the signal picker used when the stop
// timeout expires.
func (sr *ServiceRecord) TimeoutStopFailureMode() TimeoutFailureMode {
	return sr.timeoutStopFailureMode
}

// WatchdogSignal returns the signal sent on watchdog miss (0 = use
// termSignal path).
func (sr *ServiceRecord) WatchdogSignal() syscall.Signal { return sr.watchdogSignal }

// FinalKillSignal returns the escalation-final signal (0 = SIGKILL).
func (sr *ServiceRecord) FinalKillSignal() syscall.Signal {
	if sr.finalKillSignal == 0 {
		return syscall.SIGKILL
	}
	return sr.finalKillSignal
}

// SurviveFinalKillSignal reports whether the operator opted out of the
// final SIGKILL escalation. Rare — used by services that manage their
// own hard-stop path.
func (sr *ServiceRecord) SurviveFinalKillSignal() bool { return sr.surviveFinalKillSignal }

// RestartKillSignal returns the signal to use when the current stop is
// part of a restart cycle (0 = fall back to termSignal).
func (sr *ServiceRecord) RestartKillSignal() syscall.Signal { return sr.restartKillSignal }

// KillMode returns the configured KillMode.
func (sr *ServiceRecord) KillMode() KillMode { return sr.killMode }

// InAutoRestart exposes the record's auto-restart marker for callers
// that need to pick behaviour based on whether the current stop is
// part of a restart cycle (e.g. restart-kill-signal).
func (sr *ServiceRecord) InAutoRestart() bool { return sr.inAutoRestart }

// CpusetPartition returns the cgroup v2 cpuset partition mode ("" =
// don't touch).
func (sr *ServiceRecord) CpusetPartition() string { return sr.cpusetPartition }

// OpenFileRecord is the service-package copy of pkg/config's
// OpenFileSpec — kept here so the service package doesn't import
// config (would form a cycle). The loader converts one to the other
// at wire-up time.
type OpenFileRecord struct {
	Path    string
	FDName  string
	Options string
}

// Bucket D setters + accessors.
func (sr *ServiceRecord) SetPassEnvironment(names []string, set bool) {
	sr.passEnvironment = names
	sr.passEnvSet = set
}
func (sr *ServiceRecord) SetUnsetEnvironment(names []string) { sr.unsetEnvironment = names }
func (sr *ServiceRecord) SetExecSearchPath(p string)         { sr.execSearchPath = p }

// SetInheritEnvironment sets inherit-environment: the names of slinit's
// own variables the child inherits; set with no names inherits none.
func (sr *ServiceRecord) SetInheritEnvironment(names []string, set bool) {
	sr.inheritEnv = names
	sr.inheritEnvSet = set
}

// InheritEnvironment returns inherit-environment's names and whether it
// is set.
func (sr *ServiceRecord) InheritEnvironment() ([]string, bool) {
	return sr.inheritEnv, sr.inheritEnvSet
}

// SetStandardInputFile routes fd 0 from a file (launchd StandardInPath).
func (sr *ServiceRecord) SetStandardInputFile(path string) {
	sr.standardInputFile = path
}

func (sr *ServiceRecord) SetStandardInput(data []byte, set bool) {
	sr.standardInput = data
	sr.standardInputSet = set
}
func (sr *ServiceRecord) SetOpenFiles(files []OpenFileRecord) { sr.openFiles = files }
func (sr *ServiceRecord) SetImportCredentials(pats []string)  { sr.importCredentials = pats }
func (sr *ServiceRecord) SetNotifyAccess(n NotifyAccess, set bool) {
	sr.notifyAccess = n
	sr.notifyAccessSet = set
}

// The states of a reload-notify reload (ReloadState).
const (
	reloadNone      int32 = iota
	reloadSignalled       // the signal went out, RELOADING=1 not seen yet
	reloadReloading       // RELOADING=1 seen, READY=1 not yet
	reloadDone            // READY=1 after RELOADING=1
)

// SetReloadNotify sets reload-notify.
func (sr *ServiceRecord) SetReloadNotify(b bool) { sr.reloadNotify.Store(b) }

// ReloadNotify reports reload-notify.
func (sr *ServiceRecord) ReloadNotify() bool { return sr.reloadNotify.Load() }

// resetReloadState forgets a reload in progress: a new process has not
// been asked to reload, and its startup READY=1 must not finish the
// reload its predecessor died in.
func (sr *ServiceRecord) resetReloadState() { sr.reloadState.Store(reloadNone) }

// ForgetReload drops a reload that was noted but never asked for (no
// reload configured, no process, the reload-command failed).
func (sr *ServiceRecord) ForgetReload() { sr.resetReloadState() }

// NoteReloadSignalled starts a reload-notify reload: called just before
// the reload-signal is sent, so a RELOADING=1 the service sends at once
// is not taken for one from before.
func (sr *ServiceRecord) NoteReloadSignalled() {
	var ts unix.Timespec
	_ = unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
	sr.reloadBegin.Store(ts.Nano() / 1000)
	sr.reloadState.Store(reloadSignalled)
}

// ReloadState is where the last reload-notify reload is: "", "signalled",
// "reloading" or "done".
func (sr *ServiceRecord) ReloadState() string {
	switch sr.reloadState.Load() {
	case reloadSignalled:
		return "signalled"
	case reloadReloading:
		return "reloading"
	case reloadDone:
		return "done"
	}
	return ""
}

// noteReloadNotify follows systemd's Type=notify-reload protocol: a
// RELOADING=1 whose MONOTONIC_USEC= is no older than the signal starts
// the reload (without the timestamp it may be from before the signal,
// and does not count, as there), and a READY=1 after it, or in the same
// message, ends it.
func (sr *ServiceRecord) noteReloadNotify(msg process.NotifyMessage) {
	if msg.Reloading && msg.MonotonicUSec != 0 &&
		int64(msg.MonotonicUSec) >= sr.reloadBegin.Load() &&
		sr.reloadState.CompareAndSwap(reloadSignalled, reloadReloading) && msg.Ready {
		sr.finishReloadNotify()
		return
	}
	if msg.Ready && !msg.Reloading {
		sr.finishReloadNotify()
	}
}

// finishReloadNotify ends a reload-notify reload under way; the
// reload-post-command, if any, follows off the notify listener, or,
// while the reload-command still runs, once it has succeeded.
func (sr *ServiceRecord) finishReloadNotify() {
	sr.reloadMu.Lock()
	defer sr.reloadMu.Unlock()
	if !sr.reloadState.CompareAndSwap(reloadReloading, reloadDone) {
		return
	}
	if sr.reloadCmdRunning {
		sr.reloadPostPending = true
		return
	}
	crashguard.Go1("service.finishReloadNotify/reloadNotifyDone", sr.services.reloadNotifyDone, sr.self)
}

// beginReloadCommand and endReloadCommand bracket a reload-command run;
// endReloadCommand reports whether the service's READY=1 ended the
// reload meanwhile.
func (sr *ServiceRecord) beginReloadCommand() {
	sr.reloadMu.Lock()
	sr.reloadCmdRunning, sr.reloadPostPending = true, false
	sr.reloadMu.Unlock()
}

func (sr *ServiceRecord) endReloadCommand() bool {
	sr.reloadMu.Lock()
	defer sr.reloadMu.Unlock()
	done := sr.reloadPostPending
	sr.reloadCmdRunning, sr.reloadPostPending = false, false
	return done
}

// SetSocketReusePort enables SO_REUSEPORT on this service's inet
// listeners. Set before bind, it lets several services hold the same
// host:port; the kernel then hashes each incoming connection to one of
// them. Meaningless for Unix sockets, which is why openOneSocket only
// applies it to the tcp/udp forms.
func (sr *ServiceRecord) SetSocketReusePort(b bool) { sr.socketReusePort = b }

// SocketReusePort reports whether SO_REUSEPORT is requested.
func (sr *ServiceRecord) SocketReusePort() bool { return sr.socketReusePort }

// SetSocketProtocol selects MPTCP for the tcp listeners: "mptcp" fails
// the socket where the kernel has none, "mptcp-auto" falls back to TCP.
func (sr *ServiceRecord) SetSocketProtocol(p string) { sr.socketProtocol = p }

// SocketProtocol is the protocol set by SetSocketProtocol.
func (sr *ServiceRecord) SocketProtocol() string { return sr.socketProtocol }

// SetSocketMulticastGroup sets the multicast group that datagram listeners
// join after bind. Empty = no membership.
func (sr *ServiceRecord) SetSocketMulticastGroup(g string) { sr.socketMcastGrp = g }

// SocketMulticastGroup returns the configured multicast group, or "".
func (sr *ServiceRecord) SocketMulticastGroup() string { return sr.socketMcastGrp }

// SetSocketAccept turns on inetd `nowait` semantics for this service.
func (sr *ServiceRecord) SetSocketAccept(b bool) { sr.socketAccept = b }

// SocketAccept reports whether the service runs one instance per
// accepted connection.
func (sr *ServiceRecord) SocketAccept() bool { return sr.socketAccept }

// SetStartOnMount sets the mount point whose appearance starts this
// service. "*" means any new mount.
func (sr *ServiceRecord) SetStartOnMount(p string) { sr.startOnMount = p }

// StartOnMount returns the configured mount trigger, or "".
func (sr *ServiceRecord) StartOnMount() string { return sr.startOnMount }

func (sr *ServiceRecord) SetGuessMainPID(b bool)        { sr.guessMainPID = b }
func (sr *ServiceRecord) SetSELinuxContext(s string)    { sr.selinuxContext = s }
func (sr *ServiceRecord) SetSMACKProcessLabel(s string) { sr.smackProcessLabel = s }
func (sr *ServiceRecord) SetTTYPath(s string)           { sr.ttyPath = s }
func (sr *ServiceRecord) SetTTYColumns(n uint16)        { sr.ttyColumns = n }
func (sr *ServiceRecord) SetTTYRows(n uint16)           { sr.ttyRows = n }
func (sr *ServiceRecord) SetTTYVHangup(b bool)          { sr.ttyVHangup = b }
func (sr *ServiceRecord) SetTTYVTDisallocate(b bool)    { sr.ttyVTDisallocate = b }
func (sr *ServiceRecord) SetTTYReset(b bool)            { sr.ttyReset = b }

// ttyRevert resets, hangs up and clears a service's tty-path after it stops
// (Stopped); a variable so a test can see the call without a terminal.
var ttyRevert = process.RevertTTY

// TTYPath returns the tty device path (empty = no TTY handling).
func (sr *ServiceRecord) TTYPath() string { return sr.ttyPath }

// SELinuxContext returns the operator-requested SELinux domain (empty
// = don't touch).
func (sr *ServiceRecord) SELinuxContext() string { return sr.selinuxContext }

// SMACKProcessLabel returns the operator-requested SMACK label (empty
// = don't touch).
func (sr *ServiceRecord) SMACKProcessLabel() string { return sr.smackProcessLabel }

// PassEnvironment returns the operator-declared pass-list + whether
// the directive was set. When set is false the caller inherits every
// PID-1 env var; when true the caller keeps only names in the list.
func (sr *ServiceRecord) PassEnvironment() ([]string, bool) {
	return sr.passEnvironment, sr.passEnvSet
}

// UnsetEnvironment returns the operator-declared unset list.
func (sr *ServiceRecord) UnsetEnvironment() []string { return sr.unsetEnvironment }

// ExecSearchPath returns the override for $PATH (empty = inherit).
func (sr *ServiceRecord) ExecSearchPath() string { return sr.execSearchPath }

// StandardInput returns the baked stdin bytes + whether the directive
// was set. Empty slice with set=true is legal (means "provide EOF
// immediately"); nil with set=false means "inherit whatever the
// runner would attach."
func (sr *ServiceRecord) StandardInput() ([]byte, bool) {
	return sr.standardInput, sr.standardInputSet
}

// OpenFiles returns the pre-open specs to pass to the child.
func (sr *ServiceRecord) OpenFiles() []OpenFileRecord { return sr.openFiles }

// ImportCredentials returns the credential glob patterns.
func (sr *ServiceRecord) ImportCredentials() []string { return sr.importCredentials }

// NotifyAccess returns the picker + whether the directive was
// explicitly set (used by the ready-notification path to decide
// whether to wire the pipe at all).
func (sr *ServiceRecord) NotifyAccess() (NotifyAccess, bool) {
	return sr.notifyAccess, sr.notifyAccessSet
}

// GuessMainPID reports whether the cgroup-scan fallback is enabled
// for a bgprocess service that lacks a pid-file.
func (sr *ServiceRecord) GuessMainPID() bool { return sr.guessMainPID }

// DirectoryQuotas returns the (state, cache, logs) byte quotas
// requested by the operator (0 = not set).
func (sr *ServiceRecord) DirectoryQuotas() (state, cache, logs int64) {
	return sr.stateDirectoryQuota, sr.cacheDirectoryQuota, sr.logsDirectoryQuota
}

// SandboxActive reports whether any sandbox knob is set; the loader uses
// this to decide if it must auto-imply CLONE_NEWNS.
func (sr *ServiceRecord) SandboxActive() bool { return sr.sandbox.Active() }

// Sandbox returns the recorded sandbox configuration. Used by tests and
// the status reporter; the production read path is ApplyProcessAttrs.
func (sr *ServiceRecord) Sandbox() SandboxConfig { return sr.sandbox }

// SetDebug enables the pre-exec SIGSTOP debug stop for this service.
func (sr *ServiceRecord) SetDebug(b bool) { sr.debug = b }

// Debug reports whether the pre-exec debug stop is enabled.
func (sr *ServiceRecord) Debug() bool { return sr.debug }

// SetServiceDirs records the resolved auto-managed directories and the
// runtime-directory preservation policy (0=no, 1=yes, 2=restart).
func (sr *ServiceRecord) SetServiceDirs(dirs []process.ServiceDir, runtimePreserve int) {
	sr.serviceDirs = dirs
	sr.serviceDirsChanged()
	sr.runtimeDirPreserve = runtimePreserve
}

// cleanupServiceDirs removes volatile (RuntimeDirectory) directories
// when the service stops, honouring runtimeDirPreserve. willRestart is
// true when the stop is part of a restart cycle.
func (sr *ServiceRecord) cleanupServiceDirs(willRestart bool) {
	for _, d := range sr.serviceDirs {
		if !d.Volatile {
			continue
		}
		if sr.runtimeDirPreserve == 1 {
			continue // yes: never remove
		}
		if sr.runtimeDirPreserve == 2 && willRestart {
			continue // restart: keep across a restart
		}
		if err := process.RemoveServiceDir(d); err != nil {
			sr.services.logger.Error("Service '%s': runtime directory %s cleanup failed: %v",
				sr.serviceName, d.Path, err)
		}
	}
}

// StartOnPathSpec is one start-on-path-* stanza. Trigger matches the
// pathwatch.Trigger constants (1=exists, 2=changed, 3=modified,
// 4=dir-not-empty, 5=exists-glob, whose Path is a pattern).
type StartOnPathSpec struct {
	Path    string
	Trigger int
}

// PathLimit is start-on-path-limit, a pathwatch.Limit: Burst starts in
// Interval, zero for the default and a Burst below 0 for no limit.
type PathLimit struct {
	Burst    int
	Interval time.Duration
}

// pathTriggerGlob is pathwatch.TriggerExistsGlob.
const pathTriggerGlob = 5

// SetStartOnPath records a single path-activation stanza. Calling with
// trigger=0 or an empty path clears the configuration.
func (sr *ServiceRecord) SetStartOnPath(path string, trigger int) {
	if path == "" || trigger == 0 {
		sr.startOnPaths = nil
		return
	}
	sr.startOnPaths = []StartOnPathSpec{{Path: path, Trigger: trigger}}
}

// SetStartOnPaths records the path-activation stanzas (nil clears).
func (sr *ServiceRecord) SetStartOnPaths(specs []StartOnPathSpec) {
	sr.startOnPaths = append([]StartOnPathSpec(nil), specs...)
}

// SetStartOnPathMkdir records start-on-path-make-directory's mode (0 for
// none).
func (sr *ServiceRecord) SetStartOnPathMkdir(mode uint32) { sr.startOnPathMkdir = mode }

// SetStartOnPathLimit records start-on-path-limit.
func (sr *ServiceRecord) SetStartOnPathLimit(l PathLimit) { sr.startOnPathLimit = l }

// StartOnPathLimit returns it.
func (sr *ServiceRecord) StartOnPathLimit() PathLimit { return sr.startOnPathLimit }

// StartOnPathMkdir returns it.
func (sr *ServiceRecord) StartOnPathMkdir() uint32 { return sr.startOnPathMkdir }

// StartOnPaths returns a copy of the path-activation stanzas.
func (sr *ServiceRecord) StartOnPaths() []StartOnPathSpec {
	return append([]StartOnPathSpec(nil), sr.startOnPaths...)
}

// StartOnPath returns the first path-activation stanza. Empty path and
// trigger==0 mean "not configured".
func (sr *ServiceRecord) StartOnPath() (path string, trigger int) {
	if len(sr.startOnPaths) == 0 {
		return "", 0
	}
	return sr.startOnPaths[0].Path, sr.startOnPaths[0].Trigger
}

// SetSchedPolicy programs the kernel scheduling policy (unix.SCHED_*).
// Pass policySet=false to keep the inherited policy; the rest of the
// sched-* setters are then ignored at apply time.
func (sr *ServiceRecord) SetSchedPolicy(policy uint32, policySet bool) {
	sr.schedPolicy = policy
	sr.schedPolicySet = policySet
}
func (sr *ServiceRecord) SetSchedPriority(p uint32) { sr.schedPriority = p }
func (sr *ServiceRecord) SetSchedDeadlineParams(runtime, deadline, period uint64) {
	sr.schedRuntime = runtime
	sr.schedDeadline = deadline
	sr.schedPeriod = period
}
func (sr *ServiceRecord) SetSchedResetOnFork(b bool) { sr.schedResetOnFork = b }

func (sr *ServiceRecord) SetMlockallFlags(flags int) { sr.mlockallFlags = flags }

// SetMemoryTHP records the per-service THP policy (never|madvise|always).
// Empty leaves the system default. Passed through to slinit-runner.
func (sr *ServiceRecord) SetMemoryTHP(mode string) { sr.memoryTHP = mode }

// SetKeyringMode records keyring-mode (inherit is "").
func (sr *ServiceRecord) SetKeyringMode(mode string) { sr.keyringMode = mode }
func (sr *ServiceRecord) SetNumaMempolicy(mode uint32, set bool) {
	sr.numaMempolicy = mode
	sr.numaMempolicySet = set
}
func (sr *ServiceRecord) SetNumaNodes(nodes []uint) { sr.numaNodes = nodes }

func (sr *ServiceRecord) SetCloneflags(flags uintptr)             { sr.cloneflags = flags }
func (sr *ServiceRecord) SetHostMounts(on bool)                   { sr.hostMounts = on }
func (sr *ServiceRecord) Cloneflags() uintptr                     { return sr.cloneflags }
func (sr *ServiceRecord) SetUidMappings(m []syscall.SysProcIDMap) { sr.uidMappings = m }
func (sr *ServiceRecord) SetGidMappings(m []syscall.SysProcIDMap) { sr.gidMappings = m }

// EffectiveCgroupPath returns the cgroup path for this service.
// Resolution order:
//  1. Explicit cgroup = path (backward compat, wins outright).
//  2. slice = name → /sys/fs/cgroup/<slice>/<svc-name>.
//  3. Daemon default cgroup path.
//
// Empty if none apply.
// removeCgroupFunc is process.RemoveCgroup, indirected so tests can
// observe the call without a writable /sys/fs/cgroup.
var removeCgroupFunc = process.RemoveCgroup

// removeCgroupTreeFunc is the delegated-cgroup variant; separate var so a
// test can tell which of the two a service chose.
var removeCgroupTreeFunc = process.RemoveCgroupTree

// removeOwnCgroup reclaims the cgroup directory slinit created for this
// service, if the service has one of its own. A service with neither
// `cgroup` nor `slice` shares the daemon-wide default cgroup with every
// other unconfigured service, so there is nothing here that belongs to
// it alone and nothing to remove.
//
// The removal is an rmdir, so it does nothing while processes or child
// cgroups remain. That makes it safe to call unconditionally from
// Stopped(), including on a service that failed to start and never had
// a cgroup at all.
// OwnCgroupPath is EffectiveCgroupPath when the service has a cgroup of
// its own (cgroup or slice set), and "" when it only shares the daemon's
// default one with every other such service. Anything that acts on the
// cgroup as the service's - killing it, freezing it, watching it for OOM
// or pressure, waiting for it to drain, guessing the main pid from it,
// delegating it - must use this: on the shared cgroup it reached every
// other service in it (kill-mode = control-group SIGKILLed sshd and the
// gettys; delegate = yes chowned the common ancestor to the service user).
//
// Both are the cgroup of the run while there is one, from the launch to the
// end of the stop: a reload may have set another since, for the next start,
// and the processes are still in the old one.
func (sr *ServiceRecord) OwnCgroupPath() string {
	if r := sr.runCgroup.Load(); r != nil {
		return r.own
	}
	return sr.configuredCgroup().own
}

// runCgroupPaths is where a run is: its own cgroup, the effective one, and
// whether that was made by a slice.
type runCgroupPaths struct {
	own, effective string
	inSlice        bool
}

// configuredCgroup is where the next start goes.
func (sr *ServiceRecord) configuredCgroup() runCgroupPaths {
	if sr.cgroupPath != "" {
		return runCgroupPaths{own: sr.cgroupPath, effective: sr.cgroupPath}
	}
	if sr.slice != "" {
		if root, ok := sr.services.SliceRoot(); ok {
			p := root + "/" + sr.slice + "/" + sr.serviceName
			return runCgroupPaths{own: p, effective: p, inSlice: true}
		}
		// A slice with nowhere to go (a user instance without a delegated
		// cgroup) is no cgroup of the service's own: answering the shared
		// one here would have a stop kill and remove the instance's cgroup.
	}
	return runCgroupPaths{effective: sr.services.DefaultCgroupPath(), inSlice: sr.slice != ""}
}

// ConfiguredCgroupPath is the effective cgroup of the next start.
func (sr *ServiceRecord) ConfiguredCgroupPath() string { return sr.configuredCgroup().effective }

// CgroupPaths are the cgroups the service has a claim on: the effective one of
// the next start and, where a reload has set that since, the one of the run.
func (sr *ServiceRecord) CgroupPaths() []string {
	paths := []string{sr.ConfiguredCgroupPath()}
	if p := sr.EffectiveCgroupPath(); p != paths[0] {
		paths = append(paths, p)
	}
	return paths
}

// enterCgroup is for the launch of the main process (or start command): the
// run is in the cgroup configured now, until Stopped. A process launched
// again in a started service (a smooth recovery, on-demand) goes where the
// last one was: the cgroup is watched, and the stop removes that one. Caller
// holds queueMu.
func (sr *ServiceRecord) enterCgroup() {
	if sr.runCgroup.Load() != nil {
		return
	}
	if f := sr.services.cgroupFinder; f != nil && (sr.slice != "" || sr.cgroupPath != "") && f() {
		sr.services.cgroupFinder = nil
	}
	c := sr.configuredCgroup()
	sr.runCgroup.Store(&c)
}

func (sr *ServiceRecord) removeOwnCgroup() {
	path := sr.OwnCgroupPath()
	if path == "" {
		return
	}
	if sr.cgroupTreeDone {
		sr.cgroupTreeDone = false
		return
	}
	remove := removeCgroupFunc
	if sr.delegated() {
		// The payload owned this subtree and may have left children in
		// it. A plain rmdir of the parent fails with ENOTEMPTY forever
		// after, so the directories accumulate one set per restart.
		// Still rmdir per directory, just bottom-up — anything still
		// holding processes survives untouched.
		remove = removeCgroupTreeFunc
	}
	err := remove(path)
	sr.noteCgroupRemoval(path, err)
	sr.lookAgainLocked(path, remove, err)
}

// noteCgroupRemoval notes what became of the removal of path at a stop. One
// that an earlier stop left, before a reload set another, stays noted.
// Caller holds queueMu.
func (sr *ServiceRecord) noteCgroupRemoval(path string, err error) {
	if err == nil {
		sr.services.cgroupRemoved(path)
	}
	if err != nil {
		sr.cgroupLeft = path
		sr.services.logger.Info("Service '%s': cgroup %s not reclaimed: %v",
			sr.serviceName, path, err)
	} else if sr.cgroupLeft == path {
		sr.cgroupLeft = ""
	}
}

// removeDeadCgroup is for a start of a service with delegate: the cgroups
// of an earlier run are removed when nothing runs in them. A stop could not
// while processes that outlived the main one were there, and since they
// ended nothing looked again. The tree they left may hand controllers down
// over more levels than process.StartProcess takes them out of, and the
// start would fail. Only after such a stop: before the first start the
// cgroup and its limits may be an administrator's. So it is the cgroup of
// that run which is removed, also where a reload has set another since,
// unless it is another service's now. A relaunch of a STARTED
// service leaves the cgroup, which is being watched. Before the pre-start commands, which may prepare cgroups
// of their own. Caller holds queueMu.
func (sr *ServiceRecord) removeDeadCgroup() {
	path := sr.cgroupLeft
	if path == "" || !sr.delegated() || sr.state.Load() != StateStarting {
		return
	}
	if path != sr.OwnCgroupPath() && sr.cgroupHolders()(filepath.Clean(path)) != "" {
		return
	}
	if populated, err := readCgroupPopulated(path); err != nil || populated {
		return // none there, or not known to be empty
	}
	if err := removeCgroupTreeFunc(path); err != nil {
		sr.services.logger.Info("Service '%s': cgroup %s of an earlier run not removed: %v",
			sr.serviceName, path, err)
		return
	}
	sr.services.cgroupRemoved(path)
	sr.cgroupLeft = ""
}

// removeWholeCgroupTree is process.RemoveWholeCgroupTree, with the time a
// stop waits for it; a variable for tests.
var removeWholeCgroupTree = func(path string) error {
	return process.RemoveWholeCgroupTree(path, 10*time.Second)
}

// cgroupDrainWait is how long a stop waits for the processes it killed in
// cgroupTreeHold to be gone.
const cgroupDrainWait = time.Second

// signalCgroup is process.KillCgroup, and notes a signal that did not
// reach every cgroup. Also called without queueMu.
func (sr *ServiceRecord) signalCgroup(path string, sig syscall.Signal) error {
	err := process.KillCgroup(path, sig)
	if sig == syscall.SIGKILL && err == nil {
		sr.cgroupMissed.Store(0)
	} else if errors.Is(err, process.ErrCgroupsNotSignalled) {
		sr.cgroupMissed.CompareAndSwap(0, int32(sig))
	}
	return err
}

// endCutSignal deals with the processes a signal to the cgroup did not
// reach, now that the main process is gone: they get the final-kill-signal,
// and SIGKILL goes to all at once through cgroup.kill. Where
// survive-final-kill-signal rules that out they get the stop signal they
// missed. A kill-mode that spares the cgroup (process, none, and mixed
// before the final signal) never gets here, as nothing was sent to it.
// Called without queueMu.
func (sr *ServiceRecord) endCutSignal(path string, sig syscall.Signal, survive bool) {
	if err := process.KillWholeCgroup(path, sig); err != nil {
		sr.services.logger.Error("Service '%s': cgroup kill (%v): %v", sr.serviceName, sig, err)
	}
	if survive {
		return
	}
	for end := time.Now().Add(cgroupDrainWait); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if populated, _ := cgroupProcesses(path); !populated {
			return
		}
	}
}

// cgroupTreeHold reports whether the stop waits for work on the service's
// cgroup that is too long for the queue lock: a signal to the processes the
// stop signal did not reach (endCutSignal), and the removal of a delegated
// cgroup in which the payload left more cgroups than are removed at once.
// As for a cron run (cronHold), the service stays in STOPPING meanwhile, so
// that no new run finds its cgroups removed under it, and Stopped runs
// again at the end.
func (sr *ServiceRecord) cgroupTreeHold() bool {
	if sr.cgroupHeld {
		return true
	}
	path := sr.OwnCgroupPath()
	if path == "" || sr.cgroupTreeDone || sr.state.Load() != StateStopping {
		return false
	}
	missed, remove := syscall.Signal(sr.cgroupMissed.Swap(0)), sr.delegated()
	if missed == 0 {
		if !remove {
			return false
		}
		if err := removeCgroupTreeFunc(path); !errors.Is(err, process.ErrCgroupsLeft) {
			sr.cgroupTreeRemoved(path, err)
			return false
		}
	}
	survive, sig := sr.SurviveFinalKillSignal(), sr.FinalKillSignal()
	if survive {
		sig = missed
	}
	sr.cgroupHeld = true
	crashguard.Go("service.cgroupTreeHold", func() {
		if missed != 0 {
			sr.endCutSignal(path, sig, survive)
		}
		var err error
		if remove {
			err = removeWholeCgroupTree(path)
		}
		sr.services.queueMu.Lock()
		defer sr.services.queueMu.Unlock()
		sr.cgroupHeld = false
		if sr.stopEndsNow() {
			if remove {
				sr.cgroupTreeRemoved(path, err)
			}
			sr.Stopped()
		}
		sr.services.processQueuesLocked()
	})
	return true
}

// cgroupTreeRemoved notes that removeOwnCgroup has nothing left to do.
func (sr *ServiceRecord) cgroupTreeRemoved(path string, err error) {
	sr.cgroupTreeDone = true
	sr.noteCgroupRemoval(path, err)
	sr.lookAgainLocked(path, removeCgroupTreeFunc, err)
}

func (sr *ServiceRecord) EffectiveCgroupPath() string {
	if r := sr.runCgroup.Load(); r != nil {
		return r.effective
	}
	return sr.ConfiguredCgroupPath()
}

// cgroupHolders returns the CgroupHeld of one start: which other loaded
// service, running or not, puts processes directly into a cgroup, its own
// or the daemon's shared default one (--cgroup-path). A cgroup cannot both
// hold processes and hand controllers down, so a start of this service
// enables none there: that service's own start would fail.
func (sr *ServiceRecord) cgroupHolders() func(dir string) string {
	return func(dir string) string {
		if r := sr.services.cgroupSpawner(dir, sr); r != nil {
			return "service '" + r.serviceName + "'"
		}
		if dir == sr.sharedCgroup() {
			if b, err := os.ReadFile(filepath.Join(dir, "cgroup.procs")); err == nil {
				if pid, _, _ := strings.Cut(string(b), "\n"); pid != "" {
					return "process " + pid
				}
			}
		}
		return ""
	}
}

// spawnCgroups lists the cgroups processes of the service enter: its
// cgroup, unless its main process starts in a delegate-subgroup of it and
// its control processes in .control (process.ExecParams.SpawnCgroupPath).
// With a cgroup namespace the main process is born in the upper one even
// so, to be moved after.
// Both those of the run and those of the next start, where a reload has
// made them differ.
func (sr *ServiceRecord) spawnCgroups() []string {
	c := sr.configuredCgroup()
	dirs := sr.spawnCgroupsIn(c)
	if r := sr.runCgroup.Load(); r != nil && r.effective != c.effective {
		dirs = append(dirs, sr.spawnCgroupsIn(*r)...)
	}
	return dirs
}

func (sr *ServiceRecord) spawnCgroupsIn(c runCgroupPaths) []string {
	p := c.effective
	if p == "" {
		return nil
	}
	p = filepath.Clean(p)
	if !sr.delegated() || c.own == "" {
		return []string{p}
	}
	control := filepath.Join(p, ".control")
	if sr.delegateSubgroup == "" {
		return []string{p, control}
	}
	dirs := []string{filepath.Join(p, sr.delegateSubgroup), control}
	if sr.cloneflags&syscall.CLONE_NEWCGROUP != 0 {
		dirs = append(dirs, p)
	}
	return dirs
}

// sharedCgroup is the daemon's default cgroup, cleaned; "" without one.
func (sr *ServiceRecord) sharedCgroup() string {
	if d := sr.services.DefaultCgroupPath(); d != "" {
		return filepath.Clean(d)
	}
	return ""
}

// ApplyProcessAttrs fills ExecParams with process attributes from this record.
func (sr *ServiceRecord) ApplyProcessAttrs(params *process.ExecParams) {
	params.Nice = sr.nice
	params.OOMScoreAdj = sr.oomScoreAdj
	params.NoNewPrivs = sr.noNewPrivs
	params.IOPrioClass = sr.ioPrioClass
	params.IOPrioLevel = sr.ioPrioLevel
	params.CgroupPath = sr.EffectiveCgroupPath()
	// Only on a cgroup of the service's own; without one (the loader
	// refuses that) the start fails rather than run unfiltered.
	params.DevicePolicy, params.DeviceAllow = sr.devicePolicy, sr.deviceAllow
	params.IPAddressAllow, params.IPAddressDeny = sr.ipAddressAllow, sr.ipAddressDeny
	params.DeviceFilterOwnCgroup = sr.OwnCgroupPath() != ""
	params.DeviceFilterRun = sr.deviceRun
	params.DeviceFilterBuilt = func(f *process.DeviceFilter) { sr.deviceRun = f }
	params.DeviceFilterKept = func(err error) {
		sr.services.logger.Error("Service '%s': device-policy/device-allow changed since the start cannot be applied, the service's current device filter is kept: %v",
			sr.serviceName, err)
	}
	// A filter a reload took away is detached at the next start, from
	// a cgroup that outlived the stop (leftover processes, a delegated
	// payload's cgroups); a service that never had one is not asked.
	// device-policy = auto with nothing allowed attaches nothing.
	devOn := (sr.devicePolicy != "" && sr.devicePolicy != "auto") || len(sr.deviceAllow) > 0
	if !devOn {
		params.DevicePolicy, params.DeviceAllow = "", nil
	}
	ipOn := len(sr.ipAddressAllow) > 0 || len(sr.ipAddressDeny) > 0
	sr.hadDeviceFilter = sr.hadDeviceFilter || devOn
	sr.hadIPFilter = sr.hadIPFilter || ipOn
	params.DetachDeviceFilter = !devOn && sr.hadDeviceFilter && params.DeviceFilterOwnCgroup
	params.DetachIPFilter = !ipOn && sr.hadIPFilter && params.DeviceFilterOwnCgroup
	params.SocketBindAllow, params.SocketBindDeny = sr.socketBindAllow, sr.socketBindDeny
	bindOn := len(sr.socketBindAllow) > 0 || len(sr.socketBindDeny) > 0
	sr.hadBindFilter = sr.hadBindFilter || bindOn
	params.DetachBindFilter = !bindOn && sr.hadBindFilter && params.DeviceFilterOwnCgroup
	params.RestrictNetworkInterfaces, params.BindNetworkInterface = sr.restrictIfaces, sr.bindIface
	params.IfaceFilterRun = sr.ifaceRun
	params.IfaceFilterStarted = func(f *bpfiface.Filter) { sr.ifaceRun = f }
	params.DetachIfaceFilter = (len(sr.restrictIfaces) == 0 || sr.bindIface == "") && sr.hadIfaceFilter && params.DeviceFilterOwnCgroup
	sr.hadIfaceFilter = sr.hadIfaceFilter || len(sr.restrictIfaces) > 0 || sr.bindIface != ""
	params.CgroupSettings = sr.controlCgroupSettings() // a start: ApplyStartCgroups
	params.CgroupTop, params.CgroupVacate = sr.services.cgroupTop, sr.services.cgroupVacate
	params.CgroupInSlice = sr.configuredCgroup().inSlice
	if r := sr.runCgroup.Load(); r != nil {
		params.CgroupInSlice = r.inSlice
	}
	params.CgroupHeld = sr.cgroupHolders()
	params.CgroupShared = sr.sharedCgroup()
	// Only a cgroup of the service's own may be handed over.
	params.Delegate = sr.delegate && sr.OwnCgroupPath() != ""
	params.CgroupBestEffort = sr.cgroupImplied && sr.cgroupPath == ""
	params.DelegationSkipped = func() { sr.delegateSkipped.Store(true) }
	params.DelegateControllers = sr.delegateControllers
	params.DelegateMissing = sr.warnDelegateMissing
	params.DelegateSubgroup = sr.delegateSubgroup
	params.MountAPIVFS = sr.mountAPIVFS
	params.PrivatePIDs = sr.privatePIDs
	params.PrivateUsers = sr.privateUsers
	params.Pressure = sr.pressureWatches()
	params.PressureUnset = sr.pressureUnset()
	params.Rlimits = sr.rlimits
	params.AmbientCaps = sr.ambientCaps
	params.BoundingCaps = sr.boundingCaps
	params.BoundingCapsNone = sr.boundingNone
	// The manager's bits are a floor: a service adds to them and cannot
	// clear them, as with systemd's manager SecureBits=.
	params.Securebits = sr.securebits | sr.services.ManagerSecurebits()
	params.Umask = sr.umask
	params.CPUAffinity = sr.cpuAffinity
	if len(params.CPUAffinity) == 0 {
		params.CPUAffinity = sr.services.DefaultCPUAffinity()
	}
	if sr.schedPolicySet {
		params.SchedPolicy = sr.schedPolicy
		params.SchedPriority = sr.schedPriority
		params.SchedRuntime = sr.schedRuntime
		params.SchedDeadline = sr.schedDeadline
		params.SchedPeriod = sr.schedPeriod
		params.SchedResetOnFork = sr.schedResetOnFork
	}
	params.ServiceDirs = sr.serviceDirs
	params.DynamicUser = sr.dynamicUser && sr.dynamicUID != 0
	if len(sr.serviceDirs) > 0 {
		params.ServiceDirOpened = sr.noteServiceDirID
		// Not made here: every start with a directory would look at
		// every loaded service (and at the cgroups and directories of
		// the UIDs the pool keeps), 1 ms a start with 5,000 loaded,
		// while a start whose directories are its own already needs
		// no list at all.
		params.OtherServiceDirs = sr.otherServiceDirIDs
		params.ServiceDirLeftToOther = func(path string) { sr.services.UIDPool().KeepForDir(path, sr.serviceName) }
		// Also for the start of a service that is not dynamic-user:
		// a directory a dynamic-user service left is known by the
		// pool's range. Never for a dynamic-user service, whatever
		// UID it holds: its files must not pass to its static user.
		if !sr.dynamicUser {
			params.DynamicUIDMin, params.DynamicUIDMax = sr.services.UIDPool().Range()
		}
	}
	if params.DynamicUser {
		params.DynamicUIDMin, params.DynamicUIDMax = sr.services.UIDPool().Range()
		params.DynamicUIDBusy = sr.dynamicUIDBusy
		params.ServiceDirGiven = sr.noteDynamicDir
		params.ServiceDirRefused = sr.noteServiceDirRefused
	}
	params.ServiceName = sr.serviceName
	params.Credentials = sr.credentials
	params.AppArmorLoadProfile = sr.appArmorLoad
	params.AppArmorProfile = sr.appArmorSwitch
	params.SELinuxContext = sr.selinuxContext
	params.SMACKProcessLabel = sr.smackProcessLabel
	params.TTYPath = sr.ttyPath
	params.TTYColumns = sr.ttyColumns
	params.TTYRows = sr.ttyRows
	params.TTYVHangup = sr.ttyVHangup
	params.TTYVTDisallocate = sr.ttyVTDisallocate
	params.TTYReset = sr.ttyReset
	params.DebugStop = sr.debug
	params.MlockallFlags = sr.mlockallFlags
	params.NumaMempolicy = sr.numaMempolicy
	params.NumaMempolicySet = sr.numaMempolicySet
	params.NumaNodes = sr.numaNodes
	params.MemoryTHP = sr.memoryTHP
	params.KeyringMode = sr.keyringMode
	params.RunnerPath = sr.services.RunnerPath()
	params.Warn = func(msg string) { logWarn(sr.services.logger, "Service '%s': %s", sr.serviceName, msg) }
	params.NotApplied = sr.warnNotApplied
	params.Info = func(msg string) { sr.services.logger.Info("Service '%s': %s", sr.serviceName, msg) }
	params.InetdPath = sr.services.InetdPath()
	params.SocketAccept = sr.socketAccept
	sr.socketOpts.applySocketParams(params)
	params.Cloneflags = sr.cloneflags
	params.HostMounts = sr.hostMounts
	params.UidMappings = sr.uidMappings
	params.GidMappings = sr.gidMappings
	params.PrivateTmp = sr.sandbox.PrivateTmp
	params.PrivateDevices = sr.sandbox.PrivateDevices
	params.ProtectSystem = sr.sandbox.ProtectSystem
	params.ReadOnlyPaths = sr.sandbox.ReadOnlyPaths
	params.ReadWritePaths = sr.sandbox.ReadWritePaths
	params.ProtectHome = sr.sandbox.ProtectHome
	params.InaccessiblePaths = sr.sandbox.InaccessiblePaths
	params.NoExecPaths = sr.sandbox.NoExecPaths
	params.ExecPaths = sr.sandbox.ExecPaths
	params.NetworkNamespacePath = sr.sandbox.NetworkNamespacePath
	params.IPCNamespacePath = sr.sandbox.IPCNamespacePath
	params.ProtectProc = sr.sandbox.ProtectProc
	params.ProcSubset = sr.sandbox.ProcSubset
	params.BindPaths = sr.sandbox.BindPaths
	params.BindReadOnlyPaths = sr.sandbox.BindReadOnlyPaths
	params.TemporaryFileSystem = sr.sandbox.TemporaryFileSystem

	params.SeccompFilter = sr.seccomp.Filter
	params.SeccompArchitectures = sr.seccomp.Architectures
	params.SeccompErrorAction = sr.seccomp.ErrorAction
	params.SeccompLogFilter = sr.seccomp.LogFilter
	params.IOUringFilter = sr.seccomp.IOUringFilter
	// seccomp(2) requires PR_SET_NO_NEW_PRIVS for non-root callers.
	// Auto-implying it is safer than failing the install with a
	// confusing EACCES; the operator can still set
	// `options=no-new-privs` explicitly when they want it without a
	// filter.
	if sr.seccomp.Active() {
		params.NoNewPrivs = true
	}

	params.ProtectKernelTunables = sr.hardening.ProtectKernelTunables
	params.ProtectKernelModules = sr.hardening.ProtectKernelModules
	params.ProtectKernelLogs = sr.hardening.ProtectKernelLogs
	params.ProtectClock = sr.hardening.ProtectClock
	params.ProtectControlGroups = sr.hardening.ProtectControlGroups
	params.ProtectHostname = sr.hardening.ProtectHostname
	params.LockPersonality = sr.hardening.LockPersonality
	params.RestrictRealtime = sr.hardening.RestrictRealtime
	params.RestrictNamespaces = sr.hardening.RestrictNamespaces
	params.RestrictNamespacesAllow = sr.hardening.RestrictNamespacesAllow
	params.RestrictSUIDSGID = sr.hardening.RestrictSUIDSGID
	params.RestrictFileSystems = sr.hardening.RestrictFileSystems
	params.RestrictAddressFamilies = sr.hardening.RestrictAddressFamilies
	params.RestrictAFEnabled = sr.hardening.RestrictAFEnabled
	params.MemoryDenyWriteExecute = sr.hardening.MemoryDenyWriteExecute
	params.CoredumpFilter = sr.coredumpFilter
	params.TimerSlackNsec = sr.timerSlackNsec
	params.MemoryKSM = sr.memoryKSM
	params.Personality = sr.personality
	if sr.ignoreSIGPIPE != nil {
		params.IgnoreSIGPIPE = *sr.ignoreSIGPIPE
		params.IgnoreSIGPIPESet = true
	}
	if sr.standardInputSet {
		// Copy defensively: the record may live longer than the exec,
		// and a caller stashing this slice for retry would otherwise
		// see it mutated by the child's stdin pipe writer goroutine.
		params.StdinBytes = append([]byte(nil), sr.standardInput...)
	}
	if sr.standardInputFile != "" {
		params.StdinFile = sr.standardInputFile
	}
	if len(sr.openFiles) > 0 {
		ofs := make([]process.OpenFileEntry, len(sr.openFiles))
		for i, f := range sr.openFiles {
			ofs[i] = process.OpenFileEntry{Path: f.Path, FDName: f.FDName, Options: f.Options}
		}
		params.OpenFiles = ofs
	}
	if sr.hardening.Active() {
		params.NoNewPrivs = true
	}

	params.InheritEnv = sr.inheritedEnvFilter()
	params.Env = sr.withDefaultEnv(params.Env, params.RunAsUID, params.InheritEnv)

	// Inject dinit-compatible query env vars
	params.Env = append(params.Env, "SLINIT_SERVICENAME="+sr.serviceName)
	if sr.serviceDir != "" {
		params.Env = append(params.Env, "SLINIT_SERVICEDSCDIR="+sr.serviceDir)
	}
}

// Default log buffer implementations (overridden by process-based services)
func (sr *ServiceRecord) GetLogBuffer() *LogBuffer { return nil }
func (sr *ServiceRecord) GetLogType() LogType      { return LogNone }
func (sr *ServiceRecord) GetLogFile() string       { return "" }

// Boot timing getters
func (sr *ServiceRecord) StartRequestTime() time.Time { return sr.startRequestTime }
func (sr *ServiceRecord) StartedTime() time.Time      { return sr.startedTime }
func (sr *ServiceRecord) StoppedTime() time.Time      { return sr.stoppedTime }

// StartupDuration returns the time from start request to STARTED state.
// Returns 0 if the service hasn't reached STARTED yet.
func (sr *ServiceRecord) StartupDuration() time.Duration {
	if sr.startedTime.IsZero() || sr.startRequestTime.IsZero() {
		return 0
	}
	return sr.startedTime.Sub(sr.startRequestTime)
}

// IsFundamentallyStopped returns true if the service is effectively stopped:
// either in STOPPED state, or STARTING but still waiting for deps.
func (sr *ServiceRecord) IsFundamentallyStopped() bool {
	return sr.state.Load() == StateStopped ||
		(sr.state.Load() == StateStarting && sr.waitingForDeps)
}

// stopsWhileUp reports whether the service, up still though it was
// STARTING again (a start took its stop back), is being stopped: what it
// depends on waits for it. IsFundamentallyStopped takes it for one that has
// not come up. Only when its stop is under way or queued: one that goes on
// waits for that dependency itself, and the two would wait for each other.
// Caller holds queueMu.
func (sr *ServiceRecord) stopsWhileUp() bool {
	if !sr.runUp {
		return false
	}
	st := sr.state.Load()
	return st == StateStopping || st == StateStarting && (sr.propStop || sr.propFailure)
}

// CanInterruptStop returns true if a STOPPING service can immediately go back to STARTED.
//
// Not while a state hook runs (statehook.go): the start would begin a
// new run under a finish-command or env-generator whose completion
// still has the old run's exit, or end of recovery, to deliver. The
// start is not lost: desired stays STARTED, and the stop, once the hook
// is done, restarts the service.
//
// Nor the stop half of a restart (MarkRestarting): the start that
// follows it is the other half, and taking the stop back left the
// service running its old process — not restarted, its hard dependents
// stopped — whenever they took any time to stop (`slinitctl --no-wait
// restart`, a dinitctl restart). dinit's restart() forces the stop for
// the same reason.
func (sr *ServiceRecord) CanInterruptStop() bool {
	if h, ok := sr.self.(interface{ stopHasProcess() bool }); ok && h.stopHasProcess() {
		return false
	}
	if sr.runAnew && sr.hasExited() {
		return false // a new run is asked for (wantNewRun), after this stop
	}
	return sr.waitingForDeps && !sr.forceStop && !sr.restarting && !stateHookBusy(sr.self)
}

// --- State machine methods ---

// Start marks the service as explicitly started and initiates the start sequence.
func (sr *ServiceRecord) Start() { sr.startWith(nil) }

// startWith is Start, and has the run that it starts find env (nil: nothing)
// in its environment. Not one that goes on, as the stop was called off
// while its process was still there.
func (sr *ServiceRecord) startWith(env []string) {
	if sr.pinnedStopped {
		return
	}
	sr.notApplied = nil

	// Explicit start clears the 'down' marker
	if sr.markedDown {
		sr.markedDown = false
	}
	// ... and the restart counts, as systemd flushes n_restarts:
	// not for one only waiting out its restart-delay, which is still in
	// its run of restarts.
	if sr.state.Load() == StateStopped && !sr.restartPending {
		sr.resetRestartCounts()
	}
	sr.startAfterStop(true)

	if !sr.startExplicit {
		sr.requiredBy++
		sr.startExplicit = true
	}
	// An ordinary start ends a `once` (StartOnce sets it again after).
	sr.onceRun = false

	was := sr.state.Load()
	if was == StateStopped || was == StateStopping {
		sr.tellNext(env)
	}
	sr.doStart()
	switch {
	case was == StateStopping && sr.state.Load() == StateStopping:
		sr.tellNext(env) // the stop ends first
	case was == StateStopped:
		sr.nextEnv = nil // refused, if it is still there
	}
}

// StartOnce starts the service, as Start does, for one run: when it
// stops it is not restarted, whatever its restart setting (runit's
// `sv once`). The next ordinary Start restores the restart policy.
func (sr *ServiceRecord) StartOnce() {
	sr.Start()
	sr.onceRun = true
}

// Wake re-attaches a service to its active dependents without marking it as
// explicitly started. If no active dependents hold a non-ordering dependency,
// returns false (nothing to wake for). Otherwise increments requiredBy via
// the dependency acquisition and starts the service.
func (sr *ServiceRecord) Wake() bool {
	if sr.pinnedStopped {
		return false
	}
	// `manual = yes` blocks wake the same way it blocks Require:
	// auto-attaching to active dependents is exactly the kind of
	// auto-activation manual is meant to refuse.
	if sr.manualStart && !sr.startExplicit {
		return false
	}

	found := false
	for _, dept := range sr.dependents {
		if dept.IsOnlyOrdering() {
			continue
		}
		from := dept.From
		fromState := from.Record().state.Load()
		if fromState == StateStarted || fromState == StateStarting {
			found = true
			if !dept.HoldingAcq {
				dept.HoldingAcq = true
				sr.requiredBy++
			}
		}
	}

	if !found {
		return false
	}

	sr.doStart()
	return true
}

// stopNotRestart is for a stop asked of a service whose restart by request
// may be on its stop half still: the restart is off, and that stop is one for
// good, for the services part of this one too. Caller holds queueMu.
func (sr *ServiceRecord) stopNotRestart() {
	if sr.restarting && sr.desired.Load() == StateStarted && !sr.restartStop {
		sr.restartOff = true
	}
	sr.restartStop = false
}

// setStopReason is for a stop another party asks for. A start that has failed
// and is still ending keeps what it failed for: it goes by that whether
// on-failure follows. Caller holds queueMu.
func (sr *ServiceRecord) setStopReason(why StoppedReason) {
	if sr.state.Load() != StateStopping || !sr.startFailed {
		sr.stopReason = why
	}
}

// Stop removes explicit activation and optionally stops the service.
func (sr *ServiceRecord) Stop(bringDown bool) {
	if sr.startExplicit {
		sr.startExplicit = false
		sr.requiredBy--
	}

	if bringDown || sr.requiredBy == 0 {
		sr.stopNotRestart()
		sr.wantStopped()
		sr.dropDelayedNote()
	}

	if sr.IsStartPinned() {
		return
	}

	if sr.requiredBy == 0 {
		bringDown = true
		sr.propRelease = !sr.propRequire
		if sr.propRelease {
			sr.services.AddPropQueue(sr.self)
		}
	}

	if bringDown && sr.state.Load() != StateStopped {
		sr.setStopReason(ReasonNormal)
		sr.doStop(false)
	} else if bringDown {
		// Already STOPPED — but possibly only because a restart was
		// deferred to a restart-delay timer, which leaves the service
		// counted active. This is the stop that calls it off.
		sr.abandonPendingRestart()
	}
}

// Restart restarts the service. Returns true if restart was issued. Not of one
// pinned started: the pin refuses the stop, and the unpin would make up for
// it, long after, as a forced stop.
func (sr *ServiceRecord) Restart() bool {
	return sr.restartAs(ReasonNormal)
}

// restartAs is Restart for the reason why.
func (sr *ServiceRecord) restartAs(why StoppedReason) bool {
	if sr.state.Load() == StateStarted && !sr.IsStartPinned() {
		sr.stopReason = why
		sr.forceStop = true
		sr.doStop(true)
		return true
	}
	return false
}

// restartStarting is Restart for a service still starting, as asked for by a
// client: the start is interrupted, or, where it cannot be, followed by a
// restart (Started). No forced stop, as that reaches the dependents that
// wait for this start, and they are to go on waiting (stopDependents).
// Caller holds queueMu.
func (sr *ServiceRecord) restartStarting() {
	sr.restartOnceUp = sr.startGoesOn()
	if !sr.restartOnceUp {
		sr.MarkRestarting()
		sr.stopReason = ReasonNormal
		sr.doStop(true)
	}
}

// ForcedStop marks this service and all dependents for forced stop.
func (sr *ServiceRecord) ForcedStop() {
	if sr.state.Load() != StateStopped {
		sr.forceStop = true
		if sr.state.Load() == StateStarted {
			// A stop of its own, not the one that the start put off.
			sr.putOffRestart = false
		}
		if !sr.IsStartPinned() {
			sr.propStop = true
			sr.services.AddPropQueue(sr.self)
		}
	}
}

// PinStart pins the service in started state.
// SetMarkedDown sets the down-file marker.
func (sr *ServiceRecord) SetMarkedDown(v bool) { sr.markedDown = v }

// IsMarkedDown returns true if a 'down' file was found for this service.
func (sr *ServiceRecord) IsMarkedDown() bool { return sr.markedDown }

func (sr *ServiceRecord) PinStart() {
	if !sr.pinnedStarted {
		if !sr.deptPinnedStarted {
			for _, dep := range sr.dependsOn {
				if dep.IsHard() {
					toRec := dep.To.Record()
					if !toRec.deptPinnedStarted {
						toRec.propPinDpt = true
						sr.services.AddPropQueue(dep.To)
					}
				}
			}
		}
		sr.pinnedStarted = true
	}
}

// PinStop pins the service in stopped state.
func (sr *ServiceRecord) PinStop() {
	sr.pinnedStopped = true
}

// Unpin removes both start and stop pins.
func (sr *ServiceRecord) Unpin() {
	if sr.pinnedStarted {
		sr.pinnedStarted = false

		if sr.deptPinnedStarted {
			return
		}

		sr.unpinDependencies()

		// STARTING as well as STARTED (dinit acts on STARTED only): a
		// stop or release put off by the pin while the service was
		// still starting is owed just the same. Left to Started, it
		// never came for a service that does not start on its own (a
		// triggered service waiting for its trigger), and the
		// shutdown, which unpins everything, waited out its timeout.
		if st := sr.state.Load(); st == StateStarted || st == StateStarting {
			if sr.requiredBy == 0 {
				sr.propRelease = !sr.propRequire
				sr.propRequire = false
				if sr.propRelease {
					sr.services.AddPropQueue(sr.self)
				}
			}
			if sr.desired.Load() == StateStopped || sr.forceStop {
				sr.doPutOffStop()
				// Note: caller is responsible for draining queues
				// (e.g. StopAllServices calls processQueuesLocked,
				// handleUnpinService calls ProcessQueues).
			} else if !sr.services.IsShuttingDown() {
				// Not in a shutdown: StopAllServices unpins a
				// stops-last service only to pin it again, and its
				// stop comes after the rest (releaseStopsLastLocked).
				sr.followStoppingDependency()
			}
		} else {
			// Pinned while STOPPING (a `start --pin` that could not
			// interrupt the stop), it stopped with the pin up: the
			// release its activation made was put off by the pin, so
			// it is still counted active, and may hold its
			// dependencies. Settle it now.
			sr.settleUnpinnedStopped()
		}
	}
	if sr.pinnedStopped {
		sr.pinnedStopped = false
	}
}

// settleUnpinnedStopped settles a STOPPED service whose last start pin
// has just gone: a release that reached 0 while it was pinned returned
// early (Release), so it may still be counted active and hold its
// dependencies. Every door that drops a start pin must call this —
// Unpin, the dept-pin recompute in DoPropagation, failedToStart.
func (sr *ServiceRecord) settleUnpinnedStopped() {
	if sr.IsStartPinned() || sr.state.Load() != StateStopped || sr.requiredBy != 0 {
		return
	}
	if sr.restartPending {
		// Nothing wants the restart the pin kept waiting.
		sr.abandonPendingRestart()
		return
	}
	if !sr.countedActive {
		return
	}
	for _, dep := range sr.dependsOn {
		if dep.HoldingAcq {
			sr.propRelease = true
			sr.services.AddPropQueue(sr.self)
			break
		}
	}
	sr.countedActive = false
	sr.services.ServiceInactive(sr.self)
}

// unpinDependencies has the dependencies this service's start pin
// reached recompute theirs, once the pin is gone.
func (sr *ServiceRecord) unpinDependencies() {
	// A milestone counts although it may be soft by now: the pin
	// reached its target while the edge was still hard, and the
	// target must recompute it (see carriesPin).
	for _, dep := range sr.dependsOn {
		if dep.carriesPin() {
			toRec := dep.To.Record()
			if toRec.deptPinnedStarted {
				toRec.propPinDpt = true
				sr.services.AddPropQueue(dep.To)
			}
		}
	}
}

// Require increments the required_by count and triggers start if needed.
//
// `manual = yes` blocks the start trigger but still bumps requiredBy:
// the bookkeeping has to stay consistent with the caller's HoldingAcq
// flag (so a later Release() doesn't underflow). The service stays
// STOPPED; hard-depending callers see their dep unsatisfied and block
// or fail. That is the intended trade-off — `manual` declares "I am
// opt-in", and the operator owns the order via explicit
// `slinitctl start`.
func (sr *ServiceRecord) Require() {
	sr.requiredBy++
	if sr.manualStart && !sr.startExplicit {
		return
	}
	if sr.requiredBy == 1 || sr.desired.Load() == StateStopped {
		st := sr.state.Load()
		// STARTING with desired STOPPED only because its last holder
		// let it go (releasedStop; its start cannot be interrupted, so
		// it was to stop once up). This holder wants it up, so doStart
		// takes the desired state back (and its dependencies, which
		// that release may have let go); left alone, it stopped once up
		// and took this new holder down with it. Not a stop that was
		// asked for (an operator's stop, a stop from one of its own
		// dependencies), nor a forced stop or a stop pin: those stand,
		// as before. dinit's require() acts on STOPPED/STOPPING only.
		// STARTED the same way: a start pin has put off the stop, and the
		// unpin would carry it out under this holder.
		if (st != StateStarting && st != StateStarted) ||
			(sr.desired.Load() == StateStopped &&
				sr.releasedStop && !sr.forceStop && !sr.pinnedStopped) {
			sr.propStart = true
			sr.services.AddPropQueue(sr.self)
		}
	}
}

// dropDelayedNote is for a stop for good of a service that is STOPPED: only
// a restart-delay is left of its last run, and the start noted for what comes
// after it is off. A start pin may keep the restart itself pending.
func (sr *ServiceRecord) dropDelayedNote() {
	if sr.state.Load() == StateStopped {
		sr.nextEnv = nil
	}
}

// stayWhenReleased has a service with stop-when-unneeded = never go on when
// its last holder lets go: the hold becomes its explicit activation, as in
// leaveStarting, so that a stop of the service itself and the shutdown end
// it as any service started by hand. Not one that is to stop already, or
// has not begun to start; and not a release by the service's own end
// (Release without issueStop). Reports whether it took the hold.
func (sr *ServiceRecord) stayWhenReleased() bool {
	st := sr.state.Load()
	if !sr.neverUnneeded || sr.requiredBy != 1 || sr.startExplicit || sr.services.IsShuttingDown() ||
		sr.desired.Load() != StateStarted || (st != StateStarted && st != StateStarting) {
		return false
	}
	sr.startExplicit = true
	return true
}

// Release decrements the required_by count and triggers stop if appropriate.
func (sr *ServiceRecord) Release(issueStop bool) {
	if issueStop && sr.stayWhenReleased() {
		return
	}
	sr.requiredBy--
	if sr.requiredBy == 0 {
		// A start that a Require queued, and that has not run yet, was
		// for the holder that has now let go.
		sr.propStart = false
		if sr.state.Load() == StateStopping {
			if sr.desired.Load() == StateStarted && !sr.IsStartPinned() {
				sr.notifyListeners(EventStartCancelled)
			}
		}
		if sr.desired.Load() == StateStarted {
			sr.releasedStop = true
		}
		sr.desired.Store(StateStopped)
		sr.dropDelayedNote()

		if sr.IsStartPinned() {
			return
		}

		sr.propRelease = !sr.propRequire
		sr.propRequire = false
		if sr.propRelease {
			sr.services.AddPropQueue(sr.self)
		}

		if sr.state.Load() != StateStopped && sr.state.Load() != StateStopping && issueStop {
			sr.stopReason = ReasonNormal
			sr.doStop(false)
		} else if sr.state.Load() == StateStopped {
			// Nothing requires this service any more. If it was only
			// STOPPED because a restart-delay timer was going to bring
			// it back, that restart is now pointless — call it off, so
			// the active-service count it is still holding comes down.
			if sr.restartPending {
				sr.abandonPendingRestart()
			} else if sr.countedActive {
				// Stopped while still required: a start-pinned
				// dependent STARTING but waiting for another
				// dependency counts as stopped, and holds this one
				// until its own stop releases it, here. Stopped kept
				// the service counted for that holder.
				sr.countedActive = false
				sr.services.ServiceInactive(sr.self)
			}
		}
	}
}

// settleInactive runs the tail of a stop for a service that is not
// going to restart: it gives up the explicit activation (or, if it was
// held only by dependents, the active-service count directly). State is
// already STOPPED by the time this runs.
//
// Factored out of Stopped() because the restart-delay path reaches the
// same place later and by a different door — see abandonPendingRestart.
func (sr *ServiceRecord) settleInactive() {
	sr.monitorEnv.Store(nil)
	sr.nextEnv = nil
	sr.self.BecomingInactive()

	if sr.startExplicit {
		sr.startExplicit = false
		sr.Release(false)
	} else if sr.requiredBy == 0 {
		// Nothing requires it, so it must not hold its dependencies
		// either. It could: a start pin puts off the release that the
		// count reaching 0 propagates, and Unpin used to make up for
		// it only on a STARTED service, so one unpinned while STARTING
		// (the shutdown unpins everything) stopped once started and
		// kept its dependencies up for good.
		for _, dep := range sr.dependsOn {
			if dep.HoldingAcq {
				sr.propRelease = true
				sr.services.AddPropQueue(sr.self)
				break
			}
		}
		if sr.countedActive {
			sr.countedActive = false
			sr.services.ServiceInactive(sr.self)
		}
	}
}

// abandonPendingRestart calls off a restart that Stopped() deferred to a
// restart-delay timer, and settles the service into the inactive state
// Stopped() would have reached had it known the restart was not coming.
// It is a no-op for a service with no such timer armed, which is every
// service most of the time.
//
// Why every stop door has to call this: a service parked on a
// restart-delay timer sits in STOPPED while still counted active,
// because to the state machine it is mid-restart. Stop(), Release() and
// doStop() are all guarded by `state != STOPPED`, so each of them finds
// nothing to do and returns — leaving the timer armed and the count up.
// The timer then declines to restart (desired is STOPPED now) and the
// count never comes back down. CountActiveServices never reaches zero
// again, so at shutdown the event loop waits out the entire emergency
// timeout and cannot name a blocker, because every record really is
// STOPPED. A single `slinitctl restart` of a type=process service was
// enough to arm it.
func (sr *ServiceRecord) abandonPendingRestart() {
	if !sr.restartPending {
		return
	}
	sr.restartPending = false
	sr.restartsOver = true
	sr.cancelRestartTimer()
	sr.wantStopped()
	// The restart that was to restart the services part of this one is
	// off, and this is the stop instead: it reaches them as any stop
	// asked of this service does (part-of).
	sr.partOfRestartOnStart = false
	sr.inPartOfWave = false
	sr.services.propagatePartOfStop(sr.self)
	// Nor was this stop the middle of a restart, for what is kept over one.
	sr.endRunStores(false)
	// Whoever waits for the start hears that it will not come.
	sr.notifyListeners(EventStartCancelled)
	// Drop the explicit activation the way Stop() does. settleInactive
	// otherwise hands off to Release(), which has nothing left to do on
	// a service that is already STOPPED and so would not release the
	// active count either.
	if sr.startExplicit {
		sr.startExplicit = false
		sr.requiredBy--
	}
	// Dependents that started while this service was stopping hold it
	// too. Break the soft links, as Stopped() does for a service that is
	// not restarting.
	for _, dept := range sr.dependents {
		if !dept.IsHard() {
			if dept.WaitingOn {
				dept.WaitingOn = false
				dept.From.Record().dependencyStarted()
			}
			if dept.HoldingAcq {
				dept.HoldingAcq = false
				sr.Release(false)
			}
		}
	}
	if sr.requiredBy > 0 {
		// A hard dependent still holds it: it stays counted active,
		// still marked so, and the release that frees it settles it.
		// Settled now, that release would find a STOPPED service with
		// nothing pending, and the count would never come down.
		sr.restartPending = true
		// Tell that dependent, as doStop would (dinit stops the
		// hard dependents here): left waiting for a restart that
		// will not come, it stayed STARTING for good and never let
		// go.
		sr.stopDependents(false, false)
		return
	}
	sr.settleInactive()
}

// ReleaseDependencies releases all held dependency acquisitions.
func (sr *ServiceRecord) ReleaseDependencies() {
	for _, dep := range sr.dependsOn {
		if dep.HoldingAcq {
			dep.HoldingAcq = false
			if !sr.leaveStarting(dep) {
				dep.To.Record().Release(true)
			}
		}
	}
}

// leaveStarting lets the start of a service this one wants: go on when
// this one's own has failed or was stopped (startEnded). The wanted
// service has not run yet: it may be ordered after this one (before:),
// and released now, it never would. In systemd its start is a job of its
// own, which neither the failure nor a stop of the unit that wants it
// cancels. This service's hold on it becomes its explicit activation, so
// a stop of it ends it as any service started by hand. Nothing to do for
// one that something else holds too. Reports whether it took the hold.
func (sr *ServiceRecord) leaveStarting(dep *ServiceDep) bool {
	to := dep.To.Record()
	if !sr.startEnded || dep.DepType != DepSoft || sr.services.IsShuttingDown() ||
		to.requiredBy != 1 || to.startExplicit || to.desired.Load() != StateStarted ||
		to.state.Load() != StateStarting || !to.waitingForDeps {
		return false
	}
	to.startExplicit = true
	sr.services.logger.Info("Service '%s': starting without '%s', which wants it and did not start",
		to.serviceName, sr.serviceName)
	return true
}

// DoPropagation processes pending propagation flags.
func (sr *ServiceRecord) DoPropagation() {
	if sr.propRequire {
		for _, dep := range sr.dependsOn {
			// A dependency already held is already counted. doStart's
			// re-attach can take the hold first: when this service is
			// STARTING and the dependency starts before this propagation
			// runs, the dependency attaches its soft dependents itself.
			// Requiring it again counted one dependent twice, and the
			// extra count was never released, so at shutdown the
			// dependency — and everything under it — never stopped
			// (boot waits-for gdm and polkitd, gdm waits-for polkitd).
			// dinit avoids the window by running its propagation queue
			// LIFO; this queue is FIFO, so the check has to be here.
			if !dep.IsOnlyOrdering() && !dep.HoldingAcq {
				dep.To.Record().Require()
				dep.HoldingAcq = true
			} else if dep.HoldingAcq && dep.IsHard() {
				sr.rewantHeld(dep)
			}
		}
		sr.propRequire = false
	}

	if sr.propRelease {
		sr.ReleaseDependencies()
		sr.propRelease = false
	}

	if sr.propFailure {
		sr.propFailure = false
		depFailed := !sr.startLoops
		sr.startLoops = false
		sr.stopReason = ReasonDepFailed
		if !depFailed {
			sr.stopReason = ReasonFailed
		}
		sr.failStart(depFailed)
	}

	if sr.propStart {
		sr.propStart = false
		sr.doStart()
	}

	if sr.propStop {
		sr.propStop, sr.conflictStop = false, false
		sr.doStop(sr.inUserRestart)
	}

	if sr.propPinDpt {
		sr.propPinDpt = false
		deptPin := false
		for _, dept := range sr.dependents {
			if dept.IsHard() && dept.From.Record().IsStartPinned() {
				deptPin = true
				break
			}
		}
		if deptPin != sr.deptPinnedStarted {
			sr.deptPinnedStarted = deptPin
			for _, dep := range sr.dependsOn {
				if dep.carriesPin() {
					toRec := dep.To.Record()
					if toRec.deptPinnedStarted != deptPin {
						toRec.propPinDpt = true
						sr.services.AddPropQueue(dep.To)
					}
				}
			}

			if !sr.deptPinnedStarted && !sr.pinnedStarted {
				// STARTING too, as in Unpin.
				if st := sr.state.Load(); (sr.desired.Load() == StateStopped || sr.forceStop) &&
					(st == StateStarted || st == StateStarting) {
					sr.doPutOffStop()
				} else if !sr.followStoppingDependency() {
					sr.settleUnpinnedStopped()
				}
			}
		}
	}
}

// failStart fails a start that has not completed, whatever there is of it by
// now. The caller has set the reason. Caller holds queueMu.
func (sr *ServiceRecord) failStart(depFailed bool) {
	if sr.state.Load() == StateStopping {
		// A stop came between the failure and this, such as that of
		// the one dependent, which failed too: it ends what runs.
		sr.failedToStart(depFailed, false)
	} else if underWay := sr.startUnderWay(); underWay || sr.runUp {
		// It was launched before its dependency went down, to fail
		// when it came back; or this start took back a stop, and the
		// service is up still. It is stopped as any other. Declared
		// STOPPED here, what runs of it ran on with nothing
		// supervising it, past a shutdown too, and the next start
		// launched another beside it. The new run it may have been is
		// not asked for any more (wantNewRun).
		sr.runAnew = false
		ended := !underWay || sr.endLaunch()
		sr.failedToStart(depFailed, false)
		if ended {
			sr.undoRun()
		}
	} else {
		sr.state.Store(StateStopped)
		sr.failedToStart(depFailed, true)
	}
}

// startUnderWay reports whether BringUp has been called for the start and has
// not finished: something of the service may run. Caller holds queueMu.
func (sr *ServiceRecord) startUnderWay() bool {
	return sr.state.Load() == StateStarting && !sr.waitingForDeps &&
		!sr.waitingForConsole && !sr.waitingForStartSlot
}

// endLaunch ends what a start under way has launched, as a stop does. False
// means that its end is still to come, and ends the stop then. A start that a
// stop cannot interrupt is left to finish, to be undone after that
// (letStartEnd). Caller holds queueMu.
func (sr *ServiceRecord) endLaunch() bool {
	if sr.self.CanInterruptStart() {
		return sr.self.InterruptStart()
	}
	if l, ok := sr.self.(interface{ letStartEnd() bool }); ok {
		return !l.letStartEnd()
	}
	return true
}

// ExecuteTransition performs a state transition based on the current and desired states.
//
// The `!sr.waitingForDeps ||` short-circuit is the ported half of
// dinit's d24e6f9 (2026-09-07). Once the flag is cleared (in
// allDepsStarted / stopDependents), a re-entry of the transition
// no longer has to walk every dep to reach the same conclusion;
// the flag itself is authoritative. Paired with the `waitingForDeps
// = false` promotion in allDepsStarted (below) — together they make
// the flag reliable for outside observers (see startCheckDependencies's
// ordering-only-dependent check).
func (sr *ServiceRecord) ExecuteTransition() {
	if sr.state.Load() == StateStarting {
		if !sr.waitingForDeps || sr.checkDepsStarted() {
			sr.waitingForDeps = false
			sr.allDepsStarted()
		}
	} else if sr.state.Load() == StateStopping {
		if !sr.waitingForDeps || sr.stopCheckDependents() {
			sr.waitingForDeps = false
			sr.thawForStop()
			sr.self.BringDown()
		}
	}
}

// --- Internal state machine helpers ---

func (sr *ServiceRecord) notifyListeners(event ServiceEvent) {
	// Journal emit runs unconditionally — a service with zero
	// registered listeners (typical between control-connection
	// disconnects) still produces state-transition events in the
	// journal so slinit-journalctl can reconstruct the boot timeline
	// later. The Emit call is a no-op if journal.SetGlobal was never
	// called (e.g. during unit tests), so this is safe pre-Init.
	sr.emitJournalStateEvent(event)

	sr.listenerMu.Lock()
	n := len(sr.listeners)
	if n == 0 {
		sr.listenerMu.Unlock()
		return
	}
	// Fast path: single listener (most common case — one control connection)
	if n == 1 {
		l := sr.listeners[0]
		sr.listenerMu.Unlock()
		l.ServiceEvent(sr.self, event)
		return
	}
	snapshot := make([]ServiceListener, n)
	copy(snapshot, sr.listeners)
	sr.listenerMu.Unlock()
	for _, l := range snapshot {
		l.ServiceEvent(sr.self, event)
	}
}

func (sr *ServiceRecord) doStart() {
	wasActive := sr.state.Load() != StateStopped
	wasDesired := sr.desired.Load()

	if !sr.pinnedStopped {
		sr.startAfterStop(false)
	}
	sr.desired.Store(StateStarted)
	sr.releasedStop = false
	sr.startEnded = false

	if sr.pinnedStopped {
		if !wasActive {
			sr.refuseStart(false)
		} else if sr.state.Load() == StateStopping && wasDesired == StateStopped {
			// The pin may be gone once the stop has ended: the run
			// that comes then is another one, as below.
			sr.tellNext(nil)
			sr.startAnew = true
		}
		return
	}

	// 'down' marker prevents auto-start (e.g., as dependency)
	// Explicit Start() clears markedDown before calling doStart()
	if sr.markedDown {
		sr.wantStopped()
		return
	}

	// Re-attach soft dependents when starting again
	if !wasActive {
		for _, dept := range sr.dependents {
			// Not an ordering edge: it holds nothing. Counted as a
			// holder, a service ordered after this one (before:) kept
			// it up once everything that wanted it had let go.
			if !dept.IsHard() && !dept.IsOnlyOrdering() {
				deptState := dept.From.Record().state.Load()
				if !dept.HoldingAcq &&
					(deptState == StateStarted || deptState == StateStarting) {
					dept.HoldingAcq = true
					sr.requiredBy++
				}
			}
		}
	}

	if wasActive {
		if sr.state.Load() != StateStopping {
			// STARTING with a stop put off until the start completes
			// (CanInterruptStart said no): the release that stop made
			// may already have let go of the dependencies. Take them
			// back, as a start from STOPPED does; left alone, the start
			// completed holding nothing, and a hard dependency waiting
			// for this dependent to stop stayed STOPPING for good.
			if sr.state.Load() == StateStarting && wasDesired == StateStopped {
				sr.propRequire = !sr.propRelease
				sr.propRelease = false
				if sr.propRequire {
					sr.services.AddPropQueue(sr.self)
				}
				// A forced stop is not taken back, as in STOPPING
				// (CanInterruptStop): the start asks for another run
				// once this one has stopped. It was lost, unless the
				// restart setting made up for it.
				if sr.forceStop && sr.startGoesOn() {
					sr.forceStop = false
					sr.restartOnceUp = true
				}
			}
			sr.startBeforeStop(wasDesired)
			return
		}
		runs := sr.runGoesOn()
		interrupt := sr.CanInterruptStop()
		if wasDesired == StateStopped && (sr.startFailed ||
			!(interrupt && runs) && (!sr.restarting || sr.restartOff)) {
			sr.requireAnew()
		}
		if !interrupt {
			if wasDesired == StateStopped {
				// Not a restart of this run: a dependent asks for
				// another, which is not told of what started this one.
				sr.tellNext(nil)
			}
			return
		}
		if runs {
			sr.nextEnv = nil // this run goes on
		} else if sr.nextEnv == nil {
			// Nothing of it does: the start runs its command again, for
			// who asks now.
			sr.tellNext(nil)
		}
		sr.notifyListeners(EventStopCancelled)
	} else {
		if sr.restartPending {
			// STOPPED, but only because a restart-delay timer is
			// holding the restart that belongs to this same activation.
			// The service is already counted active, so take over the
			// restart rather than counting it twice: disarm the timer
			// and fall through to initiateStart below.
			sr.cancelRestartTimer()
			if wasDesired == StateStopped && sr.nextEnv == nil {
				// A stop for good came meanwhile, which a start pin
				// put off: a dependent asks for another run, which
				// is not told of what started that one.
				sr.tellNext(nil)
			}
		} else if !sr.countedActive {
			sr.countedActive = true
			sr.services.ServiceActive(sr.self)
		}
		sr.propRequire = !sr.propRelease
		sr.propRelease = false
		if sr.propRequire {
			sr.services.AddPropQueue(sr.self)
		}
	}

	sr.autoStart = false // somebody asked for this one
	sr.initiateStart()
}

// requireAnew is for a start of a service on its way down that is no restart
// of its run: like a start from STOPPED it needs its dependencies, which the
// stop has let go of. After a start that failed they are required at once, as
// they would be had it left nothing to end. After a stop only a milestone is:
// startCheckDependencies requires the regular ones when the start is made, and
// the soft ones stay as they are. Caller holds queueMu.
func (sr *ServiceRecord) requireAnew() {
	sr.startAnew = true
	if sr.propRelease {
		if !sr.startFailed {
			return // startCheckDependencies does it, after the release
		}
		sr.propRelease = false
	}
	for _, dep := range sr.dependsOn {
		if !dep.HoldingAcq && (dep.DepType == DepMilestone || sr.startFailed && !dep.IsOnlyOrdering()) {
			dep.To.Record().Require()
			dep.HoldingAcq = true
		}
	}
}

// startBeforeStop is for a start of a service that is up and which a start of
// one it conflicts with has just stopped, before that stop has begun. This
// start is the later of the two and takes the stop back, as it does one that
// waits for the dependents. The stop went on, as if for a restart of its own:
// it told no dependent, and waited for them for good.
//
// Where the stop came from part-of or propagates-stop, or from a dependency,
// the start (a chain-to or on-success of the service that stopped, to the
// same one) asks for a restart, as it does of a service that nothing else
// holds, whose stop has begun by then. The stop is told so, as part-of's
// restart is: it restarts the dependents, and what holds this service by a
// soft dependency goes on holding it. Caller holds queueMu.
func (sr *ServiceRecord) startBeforeStop(wasDesired ServiceState) {
	if sr.propStop && !sr.conflictStop && wasDesired == StateStopped &&
		!sr.forceStop && !sr.inUserRestart && !sr.IsStartPinned() {
		sr.stopReason = ReasonDepRestart
		sr.inUserRestart = true
		return
	}
	if !sr.conflictStop || sr.state.Load() != StateStarted || sr.forceStop || sr.inUserRestart {
		return
	}
	sr.propStop, sr.conflictStop, sr.propRelease = false, false, false
	sr.services.stopConflicting(sr.self)
	sr.followStoppingDependency()
}

func (sr *ServiceRecord) initiateStart() {
	sr.newStart()
	sr.gaveUp = false
	sr.takeNextEnv()
	loops := sr.startsTooOften()
	// A start is underway, so the service is no longer parked on a
	// restart-delay timer — whether this start IS that restart or took
	// it over. Before the conflicting services are stopped: that can stop
	// a dependency too (part-of), which would call off a restart it finds
	// pending, and the start that went on all the same was then unwanted
	// and STARTING for good.
	sr.restartPending = false
	if !loops {
		sr.services.stopConflicting(sr.self)
	}
	wave := sr.inPartOfWave
	sr.inPartOfWave = false
	// One refused has ended the restart: the next start is another.
	members := sr.partOfRestartOnStart && !loops
	sr.partOfRestartOnStart = false
	if members {
		sr.services.propagatePartOfRestart(sr.self, wave)
	}
	// The state leaves STOPPED just below, which is also what makes a
	// restart-delay timer that still fires bow out harmlessly.
	sr.releasedStop = false
	sr.startEnded = false
	sr.stopRestartAsked = false
	sr.stopUnexpected = false
	sr.restartOnceUp = false
	sr.putOffRestart = false
	sr.startFailed = false
	sr.startError = nil
	sr.failedBySlinit = false
	sr.failedBySlinitResult = ""
	sr.startGen.Add(1)
	// Clear the per-session Started()-emitted flag so the next
	// successful start emits its own boot-console line.
	sr.startedEmitted = false
	sr.startSkipped = false
	sr.startSkipReason = ""
	sr.startRequestTime = time.Now()
	// Mint a fresh invocation ID so every event this cycle emits
	// carries the same SLINIT_INVOCATION_ID. Matches systemd's
	// per-start UUID and gives `slinit-journalctl --list-invocations
	// -u UNIT` a stable dedupe key.
	sr.invocationID = newInvocationID()
	sr.state.Store(StateStarting)
	sr.waitingForDeps = true

	// Arm the whole-job timer (JobTimeoutSec=): dep-wait + start-timeout
	// combined. Disarmed when the service reaches STARTED / STOPPED so
	// it never fires against a healthy service.
	sr.jobTimeoutActed = false
	sr.broughtUp = false
	sr.armJobTimeoutTimer()

	if loops {
		sr.startLoops = true
		sr.propFailure = true
		sr.services.AddPropQueue(sr.self)
		return
	}
	if sr.startCheckDependencies() {
		sr.services.AddTransitionQueue(sr.self)
	}
}

func (sr *ServiceRecord) startCheckDependencies() bool {
	allStarted := true
	sr.depsStartedFrom = 0

	for _, dep := range sr.dependsOn {
		to := dep.To
		if dep.IsOnlyOrdering() && to.Record().state.Load() != StateStarting {
			continue
		}
		// Nothing brings a milestone back in a shutdown, which has stopped it.
		if sr.startAnew && dep.DepType == DepMilestone && sr.services.IsShuttingDown() {
			dep.WaitingOn = false
			continue
		}
		// A soft link this service does not hold, and is not about to
		// take (a fresh start's require is still queued), was broken
		// when the dependency stopped: the dependency is not coming
		// back for us, so waiting on it would never end. That is a
		// restart of the same activation (auto-restart, restart-delay,
		// a cancelled stop); a new start requires the dependency again.
		// An ordering edge is never held, and not a link to break: it is
		// waited on while its target is STARTING (above), restart or not.
		if !dep.IsHard() && !dep.IsOnlyOrdering() && !dep.HoldingAcq && !sr.propRequire &&
			!(sr.startAnew && dep.DepType == DepMilestone) {
			// Nor may a wait left from an earlier start, stopped while
			// it waited, hold this one: nothing would clear it. One on
			// a dependency still STARTING is cleared by its Started.
			if to.Record().state.Load() != StateStarting {
				dep.WaitingOn = false
			}
			continue
		}
		if to.Record().state.Load() != StateStarted && dep.Waits() {
			dep.WaitingOn = true
			allStarted = false
		}
		if dep.IsHard() && dep.HoldingAcq && !sr.propRequire {
			sr.rewantHeld(dep)
		}
		// A dependency STOPPING and waiting for its dependents may have
		// been waiting for this one: STARTING and waiting for its
		// dependencies now, this service counts as stopped to it
		// (IsFundamentallyStopped), but only a dependentStopped would
		// have told it so, and a stop taken back by a start (doStart)
		// never calls Stopped. Let it look again; left alone, a
		// dependency that cannot take its own stop back (the stop half
		// of a restart) waited for good, and this start with it.
		if dr := to.Record(); dr.state.Load() == StateStopping && dr.waitingForDeps {
			sr.services.AddTransitionQueue(to)
		}
		// A hard dependency this start neither holds nor is about to
		// require (propRequire) would be waited on with nothing to start
		// it, for good. Two ways to get there: a restart coming back
		// from its restart delay after the dependency gave up and let go
		// of it (cancelDependentsStart), and a start that lands on this
		// service while it is STOPPING after its release already ran
		// (slinitctl --no-wait restart: doStart's STOPPING branch takes
		// no hold). A dependency that gave up for good (its start
		// failed, its restart limit is used up, an operator pinned it
		// stopped or marked it down) fails this start, as the
		// dependents already STARTING are failed then; one that was only
		// let go of is required again.
		// A milestone not reached yet is as hard as a regular
		// dependency (IsHard) and is waited on above just the same.
		if (dep.DepType == DepRegular || dep.DepType == DepPreparedBy ||
			(dep.DepType == DepMilestone && dep.WaitingOn)) &&
			!dep.HoldingAcq && !sr.propRequire {
			dr := to.Record()
			if dr.state.Load() == StateStopped && dr.desired.Load() == StateStopped &&
				(dr.startFailed || dr.pinnedStopped || dr.markedDown || sr.inAutoRestart && dr.gaveUp) {
				sr.services.logger.Error("Service '%s': its dependency '%s' has failed or is held down, not starting",
					sr.serviceName, dr.serviceName)
				sr.propFailure = true
				sr.services.AddPropQueue(sr.self)
			} else {
				dr.Require()
				dep.HoldingAcq = true
			}
		}
	}

	for _, dept := range sr.dependents {
		if !dept.WaitingOn && dept.IsOnlyOrdering() {
			// Only force the dependent to wait if it is still
			// waiting for dependencies — a service that has
			// already reached its Starting-with-deps-resolved
			// phase should not get a stale WaitingOn flag stuck
			// against a dependency that just finished starting.
			// Port of dinit's 5fe1081 (2026-09-07): "Only apply
			// ordering constraints when pre service is waiting
			// for deps". No known misbehaviour without this;
			// consistency alignment with upstream.
			from := dept.From.Record()
			if from.state.Load() == StateStarting && from.waitingForDeps {
				dept.WaitingOn = true
				from.depsStartedFrom = 0
			}
		}
	}

	sr.startAnew = false
	return allStarted
}

// rewantHeld asks again for a hard dependency this start holds but that
// has been told to stop for good since the hold was taken (desired
// STOPPED, STOPPING or STOPPED): its dependents were told to stop with
// it, and this one is starting all the same — a start taken back
// (doStart's STARTING branch), a restart of the same activation. The
// hold is counted already, so nothing requires it again (Require is
// for a hold not taken yet), and left alone it stayed down while this
// start waited for it for good. It is started as a fresh Require would
// start it, without a second count, and left alone where Require leaves
// it (`manual = yes`, not started explicitly). One that gave up (its
// start failed, pinned stopped, marked down) fails this start, as
// startCheckDependencies does for a dependency not held on a restart;
// a fresh start retries a failed dependency instead, and waits for a
// marked-down one.
func (sr *ServiceRecord) rewantHeld(dep *ServiceDep) {
	dr := dep.To.Record()
	st := dr.state.Load()
	if dr.desired.Load() != StateStopped || (st != StateStopped && st != StateStopping) {
		return
	}
	if dr.manualStart && !dr.startExplicit {
		return
	}
	if st == StateStopped && (dr.startFailed || dr.pinnedStopped || dr.markedDown) {
		sr.services.logger.Error("Service '%s': its dependency '%s' has failed or is held down, not starting",
			sr.serviceName, dr.serviceName)
		sr.propFailure = true
		sr.services.AddPropQueue(sr.self)
		return
	}
	dr.propStart = true
	sr.services.AddPropQueue(dep.To)
}

// checkDepsStarted reports whether no dependency is still waited on.
// It resumes where the last call stopped (depsStartedFrom): rescanning
// from the first edge made a start waiting on N dependencies that come
// up in order cost O(N^2).
func (sr *ServiceRecord) checkDepsStarted() bool {
	for ; sr.depsStartedFrom < len(sr.dependsOn); sr.depsStartedFrom++ {
		if sr.dependsOn[sr.depsStartedFrom].WaitingOn {
			return false
		}
	}
	return true
}

func (sr *ServiceRecord) allDepsStarted() {
	// Clear waitingForDeps BEFORE the console-queue branch (was after,
	// pre-d24e6f9). Reason: once we reach this point, deps are fully
	// resolved regardless of whether we're about to bring up or queue
	// for the console. Keeping the flag true across the queueForConsole
	// branch made outside observers (e.g. startCheckDependencies scanning
	// for ordering-only dependents) misclassify us as still waiting on
	// deps, planting stale WaitingOn flags on our ordering dependents.
	// Paired with the ExecuteTransition short-circuit above.
	sr.waitingForDeps = false

	if sr.Flags.StartsOnConsole && !sr.haveConsole {
		sr.queueForConsole()
		return
	}

	// Check start limiter (skip during shutdown — don't queue services)
	if limiter := sr.services.GetStartLimiter(); limiter != nil && !sr.services.IsShuttingDown() {
		ok, waitCh := limiter.Acquire(sr.self)
		if !ok {
			sr.waitingForStartSlot = true
			sr.startSlotCh = waitCh
			// Wait for slot in a goroutine to avoid blocking the queue
			crashguard.Go("service.allDepsStarted", func() {
				<-waitCh
				sr.services.queueMu.Lock()
				defer sr.services.queueMu.Unlock()
				// A stop (or a failure) withdrew this wait while we
				// slept, and dropStartSlot settled the slot: the
				// service is no longer the one that asked for it.
				if !sr.waitingForStartSlot || sr.startSlotCh != waitCh {
					return
				}
				sr.waitingForStartSlot = false
				sr.startSlotCh = nil
				if sr.state.Load() != StateStarting {
					// The start ended some other way while queued: the
					// slot just granted is not needed, so give it back
					// rather than hold it until the slow threshold.
					sr.services.GetStartLimiter().Release(sr.self)
					return
				}
				sr.callBringUp()
				sr.services.processQueuesLocked()
			})
			return
		}
	}

	sr.callBringUp()
}

// callBringUp is the shared entry that gates every service-type
// BringUp behind the OnConfirmSpawn hook (systemd.confirm_spawn
// parity). Placed here rather than in each ProcessService /
// TriggeredService / InternalService / BGProcessService /
// ScriptedService.BringUp so a single gate covers all five types —
// otherwise operators booting with slinit.confirm-spawn would see
// process services prompt but internal / scripted / triggered ones
// slip through unasked (which was the initial cut's behaviour and
// made the feature much less useful than intended).
//
// Skip semantics: OnConfirmSpawn returning false transitions the
// record to Stopping + failedToStart, so dependents cascade — the
// point of a debugging tool is that "skipped" reveals dependency
// structure, not that the skipped svc gets silently pretended-up.
func (sr *ServiceRecord) callBringUp() {
	// Crash-shell freeze: pkg/shutdown.spawnCrashShell flips this on
	// via SetCrashPause before it SIGHUPs the current /dev/console
	// owner, so a restart=yes tty svc does not spawn a competing shell
	// while sulogin is holding the tty. No state transition, no
	// failedToStart — the service just sits in whatever state it was
	// in; the process is about to syscall.Reboot anyway.
	if sr.services.IsCrashPaused() {
		return
	}
	if sr.services.OnConfirmSpawn != nil && !sr.runGoesOn() && !sr.services.OnConfirmSpawn(sr.serviceName) {
		sr.services.logger.Info("Service '%s': skipped by confirm-spawn", sr.serviceName)
		sr.state.Store(StateStopping)
		if sr.runUp {
			sr.newRunEnds(sr.refuseStart)
			return
		}
		sr.refuseStart(true)
		return
	}
	sr.broughtUp = true
	sr.armJobRunningTimeout()
	if !sr.self.BringUp() {
		sr.bringUpFailed()
	}
}

// bringUpFailed ends a start whose BringUp failed. Caller holds queueMu.
func (sr *ServiceRecord) bringUpFailed() {
	sr.state.Store(StateStopping)
	failed := func(immediateStop bool) { sr.failedToStart(false, immediateStop) }
	if sr.runUp && sr.runAnew {
		sr.newRunEnds(failed)
		return
	}
	failed(true)
}

// newRunEnds ends, with fail, a start that took back a stop, where its
// command has not run: the run before is up still, and that stop goes on,
// with its stop-command and after the dependents (as for propFailure in
// DoPropagation). The new run a timer or a watched path asked for
// (wantNewRun) is over, so a start that takes the stop back now keeps the
// one there is. Caller holds queueMu.
func (sr *ServiceRecord) newRunEnds(fail func(immediateStop bool)) {
	sr.runAnew = false
	fail(false)
	sr.undoRun()
}

// undoRun goes on with the stop of a service that is up and STOPPING, once
// its dependents are down. One that is up, its start having gone on while
// this service was down and up again, has not failed with it: it is told.
// Caller holds queueMu.
func (sr *ServiceRecord) undoRun() {
	sr.waitingForDeps = !sr.stopCheckDependents()
	for _, dept := range sr.dependents {
		if dept.IsHard() && dept.From.State() == StateStarted {
			dept.From.Record().followStoppingDependency()
		}
	}
	sr.services.AddTransitionQueue(sr.self)
}

// runGoesOn reports whether this start took back a stop and BringUp only
// keeps the run there is. Nothing is spawned then, so there is nothing to
// confirm; a "no" declared the service STOPPED with its process running.
// Caller holds queueMu.
func (sr *ServiceRecord) runGoesOn() bool {
	if ps, ok := sr.self.(*ProcessService); ok && ps.drain != nil {
		return true // exit-type = cgroup, its main process gone
	}
	return sr.hasExited() || sr.self.PID() > 0 || sr.upWithoutProcess()
}

// upWithoutProcess reports whether the service is up by having started,
// with no process to tell by: a scripted, internal or triggered one that
// came up and has not stopped since. Caller holds queueMu.
func (sr *ServiceRecord) upWithoutProcess() bool {
	switch sr.recordType {
	case TypeScripted, TypeInternal, TypeTriggered:
		return sr.runUp && !sr.runAnew
	}
	return false
}

// keepRun is BringUp for a service that is up already: this start took
// back a stop which still waited for the dependents and had not touched
// the service (doStart). The run goes on; a scripted service's
// start-command is not run a second time with no stop-command between
// (dinit 5433c9e). A process service does the same by its pid. Reports
// whether there was one. Caller holds queueMu.
func (sr *ServiceRecord) keepRun() bool {
	if !sr.upWithoutProcess() {
		return false
	}
	sr.services.logger.Info("Service '%s': stop cancelled, it is still up", sr.serviceName)
	sr.Started()
	return true
}

// wantNewRun is for a timer or a watched path that finds the service
// STOPPING: it asks for a run of the job, so a start that takes the stop
// back runs a scripted service's command again and does not keep the run
// before. That one is still there to undo should the start not get that
// far. A service that remains after its process has a run to end first: its
// stop goes on, and the start follows (CanInterruptStop). Caller holds
// queueMu.
func (sr *ServiceRecord) wantNewRun() {
	if (sr.recordType == TypeScripted || sr.hasExited()) && sr.state.Load() == StateStopping {
		sr.runAnew = true
	}
}

// Started is called when the service has successfully started.
func (sr *ServiceRecord) Started() {
	// Before the return below: a smooth recovery of a bgprocess, and the
	// next process of an on-demand service, come here with the service up.
	now := time.Now()
	sr.runIsUp(now)
	sr.autoStart = false
	// Idempotent: multiple Started() calls per session (races between
	// ready-notification / ready-check / immediate-fallback paths, or
	// a re-entrant auto-restart flow) collapse to one observable
	// event. Prevents the duplicate "[ OK ] name" boot-console line
	// operators observed on ceres v1.10.46. Cleared in initiateStart()
	// for the next session.
	if sr.startedEmitted {
		return
	}
	sr.startedEmitted = true
	// A condition can skip a new run (wantNewRun) with the one before up.
	sr.runUp = !sr.startSkipped || sr.runUp && sr.runAnew
	sr.runAnew = false

	if len(sr.upholds) > 0 {
		sr.services.upholdOnStarted(sr.self)
	}

	// The run of each PREPARED_BY dependency this start came up with:
	// see the restart of them in Stopped.
	for _, dep := range sr.dependsOn {
		if dep.DepType == DepPreparedBy {
			dep.toStartGen = dep.To.Record().startGen.Load()
		}
	}

	// Job completed in time — disarm the whole-job timer so a late
	// AfterFunc firing can't fail an already-STARTED service.
	sr.cancelJobTimeoutTimer()

	// Release start limiter slot
	if limiter := sr.services.GetStartLimiter(); limiter != nil {
		limiter.Release(sr.self)
	}

	if sr.haveConsole && !sr.Flags.RunsOnConsole {
		sr.releaseConsole()
	}

	sr.startedTime = now

	// Auto-detect boot service reaching STARTED
	if sr.services.bootServiceName != "" && sr.serviceName == sr.services.bootServiceName && sr.services.bootReadyTime.IsZero() {
		sr.services.bootReadyTime = time.Now()
		sr.services.bootOver()
		// The boot is over: startup-* cgroup values give way to the
		// steady ones, as systemd's do when it leaves MANAGER_STARTING.
		sr.services.retuneStartupCgroups(false, sr.services.ListServices())
		if cb := sr.services.OnBootReady; cb != nil {
			// Off the lock: see the OnBootReady field.
			crashguard.Go("service.Started/cb", cb)
		}
	}

	// Signal filesystem/logging readiness
	if sr.Flags.RWReady && !sr.services.RWReady() {
		sr.services.SetRWReady()
		sr.services.logger.Info("Filesystem is now read-write (service '%s')", sr.serviceName)
		if f := sr.services.OnRWReady; f != nil {
			// The utmp/wtmp boot record: queued with the other utmp
			// writes, off queueMu (utmpqueue.go).
			sr.services.utmpQ.push(f)
		}
	}
	if sr.Flags.LogReady && !sr.services.LogReady() {
		sr.services.SetLogReady()
		sr.services.logger.Info("Logging system is now ready (service '%s')", sr.serviceName)
	}

	if sr.Flags.NoBootMarker {
		// Suppress the "[ OK ] name" boot-console line — used for
		// milestone-style services (`boot` etc.) whose completion
		// is implied by the tree underneath. Main log still records
		// the transition.
		sr.runLogger().Info("Service '%s' started (marker suppressed)", sr.serviceName)
	} else {
		sr.runLogger().ServiceStarted(sr.serviceName)
	}
	sr.state.Store(StateStarted)
	sr.notifyListeners(EventStarted)

	// Arm the runtime-max-sec cap (if any) now that we're STARTED.
	// Skipped path leaves runtimeMaxTimer nil; an existing timer from a
	// previous start has already been cancelled in Stopped().
	sr.armRuntimeMaxTimer()

	// Start the cgroup OOM watcher (if oom-policy demands it).
	sr.armOOMWatcher()

	// Put the service under the managed-oom monitor (if managed-oom-*
	// = kill).
	sr.registerManagedOOM()

	// Arm the cgroup v2 PSI pressure watches (if any pressure-watch is
	// enabled). No-op when no cgroup path is set — pressure files live
	// under the cgroup tree.
	sr.armPSIWatcher()

	if sr.forceStop || sr.desired.Load() == StateStopped {
		sr.doPutOffStop()
		if !sr.IsStartPinned() {
			return
		}
		// A start pin put the stop off (doStop) until the unpin: the
		// service is up meanwhile, and a dependent waiting for it to
		// start must hear so, or it waits for good (dinit returns here
		// too).
		// A restart asked for during the start is off too, and the run
		// stays what it was.
		sr.nextEnv = nil
		sr.notifyWaitingDependents()
		return
	}
	// A restart asked for while this start could not be interrupted
	// (restartStarting). What waits for this service goes on waiting.
	if sr.restartOnceUp {
		sr.restartOnceUp = false
		if !sr.IsStartPinned() {
			sr.MarkRestarting()
			sr.Restart()
			return
		}
		// Pinned since, it stays up. Who waits for the stop is told, and
		// this run, its automatic restarts too, is what it was.
		sr.nextEnv = nil
		sr.notifyListeners(EventStopCancelled)
	}
	if sr.followStoppingDependency() && !sr.IsStartPinned() {
		return
	}
	// Staying up: a restart whose stop was put off by this start (the
	// start cannot be interrupted) and whose start then came is over,
	// this run being the fresh one. Left set, the flag made the next,
	// unrelated stop uninterruptible (CanInterruptStop) and kept the fd
	// store through a final stop.
	sr.restarting, sr.restartOff = false, false
	sr.inPartOfWave = false // likewise: its next restart is another

	sr.notifyWaitingDependents()
}

// followStoppingDependency handles a hard dependency that went down
// while this service's start could not be interrupted, and is waiting
// in STOPPING for this dependent to stop: staying up would hold it
// there for good, and this service would run without it. It does what
// stopDependents would have done had the start been interruptible:
// restart with a dependency that is restarting, stop with one that is
// stopping for good. One that waits for a dependency of its own, down
// meanwhile, is as good as restarting. It reports whether it found one.
//
// A start pin puts the stop off (doStop), so the unpin calls this again
// (Unpin, the dept-pin recompute in DoPropagation): forgotten there, the
// dependency stayed STOPPING for good. Or this service is STARTING, and
// waits for one that was to start again once stopped, until a stop for good
// (part-of) called that off.
func (sr *ServiceRecord) followStoppingDependency() bool {
	st := sr.state.Load()
	if st != StateStarted && !(st == StateStarting && sr.waitingForDeps) {
		return false
	}
	for _, dep := range sr.dependsOn {
		if !dep.IsHard() {
			continue
		}
		dr := dep.To.Record()
		// It came up while the pin was set, and the dependency, starting
		// again, failed: that let go of this service (cancelDependentsStart),
		// which could not be told to stop.
		if st == StateStarted && dep.DepType != DepMilestone && !dep.HoldingAcq &&
			dr.startFailed && dr.staysDown() && !sr.IsStartPinned() {
			sr.stopFollowing(ReasonDepFailed)
			return true
		}
		if st == StateStarting {
			if !dep.WaitingOn || !dr.staysDown() {
				continue
			}
		} else if dep.DepType != DepMilestone && dr.state.Load() == StateStarting &&
			dr.waitingForDeps && !dr.checkDepsStarted() {
			// Its stop was taken back when what it depends on had gone
			// already, and it waits for that, which may never come.
			// This service starts again after it.
			sr.stopReason = ReasonDepRestart
			sr.doStop(true)
			return true
		} else if dr.state.Load() != StateStopping || !dr.waitingForDeps {
			continue
		}
		if dr.desired.Load() == StateStarted {
			sr.stopReason = ReasonDepRestart
			sr.doStop(true)
		} else {
			sr.stopFollowing(ReasonNormal)
		}
		return true
	}
	return false
}

// stopFollowing stops the service for good, for why, as a dependency of it
// is down for good. Caller holds queueMu.
func (sr *ServiceRecord) stopFollowing(why StoppedReason) {
	sr.stopReason = why
	sr.wantStopped()
	if sr.startExplicit {
		sr.startExplicit = false
		sr.Release(false)
	}
	sr.doStop(false)
}

// staysDown reports whether the service was stopped for good, or is being,
// so that who waits for it to start waits for nothing. Not one that is
// started by hand only (manual, a down file): that may still come.
func (sr *ServiceRecord) staysDown() bool {
	st := sr.state.Load()
	return (st == StateStopped || st == StateStopping) && sr.desired.Load() == StateStopped &&
		!sr.propStart && !sr.markedDown && (!sr.manualStart || sr.startExplicit)
}

// stopWaiting stops a service whose start waits for a hard dependency that
// has just stopped for good. As a rule that stop has told it already
// (stopDependents). Not one that came from another service (part-of) with
// the dependency on its way down, to start again, and pinned started: the
// pin refused it (doStop), and the stop under way ended with this service
// waiting, for good. One pinned itself is stopped at its unpin
// (followStoppingDependency).
func (sr *ServiceRecord) stopWaiting() {
	if sr.state.Load() != StateStarting || sr.desired.Load() == StateStopped ||
		sr.propFailure || sr.IsStartPinned() {
		return
	}
	sr.wantStopped()
	if sr.startExplicit {
		sr.startExplicit = false
		sr.Release(false)
	}
	sr.stopReason = ReasonNormal
	sr.propStop = true
	sr.services.AddPropQueue(sr.self)
}

// notifyWaitingDependents tells the dependents waiting for this service
// to start that it has.
func (sr *ServiceRecord) notifyWaitingDependents() {
	for _, dept := range sr.dependents {
		if dept.WaitingOn {
			dept.From.Record().dependencyStarted()
			dept.WaitingOn = false
		}
	}
}

// stopEndsNow reports whether a stop that Stopped put off still ends now.
// Stopped may have been called with a hard dependent up, as a restart does
// not wait for it (ProcessService.handleTerminationLocked). Where a stop for
// good has come since, the service would go STOPPED under that dependent:
// BringDown ends the stop once it is down. Caller holds queueMu.
func (sr *ServiceRecord) stopEndsNow() bool {
	return sr.state.Load() == StateStopping && (!sr.waitingForDeps ||
		sr.desired.Load() == StateStarted && !sr.pinnedStopped && !sr.restartLimitExhausted)
}

// Stopped is called when the service has actually stopped.
func (sr *ServiceRecord) Stopped() {
	// A cron run still under way keeps the service in STOPPING until it
	// ends, without holding the queue lock (see cronSlot.cronHold). One
	// wait for a stop, however often Stopped is called meanwhile: a second
	// could wake in the stop of a later run, and end that.
	if sr.cronHeld {
		return
	}
	if h, ok := sr.self.(interface{ cronHold() <-chan struct{} }); ok {
		if hold := h.cronHold(); hold != nil {
			sr.services.logger.Info("Service '%s': waiting for its cron-command to finish",
				sr.serviceName)
			sr.cronHeld = true
			crashguard.Go("service.Stopped", func() {
				<-hold
				sr.services.queueMu.Lock()
				defer sr.services.queueMu.Unlock()
				sr.cronHeld = false
				if sr.stopEndsNow() {
					sr.Stopped()
				}
				sr.services.processQueuesLocked()
			})
			return
		}
	}
	// So does the finish-command of a scripted or bgprocess service.
	if h, ok := sr.self.(interface{ finishFirst() bool }); ok && sr.state.Load() == StateStopping && h.finishFirst() {
		return
	}
	if sr.cgroupTreeHold() {
		return
	}
	sr.stoppedTime = time.Now()
	sr.runEnds()

	// Disarm the runtime-max-sec timer (if any). Safe to call when no
	// timer was armed (service never reached STARTED, or runtime-max
	// wasn't configured).
	sr.cancelRuntimeMaxTimer()

	// Also disarm the job-timeout timer for the same reason — the
	// job has ended (either successfully or by failure); no need for
	// the timer to fire and race a re-start.
	sr.cancelJobTimeoutTimer()

	// Cancel the OOM watcher (if armed). Idempotent — nil-safe.
	sr.cancelOOMWatcher()
	sr.unregisterManagedOOM()

	// Cancel any armed PSI pressure watchers. Idempotent — nil-safe.
	sr.cancelPSIWatcher()

	// Tear down the per-service /run/credentials/<svc>/ tmpfs (no-op
	// when no credentials were configured). Cleanup errors are logged
	// but don't block the rest of Stopped — the daemon will hold a
	// pointer to the umount target until next boot at worst.
	if len(sr.credentials) > 0 || sr.credentialsLeft {
		sr.credentialsLeft = false
		if err := process.CleanupCredentials(sr.serviceName); err != nil {
			sr.services.logger.Error(
				"Service '%s': credentials cleanup: %v", sr.serviceName, err)
		}
	}

	// Reclaim the service's own cgroup directory. Only when the service
	// has one of its own: with neither `cgroup` nor `slice` set,
	// EffectiveCgroupPath returns the daemon-wide default, which every
	// other unconfigured service shares and which must outlive them all.
	//
	// Failure is the normal case while anything is still inside, so it
	// is deliberately silent at anything above Debug.
	//
	// Thawed first if need be: a service that was killed while frozen can
	// come here with no BringDown before, and the next run would count as
	// frozen (heldStill), or not start in a cgroup that still is.
	if sr.frozen.Load() {
		sr.thawForStop()
		sr.frozen.Store(false)
	}
	sr.removeOwnCgroup()

	// tty-reset, tty-vhangup and tty-vt-disallocate act on the terminal
	// after the service as well as before it (setupTTY), as systemd does
	// on the way to dead (exec_context_revert_tty): what the service left
	// behind loses the tty, and its modes and screen do not stay.
	// Best-effort and silent, as before the start. Synchronous, so a
	// restart's getty cannot open the tty before this: RevertTTY never
	// waits on the terminal.
	if sr.ttyPath != "" && (sr.ttyReset || sr.ttyVHangup || sr.ttyVTDisallocate) {
		_ = ttyRevert(sr.ttyPath, process.TTYRevert{
			Reset: sr.ttyReset, Hangup: sr.ttyVHangup, VTDisallocate: sr.ttyVTDisallocate})
	}

	// Close the directories of a dynamic-user service, then give its
	// UID back to the pool, or keep it reserved when one could not be
	// closed (no-op when disabled).
	sr.stopDynamicUID()
	sr.dirIDs = nil
	sr.dirRefused = ""
	if len(sr.serviceDirs) > 0 {
		sr.services.releaseOrphanUIDs(sr)
	}

	// Tear down the $NOTIFY_SOCKET listener (no-op when disabled). The
	// stored fds outlive the socket — a fresh listener is created on the
	// next BringUp; see below for their lifecycle.
	sr.teardownNotifySocket()

	if sr.haveConsole {
		sr.releaseConsole()
	}

	sr.forceStop = false

	// The next stop is a new failure for the restart limit.
	sr.stopRestartAsked = false

	retry := sr.shortageRetry
	sr.shortageRetry = false

	willRestart := sr.desired.Load() == StateStarted && !sr.pinnedStopped
	if sr.desired.Load() == StateStarted && sr.pinnedStopped {
		// A dependent asked for a start while this service was
		// stopping; the stop pin refuses it now, as doStart refuses one
		// on a STOPPED service. Fail it: left alone, the dependents
		// waited for good, and their hold kept this service counted
		// active even once they let go of it, as a release reaching 0
		// on a STOPPED service does not mark it inactive.
		sr.wantStopped()
		sr.cancelDependentsStart(true)
	}
	// restart-limit-count exhausted overrides willRestart: settle into
	// the FAILED stable state instead of trying initiateStart again.
	if sr.restartLimitExhausted {
		willRestart = false
		// restart-max-consecutive leaves the service as its last run
		// did, as systemd's RestartMaxConsecutive= does: failed only if
		// that run failed.
		byCount := sr.consecutiveDenied
		sr.gaveUp = byCount
		sr.startFailed = !byCount || sr.stoppedAs() == endFailed
		sr.wantStopped()
		sr.restartLimitExhausted = false
		if !byCount {
			sr.runLogger().Error(
				"Service '%s': restart-limit-count exhausted, marking failed",
				sr.serviceName)
		}
		// A dependent may already be waiting for this start: one with
		// restart = yes that this service's last exit stopped comes back
		// at once and asks for it again. Fail it, as a failed start
		// would; left alone it waited for good. (One still parked on
		// its restart delay fails when it comes back: see
		// startCheckDependencies.)
		sr.cancelDependentsStart(true)
		// systemd StartLimitAction=: escalate a rate-limit failure into a
		// system-level action (reboot/kexec/etc). Fires here — not from
		// chooseStoppedAction — so it's independent of the failure-action
		// path and always triggers when the operator asked for it.
		// Not for restart-max-consecutive, which is no rate limit.
		if act := sr.startLimitAction; act != ActionNone && !byCount {
			sr.services.logger.Info(
				"Service '%s': start-limit-action=%s — initiating system action",
				sr.serviceName, act)
			// Off the lock: see the OnSystemAction field. A failure,
			// with no status of its own (systemd passes none for
			// StartLimitAction= either).
			sr.services.fireSystemAction(act, sr.rebootArgument, ExitStatusNoneOnFailure)
		}
	}

	sr.consecutiveDenied = false

	// propagates-stop-to: the service ended on its own (doStop noted
	// it), so the services it reaches stop, and the restart to come does
	// not bring them back; not with restart-mode = direct, which never
	// leaves "active" (stopprop.go).
	if sr.stopUnexpected {
		sr.stopUnexpected = false
		if !(willRestart && sr.restartMode == RestartModeDirect) {
			sr.services.propagateStop(sr.self)
		}
	}

	// slinitctl restart stops and starts as two requests, so willRestart
	// alone would call it a final deactivation.
	middle := willRestart || sr.restarting && !sr.restartOff
	sr.endRunStores(middle)
	// A restart, automatic or asked for, restarts the services part of
	// this one when it starts again (initiateStart): after any
	// restart-delay, so one ordered after: this service does not come
	// up while it still waits out the delay. RestartMode=direct keeps
	// them up, as it keeps dependents up.
	rerun := sr.rerunJob
	sr.rerunJob = false
	pathRerun := rerun && willRestart && (sr.startSkipped || sr.runsJobAgain())
	// Nor again at each try after a shortage (retry): the first did it, and a
	// member's restart that meets the same shortage is not tried again.
	if middle && sr.restartMode != RestartModeDirect && !rerun && !retry {
		sr.partOfRestartOnStart = true
	}
	asked := sr.restarting
	sr.restarting, sr.restartOff = false, false
	sr.restartsOver = !willRestart

	// If we won't restart, break soft dependencies
	if !willRestart {
		for _, dept := range sr.dependents {
			if !dept.IsHard() {
				if dept.WaitingOn {
					dept.WaitingOn = false
					dept.From.Record().dependencyStarted()
				}
				if dept.HoldingAcq {
					dept.HoldingAcq = false
					sr.Release(false)
				}
			} else if dept.WaitingOn && sr.staysDown() {
				dept.From.Record().stopWaiting()
			}
		}
	}

	// Signal dependencies that we've stopped
	for _, dep := range sr.dependsOn {
		dep.To.Record().dependentStopped()
	}

	sr.runCgroup.Store(nil)
	sr.runUp = false
	sr.runAnew = false
	sr.state.Store(StateStopped)

	// One that comes back by itself needs nobody to start it again.
	if !willRestart && !sr.services.IsShuttingDown() {
		sr.services.upholdOnStopped(sr.self)
	}

	if !willRestart {
		sr.startAnew = false
	}
	if willRestart {
		// Record this as a supervisor-driven restart for heartbeat /
		// health-signal accounting. First-boot BringUp does not count,
		// nor does a start asked for while the service was stopping.
		if !rerun && (sr.inAutoRestart || sr.inUserRestart) {
			sr.restarts.Add(1)
			sr.services.NoteRestart()
		}

		// Restart any PREPARED_BY dependencies first. They are hard deps
		// (IsHard returns true), so startCheckDependencies in initiateStart
		// below will see them in non-STARTED state and make us wait until
		// they reach STARTED again.
		//
		// One that started again since this service came up (its own
		// restart after the crash that stopped this one) is already
		// the fresh run: restarting it again killed that run
		// part-way, and spawned once more past the restart limit.
		for _, dep := range sr.dependsOn {
			if !rerun && dep.DepType == DepPreparedBy && dep.To.Record().startGen.Load() == dep.toStartGen {
				if dep.To.State() == StateStarted { // else no restart
					sr.passPartOfWave(dep.To.Record())
				}
				// Not its own automatic restart, over which
				// restart-mode = direct keeps its dependents.
				dep.To.Record().restartAs(ReasonDepRestart)
			}
		}
		// Honour restart-delay / restart-delay-step / restart-delay-cap
		// on the willRestart path. If the service arms a private timer,
		// it will call initiateStart itself when the timer fires — we
		// bail out here so the two paths don't race. Services without
		// restart-delay semantics (default ServiceRecord) return false
		// and the immediate initiateStart runs as before.
		// Not for a restart asked for (RestartService), which also
		// starts the count of restart-steps anew, as Start does.
		if asked {
			sr.resetRestartCounts()
			// Its stop half is a stop asked for to on-success: see below.
			if sr.broughtUp && sr.stoppedAs() != endFailed {
				sr.services.queueOnSuccess(sr.self)
			}
		}
		sr.autoStart = sr.inAutoRestart && !rerun && !asked
		if retry {
			sr.scheduleShortageRetry()
			sr.restartPending = true
		} else if !rerun && !asked && sr.self.ScheduleRestartWithBackoff() {
			sr.restartPending = true
		} else {
			sr.initiateStart()
		}
	} else {
		sr.settleInactive()
	}

	// systemd-style failure-action / success-action: pick whichever
	// applies and let main's shutdown initiator handle it. The hook is
	// invoked AFTER state is STOPPED so a reboot-action service is
	// reported as STOPPED to listeners that fire before the reboot.
	// Not for a start that failed because a dependency did, unless
	// failure-conditions counts that (systemd does not run OnFailure=
	// for a job that failed on a dependency). failure-action keeps its
	// older reading, which a setup may rely on.
	if len(sr.onFailure) > 0 && !willRestart && !sr.services.IsShuttingDown() && sr.stoppedAs() == endFailed &&
		(sr.stopReason != ReasonDepFailed || sr.failureConditions.Dependency) {
		sr.services.queueOnFailure(sr.self)
	}
	// on-success: systemd starts the OnSuccess= units when the unit
	// enters "inactive", not "failed": an end that is no failure, a
	// stop asked for included (a stop for a dependency's failure too,
	// unless failure-conditions counts it), with no automatic restart
	// to come (auto-restart is not inactive). Only once the attempt
	// reached BringUp: a start cancelled while it waited for its
	// dependencies, or ended by a dependency's failure then, never left
	// "inactive" in systemd.
	if len(sr.onSuccess) > 0 && sr.broughtUp && !willRestart && !sr.services.IsShuttingDown() &&
		sr.stoppedAs() != endFailed {
		sr.services.queueOnSuccess(sr.self)
	}
	if action, failure := sr.chooseStoppedAction(willRestart); action != ActionNone {
		kind := "success"
		if failure {
			kind = "failure"
		}
		sr.services.logger.Info(
			"Service '%s': %s-action=%s — initiating system action",
			sr.serviceName, kind, action)
		// Off the lock: see the OnSystemAction field.
		sr.services.fireSystemAction(action, sr.rebootArgument, sr.actionExitStatus(failure))
	}

	if !sr.startFailed && !(retry && willRestart) { // else it was not up
		sr.runLogger().ServiceStopped(sr.serviceName)

		// Chain to next service if applicable
		if sr.chainTo != "" && !sr.services.IsShuttingDown() {
			shouldChain := sr.Flags.AlwaysChain ||
				(sr.stopReason.DidFinish() && sr.cleanEnd(sr.self.GetExitStatus()) && !willRestart)
			if shouldChain && !sr.services.startAfterLoad(onFailureStart{from: sr.serviceName, name: sr.chainTo, why: "chain-to"}) {
				chainSvc, err := sr.services.LoadService(sr.chainTo)
				if err != nil {
					sr.services.logger.Error("Couldn't chain to service %s: %v", sr.chainTo, err)
				} else {
					chainSvc.Start()
				}
			}
		}
	}
	sr.quietRun = false // the next start may be another's
	sr.stoppedToRerun = pathRerun
	sr.notifyListeners(EventStopped)
	sr.stoppedToRerun = false
}

// endRunStores drops what a stopped service keeps only over a restart: its
// stored descriptors and its runtime directories, each as its *-preserve
// setting says. A restart asked for (slinitctl restart) counts as one.
//
// fd store, per systemd v261:
//
//	""|"no"      → closed on final deactivation (systemd default)
//	"yes"        → kept across deactivation until the daemon exits
//	"on-success" → kept only if this stop is a clean exit
func (sr *ServiceRecord) endRunStores(restart bool) {
	if sr.fdStore != nil {
		keep := restart
		if !keep {
			switch sr.fdStorePreserve {
			case "yes":
				keep = true
			case "on-success":
				es := sr.self.GetExitStatus()
				keep = sr.stopReason == ReasonNormal ||
					(sr.stopReason == ReasonTerminated && sr.cleanEnd(es))
			}
		}
		if !keep {
			sr.fdStore.Close()
		}
	}
	sr.cleanupServiceDirs(restart)
}

// cancelDependentsStart fails the start of the hard dependents waiting
// for this service, lets the soft ones go on without it, and releases
// what every dependent holds on it.
//
// onlyWaiting skips a milestone dependent no longer waiting for this
// service: Stopped() calls it for a service that had started, so such a
// dependent's milestone was reached and its own start is under way.
// failedToStart passes false: a service that never started has no
// reached milestones, and dinit fails every STARTING milestone there.
func (sr *ServiceRecord) cancelDependentsStart(onlyWaiting bool) {
	for _, dept := range sr.dependents {
		if onlyWaiting && dept.DepType == DepMilestone && !dept.WaitingOn {
			continue
		}
		switch dept.DepType {
		case DepRegular, DepPreparedBy, DepMilestone:
			if dept.From.Record().state.Load() == StateStarting {
				dept.From.Record().propFailure = true
				sr.services.AddPropQueue(dept.From)
			}
		case DepWaitsFor, DepSoft, DepBefore, DepAfter:
			if dept.WaitingOn {
				dept.WaitingOn = false
				dept.From.Record().dependencyStarted()
			}
		}

		if dept.HoldingAcq {
			dept.HoldingAcq = false
			sr.Release(false)
		}
	}
}

// checkRestartOnce asks the restart limit whether the stop under way
// may restart, once per stop. doStop asks it for the service's own
// restart and stopDependents for the restart of its dependents (a
// dependency's limit limits them too); each call used to count the stop
// against the limit again, so restart-limit-count = 3 allowed 2
// restarts. The answer is forgotten when the stop ends (Stopped). A start
// pin refuses the stop (doStop): there is no restart to count.
func (sr *ServiceRecord) checkRestartOnce() bool {
	if sr.IsStartPinned() {
		return false
	}
	if !sr.stopRestartAsked {
		sr.stopRestartAsked = true
		sr.stopRestartOK = sr.self.CheckRestart()
	}
	return sr.stopRestartOK
}

// refuseStart is failedToStart for a start an operator refused (a stop
// pin, a "no" at confirm-spawn): that is the operator's will, not a
// failure, so an earlier stop request stands.
func (sr *ServiceRecord) refuseStart(immediateStop bool) {
	marked := sr.services.OperatorStopRequested()
	sr.failedToStart(false, immediateStop)
	if marked {
		sr.services.MarkOperatorStop()
	}
}

// failedToStart handles start failure.
func (sr *ServiceRecord) failedToStart(depFailed bool, immediateStop bool) {
	if !depFailed && immediateStop && sr.retryAfterShortage() {
		return
	}
	// A boot that failed is over too: systemd leaves MANAGER_STARTING
	// when its job queue empties, failed jobs or not. Without this the
	// startup-* values held for every later start, forever.
	if sr.services.bootServiceName != "" && sr.serviceName == sr.services.bootServiceName && !sr.services.bootDone.Load() {
		sr.services.bootOver()
		sr.services.retuneStartupCgroups(false, sr.services.ListServices())
	}
	// A start that failed on its own is a failure, not a stop on
	// request: a container that ends now must not report an operator's
	// earlier stop (a restart whose start failed after an upgrade
	// removed the binary exited 0). A dependent failing with it changes
	// nothing more.
	if !depFailed {
		sr.services.ClearOperatorStop()
	}
	// Release start limiter slot or cancel waiting
	sr.dropStartSlot()

	sr.startEnded = true
	sr.wantStopped()

	if sr.waitingForConsole {
		sr.services.UnqueueConsole(sr.self)
		sr.waitingForConsole = false
	}

	if sr.startExplicit {
		sr.startExplicit = false
		sr.Release(false)
	}

	sr.cancelDependentsStart(false)

	// A start that failed is over: STOPPING until the process, if any,
	// is gone (dinit's failed_to_start). Left in STARTING, the process's
	// exit was taken for another failed start and reported again.
	if sr.state.Load() != StateStopped {
		sr.state.Store(StateStopping)
	}

	sr.startFailed = true
	sr.runLogger().ServiceFailed(sr.serviceName, depFailed)
	sr.notifyListeners(EventFailedStart)
	if sr.pinnedStarted {
		sr.pinnedStarted = false
		// The pin reached the dependencies too: dropped here alone, it
		// kept them pinned by a dependent that pinned nothing, and they
		// could not be stopped again, at shutdown either.
		if !sr.deptPinnedStarted {
			sr.unpinDependencies()
		}
		sr.settleUnpinnedStopped()
	}

	if immediateStop {
		sr.Stopped()
	}
}

func (sr *ServiceRecord) doStop(withRestart bool) {
	if sr.IsStartPinned() {
		// No stop: a restart answer a watchdog or health check asked
		// for is not this service's next failure.
		sr.stopRestartAsked = false
		sr.consecutiveDenied = false
		return
	}

	sr.inAutoRestart = false
	sr.inUserRestart = false

	if sr.state.Load() == StateStarting && !sr.releasedStop && !sr.restarting {
		sr.startEnded = true
	}

	// A stop that was asked for, and is not the first half of a
	// restart, stops the services part of this one; a crash does not
	// (desired is still STARTED then), as systemd propagates stop jobs
	// and not a unit's own death.
	if !withRestart && (!sr.restarting || sr.restartOff) && sr.desired.Load() == StateStopped {
		sr.partOfRestartOnStart = false
		sr.inPartOfWave = false
		sr.services.propagatePartOfStop(sr.self)
	}
	// propagates-stop-to, the retroactive half: the service's own end
	// after it started (its process died; its watchdog, health check or
	// runtime-max-sec stopped it), with no stop asked of it. Acted on in
	// Stopped, which knows whether a restart follows (stopprop.go).
	if sr.state.Load() == StateStarted && (sr.stopReason == ReasonTerminated || sr.stopReason == ReasonTimedOut) {
		sr.stopUnexpected = true
	}

	forRestart := withRestart
	// systemd RestartMode=direct: keep dependents up through this
	// service's restart cycle. `withRestart` still gates the parent
	// itself, only the cascade to dependents is suppressed.
	// That is for its automatic restart: one asked for restarts them,
	// as in systemd, and so does one that comes from another service (its
	// dependency's, part-of). The stop waits for them.
	restartDeps := withRestart && !sr.rerunJob &&
		(sr.restartMode != RestartModeDirect || sr.restarting || sr.stopReason == ReasonDepRestart)

	if !withRestart {
		// upstart-style `normal exit`: codes / signals the operator
		// declared as success suppress respawn even with restart=yes.
		// Apply this *before* the per-mode logic so it shadows both
		// RestartAlways and RestartOnFailure uniformly.
		exitStatus := sr.self.GetExitStatus()
		normal := sr.IsNormalExit(exitStatus)
		// With remain-after-exit that end is past, and left the service
		// up: it is not what stops it now.
		exited := sr.hasExited()

		// Track whether auto-restart was asked for; if CheckRestart
		// denies it (rate-limit exhausted) we land in the
		// restart-limit-exhausted branch below and treat the service
		// as failed instead of looping.
		wantedRestart := false
		autoRestart := sr.autoRestartThisRun()

		// systemd RestartForceExitStatus: codes and signals that force a restart
		// regardless of the `restart =` setting. Applied FIRST so
		// even a normal-exit code entry gets overridden — the
		// operator's declared "always come back on THIS" wins
		// over both `restart = no` and `normal-exit`.
		if !sr.onceRun && sr.desired.Load() == StateStarted && !exited && sr.IsForceRestartExit(exitStatus) {
			wantedRestart = true
			forRestart = sr.checkRestartOnce()
			sr.inAutoRestart = forRestart
			// Skip the per-mode auto-restart block below — the force
			// path already decided.
			sr.restartLimitExhausted = wantedRestart && !forRestart
			goto forceHandled
		}

		// Check for auto-restart
		if autoRestart == RestartAlways && sr.desired.Load() == StateStarted {
			if !normal {
				wantedRestart = true
				forRestart = sr.checkRestartOnce()
				sr.inAutoRestart = forRestart
			}
		} else if autoRestart == RestartOnFailure && sr.desired.Load() == StateStarted {
			// failure-conditions decides what "failure" means here;
			// its default is the exit-status reading below.
			if sr.stopReason == ReasonDepFailed && sr.failureConditions.Dependency {
				wantedRestart = true
				forRestart = !sr.depRestartDenied && sr.checkRestartOnce()
				sr.inAutoRestart = forRestart
				sr.depRestartDenied = false
			} else if sr.stopReason == ReasonFailed ||
				(!normal && sr.processEndIsFailure(exitStatus, sr.restartableFailure(exitStatus))) {
				wantedRestart = true
				forRestart = sr.checkRestartOnce()
				sr.inAutoRestart = forRestart
			}
		} else if autoRestart == RestartOnSuccess && sr.desired.Load() == StateStarted {
			if !normal {
				// The inverse of on-failure, and deliberately strict
				// about what counts: only a real exit with code 0.
				//
				// A signal is not a clean exit, whatever the signal —
				// launchd's wording is "exits and with an exit status of
				// zero", and a job killed by SIGTERM has not finished its
				// work. And Vanished carries no status at all: a daemon
				// that disappeared cannot be said to have succeeded, so
				// the cycle ends rather than looping on an unknown.
				// A status success-exit-status lists is a clean exit
				// too, a signal included: the operator said so.
				if !exited && sr.cleanEnd(exitStatus) {
					wantedRestart = true
					forRestart = sr.checkRestartOnce()
					sr.inAutoRestart = forRestart
				}
			}
		}

		// Remember whether auto-restart was wanted but denied so the
		// post-stop logic below can route the service into the FAILED
		// state instead of letting it loop. Without this, Stopped() sees
		// desired=Started and re-enters initiateStart, which resets
		// startFailed=false and BringUp clears exitStatus={} — leaving
		// slinitctl is-failed racy because it can sample mid-iteration.
		sr.restartLimitExhausted = wantedRestart && !forRestart
	forceHandled:
		// On its way down already, to start again: a restart asked for, or a
		// start that came after the stop, its own or a dependent's
		// (startAnew). A dependency that goes down meanwhile (ForcedStop)
		// does not call that off, and the start waits for it. A stop for
		// a conflict, queued before a dependent's start, does.
		if (!wantedRestart || forRestart) && sr.state.Load() == StateStopping && sr.desired.Load() == StateStarted &&
			(sr.startExplicit || sr.startAnew && sr.forceStop || sr.restarting && !sr.restartOff) {
			forRestart, restartDeps = true, true
		}
	}

	// If we won't restart, release explicit activation
	if !forRestart {
		if sr.startExplicit {
			sr.startExplicit = false
			sr.Release(false)
		}
	}

	allDepsStopped := sr.stopDependents(forRestart, restartDeps)

	if sr.state.Load() != StateStarted {
		if sr.state.Load() == StateStarting {
			if !sr.waitingForDeps && !sr.waitingForConsole && !sr.waitingForStartSlot {
				if !sr.self.CanInterruptStart() {
					sr.putOffRestart = withRestart
					return
				}
				if !sr.self.InterruptStart() {
					sr.notifyListeners(EventStartCancelled)
					return
				}
				// The start ends here, without Started or
				// failedToStart: give its slot back.
				sr.dropStartSlot()
			} else if sr.waitingForConsole {
				sr.services.UnqueueConsole(sr.self)
				sr.waitingForConsole = false
			} else if sr.waitingForStartSlot {
				// Nothing has been launched yet, so like the
				// console wait it can always be interrupted.
				sr.dropStartSlot()
			}

			// Its command has not run: a new run it may have been
			// (wantNewRun) is not asked for any more.
			sr.runAnew = false
			sr.notifyListeners(EventStartCancelled)
		} else {
			return
		}
	}

	sr.state.Store(StateStopping)
	sr.runEnds()
	sr.endReloadLocked()
	// A pressure event is of no use once the service is on its way down,
	// and closing the triggers now keeps their teardown off the rmdir in
	// Stopped (see psiWatcher).
	sr.cancelPSIWatcher()
	// Nor is a managed-oom kill of a service already stopping.
	sr.unregisterManagedOOM()
	sr.waitingForDeps = !allDepsStopped
	if allDepsStopped {
		sr.services.AddTransitionQueue(sr.self)
	}
}

// doPutOffStop makes the stop that a start which could not be interrupted, or
// a start pin, has put off. Caller holds queueMu.
func (sr *ServiceRecord) doPutOffStop() {
	sr.doStop(sr.putOffRestart && sr.desired.Load() == StateStarted)
}

// dropStartSlot gives back what the start limiter holds for this
// service: a queued wait is withdrawn (waking its goroutine, which then
// sees the wait is gone), and a slot already granted is released.
func (sr *ServiceRecord) dropStartSlot() {
	limiter := sr.services.GetStartLimiter()
	if limiter == nil {
		return
	}
	if sr.waitingForStartSlot {
		sr.waitingForStartSlot = false
		sr.startSlotCh = nil
		if limiter.CancelWait(sr.self) {
			return
		}
	}
	limiter.Release(sr.self)
}

func (sr *ServiceRecord) dependencyStarted() {
	if (sr.state.Load() == StateStarting || sr.state.Load() == StateStarted) && sr.waitingForDeps {
		sr.services.AddTransitionQueue(sr.self)
	}
}

func (sr *ServiceRecord) dependentStopped() {
	if sr.state.Load() == StateStopping && sr.waitingForDeps {
		sr.services.AddTransitionQueue(sr.self)
	}
	// systemd StopWhenUnneeded=: once the last dependent falls off and
	// nobody explicitly asked us to be up, spontaneously stop. Guarded
	// on stopCheckDependents so we don't rip out a service that still
	// has another live dependent, and on !startExplicit so an operator
	// hold beats the auto-stop.
	if sr.stopWhenUnneeded &&
		sr.state.Load() == StateStarted &&
		!sr.startExplicit &&
		!sr.pinnedStarted &&
		sr.stopCheckDependents() {
		sr.wantStopped()
		sr.propStop = true
		sr.services.AddPropQueue(sr.self)
	}
}

// stopCheckDependents reports whether no hard dependent is still up. It
// begins at the edge that kept the last call waiting and goes round to
// it: a stop waiting on N dependents that go down one by one, asking
// again after each, otherwise cost O(N^2). Where it begins changes
// nothing in the answer, so the edges may change between two calls.
func (sr *ServiceRecord) stopCheckDependents() bool {
	n := len(sr.dependents)
	from := sr.stopBlocker
	if from >= n {
		from = 0 // edges have gone since
	}
	for k := range n {
		i := from + k
		if i >= n {
			i -= n
		}
		dept := sr.dependents[i]
		// The dependent's actual state, not HoldingAcq. HoldingAcq is
		// released when the dependent *begins* stopping, so reading it
		// here answered "has it been asked to stop", not "has it
		// stopped" — and we would go down underneath a hard dependent
		// still in STOPPING. dinit carried the same bug and fixed it in
		// 5409175 (its issue #591); neither project's tests caught it.
		//
		// WaitingOn still means restarting: the flag is cleared when we
		// stop and is only set again if the dependent tries to come back
		// up, so such a dependent counts as stopped for this decision.
		// Not one that is up still and stops itself (stopsWhileUp).
		dr := dept.From.Record()
		if dept.IsHard() && (!dept.WaitingOn || dr.stopsWhileUp()) && dr.state.Load() != StateStopped {
			sr.stopBlocker = i
			return false
		}
	}
	return true
}

// startGoesOn reports whether a stop asked of this service now is put
// off until its start completes: STARTING, past its waits, with a start
// that cannot be interrupted (doStop's first return).
func (sr *ServiceRecord) startGoesOn() bool {
	return sr.state.Load() == StateStarting && !sr.waitingForDeps &&
		!sr.waitingForConsole && !sr.waitingForStartSlot && !sr.self.CanInterruptStart()
}

func (sr *ServiceRecord) stopDependents(forRestart bool, restartDeps bool) bool {
	allStopped := true

	// Restarting a dependent restarts this service with it, so what limits
	// this one has to limit that: otherwise a dependency that dies as soon as
	// it starts, and has no restart of its own to count, loops for ever. Asked
	// once per stop, however many dependents, and inherited down a chain.
	depFailure, depRestartDenied := false, false
	if sr.forceStop && sr.desired.Load() != StateStopped && sr.stopIsFailure() {
		depFailure = true
		depRestartDenied = sr.depRestartDenied || !sr.checkRestartOnce()
	}

	for _, dept := range sr.dependents {
		if dept.IsHard() {
			depFrom := dept.From.Record()

			if !depFrom.IsFundamentallyStopped() {
				allStopped = false
			}

			// A restart asked for while this service was starting, or a
			// stop of one on its way down that is to start again: one
			// that waits for it, with nothing launched, goes on waiting.
			if restartDeps && (sr.restarting || sr.state.Load() == StateStopping && sr.desired.Load() == StateStarted) &&
				dept.WaitingOn && depFrom.IsFundamentallyStopped() && !depFrom.runUp {
				continue
			}

			// A dependent that is already STOPPED has nothing to stop
			// and keeps the reason it stopped for (dinit: continue).
			// One parked on a restart-delay timer is still active and
			// still has to learn it is not wanted any more.
			if depFrom.state.Load() == StateStopped && !depFrom.restartPending {
				continue
			}

			if sr.forceStop {
				if sr.desired.Load() == StateStopped {
					// The dependent stops for this service's reason: it
					// failed only if this service did (dinit's
					// is_dept_failure).
					if sr.stopIsFailure() {
						depFrom.setStopReason(ReasonDepFailed)
					} else {
						depFrom.setStopReason(ReasonNormal)
					}
					depFrom.UnrecoverableStop()
				} else {
					// The path a dying dependency takes: its desired
					// state is still STARTED here. dependency-fails is
					// decided on this branch in dinit too.
					if depFrom.failureConditions.Dependency {
						if depFailure {
							depFrom.setStopReason(ReasonDepFailed)
							depFrom.depRestartDenied = depRestartDenied
						} else if depFrom.stopReason != ReasonDepFailed ||
							depFrom.state.Load() != StateStopping {
							// A dependent still stopping for this failure
							// keeps it. A restart that outruns the dependent
							// brings this service here a second time, its
							// exit status gone, looking like a clean stop.
							depFrom.setStopReason(ReasonNormal)
						}
					}
					sr.passPartOfWave(depFrom)
					depFrom.ForcedStop()
				}
			}

			if depFrom.state.Load() == StateStopped && depFrom.restartPending {
				// Parked on its restart delay, still holding this
				// service: a stop of this service is the stop of its
				// restart too. Left wanting to start, it came back
				// when the delay ran out and waited for good on this
				// service, STOPPED and held by it.
				if sr.desired.Load() == StateStopped {
					depFrom.abandonPendingRestart()
				}
			} else if dept.From.Record().state.Load() != StateStopped {
				if sr.desired.Load() == StateStopped {
					if depFrom.desired.Load() != StateStopped {
						depFrom.wantStopped()
						if depFrom.startExplicit {
							depFrom.startExplicit = false
							depFrom.Release(true)
						}
						depFrom.propStop = true
						sr.services.AddPropQueue(dept.From)
					}
				} else if restartDeps && dept.From.Record().state.Load() != StateStopping {
					depFrom.setStopReason(ReasonDepRestart)
					sr.passPartOfWave(depFrom)
					depFrom.inUserRestart = true
					depFrom.propStop = true
					sr.services.AddPropQueue(dept.From)
				}
			}
			if depFrom.stopsWhileUp() {
				allStopped = false
			}
		} else if !forRestart {
			// Soft dependency: break the link. Not an ordering wait
			// while this service's start goes on (doStop puts the stop
			// off below): it is still coming up, and a start or wake
			// may take the stop back, so what is ordered after it
			// waits for its Started, or for the stop that follows it,
			// which breaks the link then. An ordering edge holds
			// nothing. dinit breaks it here too.
			if dept.WaitingOn && dept.IsOnlyOrdering() && sr.startGoesOn() {
				continue
			}
			if dept.WaitingOn {
				dept.WaitingOn = false
				dept.From.Record().dependencyStarted()
			}
			if dept.HoldingAcq {
				dept.HoldingAcq = false
				sr.Release(false)
			}
		}
	}

	return allStopped
}

func (sr *ServiceRecord) queueForConsole() {
	// Guard against double-enqueue if allDepsStarted re-enters while
	// we are still waiting for the console — that would corrupt the
	// console queue (same service appears twice, second PullConsoleQueue
	// finds a service that has already released the console). Port of
	// dinit's a000e76 (2026-09-07).
	if sr.waitingForConsole {
		return
	}
	sr.waitingForConsole = true
	sr.services.AppendConsoleQueue(sr.self)
}

func (sr *ServiceRecord) releaseConsole() {
	sr.haveConsole = false
	sr.services.consoleHeld = false
	sr.services.PullConsoleQueue()
}

// AcquiredConsole is called when the console becomes available.
func (sr *ServiceRecord) AcquiredConsole() {
	sr.waitingForConsole = false
	sr.haveConsole = true
	sr.services.consoleHeld = true

	if sr.state.Load() != StateStarting {
		sr.releaseConsole()
	} else if sr.checkDepsStarted() {
		sr.allDepsStarted()
	} else {
		sr.releaseConsole()
	}
}

// AddDep adds a dependency to the service.
func (sr *ServiceRecord) AddDep(to Service, depType DependencyType) *ServiceDep {
	dep := NewServiceDep(sr.self, to, depType)
	if sr.dependsOn == nil {
		sr.dependsOn = make([]*ServiceDep, 0, 4)
	}
	sr.dependsOn = append(sr.dependsOn, dep)
	sr.graphChanged()
	toRec := to.Record()
	if toRec.dependents == nil {
		toRec.dependents = make([]*ServiceDep, 0, 4)
	}
	toRec.dependents = append(toRec.dependents, dep)
	// The run of a PREPARED_BY dependency that is current when the edge
	// comes, so a dependent already up (add-dep, a reload) still has
	// it restarted at its own next restart: see Started and Stopped.
	if depType == DepPreparedBy {
		dep.toStartGen = toRec.startGen.Load()
	}

	if depType != DepBefore && depType != DepAfter {
		if depType == DepRegular || depType == DepPreparedBy ||
			to.Record().state.Load() == StateStarted ||
			to.Record().state.Load() == StateStarting {
			if sr.state.Load() == StateStarting || sr.state.Load() == StateStarted {
				toRec.Require()
				dep.HoldingAcq = true
			}
		}
	}
	// A pin reaches the dependency that comes while it is set too, as
	// PinStart has it reach the others.
	if dep.IsHard() && sr.IsStartPinned() && !toRec.deptPinnedStarted {
		toRec.propPinDpt = true
		sr.services.AddPropQueue(to)
	}

	return dep
}

// graphChanged notes a change of the edges, for GraphGen.
func (sr *ServiceRecord) graphChanged() {
	if sr.services != nil {
		sr.services.graphGen.Add(1)
	}
}

// RmDep removes a dependency of the given type to the given service.
func (sr *ServiceRecord) RmDep(to Service, depType DependencyType) bool {
	for i, dep := range sr.dependsOn {
		if dep.To == to && dep.DepType == depType {
			sr.rmDepByIndex(i)
			return true
		}
	}
	return false
}

func (sr *ServiceRecord) rmDepByIndex(i int) {
	dep := sr.dependsOn[i]
	toRec := dep.To.Record()
	sr.graphChanged()

	// Remove from target's dependents
	for j, d := range toRec.dependents {
		if d == dep {
			toRec.dependents = append(toRec.dependents[:j], toRec.dependents[j+1:]...)
			break
		}
	}

	if dep.HoldingAcq {
		toRec.Release(true)
	}

	sr.dependsOn = append(sr.dependsOn[:i], sr.dependsOn[i+1:]...)
	sr.depsStartedFrom = 0

	// A pin that came down this edge has to be recomputed, as Unpin
	// does: left alone, the target stayed pinned by a dependent it no
	// longer had, and could not be stopped again, at shutdown either.
	if dep.carriesPin() && toRec.deptPinnedStarted {
		toRec.propPinDpt = true
		sr.services.AddPropQueue(dep.To)
	}
	// A target stopping may have been waiting for this dependent to
	// stop: let it check again, as dependentStopped does, or it waited
	// for a dependent it no longer had.
	if toRec.state.Load() == StateStopping && toRec.waitingForDeps {
		sr.services.AddTransitionQueue(dep.To)
	}

	// A start waiting on this dependency has nothing left to wait for
	// from it: let the start re-check the dependencies it still has,
	// as stopDependents does when it breaks a soft link. dinit's
	// rm_dep has the same gap.
	if dep.WaitingOn {
		dep.WaitingOn = false
		sr.dependencyStarted()
	}
}

// SetDependents replaces the dependents slice (used during reload to transfer dependents).
func (sr *ServiceRecord) SetDependents(deps []*ServiceDep) {
	sr.dependents = deps
	sr.graphChanged()
}

// ClearDependencies removes all dependencies without updating the target's dependents.
func (sr *ServiceRecord) ClearDependencies() {
	sr.graphChanged()
	sr.dependsOn = nil
	sr.depsStartedFrom = 0
}

// HasLoneRef returns true if this service has no significant references beyond
// the given handleCount (control connection handles). A service can be unloaded
// only if all its dependents are ordering-only (BEFORE/AFTER).
//
// A log consumer does not hold the service: UnloadService hands the pipe
// and the link to a placeholder, as dinit's has_lone_ref allows.
func (sr *ServiceRecord) HasLoneRef(handleCount int) bool {
	for _, dept := range sr.dependents {
		if !dept.IsOnlyOrdering() {
			return false
		}
	}
	return true
}

// PrepareForUnload removes all dependency links bidirectionally before the
// service is removed from the ServiceSet.
func (sr *ServiceRecord) PrepareForUnload() {
	// A record about to leave the set must not leave a restart-delay
	// timer armed behind it, nor the active-service count it is still
	// holding — GetActiveServiceInfo would no longer be able to name it
	// as a blocker, since it is about to stop being a record at all.
	sr.abandonPendingRestart()
	sr.graphChanged()

	// Remove ourselves from each dependency's dependents list
	for _, dep := range sr.dependsOn {
		toRec := dep.To.Record()
		for j, d := range toRec.dependents {
			if d == dep {
				toRec.dependents = append(toRec.dependents[:j], toRec.dependents[j+1:]...)
				break
			}
		}
		if dep.HoldingAcq {
			dep.To.Record().Release(false)
		}
		// As in rmDepByIndex: a pin that came down this edge goes with
		// it. A STOPPED service may be pinned, and be unloaded so.
		if dep.carriesPin() && toRec.deptPinnedStarted {
			toRec.propPinDpt = true
			sr.services.AddPropQueue(dep.To)
		}
	}
	sr.dependsOn = nil
	sr.depsStartedFrom = 0

	// Remove ourselves from each dependent's dependsOn list
	for _, dept := range sr.dependents {
		fromRec := dept.From.Record()
		for j, d := range fromRec.dependsOn {
			if d == dept {
				fromRec.dependsOn = append(fromRec.dependsOn[:j], fromRec.dependsOn[j+1:]...)
				fromRec.depsStartedFrom = 0
				break
			}
		}
	}
	sr.dependents = nil

	// Clear consumer-of cross-links
	if sr.logConsumer != nil {
		sr.logConsumer.Record().consumerFor = nil
		sr.logConsumer = nil
	}
	if sr.consumerFor != nil {
		sr.consumerFor.Record().logConsumer = nil
		sr.consumerFor = nil
	}
}

// rmDepRecord removes this exact dependency record, by identity rather
// than by (target, type) pair. Returns false if it is not ours.
// Caller must hold the graph lock.
func (sr *ServiceRecord) rmDepRecord(dep *ServiceDep) bool {
	for i, d := range sr.dependsOn {
		if d == dep {
			sr.rmDepByIndex(i)
			return true
		}
	}
	return false
}
