// Package service implements the core service management types and state machine
// for the slinit init system / service manager.
package service

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
)

// extractErrno tries to extract a syscall.Errno from an error chain.
func extractErrno(err error) int32 {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return int32(errno)
	}
	var se *os.SyscallError
	if errors.As(err, &se) {
		if errors.As(se.Err, &errno) {
			return int32(errno)
		}
	}
	return -1
}

// ServiceState represents the current state of a service.
type ServiceState uint8

const (
	StateStopped  ServiceState = iota // Service is not running
	StateStarting                     // Service is starting
	StateStarted                      // Service is running
	StateStopping                     // Service is stopping
)

func (s ServiceState) String() string {
	switch s {
	case StateStopped:
		return "STOPPED"
	case StateStarting:
		return "STARTING"
	case StateStarted:
		return "STARTED"
	case StateStopping:
		return "STOPPING"
	default:
		return fmt.Sprintf("ServiceState(%d)", s)
	}
}

// IsFinal returns true if this is a final state (STOPPED or STARTED).
func (s ServiceState) IsFinal() bool {
	return s == StateStopped || s == StateStarted
}

// ServiceType identifies the kind of service.
type ServiceType uint8

const (
	TypePlaceholder ServiceType = iota // Placeholder service, used during loading/reloading
	TypeProcess                        // Long-running monitored process
	TypeBGProcess                      // Self-backgrounding daemon process
	TypeScripted                       // Start/stop via external commands
	TypeInternal                       // No external process
	TypeTriggered                      // Externally triggered service
)

func (t ServiceType) String() string {
	switch t {
	case TypePlaceholder:
		return "placeholder"
	case TypeProcess:
		return "process"
	case TypeBGProcess:
		return "bgprocess"
	case TypeScripted:
		return "scripted"
	case TypeInternal:
		return "internal"
	case TypeTriggered:
		return "triggered"
	default:
		return fmt.Sprintf("ServiceType(%d)", t)
	}
}

// DependencyType identifies the kind of dependency relationship.
type DependencyType uint8

const (
	DepRegular   DependencyType = iota // Hard dependency
	DepSoft                            // wants: starts with the dependent, which does not wait for it
	DepWaitsFor                        // Like soft, but dependent waits for start/fail
	DepMilestone                       // Must start successfully, then becomes soft
	// DepBefore and DepAfter order two starts and require nothing: the
	// service holding the edge waits while its target is STARTING, for
	// both. They differ in who declared the edge, as in dinit: an after:
	// edge is held by the service that wrote `after: x`, a before: edge
	// by the target of `before: x`, so `a: before: x` is the edge x→a
	// (x waits for a) and belongs to a's description. ServiceSet's
	// AddDependency/RemoveDependency and the loader take the declared
	// form and store it that way.
	DepBefore
	DepAfter
	DepPreparedBy // Like REGULAR, but dependency restarts when dependent restarts
)

func (d DependencyType) String() string {
	switch d {
	case DepRegular:
		return "regular"
	case DepSoft:
		return "wants"
	case DepWaitsFor:
		return "waits-for"
	case DepMilestone:
		return "milestone"
	case DepBefore:
		return "before"
	case DepAfter:
		return "after"
	case DepPreparedBy:
		return "prepared-by"
	default:
		return fmt.Sprintf("DependencyType(%d)", d)
	}
}

// ServiceEvent represents a service lifecycle event.
type ServiceEvent uint8

const (
	EventStarted        ServiceEvent = iota // Service reached STARTED state
	EventStopped                            // Service reached STOPPED state
	EventFailedStart                        // Service failed to start
	EventStartCancelled                     // Start was cancelled by a stop request
	EventStopCancelled                      // Stop was cancelled by a start request
	EventPressureMemory                     // cgroup v2 memory.pressure crossed threshold
	EventPressureCPU                        // cgroup v2 cpu.pressure crossed threshold
	EventPressureIO                         // cgroup v2 io.pressure crossed threshold
)

