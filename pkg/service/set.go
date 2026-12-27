package service

import (
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// ServiceLogger is the interface for logging service events.
type ServiceLogger interface {
	ServiceStarted(name string)
	ServiceStopped(name string)
	ServiceFailed(name string, depFailed bool)
	Error(format string, args ...interface{})
	Info(format string, args ...interface{})
}

// ServiceLoader is the interface for loading service descriptions from files.
type ServiceLoader interface {
	LoadService(name string) (Service, error)
	ReloadService(svc Service) (Service, error)
	ServiceDirs() []string
}

// ServiceNotFound is returned when a requested service cannot be found.
type ServiceNotFound struct {
	Name string
}

func (e *ServiceNotFound) Error() string {
	return fmt.Sprintf("service not found: %s", e.Name)
}

// EnvListener is notified when the global environment changes (setenv/unsetenv).
type EnvListener interface {
	EnvEvent(varString string, override bool)
}

// ServiceSet manages all loaded services and the processing queues.
type ServiceSet struct {
	carried carriedFDs // see SetCarriedFDs

	// calendar is the set's CalendarStarter, for show; nil without one.
	calendar atomic.Pointer[CalendarStarter]

	mu             sync.RWMutex
	records        map[string]Service
	aliases        map[string]Service // provides → service mapping
	graphGen       atomic.Uint64      // see GraphGen
	cgroups        pathIndex          // by cgroup
	signalled      pathIndex          // by the cgroup it signals whole, where it does
	svcDirs        pathIndex          // by state-directory and its like
	activeServices int

	// clientRestarts counts restarts a client is in the middle of: it
	// has sent the stop (with StopFlagRestarting) and not yet the start.
	// See BeginClientRestart.
	clientRestarts atomic.Int32
	// restartEnabled and shutdownType (a ShutdownType) are set under
	// queueMu by StopAllServices but read without it, by control
	// connections through IsShuttingDown.
	restartEnabled atomic.Bool
	// bootDone: the boot service has reached STARTED (bootReadyTime is
	// set). Atomic, as ResetBootTiming clears it off the queue lock
	// while starts read it (startup.go).
	bootDone atomic.Bool
	// cgroupWrites counts the starts that wrote cgroup values
	// (cgrouplift.go). Under queueMu.
	cgroupWrites uint64
	// cgroupWriters: by cgroup, the services whose last start wrote values
	// there (cgroupWrittenIn), until slinit removes it. Under queueMu.
	cgroupWriters map[string][]*ServiceRecord
	// sliceStates: by cgroup, what was written into a slice's
	// (slicelimits.go). Under queueMu.
	sliceStates map[string]*sliceState
	// sliceLoads counts the descriptions loaded with a slice-setting.
	sliceLoads atomic.Uint64
	// bootWait is what WhenBooted holds until then.
	bootWaitMu sync.Mutex
	bootWait   []func()
	afterBoot  []func() // AfterBoot's, guarded by bootWaitMu
	// stopsLast holds the services StopAllServices pinned because they
	// are marked stops-last; they are released once everything else has
	// stopped (releaseStopsLastLocked).
	stopsLast    []Service
	shutdownType atomic.Uint32
	// finalKill is set by KillActiveServices, the shutdown's last
	// resort; no state hook is started after it (statehook.go).
	finalKill atomic.Bool

	// stopsLastBlocker is the service releaseStopsLastLocked last found
	// still running; checked first on the next call. Under queueMu.
	stopsLastBlocker Service
	// partOfGen numbers part-of restart waves (partof.go).
	partOfGen uint64
	// relNamers holds, per by-name relation, the names of the services
	// that declare it, by whom they name, so a start or stop looks at
	// those and not at every record (relations.go). Under mu.
	relNamers [relationCount]relationNamers
	// onFailureQueue holds on-failure starts until the queues are
	// drained (onfailure.go).
	onFailureQueue []onFailureStart
	// triggerLoads are the services such starts wait for (triggerload.go).
	triggerLoads map[string]*triggerLoad

	// queueMu protects the processing queues, console queue, and
	// activeServices counter, plus service-state fields mutated during
	// scheduling. It is held across entire ProcessQueues drain loops
	// and at top-level entry points (StartService, StopService, etc.)
	// so that internal callbacks (AddPropQueue, AddTransitionQueue,
	// ServiceActive, ServiceInactive) can be called without re-locking.
	// Monitor goroutines (process exit, timer expiry, daemon polling)
	// acquire it before mutating state; getters (State, PID) RLock.
	queueMu schedLock

	// Processing queues
	propQueue    []Service // propagation queue
	stopQueue    []Service // transition/stop queue
	drain        uint64    // counts processQueuesLocked (startloop.go)
	consoleQueue []Service // console access queue
	consoleHeld  bool      // a service has the console (AcquiredConsole..releaseConsole)

	// Service loader
	loader ServiceLoader

	// Logger
	logger ServiceLogger

	// Boot timing
	bootStartTime   time.Time     // when slinit started (userspace begins)
	bootReadyTime   time.Time     // when boot service reached STARTED
	bootServiceName string        // name of the boot target service
	kernelUptime    time.Duration // how long the kernel took to reach slinit on the original boot
	startUptime     time.Duration // machine uptime when THIS generation started
	softReboots     int           // soft reboots between the original boot and this generation

	// Filesystem/logging readiness flags (set by services with starts-rwfs / starts-log)
	rwReady  bool
	logReady bool

	// OnPassCSFD is called when a service with pass-cs-fd creates a socketpair.
	// The callback receives the server-end net.Conn and should spawn a control
	// connection handler. Set by the control server at startup.
	OnPassCSFD func(conn net.Conn)

	// UTMP callbacks — wired by main.go to utmp package functions.
	// Keeping these as callbacks avoids a cgo dependency in the service package.
	// They run on utmpQ's goroutine, never under queueMu (utmpqueue.go).
	OnUtmpCreate func(id, line, mode string, pid int)
	OnUtmpClear  func(id, line string)
	utmpQ        utmpQueue
	OnRWReady    func() // called when starts-rwfs service reaches STARTED; runs on utmpQ
	// OnBootReady is called once, when the boot service reaches
	// STARTED: the --ready-fd notification, the watchdog grace, the
	// console mute, the system-up hooks, ifup and rc.local.
	//
	// It runs on its own goroutine. Started() is called with queueMu
	// held, and the hooks and rc.local run for minutes at worst and may
	// call slinitctl, which needs queueMu: a direct call froze the state
	// machine for as long, and an rc.local `slinitctl start` deadlocked
	// until the rc.local timeout. Nothing in it has to happen before the
	// next queue pass.
	OnBootReady func()

	// Path-activation hooks. The loader invokes OnServiceLoaded after a
	// service description has been fully applied (so StartOnPath is
	// readable); OnServiceUnloaded fires from UnloadService. A reload
	// calls OnServiceUnloaded with the old record and configuration and
	// then OnServiceLoaded with the new ones (the same record when it is
	// updated in place), and neither when it fails or leaves the
	// start-on-path-* and start-on-mount settings unchanged: loading
	// re-arms a watch, which fires at once when its condition holds. A
	// reload that replaces the record (a type change) with those settings
	// unchanged calls OnServiceReplaced instead. All are wired by main.go
	// to a pkg/pathwatch.Watcher and a pkg/mountwatch.Watcher. Keeping
	// them as callbacks avoids importing those packages from pkg/service.
	OnServiceLoaded   func(svc Service)
	OnServiceUnloaded func(svc Service)
	OnServiceReplaced func(oldSvc, newSvc Service)
	// OnServiceRemoved fires from UnloadService only, after
	// OnServiceUnloaded: not from a reload, which unloads and loads the
	// same name, so what a monotonic timer keeps across a reload can be
	// dropped for a name that is gone.
	OnServiceRemoved func(svc Service)
	// OnServiceTimersChanged: a reload changed only the service's timers
	// (start-on-calendar*, start-on-boot-sec, start-on-unit-active-sec),
	// not its path or mount watch, which unload + load would re-arm and
	// fire on arm.
	OnServiceTimersChanged func(svc Service)

	// OnConsoleAcquire fires from ProcessService.BringUp just before a
	// service that has RunsOnConsole (or StartsOnConsole) opens
	// /dev/console, and before the pre-start-command of one that has
	// start-when-idle. Wired by main.go to recovery.Debugger.StopOrDefer so the
	// boot debugger releases its raw-mode grip on the tty BEFORE the
	// child inherits it — otherwise interactive shells (bash --login)
	// capture our raw termios as their "original" and can't ever get
	// echo back. Called at most once per process spawn; the callback
	// itself must be idempotent because service restarts fire it again.
	// It runs with the scheduling lock held, so it must not block.
	OnConsoleAcquire func()

	// OnConfirmSpawn fires from ProcessService.BringUp at the very start
	// of every service activation, giving the operator a [y/n] gate
	// before each fork+exec — systemd.confirm_spawn parity. Return true
	// to proceed with the start (default behavior when unset), false to
	// skip the start (BringUp returns false → the state machine treats
	// it as a failed start). Wired by main.go when kernel cmdline has
	// slinit.confirm-spawn. Slows boot dramatically — intended for
	// diagnosing which service is misbehaving.
	OnConfirmSpawn func(name string) bool

	// crashPaused, when true, freezes every callBringUp invocation.
	// Set by SetCrashPause during the crash-shell drop so a running
	// tty svc (with restart=yes) does not respawn its shell while the
	// crash-shell holds /dev/console — two shells reading the same
	// tty race for keystrokes and the operator sees interleaved
	// nonsense. atomic so pkg/shutdown can flip it from the crash
	// goroutine without grabbing queueMu (which the event loop may
	// hold at panic time).
	crashPaused atomic.Bool

	// OnSystemAction is wired by main to the event loop's shutdown
	// initiator. It fires when a service's configured failure-action /
	// success-action triggers a system-level transition (reboot,
	// poweroff, halt, supervisor exit). Keeping it a callback avoids
	// pulling pkg/eventloop into pkg/service.
	//
	// It runs on its own goroutine. Stopped() is called with queueMu
	// held, and the shutdown it starts takes queueMu to stop every
	// service, so a direct call deadlocked the daemon: every
	// success-action, failure-action and start-limit-action logged
	// "Shutting down" and froze PID 1 there, SIGTERM included.
	//
	// exitStatus is the status an ActionExit gives slinit, -1 for none,
	// or ExitStatusNoneOnFailure for none on a failure.
	OnSystemAction func(action SystemAction, rebootArg string, exitStatus int)
	// actionMu guards OnSystemAction's handover (SetOnSystemAction) and
	// pendingActions: actions a service fired before main wired the
	// callback, which it does only after the boot services are started.
	// A boot service that failed at once (a command that does not
	// exist) lost its failure-action that way.
	actionMu       sync.Mutex
	pendingActions []pendingAction

	// Global daemon-level environment (from --env-file/-e)
	// Protected by envMu for concurrent access from control socket goroutines.
	// globalEnvVer is bumped on every mutation; readers cache (snapshot, ver)
	// and skip re-copy if version matches.
	envMu          sync.Mutex
	globalEnv      []string
	globalEnvVer   uint64         // monotonically increasing version
	globalEnvSnap  []string       // cached snapshot
	globalEnvSnapV uint64         // version of cached snapshot
	globalEnvIdx   map[string]int // key → index in globalEnv for O(1) lookup
	envListeners   []EnvListener
	// operatorEnv holds the keys set through GlobalSetEnv (setenv-global,
	// or a snapshot restore replaying one), as opposed to those the
	// env-file supplied: only these are operator intent to carry across
	// a soft reboot.
	operatorEnv map[string]struct{}

	// Parallel start limiter (from --parallel-start-limit)
	startLimiter *StartLimiter

	// Dynamic-user UID pool. Lazily created on first dynamic-user=yes
	// service so set-ups that never use the feature pay nothing.
	uidPool *UIDPool

	// Shared log multiplexers: logger service name → mux.
	//
	// Guarded by muxMu. The map is written from the loader
	// (DirLoader.setupSharedLogger, on a service load) and read from the
	// start path (ScriptedService.BringUp), which are different
	// goroutines — one per control connection for the first, the state
	// machine for the second. Whether an outer lock happens to serialise
	// every pair of callers today was not the thing to rely on: all
	// three of slinit's recorded map-race kernel panics were accidentally
	// safe until a new caller appeared, and this map is cold enough that
	// a mutex costs nothing.
	muxMu          sync.Mutex
	sharedLogMuxes map[string]*SharedLogMux

	// Default cgroup base path (from --cgroup-path/-b)
	defaultCgroupPath string
	// sliceRoot is the cgroup a slice setting is made under:
	// /sys/fs/cgroup for the system instance (the zero value), the
	// instance's own delegated cgroup for a user one, as systemd --user
	// makes its slices under user@UID.service. Empty: an instance
	// with no cgroup it may write, whose services stay in its own.
	sliceRoot atomic.Pointer[string] // nil: /sys/fs/cgroup; "": off
	// cgroupFinder sets the two when no cgroup file system was there at
	// start; true once it was. Under queueMu.
	cgroupFinder func() bool
	// cgroupTop is the highest cgroup whose controllers this instance may
	// hand down; "" when the hierarchy is another manager's.
	cgroupTop string
	// cgroupVacate is process.CgroupLevels.Vacate for it, nil when slinit
	// has moved nothing out of it.
	cgroupVacate func() bool

	// Default CPU affinity (from --cpu-affinity/-a)
	defaultCPUAffinity []uint
	// managerSecurebits are added to every service's own securebits
	// (slinit --securebits). Applied by slinit-runner, so setting them
	// routes every service through it.
	managerSecurebits uint32

	// Path to slinit-runner, used to wrap commands that configure
	// mlockall(2) or set_mempolicy(2). Empty means "no helper found,
	// fall back to ignoring those settings".
	runnerPath string
	inetdPath  string
	ctlPath    string // slinitctl, for bus-name

	// Ready notification fd (from --ready-fd/-F), -1 if unset
	readyFD int

	// Notification channel: signaled when a service becomes inactive
	inactiveCh chan struct{}

	// activeProfile is the currently active profile name (runsvchdir
	// analogue). Empty string means "no profile filter active" —
	// every service that boots is eligible regardless of its
	// profile tags. Set at boot via --active-profile and mutated at
	// runtime via ActivateProfile.
	activeProfile string

	// restartLog counts the service restarts the supervisor drives, by
	// the second, used by the heartbeat reporter to compute a "restart
	// rate" health signal. Entries over restartLogHorizon are pruned by
	// NoteRestart. Protected by mu.
	restartLog []restartCount

	// watchdogMisses counts every watchdog-triggered restart across
	// the daemon's lifetime. Incremented atomically so the heartbeat
	// reader doesn't need to hold mu.
	watchdogMisses atomic.Uint64

	// restartsTotal counts every supervisor-driven restart since the
	// daemon started, alongside restartLog's one-hour window: a metric
	// that a scraper rates itself has to be monotonic.
	restartsTotal atomic.Uint64

	// operatorStopped records that someone asked for a service to be
	// stopped over the control socket. Container mode reads it to tell
	// a requested teardown from a collapse: both end with nothing
	// running, but only one of them is a failure.
	operatorStopped atomic.Bool

	// managedOOM is the managed-oom monitor (oomd.go).
	managedOOM oomMonitor
}

// NewServiceSet creates a new ServiceSet.
func NewServiceSet(logger ServiceLogger) *ServiceSet {
	ss := &ServiceSet{
		records:        make(map[string]Service),
		aliases:        make(map[string]Service),
		sharedLogMuxes: make(map[string]*SharedLogMux),
		logger:         logger,
		readyFD:        -1,
		// Created here, not on first InactiveCh call: the boot cascade
		// runs before the event loop, and a boot service that dies in
		// that gap must leave its notification buffered for Run.
		inactiveCh: make(chan struct{}, 1),
	}
	ss.restartEnabled.Store(true)
	return ss
}

// SetLoader sets the service loader for this set.
func (ss *ServiceSet) SetLoader(loader ServiceLoader) {
	ss.loader = loader
}

// FindService locates an existing service by name or alias (provides).
// If findPlaceholders is false, placeholder services are excluded.
func (ss *ServiceSet) FindService(name string, findPlaceholders bool) Service {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	svc, ok := ss.records[name]
	if !ok {
		// Check aliases
		svc, ok = ss.aliases[name]
		if !ok {
			return nil
		}
	}
	if !findPlaceholders && svc.Type() == TypePlaceholder {
		return nil
	}
	return svc
}

// LoadService loads a service (and its dependencies) by name.
func (ss *ServiceSet) LoadService(name string) (Service, error) {
	if svc := ss.FindService(name, false); svc != nil {
		return svc, nil
	}
	if ss.loader != nil {
		return ss.loader.LoadService(name)
	}
	return nil, &ServiceNotFound{Name: name}
}

// PrepareLoad has the loader do beforehand what a load of name, or with
// reload a reload, would otherwise do under the graph lock and can take
// long: run init.d scripts for their dependencies. Call it without the
// lock, before the load.
func (ss *ServiceSet) PrepareLoad(name string, reload bool) {
	if !reload && ss.FindService(name, false) != nil {
		return
	}
	if p, ok := ss.loader.(interface{ PrepareLoad(string, bool) }); ok {
		p.PrepareLoad(name, reload)
	}
}

// StopLoadScripts has the loader end what PrepareLoad and loads run, and run
// no more, for good: a shutdown is not taken back. It takes no lock, as a
// load that waits for a script holds the graph lock.
func (ss *ServiceSet) StopLoadScripts() {
	if s, ok := ss.loader.(interface{ StopScripts() }); ok {
		s.StopScripts()
	}
}

// GetLoader returns the service loader.
func (ss *ServiceSet) GetLoader() ServiceLoader { return ss.loader }

// ReplaceService atomically replaces an old service with a new one in the
// set. It does nothing, and reports false, if oldSvc is no longer what
// the set holds under its name: replacing it then would bring back a
// name that was unloaded, or overwrite a newer object.
func (ss *ServiceSet) ReplaceService(oldSvc, newSvc Service) bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.records[oldSvc.Name()] != oldSvc {
		return false
	}
	// Remove old alias
	if alias := oldSvc.Record().Provides(); alias != "" && alias != newSvc.Record().Provides() {
		ss.dropAliasLocked(alias, oldSvc)
	}
	// An alias registered for the service otherwise (a systemd alias
	// symlink the loader followed) moves to the replacement.
	for a, s := range ss.aliases {
		if s == oldSvc {
			ss.aliases[a] = newSvc
		}
	}
	ss.records[oldSvc.Name()] = newSvc
	ss.notePaths(oldSvc)
	ss.notePaths(newSvc)
	ss.graphGen.Add(1)
	ss.indexRelationsLocked(newSvc)
	// Register new alias
	if alias := newSvc.Record().Provides(); alias != "" {
		ss.aliases[alias] = newSvc
	}
	return true
}