func (e ServiceEvent) String() string {
	switch e {
	case EventStarted:
		return "STARTED"
	case EventStopped:
		return "STOPPED"
	case EventFailedStart:
		return "FAILEDSTART"
	case EventStartCancelled:
		return "STARTCANCELLED"
	case EventStopCancelled:
		return "STOPCANCELLED"
	case EventPressureMemory:
		return "PRESSURE-MEMORY"
	case EventPressureCPU:
		return "PRESSURE-CPU"
	case EventPressureIO:
		return "PRESSURE-IO"
	default:
		return fmt.Sprintf("ServiceEvent(%d)", e)
	}
}

// ShutdownType represents shutdown modes.
type ShutdownType uint8

const (
	ShutdownNone       ShutdownType = iota // No explicit shutdown
	ShutdownRemain                         // Continue running with no services
	ShutdownHalt                           // Halt system without powering down
	ShutdownPoweroff                       // Power off system
	ShutdownReboot                         // Reboot system
	ShutdownSoftReboot                     // Reboot slinit only
	ShutdownKexec                          // Reboot with kexec (no firmware reinit)
)

func (s ShutdownType) String() string {
	switch s {
	case ShutdownNone:
		return "none"
	case ShutdownRemain:
		return "remain"
	case ShutdownHalt:
		return "halt"
	case ShutdownPoweroff:
		return "poweroff"
	case ShutdownReboot:
		return "reboot"
	case ShutdownSoftReboot:
		return "softreboot"
	case ShutdownKexec:
		return "kexec"
	default:
		return fmt.Sprintf("ShutdownType(%d)", s)
	}
}

// StoppedReason explains why a service stopped.
type StoppedReason uint8

const (
	ReasonNormal     StoppedReason = iota // Normal stop
	ReasonDepRestart                      // Hard dependency was restarted
	ReasonDepFailed                       // Dependency failed to start
	ReasonFailed                          // Failed to start (process terminated)
	ReasonExecFailed                      // Failed to start (couldn't launch process)
	ReasonTimedOut                        // Timed out when starting
	ReasonTerminated                      // Process terminated after starting
)

func (r StoppedReason) String() string {
	switch r {
	case ReasonNormal:
		return "normal"
	case ReasonDepRestart:
		return "dependency-restart"
	case ReasonDepFailed:
		return "dependency-failed"
	case ReasonFailed:
		return "failed"
	case ReasonExecFailed:
		return "exec-failed"
	case ReasonTimedOut:
		return "timed-out"
	case ReasonTerminated:
		return "terminated"
	default:
		return fmt.Sprintf("StoppedReason(%d)", r)
	}
}

// DidFinish returns true if the reason indicates the service ran and then terminated.
func (r StoppedReason) DidFinish() bool {
	return r == ReasonTerminated
}

// SystemAction is a system-level action triggered by a per-service
// failure-action / success-action stanza. ActionNone leaves slinit
// silent; the others ask the daemon to initiate the corresponding
// shutdown sequence (or, for ActionExit, terminate the supervisor
// itself — meaningful only in user-instance / container mode).
type SystemAction uint8

const (
	ActionNone       SystemAction = iota // Default: no system-level action
	ActionReboot                         // Initiate system reboot
	ActionPoweroff                       // Initiate system poweroff
	ActionHalt                           // Halt the system without powering down
	ActionExit                           // Terminate slinit (user/container mode only)
	ActionSoftReboot                     // Soft-reboot: restart slinit, not the kernel
	ActionKexec                          // Reboot through kexec
)

// String returns the kebab-case form accepted by the parser.
func (a SystemAction) String() string {
	switch a {
	case ActionNone:
		return "none"
	case ActionReboot:
		return "reboot"
	case ActionPoweroff:
		return "poweroff"
	case ActionHalt:
		return "halt"
	case ActionExit:
		return "exit"
	case ActionSoftReboot:
		return "soft-reboot"
	case ActionKexec:
		return "kexec"
	default:
		return fmt.Sprintf("SystemAction(%d)", a)
	}
}