// GraphGen changes whenever a dependency edge is added or removed, or a
// service joins the set, leaves it or takes another's place.
func (ss *ServiceSet) GraphGen() uint64 { return ss.graphGen.Load() }

// AddService adds a service to the set. If the service has a provides
// alias, it is also registered for lookup by alias name.
func (ss *ServiceSet) AddService(svc Service) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if old := ss.records[svc.Name()]; old != nil {
		ss.notePaths(old)
	}
	ss.records[svc.Name()] = svc
	ss.notePaths(svc)
	ss.graphGen.Add(1)
	ss.indexRelationsLocked(svc)
	if alias := svc.Record().Provides(); alias != "" {
		ss.aliases[alias] = svc
	}
}

// RegisterAlias registers a provides alias for a service.
func (ss *ServiceSet) RegisterAlias(alias string, svc Service) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.aliases[alias] = svc
}

// UnregisterAlias drops a provides alias, if it still names svc.
func (ss *ServiceSet) UnregisterAlias(alias string, svc Service) {
	if alias == "" {
		return
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.dropAliasLocked(alias, svc)
}

// dropAliasLocked takes alias from svc, if svc has it: another service
// may provide the same name and have it since. One that still provides it
// gets it back. Caller holds mu.
func (ss *ServiceSet) dropAliasLocked(alias string, svc Service) {
	if ss.aliases[alias] != svc {
		return
	}
	delete(ss.aliases, alias)
	for _, s := range ss.records {
		if s != svc && s.Record().Provides() == alias {
			ss.aliases[alias] = s
			return
		}
	}
}

// RemoveService removes a service from the set.
func (ss *ServiceSet) RemoveService(svc Service) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if old := ss.records[svc.Name()]; old != nil {
		ss.notePaths(old)
	}
	delete(ss.records, svc.Name())
	ss.graphGen.Add(1)
	ss.unindexRelationsLocked(svc.Name())
	// Every alias naming it: none may outlive the service.
	for a, s := range ss.aliases {
		if s == svc {
			ss.dropAliasLocked(a, svc)
		}
	}
}

// notice logs at the level notice where the logger has it, as PID 1's does.
func (ss *ServiceSet) notice(format string, args ...any) {
	if l, ok := ss.logger.(interface{ Notice(string, ...any) }); ok {
		l.Notice(format, args...)
		return
	}
	ss.logger.Info(format, args...)
}

// UnloadService removes a service from the set after cleaning up all dependency links.
// The service must be STOPPED before calling this.
//
// Takes the graph lock: PrepareForUnload splices this service out of
// every neighbour's slice, and both callers — the unload control handler
// and the service-directory watcher's Disappeared callback — run on
// goroutines that hold nothing. Nothing calls this from inside the lock.
//
// A producer whose log consumer stays loaded leaves a placeholder that
// keeps the output pipe and the consumer link, so the consumer's input
// survives and the producer, loaded again, takes both back (dinit's
// unload_service). Otherwise the pipe is closed here. Unloading a
// consumer whose producer is a placeholder removes that placeholder too:
// nothing refers to it any more.
func (ss *ServiceSet) UnloadService(svc Service) {
	ss.unloadService(svc, nil)
}

// UnloadServiceIfLone unloads svc only if it is STOPPED, nothing but
// ordering links refer to it (HasLoneRef), and held, when non-nil, reports
// no control client holding it. All three are checked under the graph
// lock that the unload and the removal from the set take, so no
// dependent can attach and no client can take a handle in between (a
// client allocating one re-checks, under the same lock, that the service
// is still in the set). A command of its sockets that still runs refuses it
// too. It reports whether the service was unloaded.
// This is the gate the unload control command applies; a caller that
// skips it strips a hard dependency from every dependent, which then
// starts without it.
func (ss *ServiceSet) UnloadServiceIfLone(svc Service, held func(Service) bool) bool {
	return ss.unloadService(svc, func() bool {
		return svc.State() == StateStopped && svc.Record().HasLoneRef(0) &&
			(held == nil || !held(svc))
	})
}

// unloadService is UnloadService's body; when allowed is non-nil it is
// asked, under queueMu, whether the unload may go ahead.
func (ss *ServiceSet) unloadService(svc Service, allowed func() bool) bool {
	rec := svc.Record()
	var ph *PlaceholderService
	var orphan *PlaceholderService

	ss.queueMu.Lock()
	if allowed != nil && !allowed() {
		ss.queueMu.Unlock()
		return false
	}
	// A state hook's completion still refers to the service: not
	// expected (the service cannot be STOPPED meanwhile), refused all
	// the same.
	if stateHookBusy(svc) {
		ss.queueMu.Unlock()
		ss.logger.Error("Service '%s': not unloaded: a hook of it still runs", svc.Name())
		return false
	}
	// Nor may a command of its sockets run on: a service loaded again under
	// the name would not wait for it, and a socket-post-stop-command that
	// removes the socket's file took that service's.
	if p, ok := svc.(*ProcessService); ok && p.socketHookHoldsLocked() {
		ss.queueMu.Unlock()
		return false
	}
	if consumer := rec.logConsumer; consumer != nil {
		ph = NewPlaceholderService(ss, svc.Name())
		r, w := rec.TransferOutputPipe()
		ph.SetOutputPipeFDs(r, w)
		ph.logConsumer = consumer
		consumer.Record().consumerFor = ph
		rec.logConsumer = nil
	}
	if p, ok := rec.consumerFor.(*PlaceholderService); ok {
		orphan = p
	}
	rec.PrepareForUnload()
	rec.unloadDynamicUID()
	ss.releaseOrphanUIDs(rec)
	rec.CloseOutputPipe()
	if rec.fdStore != nil {
		rec.fdStore.Close() // file-descriptor-store-preserve = yes kept it
	}
	if orphan != nil {
		orphan.CloseOutputPipe()
	}
	ss.processQueuesLocked()
	// Removed from the set before the lock is let go, so a lookup made
	// under the lock sees the service either loaded or gone, never
	// unloaded but still listed.
	ss.RemoveService(svc)
	if orphan != nil {
		ss.RemoveService(orphan)
	}
	if ph != nil {
		ss.AddService(ph)
	}
	muxes := ss.dropSharedLoggerLocked(rec)
	ss.queueMu.Unlock()

	for _, m := range muxes {
		m.Close() // waits for its readers, so not under the lock
	}

	if ss.OnServiceUnloaded != nil {
		ss.OnServiceUnloaded(svc)
	}
	if ss.OnServiceRemoved != nil {
		ss.OnServiceRemoved(svc)
	}
	return true
}

// CloseStoredFDs drops the descriptors that stopped services had stored and
// kept (file-descriptor-store-preserve), for a process about to exec.
func (ss *ServiceSet) CloseStoredFDs() {
	for _, svc := range ss.ListServices() {
		if store := svc.Record().FDStore(); store != nil {
			store.Close()
		}
	}
	for _, name := range ss.CarriedFDServices() {
		ss.DropCarriedFDs(name)
	}
}

// ListServices returns all loaded services.
func (ss *ServiceSet) ListServices() []Service {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	result := make([]Service, 0, len(ss.records))
	for _, svc := range ss.records {
		// A placeholder is not a loaded service (dinit's list skips it too).
		if svc.Type() == TypePlaceholder {
			continue
		}
		result = append(result, svc)
	}
	return result
}

// StartService starts a service and processes queues.
func (ss *ServiceSet) StartService(svc Service) {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	svc.Start()
	ss.processQueuesLocked()
}

// StartServiceUnlessShuttingDown is StartService, then PinStartService
// when pin is set, for a control connection: it refuses, returning
// false, once a shutdown has begun. The check is made under the same
// hold of queueMu as the start, because StopAllServices begins the
// shutdown under queueMu: a start checked before it and made after it
// would leave the service explicitly active (and pinned) with nothing
// left to stop it, and the shutdown waiting for it until its timeout.
func (ss *ServiceSet) StartServiceUnlessShuttingDown(svc Service, pin bool) bool {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	if ss.IsShuttingDown() {
		return false
	}
	svc.Start()
	ss.processQueuesLocked()
	if pin {
		svc.PinStart()
		ss.processQueuesLocked()
	}
	return true
}

// StartActivated is StartService for a start slinit makes on its own
// (path activation, mount activation, cmd/slinit): once a shutdown has
// begun it starts nothing and returns false, as auto-restart, upholds,
// the calendar and on-failure do not start either. A start made after
// StopAllServices is in nothing the shutdown stops: the service stayed
// active, and the shutdown waited for it until the emergency timeout.
// Path activation re-arms when its service stops, so the shutdown's own
// stop fired it whenever the path was still there. Checked under the
// same hold of queueMu as the start (see StartServiceUnlessShuttingDown).
func (ss *ServiceSet) StartActivated(svc Service) bool {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	if ss.IsShuttingDown() {
		return false
	}
	svc.Start()
	ss.processQueuesLocked()
	return true
}

// WakeService starts a service without marking it active (re-attaches to
// active dependents). Returns false if no active dependents were found,
// and once a shutdown has begun: a stops-last dependent is up then until
// all else has stopped, and would wait for what was woken, which it
// holds. Checked under the same hold of queueMu as the start (see
// StartServiceUnlessShuttingDown).
func (ss *ServiceSet) WakeService(svc Service) bool {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	if ss.IsShuttingDown() {
		return false
	}
	ok := svc.Record().Wake()
	ss.processQueuesLocked()
	return ok
}

// StopService stops a service and processes queues. It is the stop or
// restart asked of the service itself, so its propagates-stop-to
// reaches its targets, whatever state it is in (stopprop.go).
func (ss *ServiceSet) StopService(svc Service) {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	ss.dropTriggerStarts(svc)
	svc.Stop(true)
	ss.propagateStop(svc)
	ss.processQueuesLocked()
}