// ParseSystemAction parses a value from the failure-action / success-action
// settings. Empty string is treated as ActionNone.
func ParseSystemAction(s string) (SystemAction, error) {
	switch s {
	case "", "none":
		return ActionNone, nil
	case "reboot":
		return ActionReboot, nil
	case "poweroff":
		return ActionPoweroff, nil
	case "halt":
		return ActionHalt, nil
	case "exit":
		return ActionExit, nil
	case "soft-reboot":
		return ActionSoftReboot, nil
	case "kexec":
		return ActionKexec, nil
	}
	return ActionNone, fmt.Errorf("unknown system action %q (use none/reboot/poweroff/halt/exit/soft-reboot/kexec)", s)
}

// AsShutdownType maps a SystemAction to the shutdown.ShutdownType the
// daemon's shutdown executor speaks. Returns ShutdownNone for ActionNone
// and ActionExit (the latter is handled separately by the daemon).
func (a SystemAction) AsShutdownType() ShutdownType {
	switch a {
	case ActionReboot:
		return ShutdownReboot
	case ActionPoweroff:
		return ShutdownPoweroff
	case ActionHalt:
		return ShutdownHalt
	case ActionSoftReboot:
		return ShutdownSoftReboot
	case ActionKexec:
		return ShutdownKexec
	}
	return ShutdownNone
}

// OOMPolicy describes what slinit does when the service's cgroup v2
// reports an OOM kill. Mirrors systemd's OOMPolicy=.
type OOMPolicy uint8

const (
	OOMContinue OOMPolicy = iota // Default: just log, take no action
	OOMStop                      // Issue a clean stop on the service
	OOMKill                      // SIGKILL everything in the cgroup
)

// String returns the kebab-case form accepted by the parser.
func (p OOMPolicy) String() string {
	switch p {
	case OOMContinue:
		return "continue"
	case OOMStop:
		return "stop"
	case OOMKill:
		return "kill"
	default:
		return fmt.Sprintf("OOMPolicy(%d)", p)
	}
}

// ParseOOMPolicy decodes the oom-policy= setting value.
func ParseOOMPolicy(s string) (OOMPolicy, error) {
	switch s {
	case "", "continue":
		return OOMContinue, nil
	case "stop":
		return OOMStop, nil
	case "kill":
		return OOMKill, nil
	}
	return OOMContinue, fmt.Errorf("unknown oom-policy %q (use continue/stop/kill)", s)
}

// AutoRestartMode controls restart behavior.
type AutoRestartMode uint8

const (
	RestartNever     AutoRestartMode = iota // Never automatically restart
	RestartAlways                           // Always restart
	RestartOnFailure                        // Only restart when process fails
	// RestartOnSuccess is the inverse of RestartOnFailure: restart only
	// while the process keeps exiting cleanly, and stop as soon as it
	// fails. Adapted from launchd's KeepAlive{SuccessfulExit: true},
	// whose stated meaning is "restarted as long as the program exits
	// and with an exit status of zero".
	//
	// The use is a job that is meant to run repeatedly and whose first
	// failure should end the cycle rather than be retried — the
	// opposite assumption from on-failure, and not expressible with it.
	RestartOnSuccess
)

func (a AutoRestartMode) String() string {
	switch a {
	case RestartNever:
		return "never"
	case RestartAlways:
		return "always"
	case RestartOnFailure:
		return "on-failure"
	case RestartOnSuccess:
		return "on-success"
	default:
		return fmt.Sprintf("AutoRestartMode(%d)", a)
	}
}

// FailurePrimary says which ends of the service's own process count as
// a failure. The zero value is the rule slinit always applied.
type FailurePrimary uint8

const (
	// FailOnProcessError: an exit with a non-zero code, or death by a
	// signal, is a failure ("process-fails"). Each consumer keeps its
	// own long-standing reading of that — on-failure exempts the admin
	// signals, failure-action does not — so the default changes nothing.
	FailOnProcessError FailurePrimary = iota
	// FailOnProcessStop: any end of the process is a failure, a clean
	// exit 0 included ("process-stops").
	FailOnProcessStop
	// FailNever: no end of the process is a failure ("none").
	FailNever
)

// FailureConditions is the failure-conditions setting: when a service
// that had started counts as failed rather than merely stopped.
// Adapted from dinit's failure-conditions (development branch, not yet
// in a release); the zero value is slinit's behaviour before it, which
// differs from dinit's default in leaving Dependency off — slinit never
// marked a dependent failed because a running dependency died.
//
// Start failures are failures under every setting, as in dinit.
type FailureConditions struct {
	Primary FailurePrimary
	// Dependency: a hard dependency that stops with a failure makes this
	// service stop with dependency-failed instead of normal
	// ("dependency-fails").
	Dependency bool
}

// ParseFailureConditions reads the space-separated value of
// failure-conditions. The value replaces the whole set, as in dinit:
// "dependency-fails" alone means no end of the process is a failure.
func ParseFailureConditions(s string) (FailureConditions, error) {
	fc := FailureConditions{Primary: FailNever}
	var sawFails, sawStops bool
	for _, tok := range strings.Fields(s) {
		switch tok {
		case "none":
		case "process-fails":
			sawFails = true
		case "process-stops":
			sawStops = true
		case "dependency-fails":
			fc.Dependency = true
		default:
			return FailureConditions{}, fmt.Errorf("failure-conditions: unknown condition %q "+
				"(use none, process-fails, process-stops, dependency-fails)", tok)
		}
	}
	switch {
	case sawFails && sawStops:
		// dinit ORs the bits and then matches neither, so the pair
		// means no failure at all there. Refusing is better than
		// copying that, and better than guessing.
		return FailureConditions{}, fmt.Errorf("failure-conditions: process-fails and " +
			"process-stops together are ambiguous; process-stops already includes every failure")
	case sawStops:
		fc.Primary = FailOnProcessStop
	case sawFails:
		fc.Primary = FailOnProcessError
	}
	return fc, nil
}

func (fc FailureConditions) String() string {
	var parts []string
	switch fc.Primary {
	case FailOnProcessError:
		parts = append(parts, "process-fails")
	case FailOnProcessStop:
		parts = append(parts, "process-stops")
	}
	if fc.Dependency {
		parts = append(parts, "dependency-fails")
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, " ")
}

// LogType identifies the type of logging output.
type LogType uint8

const (
	LogNone      LogType = iota // Discard all output
	LogToFile                   // Log to a file
	LogToBuffer                 // Log to a memory buffer
	LogToPipe                   // Pipe to another process (service)
	LogToCommand                // Pipe to an external command (OpenRC OUTPUT_LOGGER)
	// LogToJournal sends each line to slinit's journal, through the
	// same rotator pipeline as LogToFile (filters, rate limit, level),
	// and to logfile as well when one is set.
	LogToJournal
)

// ExitStatus holds the exit status of a child process.
type ExitStatus struct {
	WaitStatus syscall.WaitStatus
	// Whether the status has been set
	HasStatus bool
	// ExecFailed indicates the process failed during setup (before exec).
	ExecFailed bool
	// ExecStage is the stage at which exec failed (valid when ExecFailed is true).
	ExecStage uint8
	// ExecErrno is the errno from the failed exec stage (valid when ExecFailed is true).
	ExecErrno int32

	// Vanished marks a process that terminated without slinit being able
	// to obtain a wait status for it, because it was never slinit's child
	// to wait on. A bgprocess daemon is the case: it is read from a
	// pidfile and watched with kill(pid, 0), so its disappearance is
	// observed rather than reaped.
	//
	// Deliberately not the same as HasStatus being false, which also
	// covers "no status yet" — BringUp clears the struct before every
	// start, so a service that failed to start reaches the restart policy
	// with an empty one too, and treating absence as failure would make
	// start failures restart. Vanished says something narrower: the
	// process WAS running, it is gone, and nobody can say how it went.
	Vanished bool
}