// RestartService restarts a started service by request, as dinit's
// restart() does: it keeps its hold on its dependencies and the hold of
// whatever wants it, and the hard dependents that were up stop with it
// and start again after it. restart-delay does not apply. One that is
// still starting is started over, after the start under way where that
// cannot be interrupted, and one that waits out its restart delay is
// started now: the dependents that wait for it go on waiting. False when
// there is nothing to restart that way (stopped, pinned started, or a
// shutdown has begun): the caller stops and starts it. gen tells
// RestartProgress which start came before.
func (ss *ServiceSet) RestartService(svc Service) (gen uint64, ok bool) {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	r := svc.Record()
	// One asked for already and still on its stop half: join it. Stopped
	// and started now, its dependents would stay down.
	if !ss.IsShuttingDown() && r.state.Load() == StateStopping && r.restarting &&
		r.desired.Load() == StateStarted && !r.pinnedStopped && !r.IsStartPinned() {
		return r.startGen.Load(), true
	}
	if ss.IsShuttingDown() || r.desired.Load() != StateStarted || r.pinnedStopped || r.IsStartPinned() {
		return 0, false
	}
	st := r.state.Load()
	if st != StateStarted && st != StateStarting && !(st == StateStopped && r.restartPending) {
		return 0, false
	}
	gen = r.startGen.Load()
	// What a start by request does besides starting (Start, StartOnce).
	r.onceRun = false
	r.notApplied = nil
	r.tellNext(nil) // the new run is this request's
	if st == StateStopped {
		r.resetRestartCounts()
		r.doStart()
		ss.processQueuesLocked()
		return gen, true
	}
	if st == StateStarting {
		r.restartStarting()
	} else {
		r.MarkRestarting()
		r.Restart()
	}
	ss.propagateStop(svc)
	ss.processQueuesLocked()
	if r.desired.Load() == StateStopped && r.startGen.Load() == gen {
		// propagates-stop-to names a service this one depends on, and
		// its stop took this one along for good. A start brings both
		// back (stopprop.go), and does not take that stop back.
		for _, dep := range r.dependsOn {
			if d := dep.To.Record(); dep.IsHard() && d.state.Load() == StateStopping && d.desired.Load() == StateStopped {
				d.MarkRestarting()
			}
		}
		svc.Start()
		ss.processQueuesLocked()
	}
	return gen, true
}

// RestartProgress reports whether a restart by RestartService stands, so
// that it needs no start: one would run a second time a service that has
// finished already, or failed to start. False when something stopped the
// service for good; a start is a new one then. When the start is over, tell
// is called with how it ended, before the graph lock is let go: the event
// went out while the client was still at the stop.
func (ss *ServiceSet) RestartProgress(svc Service, gen uint64, tell func(ServiceEvent)) bool {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	r := svc.Record()
	if r.startGen.Load() != gen {
		if r.startFailed {
			tell(EventFailedStart)
			return true
		}
		if !r.startedTime.Before(r.startRequestTime) {
			tell(EventStarted)
			return true
		}
	}
	return r.desired.Load() == StateStarted && (r.state.Load() != StateStopped || r.restartPending)
}

// ForceStopService force-stops a service and all its dependents.
//
// The stop comes first, as in dinit's control.cc (stop(true) then
// forced_stop()): it drops the explicit activation and sets the desired
// state to STOPPED. ForcedStop alone left both, so a restart = yes
// service, or one a dependent held, was restarted rather than stopped.
func (ss *ServiceSet) ForceStopService(svc Service) {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	ss.dropTriggerStarts(svc)
	svc.Stop(true)
	svc.Record().ForcedStop()
	ss.propagateStop(svc)
	ss.processQueuesLocked()
}

// PinStartService pins the service in started state and drains the
// resulting dept_pinned_started propagation atomically. Mirrors dinit's
// control layer convention where `pin_start()` is always paired with
// `process_queues()` (see dinit control.cc). Without this drain, a
// racing `Stop(dep)` observes stale `deptPinnedStarted=false` on the
// dep and wedges it in STOPPING because Stop's `IsStartPinned()` check
// returns false before propagation has reached the dep. Callers must
// use this wrapper rather than raw `svc.PinStart()` unless they are
// already inside a queueMu-held region and manually call
// processQueuesLocked() before releasing the lock.
func (ss *ServiceSet) PinStartService(svc Service) {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	svc.PinStart()
	ss.processQueuesLocked()
}

// UnpinService clears both start and stop pins and drains the resulting
// propagation atomically. Same rationale as PinStartService — an
// interleaved Stop/Start on a former dep would see stale pin state.
func (ss *ServiceSet) UnpinService(svc Service) {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	svc.Unpin()
	ss.processQueuesLocked()
}

// The wrappers below give a caller outside the event loop — a control
// connection, the boot-time pin replay, snapshot restore — the same
// footing as StartService: the change is made under queueMu and what it
// queued is drained before the lock is let go. Called bare, they raced
// the event loop on the service's fields and on the queues themselves
// (Stop reaches AddPropQueue; SetTrigger can run Started).

// ReleaseService removes the service's explicit activation, stopping it
// if nothing else requires it (`slinitctl release`).
func (ss *ServiceSet) ReleaseService(svc Service) {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	ss.dropTriggerStarts(svc)
	// Nothing to release of one that is stopping for good: stopped once
	// more, it would take along what is to start again after it.
	if r := svc.Record(); r.startExplicit || r.state.Load() != StateStopping || r.desired.Load() != StateStopped {
		svc.Stop(false)
	}
	ss.processQueuesLocked()
}

// PinStopService pins the service in the stopped state.
func (ss *ServiceSet) PinStopService(svc Service) {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	svc.PinStop()
}

// SetTriggerService sets or clears a triggered service's trigger; set
// while the service is STARTING, it completes the start.
func (ss *ServiceSet) SetTriggerService(svc *TriggeredService, triggered bool) {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	svc.SetTrigger(triggered)
	ss.processQueuesLocked()
}

// ResetFailedService clears the service's failed flag.
func (ss *ServiceSet) ResetFailedService(svc Service) {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	svc.Record().ResetFailed()
}

// MarkRestartingService records that a start follows the coming stop
// (see MarkRestarting). A service already STOPPED has no stop coming:
// the caller checked its state without this lock, and the stop may have
// finished since. Marked then, nothing would clear the flag (no Stopped
// or Started follows when the start never comes), and the service's
// next, unrelated stop would run as a restart's: uninterruptible, its
// part-of members left up, its fd store kept.
func (ss *ServiceSet) MarkRestartingService(svc Service) {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	if svc.State() == StateStopped {
		return
	}
	svc.Record().MarkRestarting()
	svc.Record().restartStop = true
}

// SignalService sends sig to the service's process (`slinitctl signal`,
// reload-signal), or runs its control-command-<SIG> when one is set. The
// pid is read and signalled under queueMu, the lock its exit handler
// clears it under, so the signal cannot reach a pid the service has
// already let go of; a control command is run after the lock is let go,
// since it can take up to the hook timeout. hasPID is false, and nothing
// is sent, when the service has no process.
func (ss *ServiceSet) SignalService(svc Service, sig syscall.Signal) (hasPID bool, err error) {
	return ss.signalService(svc, sig, false)
}

// SignalServiceMain is SignalService for the main process alone
// (`slinitctl kill --kill-whom=main`). Once that has ended, what is left of
// an exit-type = cgroup service is not signalled.
func (ss *ServiceSet) SignalServiceMain(svc Service, sig syscall.Signal) (hasPID bool, err error) {
	return ss.signalService(svc, sig, true)
}

func (ss *ServiceSet) signalService(svc Service, sig syscall.Signal, mainOnly bool) (hasPID bool, err error) {
	ss.queueMu.Lock()
	var run func()
	if r := svc.Record(); r.hasExited() {
		// What the process left in the service's cgroup (remain-after-exit).
		if path := r.OwnCgroupPath(); path != "" && !mainOnly && !r.Flags.SignalProcessOnly {
			if left, _ := cgroupProcesses(path); left {
				hasPID, err = true, process.KillCgroup(path, sig)
			}
		}
	} else if ps, ok := svc.(*ProcessService); ok {
		run, hasPID, err = ps.signalWithControl(sig, mainOnly || ps.Flags.SignalProcessOnly)
	} else if pid := svc.PID(); pid > 0 {
		hasPID, err = true, syscall.Kill(pid, sig)
	}
	ss.queueMu.Unlock()
	if run != nil {
		run()
	}
	return hasPID, err
}

// PauseService stops the service's process with SIGSTOP, or runs its
// control-command-STOP (`slinitctl pause`). It reports false if there is
// no process or it is already paused. Locking as SignalService.
func (ss *ServiceSet) PauseService(svc *ProcessService) bool {
	ss.queueMu.Lock()
	run, ok := svc.pause()
	ss.queueMu.Unlock()
	if run != nil {
		run()
	}
	return ok
}

// ContinueService resumes a paused service with SIGCONT, or runs its
// control-command-CONT (`slinitctl continue`). It reports false if there
// is no process or it is not paused. Locking as SignalService.
func (ss *ServiceSet) ContinueService(svc *ProcessService) bool {
	ss.queueMu.Lock()
	run, ok := svc.resume()
	ss.queueMu.Unlock()
	if run != nil {
		run()
	}
	return ok
}

// StartOnceService starts the service for one run, not restarted when
// it stops (`slinitctl once`). Its restart setting is left alone: the
// next ordinary start restores it.
//
// It refuses, returning false, once a shutdown has begun, checking under
// the same hold of queueMu for the reason StartServiceUnlessShuttingDown
// gives.
func (ss *ServiceSet) StartOnceService(svc Service) bool {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	if ss.IsShuttingDown() {
		return false
	}
	svc.Record().StartOnce()
	ss.processQueuesLocked()
	return true
}

// StopAllServices stops all services (for shutdown).
func (ss *ServiceSet) StopAllServices(shutdownType ShutdownType) {
	ss.StopLoadScripts()
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	// The snapshot is taken under queueMu (then ss.mu, the order
	// releaseStopsLastLocked uses), in the same hold that marks the
	// shutdown. Taken before it, a service loaded and started between
	// the two (StartServiceUnlessShuttingDown saw no shutdown yet) was
	// missing from the list and never stopped: the shutdown waited out
	// its timeout for it.
	ss.mu.RLock()
	snapshot := make([]Service, 0, len(ss.records))
	for _, svc := range ss.records {
		snapshot = append(snapshot, svc)
	}
	ss.mu.RUnlock()
	// The type first: whoever sees the shutdown sees its type.
	ss.shutdownType.Store(uint32(shutdownType))
	ss.restartEnabled.Store(false)
	ss.triggerLoads = nil // not waited for
	// Shutting down: startup-* cgroup values hold again, as systemd's
	// do in MANAGER_STOPPING.
	ss.retuneStartupCgroups(true, snapshot)
	ss.stopsLast, ss.stopsLastBlocker = nil, nil
	for _, svc := range snapshot {
		rec := svc.Record()
		if rec.Flags.StopsLast && svc.State() != StateStopped {
			// Hold it, and through the pin its hard dependencies, until
			// the rest are down. An operator's pin is dropped as for
			// any other service, then replaced by this one.
			svc.Unpin()
			rec.PinStart()
			svc.Stop(false)
			ss.stopsLast = append(ss.stopsLast, svc)
			continue
		}
		svc.Stop(false)
		svc.Unpin()
	}
	if len(ss.stopsLast) > 0 {
		ss.drainQueuesLocked() // the pins reach the hard dependencies
		ss.dropSoftHoldsOfPinned(snapshot)
	}
	ss.processQueuesLocked()
}

// dropSoftHoldsOfPinned releases what the services a shutdown keeps until
// last, those stops-last and their hard dependencies, hold by a soft
// dependency. The pin does not cover it, so it is among the services that
// stop first; but held by one that waits for it to stop, it never did, and
// the shutdown waited out its timeout. Caller holds queueMu.
func (ss *ServiceSet) dropSoftHoldsOfPinned(svcs []Service) {
	for _, svc := range svcs {
		rec := svc.Record()
		if !rec.IsStartPinned() {
			continue
		}
		for _, dep := range rec.dependsOn {
			to := dep.To.Record()
			if dep.IsHard() || !dep.HoldingAcq || to.IsStartPinned() {
				continue
			}
			dep.HoldingAcq = false
			to.Release(true)
		}
	}
}

// dropSoftHoldsOn is dropSoftHoldsOfPinned for svc, which came to be held so
// only after the shutdown began: another service kept until last pinned it,
// and has failed since, or it was started for one that was still starting.
// svc may be only what such a service depends on, so the ones that hold it
// are looked at too. seen has those done. Reports whether it let go of
// anything. Caller holds queueMu.
func (ss *ServiceSet) dropSoftHoldsOn(svc Service, seen map[Service]bool) bool {
	rec := svc.Record()
	if seen[svc] || rec.desired.Load() == StateStopped {
		return false // done, or on its way down
	}
	seen[svc] = true
	dropped := false
	for _, dept := range rec.dependents {
		if !dept.IsHard() && dept.HoldingAcq && dept.From.Record().IsStartPinned() {
			dept.HoldingAcq = false
			rec.Release(true)
			dropped = true
		} else if dept.HoldingAcq && !dept.From.Record().IsStartPinned() && ss.dropSoftHoldsOn(dept.From, seen) {
			dropped = true
		}
	}
	return dropped
}

// releaseStopsLastLocked unpins the stops-last services once every
// other service has stopped, so they and their dependencies stop in
// turn. It reports whether it released anything (or let go of one it waits
// for: dropSoftHoldsOn). Caller holds queueMu.
//
// It runs on every queue pass of a shutdown, and the scan of every
// record made that O(N^2) over the shutdown. So the service the last
// scan stopped at is checked first: if it is still a record of the set,
// not held, not dependency-pinned and not STOPPED, it is a record the
// scan would stop at too, and the answer is the scan's (false). In
// every other case the scan runs as before, so the result is always
// the scan's.
func (ss *ServiceSet) releaseStopsLastLocked() bool {
	if len(ss.stopsLast) == 0 {
		return false
	}
	if b := ss.stopsLastBlocker; b != nil {
		rec := b.Record()
		if !rec.deptPinnedStarted && rec.state.Load() != StateStopped && !slices.Contains(ss.stopsLast, b) {
			ss.mu.RLock()
			inSet := ss.records[b.Name()] == b
			ss.mu.RUnlock()
			if inSet {
				return ss.dropSoftHoldsOn(b, map[Service]bool{})
			}
		}
	}
	held := map[Service]bool{}
	for _, svc := range ss.stopsLast {
		held[svc] = true
	}
	ss.mu.RLock()
	for _, svc := range ss.records {
		rec := svc.Record()
		if held[svc] || rec.deptPinnedStarted {
			continue
		}
		if rec.state.Load() != StateStopped {
			ss.mu.RUnlock()
			ss.stopsLastBlocker = svc
			return ss.dropSoftHoldsOn(svc, map[Service]bool{})
		}
	}
	ss.mu.RUnlock()
	release := ss.stopsLast
	ss.stopsLast, ss.stopsLastBlocker = nil, nil
	for _, svc := range release {
		svc.Unpin()
		svc.Stop(false)
	}
	return true
}

// --- Queue management ---

// AddPropQueue adds a service to the propagation queue.
func (ss *ServiceSet) AddPropQueue(svc Service) {
	rec := svc.Record()
	if !rec.InPropQueue {
		rec.InPropQueue = true
		ss.propQueue = append(ss.propQueue, svc)
	}
}

// AddTransitionQueue adds a service to the transition queue.
func (ss *ServiceSet) AddTransitionQueue(svc Service) {
	rec := svc.Record()
	if !rec.InStopQueue {
		rec.InStopQueue = true
		ss.stopQueue = append(ss.stopQueue, svc)
	}
}

// ProcessQueues drains both propagation and transition queues until empty.
// This is the public entry point — it acquires queueMu. Internal callers
// that already hold queueMu must use processQueuesLocked instead.
func (ss *ServiceSet) ProcessQueues() {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	ss.processQueuesLocked()
}

// processQueuesLocked is the core scheduling loop. Caller must hold queueMu.
func (ss *ServiceSet) processQueuesLocked() {
	for {
		ss.drainQueuesLocked()
		if ss.startQueuedOnFailure() {
			continue
		}
		if !ss.releaseStopsLastLocked() {
			ss.drain++ // a start asked for from now on is in the next
			return
		}
	}
}

// drainQueuesLocked runs the propagation and transition queues until
// both are empty.
func (ss *ServiceSet) drainQueuesLocked() {
	for len(ss.propQueue) > 0 || len(ss.stopQueue) > 0 {
		// Drain the propagation queue until it is empty, including
		// whatever the propagations themselves queue, before running a
		// transition — dinit's process_queues() does the same (inner
		// while over prop_queue). One pass over a snapshot let a
		// transition run while a release was still queued: the
		// dependency reached STOPPED still counted as required, and the
		// later release found it STOPPED and never uncounted it.
		for len(ss.propQueue) > 0 {
			pq := ss.propQueue
			ss.propQueue = nil
			for i := range pq {
				svc := pq[i]
				pq[i] = nil // allow GC
				svc.Record().InPropQueue = false
				svc.Record().DoPropagation()
			}
		}

		if len(ss.stopQueue) > 0 {
			svc := ss.stopQueue[0]
			ss.stopQueue[0] = nil
			ss.stopQueue = ss.stopQueue[1:]
			svc.Record().InStopQueue = false
			svc.Record().ExecuteTransition()
		}
	}
	ss.stopQueue = nil
}

// --- Console queue ---

// AppendConsoleQueue adds a service to the console wait queue.
//
// When the console is free and nobody else is waiting, the new waiter
// gets it at once. Nothing else would hand it over: the queue is only
// pulled when a holder releases the console, so a starts-on-console
// service with no holder ahead of it stayed STARTING forever. dinit
// does the same on the empty-to-non-empty step, once its own console
// log has flushed — slinit's log does not hold the console.
func (ss *ServiceSet) AppendConsoleQueue(svc Service) {
	ss.consoleQueue = append(ss.consoleQueue, svc)
	if len(ss.consoleQueue) == 1 && !ss.consoleHeld {
		ss.PullConsoleQueue()
	}
}

// PullConsoleQueue dispatches the next service waiting for the console.
func (ss *ServiceSet) PullConsoleQueue() {
	if len(ss.consoleQueue) == 0 {
		return
	}
	front := ss.consoleQueue[0]
	ss.consoleQueue = ss.consoleQueue[1:]
	front.Record().AcquiredConsole()
}

// UnqueueConsole removes a service from the console queue, keeping
// the others in the order they asked for it.
func (ss *ServiceSet) UnqueueConsole(svc Service) {
	for i, s := range ss.consoleQueue {
		if s == svc {
			last := len(ss.consoleQueue) - 1
			copy(ss.consoleQueue[i:], ss.consoleQueue[i+1:])
			ss.consoleQueue[last] = nil
			ss.consoleQueue = ss.consoleQueue[:last]
			return
		}
	}
}

// --- Active service tracking ---