// ExecFailureStatus turns a StartProcess error into an ExitStatus for a
// process that never ran.
//
// HasStatus stays false deliberately: there is no wait status, and a zero
// syscall.WaitStatus means "exited with code 0" — setting HasStatus would
// make every failed exec report a clean exit, which is the mistake that
// cost a release when cmd.Wait()'s ECHILD was flattened the same way.
// Only the exec fields are filled.
func ExecFailureStatus(stage uint8, errno int32) ExitStatus {
	return ExitStatus{
		ExecFailed: true,
		ExecStage:  stage,
		ExecErrno:  errno,
	}
}

// Exited returns true if the process exited normally.
func (e ExitStatus) Exited() bool {
	return e.HasStatus && e.WaitStatus.Exited()
}

// ExitCode returns the exit code if the process exited normally.
func (e ExitStatus) ExitCode() int {
	if e.Exited() {
		return e.WaitStatus.ExitStatus()
	}
	return -1
}

// Signaled returns true if the process was killed by a signal.
func (e ExitStatus) Signaled() bool {
	return e.HasStatus && e.WaitStatus.Signaled()
}

// Signal returns the signal that killed the process.
func (e ExitStatus) Signal() syscall.Signal {
	return e.WaitStatus.Signal()
}

// SiCode returns the siginfo si_code value for protocol v5 encoding.
func (e ExitStatus) SiCode() int32 {
	if !e.HasStatus {
		return 0
	}
	if e.ExecFailed {
		return 0
	}
	if e.WaitStatus.Exited() {
		return 1 // CLD_EXITED
	}
	if e.WaitStatus.Signaled() {
		if e.WaitStatus.CoreDump() {
			return 3 // CLD_DUMPED
		}
		return 2 // CLD_KILLED
	}
	return 0
}

// SiStatus returns the siginfo si_status value for protocol v5 encoding.
func (e ExitStatus) SiStatus() int32 {
	if !e.HasStatus {
		return 0
	}
	if e.WaitStatus.Exited() {
		return int32(e.WaitStatus.ExitStatus())
	}
	if e.WaitStatus.Signaled() {
		return int32(e.WaitStatus.Signal())
	}
	return 0
}

// ServiceFlags holds behavioral flags for a service.
type ServiceFlags struct {
	RWReady            bool // Filesystem is ready when this service starts
	LogReady           bool // Logging is ready when this service starts
	RunsOnConsole      bool // Service runs on the console
	StartsOnConsole    bool // Service uses console during startup
	SharesConsole      bool // Service shares the console
	PassCSFD           bool // Pass control socket fd to child
	StartInterruptible bool // Startup can be interrupted
	Skippable          bool // Service can be skipped during boot
	SignalProcessOnly  bool // Only signal the process, not the process group
	AlwaysChain        bool // Always chain to the next service
	// StopsLast keeps the service, and what it hard-depends on, running
	// through a shutdown until every other service has stopped — for a
	// log daemon, so the rest of the shutdown is persisted.
	StopsLast     bool
	KillAllOnStop bool // Kill all processes in cgroup on stop
	UnmaskIntr    bool // Unmask SIGINT when running on console
	// NoBootMarker suppresses the "[ OK ] name" boot-console line
	// when the service reaches STARTED. Meant for milestone-style
	// internal services whose completion is implied by the tree
	// underneath them (a boot target reached STARTED after tty
	// spawned bash — the boot marker printed after the login prompt
	// looked cluttered). Only affects the boot-console renderer;
	// the main log still records the transition.
	NoBootMarker bool
}

// TimeoutFailureMode picks the signal delivered when a start-timeout
// (or, in a future extension, stop-timeout) elapses without the
// child having reached the expected state. Mirrors systemd's
// TimeoutStartFailureMode= / TimeoutStopFailureMode=.
type TimeoutFailureMode uint8

const (
	// TimeoutFailureTerminate is the default: send SIGTERM (fall
	// back to SIGKILL after stop-timeout via the existing escalation).
	TimeoutFailureTerminate TimeoutFailureMode = iota
	// TimeoutFailureAbort sends SIGABRT so the child can dump core /
	// print a stack trace before the kernel terminates it.
	TimeoutFailureAbort
	// TimeoutFailureKill sends SIGKILL immediately — no coredump, no
	// cleanup opportunity.
	TimeoutFailureKill
)

func (m TimeoutFailureMode) String() string {
	switch m {
	case TimeoutFailureAbort:
		return "abort"
	case TimeoutFailureKill:
		return "kill"
	}
	return "terminate"
}

// ExitType picks what "the service has stopped" means. Mirrors
// systemd's ExitType= directive: with `main` the service is considered
// stopped as soon as the tracked main pid exits (default, historical
// behaviour); with `cgroup` slinit additionally waits for the delegated
// cgroup to drain — useful when the entry-point fork-exec's a real
// worker and returns immediately.
type ExitType uint8

const (
	ExitTypeMain   ExitType = iota // wait only for the main pid
	ExitTypeCgroup                 // wait for the entire cgroup to drain
)

func (t ExitType) String() string {
	if t == ExitTypeCgroup {
		return "cgroup"
	}
	return "main"
}

// ParseExitType decodes the config value.
func ParseExitType(s string) (ExitType, error) {
	switch s {
	case "", "main":
		return ExitTypeMain, nil
	case "cgroup":
		return ExitTypeCgroup, nil
	}
	return 0, fmt.Errorf("unknown exit-type %q (use main|cgroup)", s)
}

// NotifyAccess picks which processes can post to the readiness pipe.
// Mirrors systemd's NotifyAccess=. slinit's pipe-based notification
// (vs systemd's Unix socket + SO_PEERCRED) makes most of these
// distinctions trivial — the fd is only inherited by the child of
// the fork+exec, so a "main pid only" restriction is intrinsic. The
// enum is honoured mainly for config-parity + to allow the operator
// to disable notification entirely via "none".
type NotifyAccess uint8

const (
	// NotifyAccessNone is the zero value: no notification pipe is
	// wired. Systemd calls this "the service can't call sd_notify at
	// all"; we translate it as "don't set up ready-notification even
	// if ready-notification = pipefd:VAR is set." Load-bearing
	// zero-value: an unconfigured record MUST default to Main to
	// preserve historical behaviour, so ParseNotifyAccess maps ""
	// and "main" to NotifyAccessMain (not to the enum's zero).
	NotifyAccessMain NotifyAccess = iota
	NotifyAccessAll
	NotifyAccessExec
	NotifyAccessNone
)

func (n NotifyAccess) String() string {
	switch n {
	case NotifyAccessAll:
		return "all"
	case NotifyAccessExec:
		return "exec"
	case NotifyAccessNone:
		return "none"
	}
	return "main"
}

// ParseNotifyAccess decodes the config value. Empty string returns
// NotifyAccessMain (systemd's documented default).
func ParseNotifyAccess(s string) (NotifyAccess, error) {
	switch s {
	case "", "main":
		return NotifyAccessMain, nil
	case "all":
		return NotifyAccessAll, nil
	case "exec":
		return NotifyAccessExec, nil
	case "none":
		return NotifyAccessNone, nil
	}
	return 0, fmt.Errorf("unknown notify-access %q (use main|all|exec|none)", s)
}