// ServiceActive increments the active service count.
func (ss *ServiceSet) ServiceActive(svc Service) {
	ss.activeServices++
}

// ServiceInactive decrements the active service count.
func (ss *ServiceSet) ServiceInactive(svc Service) {
	ss.activeServices--
	// Notify event loop that a service became inactive
	if ss.inactiveCh != nil {
		select {
		case ss.inactiveCh <- struct{}{}:
		default:
		}
	}
}

// BeginClientRestart records that a client has sent the stop half of a
// restart and will send the start next. slinitctl restart stops, waits
// for the stop, then starts, as two requests; in between, the service
// and whatever it took down with it (a boot target that depends on it)
// can all be stopped, and a container's slinit, which ends when nothing
// is active, ended there: `docker exec ... slinitctl restart app` killed
// the container about half the time. While a restart is pending the
// "nothing is active" exit waits (ClientRestartPending).
func (ss *ServiceSet) BeginClientRestart() { ss.clientRestarts.Add(1) }

// EndClientRestart ends what BeginClientRestart began: the start came,
// was refused, or the client went away. The event loop looks again at
// whether anything is active, as it would after a service stopped.
func (ss *ServiceSet) EndClientRestart() {
	if ss.clientRestarts.Add(-1) < 0 {
		ss.clientRestarts.Store(0)
	}
	ss.PokeInactive()
}

// PokeInactive makes the event loop look again at whether anything is
// active, as it does after a service stopped.
func (ss *ServiceSet) PokeInactive() {
	if ss.inactiveCh != nil {
		select {
		case ss.inactiveCh <- struct{}{}:
		default:
		}
	}
}

// RestartPending reports whether svc is STOPPED but waiting out a restart
// delay, still counted active.
func (ss *ServiceSet) RestartPending(svc Service) bool {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	return svc.Record().restartPending
}

// ClientRestartPending reports whether a client is between the stop and
// the start of a restart.
func (ss *ServiceSet) ClientRestartPending() bool { return ss.clientRestarts.Load() > 0 }

// CountActiveServices returns the number of active services, with those that
// are about to be loaded and started (triggerload.go).
func (ss *ServiceSet) CountActiveServices() int {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	return ss.activeServices + len(ss.triggerLoads)
}

// InactiveCh returns a channel that receives a signal when any service
// becomes inactive. The event loop selects on this to detect shutdown completion.
//
// The channel exists from NewServiceSet on. It used to be created here,
// lazily, which dropped every notification sent before the event loop
// first asked — so a boot service that exited before Run started left
// Run waiting forever.
func (ss *ServiceSet) InactiveCh() <-chan struct{} {
	return ss.inactiveCh
}

// IsShuttingDown returns true if automatic restart is disabled (shutdown in progress).
func (ss *ServiceSet) IsShuttingDown() bool {
	return !ss.restartEnabled.Load()
}

// SetCrashPause flips the crash-shell freeze flag. When true, every
// subsequent callBringUp is a no-op — services that exit (e.g. because
// pkg/shutdown.spawnCrashShell sent them SIGHUP) do not respawn. Once
// the crash-shell exits and CrashRecovery proceeds to the emergency
// reboot, the flag is moot because the whole process is about to
// syscall.Reboot anyway. Callable from any goroutine.
func (ss *ServiceSet) SetCrashPause(paused bool) { ss.crashPaused.Store(paused) }

// IsCrashPaused reports whether the crash-shell freeze flag is set.
// callBringUp checks this before invoking the concrete BringUp so a
// pending restart can be short-circuited without racing against the
// service state machine's normal exit-handling flow.
func (ss *ServiceSet) IsCrashPaused() bool { return ss.crashPaused.Load() }

// ActiveServiceInfo holds info about a non-stopped service (for shutdown reporting).
type ActiveServiceInfo struct {
	Name  string
	State ServiceState
	PID   int
}

// GetActiveServiceInfo returns info about all services not in STOPPED state.
// Safe for concurrent use (acquires read lock).
func (ss *ServiceSet) GetActiveServiceInfo() []ActiveServiceInfo {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	result := make([]ActiveServiceInfo, 0, len(ss.records))
	for _, svc := range ss.records {
		st := svc.State()
		if st != StateStopped {
			result = append(result, ActiveServiceInfo{
				Name:  svc.Name(),
				State: st,
				PID:   svc.PID(),
			})
		}
	}
	return result
}

// KillActiveServices sends SIGKILL to all services with a valid PID.
// Used during emergency shutdown escalation.
// stopCommandGrace is how long a stop-command that is already running
// gets to finish before the immediate-kill path shoots it.
//
// `shutdown <kind> now` promises that "a service with a long
// stop-timeout cannot hold the machine up". What it is impatient with
// is a slow stop — not the cleanup script itself, which for a service
// that manages a detached daemon is the only thing that will ever stop
// that daemon. Killing it mid-flight left sleepers and supervisors
// running with their pidfiles intact, and the next boot's
// start-stop-daemon refused to start over them: one hurried reboot cost
// every later boot, until a full kernel boot cleared the orphans.
//
// A second is far more than a real stop-command needs (the ones that
// exposed this finish in milliseconds) and far less than the 10s
// default stop-timeout it stands in for, so the promise above holds.
// A variable, not a constant, so tests need not sleep for a second.
var stopCommandGrace = time.Second

// killFunc is syscall.Kill, indirected for tests.
var killFunc = syscall.Kill

func (ss *ServiceSet) KillActiveServices() {
	// Before the hooks are cancelled: a completion of one cancelled
	// here must not start another (startStateHookLocked).
	ss.finalKill.Store(true)
	ss.mu.RLock()
	var cleaning []*ScriptedService
	for _, svc := range ss.records {
		// A scripted service reports its stop-command as its PID once
		// the start command is gone (ScriptedService.PID), so without
		// this check the loop kills the cleanup instead of the
		// workload. No other service type does that: ProcessService
		// reports its main process and BGProcessService its daemon, and
		// both keep the stop-command's pid out of PID() entirely.
		sc, _ := svc.(*ScriptedService)
		if sc != nil {
			if _, stopCommand := sc.publishedPID(); stopCommand {
				cleaning = append(cleaning, sc)
				continue
			}
		}
		// A hook a transition is waiting on (pre-start, pre-stop,
		// control-command, finish-command) runs off the lock with its
		// own process group, which the kill below does not reach. It
		// is ended too, and its completion moves the service on.
		if h, ok := svc.(stateHookHolder); ok {
			h.cancelStateHook()
		}
		if ps, ok := svc.(*ProcessService); ok {
			ps.cancelSocketHook()
		}
		pid := svc.PID()
		if sc != nil {
			var stopCommand bool
			if pid, stopCommand = sc.publishedPID(); stopCommand { // begun just now
				cleaning = append(cleaning, sc)
				continue
			}
		}
		if pid > 0 {
			killFunc(pid, syscall.SIGKILL)
		}
	}
	ss.mu.RUnlock()

	if len(cleaning) == 0 {
		return
	}
	// Off the caller's goroutine: the teardown carries on killing
	// everything else while these finish. Each one re-reads its own pid
	// when the grace expires, so a stop-command that exited in the
	// meantime is not signalled at a number the kernel has since handed
	// to somebody else.
	// Read the grace once, here, and carry it in: the goroutine then
	// touches no package-level state at all, which keeps it independent
	// of anything a test does to those variables after this returns.
	grace := stopCommandGrace
	crashguard.Go("service.KillActiveServices", func() {
		time.Sleep(grace)
		for _, sc := range cleaning {
			sc.killStopCommand(grace)
		}
	})
}

// GetShutdownType returns the current shutdown type.
func (ss *ServiceSet) GetShutdownType() ShutdownType {
	return ShutdownType(ss.shutdownType.Load())
}

// --- Boot timing ---

func (ss *ServiceSet) SetBootStartTime(t time.Time)    { ss.bootStartTime = t }
func (ss *ServiceSet) SetBootServiceName(name string)  { ss.bootServiceName = name }
func (ss *ServiceSet) SetKernelUptime(d time.Duration) { ss.kernelUptime = d }

// SetStartUptime records the machine uptime at this generation's start.
// On a fresh boot it equals the kernel figure; after a soft reboot the
// two diverge, and the difference is how long the previous generation
// ran. Zero means /proc/uptime could not be read.
func (ss *ServiceSet) SetStartUptime(d time.Duration) { ss.startUptime = d }

// SetSoftReboots records how many soft reboots separate this generation
// from the original boot. Restored from the soft-reboot snapshot.
func (ss *ServiceSet) SetSoftReboots(n int) { ss.softReboots = n }

func (ss *ServiceSet) BootStartTime() time.Time    { return ss.bootStartTime }
func (ss *ServiceSet) BootReadyTime() time.Time    { return ss.bootReadyTime }
func (ss *ServiceSet) BootServiceName() string     { return ss.bootServiceName }
func (ss *ServiceSet) KernelUptime() time.Duration { return ss.kernelUptime }
func (ss *ServiceSet) StartUptime() time.Duration  { return ss.startUptime }
func (ss *ServiceSet) SoftReboots() int            { return ss.softReboots }

// ResetBootTiming resets boot timing for a fresh boot cycle (e.g., after recovery).
// Sets bootStartTime to now and clears bootReadyTime so it will be set again
// when the boot service next reaches STARTED.
func (ss *ServiceSet) ResetBootTiming() {
	ss.bootStartTime = time.Now()
	ss.bootReadyTime = time.Time{}
	ss.bootDone.Store(false)
}

// --- Global daemon settings ---

func (ss *ServiceSet) SetGlobalEnv(env []string) {
	ss.envMu.Lock()
	defer ss.envMu.Unlock()
	ss.globalEnv = env
	// Rebuild index map
	ss.globalEnvIdx = make(map[string]int, len(env))
	for i, e := range env {
		if k, _, ok := strings.Cut(e, "="); ok {
			ss.globalEnvIdx[k] = i
		}
	}
	ss.globalEnvVer++
}

// GlobalEnv returns a snapshot of the global environment.
// Uses copy-on-write: the snapshot is cached and only rebuilt when the env changes.
func (ss *ServiceSet) GlobalEnv() []string {
	ss.envMu.Lock()
	defer ss.envMu.Unlock()
	if ss.globalEnvSnapV == ss.globalEnvVer && ss.globalEnvSnap != nil {
		return ss.globalEnvSnap
	}
	snap := make([]string, len(ss.globalEnv))
	copy(snap, ss.globalEnv)
	ss.globalEnvSnap = snap
	ss.globalEnvSnapV = ss.globalEnvVer
	return snap
}

// OperatorGlobalEnv returns, as KEY=VALUE, the global variables set
// through GlobalSetEnv, leaving out those only the env-file supplied.
func (ss *ServiceSet) OperatorGlobalEnv() []string {
	ss.envMu.Lock()
	defer ss.envMu.Unlock()
	var out []string
	for _, e := range ss.globalEnv {
		if k, _, ok := strings.Cut(e, "="); ok {
			if _, op := ss.operatorEnv[k]; op {
				out = append(out, e)
			}
		}
	}
	return out
}

// ValidEnvAssignment reports whether key=value can go into a process
// environment: a non-empty key without '=' or NUL, a value without NUL.
// A key holding '=' cannot be told apart from its value once joined,
// and a NUL makes every later exec fail with EINVAL.
func ValidEnvAssignment(key, value string) bool {
	return key != "" && !strings.ContainsAny(key, "=\x00") &&
		!strings.ContainsRune(value, 0)
}

// GlobalSetEnv sets a global environment variable and notifies listeners.
// An assignment ValidEnvAssignment refuses is ignored: the index below
// is keyed by the text before the first '=', so a key containing one
// left it pointing past the slice, and the next set of that key indexed
// out of range in PID 1.
func (ss *ServiceSet) GlobalSetEnv(key, value string) {
	ss.globalSetEnv(key, value, true)
}

// ServiceSetGlobalEnv is GlobalSetEnv for a value a service's
// configuration supplies (socket-set-environment): the same variable for
// every service and the same notification, but not the operator's
// intent, so OperatorGlobalEnv (what a soft reboot carries over) leaves
// it out; the next generation sets it again from its own configuration,
// or not at all if that changed.
func (ss *ServiceSet) ServiceSetGlobalEnv(key, value string) {
	ss.globalSetEnv(key, value, false)
}

func (ss *ServiceSet) globalSetEnv(key, value string, operator bool) {
	if !ValidEnvAssignment(key, value) {
		return
	}
	ss.envMu.Lock()
	varStr := key + "=" + value
	override := false
	if idx, ok := ss.globalEnvIdx[key]; ok {
		override = true
		ss.globalEnv[idx] = varStr
	} else {
		if ss.globalEnvIdx == nil {
			ss.globalEnvIdx = make(map[string]int, len(ss.globalEnv)+1)
		}
		ss.globalEnvIdx[key] = len(ss.globalEnv)
		ss.globalEnv = append(ss.globalEnv, varStr)
	}
	if operator {
		if ss.operatorEnv == nil {
			ss.operatorEnv = make(map[string]struct{})
		}
		ss.operatorEnv[key] = struct{}{}
	}
	ss.globalEnvVer++
	listeners := ss.copyEnvListeners()
	ss.envMu.Unlock()
	ss.notifyEnvListenersSnapshot(listeners, varStr, override)
}

// GlobalUnsetEnv removes a global environment variable and notifies listeners.
func (ss *ServiceSet) GlobalUnsetEnv(key string) {
	ss.envMu.Lock()
	idx, ok := ss.globalEnvIdx[key]
	if !ok {
		ss.envMu.Unlock()
		return
	}
	// Swap-with-last removal
	last := len(ss.globalEnv) - 1
	if idx != last {
		ss.globalEnv[idx] = ss.globalEnv[last]
		// Update index of the moved element
		if k, _, ok2 := strings.Cut(ss.globalEnv[idx], "="); ok2 {
			ss.globalEnvIdx[k] = idx
		}
	}
	ss.globalEnv = ss.globalEnv[:last]
	delete(ss.globalEnvIdx, key)
	delete(ss.operatorEnv, key)
	ss.globalEnvVer++
	listeners := ss.copyEnvListeners()
	ss.envMu.Unlock()
	ss.notifyEnvListenersSnapshot(listeners, key, true)
}

// AddEnvListener registers a listener for global env changes.
func (ss *ServiceSet) AddEnvListener(l EnvListener) {
	ss.envMu.Lock()
	defer ss.envMu.Unlock()
	ss.envListeners = append(ss.envListeners, l)
}

// RemoveEnvListener unregisters a listener for global env changes.
func (ss *ServiceSet) RemoveEnvListener(l EnvListener) {
	ss.envMu.Lock()
	defer ss.envMu.Unlock()
	for i, existing := range ss.envListeners {
		if existing == l {
			last := len(ss.envListeners) - 1
			ss.envListeners[i] = ss.envListeners[last]
			ss.envListeners[last] = nil
			ss.envListeners = ss.envListeners[:last]
			return
		}
	}
}

// copyEnvListeners returns a snapshot of the env listeners slice. Caller must hold envMu.
func (ss *ServiceSet) copyEnvListeners() []EnvListener {
	snapshot := make([]EnvListener, len(ss.envListeners))
	copy(snapshot, ss.envListeners)
	return snapshot
}

// notifyEnvListenersSnapshot notifies a snapshot of listeners outside the lock.
func (ss *ServiceSet) notifyEnvListenersSnapshot(listeners []EnvListener, varString string, override bool) {
	for _, l := range listeners {
		l.EnvEvent(varString, override)
	}
}

// SetStartLimiter configures a parallel start limiter.
func (ss *ServiceSet) SetStartLimiter(max int, slowThreshold time.Duration) {
	ss.startLimiter = NewStartLimiter(max, slowThreshold)
}

// StartLimiter returns the start limiter, or nil if not configured.
func (ss *ServiceSet) GetStartLimiter() *StartLimiter { return ss.startLimiter }

// UIDPool returns the dynamic-user UID pool, creating one with the
// systemd-style range (61184..65519) on first call. Concurrent callers
// race the lazy init under queueMu; the loser sees the winner's pool.
func (ss *ServiceSet) UIDPool() *UIDPool {
	if ss.uidPool == nil {
		ss.uidPool = NewUIDPool(0, 0)
		ss.uidPool.warn = ss.logger.Error
	}
	return ss.uidPool
}

// GetOrCreateSharedLogMux returns the shared log mux for the given logger service,
// creating one if it doesn't exist yet. Options only apply on first
// creation — the first caller wins, later callers get the existing mux
// regardless of what they pass. This is deliberate: the mux belongs
// to the logger service, and its lossy/blocking mode is a property of
// that sink, not of the producers that happen to connect to it.
func (ss *ServiceSet) GetOrCreateSharedLogMux(loggerName string, opts SharedLogMuxOptions) (*SharedLogMux, error) {
	ss.muxMu.Lock()
	defer ss.muxMu.Unlock()
	if mux, ok := ss.sharedLogMuxes[loggerName]; ok {
		return mux, nil
	}
	// Created under the lock so two concurrent first-callers cannot each
	// build a mux and have one of them silently dropped, which would
	// leave its producers writing into a sink nothing reads.
	mux, err := NewSharedLogMuxWithOptions(opts)
	if err != nil {
		return nil, err
	}
	ss.sharedLogMuxes[loggerName] = mux
	return mux, nil
}

// GetSharedLogMux returns the shared log mux for a logger, or nil if none exists.
func (ss *ServiceSet) GetSharedLogMux(loggerName string) *SharedLogMux {
	ss.muxMu.Lock()
	defer ss.muxMu.Unlock()
	return ss.sharedLogMuxes[loggerName]
}

// dropSharedLoggerLocked forgets what the shared loggers keep for an
// unloaded service: its entry as a producer, and the mux of a logger
// that neither is loaded nor has a loaded producer any more. Each mux has
// a pipe, and a goroutine when it is lossy, kept until slinit exits
// otherwise. It returns the muxes to close. Caller holds queueMu.
func (ss *ServiceSet) dropSharedLoggerLocked(rec *ServiceRecord) []*SharedLogMux {
	ss.muxMu.Lock()
	defer ss.muxMu.Unlock()
	if len(ss.sharedLogMuxes) == 0 {
		return nil
	}
	var out []*SharedLogMux
	for logger, mux := range ss.sharedLogMuxes {
		mux.forgetProducer(rec.serviceName)
		if logger != rec.serviceName && logger != rec.sharedLoggerName || ss.sharedLoggerUsed(logger, mux) {
			continue
		}
		delete(ss.sharedLogMuxes, logger)
		out = append(out, mux)
	}
	return out
}

// sharedLoggerUsed reports whether the mux of logger is still needed: the
// logger or a service that logs to it is loaded, or one that a reload gave
// another logger still runs with its output in this one.
func (ss *ServiceSet) sharedLoggerUsed(logger string, mux *SharedLogMux) bool {
	if ss.FindService(logger, false) != nil {
		return true
	}
	for _, name := range mux.ProducerNames() {
		if s := ss.FindService(name, false); s != nil && s.Record().state.Load() != StateStopped {
			return true
		}
	}
	for _, s := range ss.ListServices() {
		if s.Record().sharedLoggerName == logger {
			return true
		}
	}
	return false
}