// KillMode picks which processes get signalled on stop. Mirrors
// systemd's KillMode= directive (unit_kill_context, src/core/unit.c).
// slinit already covered the main distinctions via the kill-all-on-stop
// option flag; this enum surfaces them under the systemd-familiar
// spelling and adds the "none" mode (rare — used by services that manage
// their own lifecycle after receiving SIGTERM).
type KillMode uint8

const (
	// KillModeDefault is the zero value: no kill-mode set, slinit's
	// historical behaviour. The stop signal and the final kill go to
	// the main process and its process group (the group unless
	// signal-process-only, the final kill to the group always), the
	// group is swept when the main process exits, and the cgroup only
	// with kill-all-on-stop. Putting this first is load-bearing — every
	// service without an explicit kill-mode= directive lands here, so
	// the zero value MUST reproduce that behaviour. (Regression caught
	// by acceptance test 59-options-kill-all-on-stop's negative-control
	// probe.) It renders as "process", as it always did in show.
	KillModeDefault KillMode = iota
	// KillModeControlGroup: SIGTERM to every process in the cgroup +
	// SIGKILL escalation. Equivalent to options=kill-all-on-stop.
	KillModeControlGroup
	// KillModeMixed: SIGTERM to the main pid, SIGKILL to the whole
	// cgroup at escalation. Compromise for services that want a soft
	// stop for the leader but a hard cleanup for children.
	KillModeMixed
	// KillModeNone: send nothing. The service is expected to notice
	// the stop request through some other channel (control-command,
	// custom signal handler, etc). Rarely useful.
	KillModeNone
	// KillModeProcess: kill-mode = process as written — the main
	// process alone, at the stop signal and at the final kill, and the
	// rest of its group left running when it exits, as systemd's
	// KillMode=process does. Until 4.15.0 it was the default's
	// behaviour.
	KillModeProcess
)

func (m KillMode) String() string {
	switch m {
	case KillModeControlGroup:
		return "control-group"
	case KillModeMixed:
		return "mixed"
	case KillModeNone:
		return "none"
	}
	return "process"
}

// ParseKillMode decodes the config value. An empty one is no kill-mode.
func ParseKillMode(s string) (KillMode, error) {
	switch s {
	case "":
		return KillModeDefault, nil
	case "process":
		return KillModeProcess, nil
	case "control-group":
		return KillModeControlGroup, nil
	case "mixed":
		return KillModeMixed, nil
	case "none":
		return KillModeNone, nil
	}
	return 0, fmt.Errorf("unknown kill-mode %q (use control-group|process|mixed|none)", s)
}

// RestartMode picks the cascade behaviour on auto-restart. Mirrors
// systemd's RestartMode= directive.
type RestartMode uint8

const (
	// RestartModeNormal (default) — restart the service AND cascade
	// the restart to hard-dependent services so they see a clean
	// stopped-then-started sequence.
	RestartModeNormal RestartMode = iota
	// RestartModeDirect — restart only this service. Dependents keep
	// running through the restart. Useful for helper services whose
	// dependents can tolerate a brief unavailability without needing
	// to be recycled themselves.
	RestartModeDirect
)

func (m RestartMode) String() string {
	if m == RestartModeDirect {
		return "direct"
	}
	return "normal"
}

// ParseRestartMode decodes the config value.
func ParseRestartMode(s string) (RestartMode, error) {
	switch s {
	case "", "normal":
		return RestartModeNormal, nil
	case "direct":
		return RestartModeDirect, nil
	}
	return 0, fmt.Errorf("unknown restart-mode %q (use normal|direct)", s)
}

// ParseTimeoutFailureMode decodes the config value.
func ParseTimeoutFailureMode(s string) (TimeoutFailureMode, error) {
	switch s {
	case "", "terminate":
		return TimeoutFailureTerminate, nil
	case "abort":
		return TimeoutFailureAbort, nil
	case "kill":
		return TimeoutFailureKill, nil
	}
	return 0, fmt.Errorf("unknown timeout-failure-mode %q (use terminate|abort|kill)", s)
}