// RemoveSharedLogMux closes and removes the shared log mux for a logger.
func (ss *ServiceSet) RemoveSharedLogMux(loggerName string) {
	ss.muxMu.Lock()
	mux, ok := ss.sharedLogMuxes[loggerName]
	if ok {
		delete(ss.sharedLogMuxes, loggerName)
	}
	ss.muxMu.Unlock()
	// Closed outside the lock: Close drains the mux, and holding muxMu
	// across it would block every service start that wants to look up a
	// different logger.
	if ok {
		mux.Close()
	}
}

func (ss *ServiceSet) SetDefaultCgroupPath(p string) { ss.defaultCgroupPath = p }
func (ss *ServiceSet) DefaultCgroupPath() string     { return ss.defaultCgroupPath }

// SetSliceRoot sets the cgroup slices are made under; "" turns slices
// off (a user instance with no delegated cgroup). Set at start, or by the
// cgroup finder.
func (ss *ServiceSet) SetSliceRoot(p string) { ss.sliceRoot.Store(&p) }

// SetCgroupFinder has f asked for the two when a service with a cgroup
// starts, until it returns true: no cgroup file system is mounted yet. It is
// called with queueMu held.
func (ss *ServiceSet) SetCgroupFinder(f func() bool) { ss.cgroupFinder = f }

// SetCgroupTop sets the highest cgroup whose controllers this instance
// enables for the cgroups below: the root for PID 1, its delegated cgroup
// for a user instance. Unset, only the parent of a service's cgroup is
// written: another manager owns what is above. Set as SetSliceRoot is.
func (ss *ServiceSet) SetCgroupTop(p string) { ss.cgroupTop = p }

// SetCgroupVacate sets what moves the processes that came into that cgroup
// since out of it again. f is called with queueMu held.
func (ss *ServiceSet) SetCgroupVacate(f func() bool) { ss.cgroupVacate = f }

// SliceRoot is where a slice setting puts a service's cgroup; false when
// slices are off.
func (ss *ServiceSet) SliceRoot() (string, bool) {
	if p := ss.sliceRoot.Load(); p != nil {
		return *p, *p != ""
	}
	return "/sys/fs/cgroup", true
}
func (ss *ServiceSet) SetDefaultCPUAffinity(cpus []uint) { ss.defaultCPUAffinity = cpus }
func (ss *ServiceSet) DefaultCPUAffinity() []uint        { return ss.defaultCPUAffinity }
func (ss *ServiceSet) SetRunnerPath(p string)            { ss.runnerPath = p }
func (ss *ServiceSet) RunnerPath() string                { return ss.runnerPath }
func (ss *ServiceSet) SetInetdPath(p string)             { ss.inetdPath = p }
func (ss *ServiceSet) InetdPath() string                 { return ss.inetdPath }
func (ss *ServiceSet) SetCtlPath(p string)               { ss.ctlPath = p }
func (ss *ServiceSet) CtlPath() string                   { return ss.ctlPath }
func (ss *ServiceSet) SetReadyFD(fd int)                 { ss.readyFD = fd }
func (ss *ServiceSet) ReadyFD() int                      { return ss.readyFD }

// SetManagerSecurebits sets the securebits every service gets on top of
// its own (systemd's manager SecureBits=).
func (ss *ServiceSet) SetManagerSecurebits(bits uint32) { ss.managerSecurebits = bits }

// ManagerSecurebits returns the bits set by SetManagerSecurebits.
func (ss *ServiceSet) ManagerSecurebits() uint32 { return ss.managerSecurebits }

// RWReady returns true when a service with starts-rwfs has reached STARTED.
func (ss *ServiceSet) RWReady() bool { return ss.rwReady }

// LogReady returns true when a service with starts-log has reached STARTED.
func (ss *ServiceSet) LogReady() bool { return ss.logReady }

// SetRWReady marks the filesystem as read-write ready.
func (ss *ServiceSet) SetRWReady() { ss.rwReady = true }

// SetLogReady marks the logging system as ready.
func (ss *ServiceSet) SetLogReady() { ss.logReady = true }

// restartLogHorizon is how long NoteRestart remembers.
const restartLogHorizon = 1 * time.Hour

// restartCount is the restarts of one second, from at on.
type restartCount struct {
	at time.Time
	n  int
}

// NoteRestart records that a service has been (re)started as part of
// the supervisor's own restart machinery, not a first-time boot.
// Called from the state machine's post-stop restart branch. The log
// has one entry a second at most: a service restarting without a delay
// does so thousands of times a second.
func (ss *ServiceSet) NoteRestart() { ss.noteRestartAt(time.Now()) }

func (ss *ServiceSet) noteRestartAt(now time.Time) {
	ss.restartsTotal.Add(1)
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if n := len(ss.restartLog); n > 0 && now.Sub(ss.restartLog[n-1].at) < time.Second {
		ss.restartLog[n-1].n++
		return
	}
	old := 0
	for old < len(ss.restartLog) && now.Sub(ss.restartLog[old].at) >= restartLogHorizon {
		old++
	}
	ss.restartLog = append(slices.Delete(ss.restartLog, 0, old), restartCount{now, 1})
}

// RestartsInLast reports the number of NoteRestart calls that landed
// within the window ending now, to about a second. Zero-value window
// returns the full count without pruning.
func (ss *ServiceSet) RestartsInLast(window time.Duration) int {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	cutoff := time.Now().Add(-window)
	n := 0
	for _, c := range ss.restartLog {
		if window <= 0 || c.at.After(cutoff) {
			n += c.n
		}
	}
	return n
}

// NoteWatchdogMiss records one watchdog-triggered restart. Atomic so
// hot paths on the service side don't have to hold ss.mu.
func (ss *ServiceSet) NoteWatchdogMiss() {
	ss.watchdogMisses.Add(1)
}

// WatchdogMisses returns the cumulative watchdog-miss count over the
// daemon's lifetime. Never decreases; the operator interprets deltas
// between heartbeats.
func (ss *ServiceSet) WatchdogMisses() uint64 {
	return ss.watchdogMisses.Load()
}

// RestartsTotal reports every supervisor-driven restart since the
// daemon started. Unlike RestartsInLast it never decreases.
func (ss *ServiceSet) RestartsTotal() uint64 { return ss.restartsTotal.Load() }

// MarkOperatorStop records that a stop was asked for over the control
// socket. The control server calls it before handing the request on.
func (ss *ServiceSet) MarkOperatorStop() { ss.operatorStopped.Store(true) }

// OperatorStopRequested reports whether anyone has asked for a service
// to be stopped. Container mode uses it to decide what an empty service
// set means: a collapse, or the teardown someone just asked for.
func (ss *ServiceSet) OperatorStopRequested() bool { return ss.operatorStopped.Load() }

// ClearOperatorStop takes back MarkOperatorStop: a started service's
// process died or failed on its own, so a container that ends now ends
// as a failure, whatever an operator asked to stop earlier. The mark
// used to hold for good: `slinitctl stop extra`, then a crash of the
// workload, ended the container with exit 0, a Succeeded pod for a
// crash. Called from the unexpected-termination paths, not from stops,
// since a stop's StopReason can be stale (a start never resets it).
func (ss *ServiceSet) ClearOperatorStop() { ss.operatorStopped.Store(false) }

// CountByState returns a snapshot of how many currently-loaded
// services are in each of the health-relevant states. The heartbeat
// reporter turns this into a one-line "active=%d failed=%d
// stopped=%d" health summary.
type StateCounts struct {
	Active   int // STARTED
	Starting int // STARTING (transient)
	Stopping int // STOPPING (transient)
	Stopped  int // STOPPED (idle, no failure)
	Failed   int // last exit was a failure that couldn't be recovered
}

// CountByState counts the services in each state. Caller holds the graph
// lock (WithGraphLock).
func (ss *ServiceSet) CountByState() StateCounts {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	var out StateCounts
	for _, svc := range ss.records {
		rec := svc.Record()
		switch rec.State() {
		case StateStarted:
			out.Active++
		case StateStarting:
			out.Starting++
		case StateStopping:
			out.Stopping++
		case StateStopped:
			if rec.DidStartFail() {
				out.Failed++
			} else {
				out.Stopped++
			}
		}
	}
	return out
}

type pendingAction struct {
	action     SystemAction
	rebootArg  string
	exitStatus int
}

// fireSystemAction runs OnSystemAction on its own goroutine (see the
// field), or keeps the action for SetOnSystemAction when none is wired
// yet.
func (ss *ServiceSet) fireSystemAction(action SystemAction, rebootArg string, exitStatus int) {
	ss.actionMu.Lock()
	cb := ss.OnSystemAction
	if cb == nil {
		ss.pendingActions = append(ss.pendingActions, pendingAction{action, rebootArg, exitStatus})
	}
	ss.actionMu.Unlock()
	if cb != nil {
		crashguard.Go3("service.fireSystemAction/cb", cb, action, rebootArg, exitStatus)
	}
}

// SetOnSystemAction wires OnSystemAction and runs the actions fired
// before it was, in order.
func (ss *ServiceSet) SetOnSystemAction(cb func(action SystemAction, rebootArg string, exitStatus int)) {
	ss.actionMu.Lock()
	ss.OnSystemAction = cb
	pending := ss.pendingActions
	ss.pendingActions = nil
	ss.actionMu.Unlock()
	if cb == nil || len(pending) == 0 {
		return
	}
	crashguard.Go("service.SetOnSystemAction", func() {
		for _, a := range pending {
			cb(a.action, a.rebootArg, a.exitStatus)
		}
	})
}
