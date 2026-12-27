package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The lifecycle directives of [Service]: how a service is restarted,
// stopped, killed and timed, what its exit statuses mean, and what the
// system does when it fails. slinit implements most of them under
// systemd's own names (kill-mode, restart-kill-signal, oom-policy, ...),
// but several of those settings differ from systemd in a way a unit
// cannot see. Each such difference is a NOTE from the conv below rather
// than a silent mapping, and the ones that change what the directive
// means are gaps.
//
// Some directives only have a meaning together with another one the
// unit may set before or after it, in a drop-in as well: RuntimeMaxSec=
// and BusName= depend on Type=. Their rules record what the lines say
// in lcState, and lcFinish decides once the whole unit is read, so the
// order of the lines does not change the result. The rest say what
// holds in every case (RemainAfterExit=), or are gaps (TimeoutAbortSec=).
// RestartSteps= and RestartMaxDelaySec= apply only together, and on top
// of RestartSec=.

// lcState is what the lifecycle rules saw, for lcFinish.
type lcState struct {
	// RestartPreventExitStatus= (normal-exit) and SuccessExitStatus=
	// (success-exit-status), as converted so far: an empty assignment
	// resets the one it is for.
	prevent, success []string

	runtimeMax    string // runtime-max-sec, "" for no limit
	runtimeMaxRaw string

	busName, busNameRaw string

	// RestartSteps= and RestartMaxDelaySec=, as written.
	restartSteps, restartMaxDelay string

	// StabilitySec= and RestartMaxConsecutive= in slinit's form; "" for
	// systemd's default.
	stability, maxConsecutive string
}

func lcStateOf(cfg *SystemdConfig) *lcState {
	return sdState(cfg, "lifecycle", func() *lcState { return &lcState{} })
}

func sdRegisterLifecycle() {
	// --- Restart policy ---

	// slinit's normal-exit is upstart's "normal exit": exit codes and
	// signals that keep the service from being restarted, under every
	// restart= setting. That is RestartPreventExitStatus= exactly.
	registerService("RestartPreventExitStatus", sdRule{custom: lcExitList})
	// SuccessExitStatus= says the exit is a success, and so does
	// slinit's success-exit-status, everywhere: restart, failure-action
	// and success-action, a scripted start, is-failed. Exit 0 is left
	// out, a success in both already.
	registerService("SuccessExitStatus", sdRule{custom: lcExitList})
	// 0 is kept: it forces a restart after a clean exit in both
	// (IsForceRestartExit takes it).
	registerService("RestartForceExitStatus", sdRule{key: "restart-force-exit-status", shape: sdList,
		conv: lcStatusList("RestartForceExitStatus", false)})
	registerService("RestartMode", sdRule{key: "restart-mode", conv: lcRestartMode})
	registerService("RestartRandomizedDelaySec", sdRule{key: "restart-randomized-delay",
		// systemd refuses infinity here and ignores the line (service_verify).
		conv: lcSeconds("")})

	// systemd's start rate limit, in its pre-v230 [Service] spelling.
	// Both 0 values turn the limit off on either side, and infinity is
	// a window that never ends: secondsToDuration saturates it.
	registerService("StartLimitInterval", sdRule{key: "restart-limit-interval", conv: lcSeconds("infinity")})
	registerService("StartLimitBurst", sdRule{key: "restart-limit-count", conv: lcStartLimitBurst})
	registerService("StartLimitAction", sdRule{key: "start-limit-action", conv: lcAction})
	registerService("FailureAction", sdRule{key: "failure-action", conv: lcAction})
	registerService("RebootArgument", sdRule{custom: lcRebootArgument})

	// --- Stopping and killing ---

	// An empty KillMode= is back to the default (config_parse_kill_mode).
	registerService("KillMode", exScalar("kill-mode", lcKillMode))
	// An empty assignment resets the signal to its default in systemd
	// (config_parse_signal), so it drops the setting. ReloadSignal= is
	// decided with ExecReload= (systemd_map_exec.go).
	registerService("FinalKillSignal", exScalar("final-kill-signal", lcSignal))
	registerService("RestartKillSignal", exScalar("restart-kill-signal", lcSignal))
	registerService("WatchdogSignal", exScalar("watchdog-signal", lcSignal))
	// slinit's survive-final-kill-signal is SendSIGKILL= inverted: it
	// turns off the final-kill-signal escalation of a stop that timed
	// out, and nothing else.
	registerService("SendSIGKILL", sdRule{key: "survive-final-kill-signal", conv: lcSendSIGKILL})
	registerService("TimeoutStartFailureMode", sdRule{key: "timeout-start-failure-mode", conv: lcWord})
	registerService("TimeoutStopFailureMode", sdRule{key: "timeout-stop-failure-mode", conv: lcStopFailureMode})
	registerService("ExitType", sdRule{key: "exit-type"})
	registerService("OOMPolicy", sdRule{key: "oom-policy", conv: lcWord})
	registerService("RuntimeMaxSec", sdRule{custom: lcRuntimeMaxRule})
	registerService("RuntimeRandomizedExtraSec", sdRule{key: "runtime-randomized-extra", conv: lcSeconds("infinity")})

	// --- Process setup and notification ---

	registerService("IgnoreSIGPIPE", sdRule{key: "ignore-sigpipe", conv: lcBool})
	registerService("GuessMainPID", sdRule{key: "guess-main-pid", conv: lcBool})
	registerService("SendSIGHUP", sdRule{key: "send-sighup", conv: lcBool})
	registerService("NotifyAccess", sdRule{key: "notify-access", conv: lcWord})
	registerService("BusName", sdRule{custom: lcBusName})
	registerService("FileDescriptorStoreMax", sdRule{key: "file-descriptor-store-max", conv: lcUnsigned})
	registerService("FileDescriptorStorePreserve", sdRule{key: "file-descriptor-store-preserve", conv: lcFDStorePreserve})
	registerService("NonBlocking", sdRule{custom: lcNonBlocking})
	registerService("ExecCondition", sdRule{custom: lcExecCondition})
	registerService("RemainAfterExit", sdRule{custom: lcRemainAfterExit})
	// A rule, not a gap: the bespoke case for WatchdogSec= is reached
	// before the gap table, and it pointed at a setting that does not
	// take the keepalives such a service sends.
	registerService("WatchdogSec", sdRule{custom: mapWatchdogSec})
	// Read ahead of the other keys (permissionsStartOnly in systemd.go);
	// the rule only validates and reports it.
	registerService("PermissionsStartOnly", sdRule{custom: lcPermissionsStartOnly})

	// --- No equivalent ---

	for k, why := range map[string]string{
		"TimeoutAbortSec": "it bounds the wait after a watchdog abort, and slinit's timeout-abort-sec instead puts a SIGABRT " +
			"phase into every stop timeout; with TimeoutStopFailureMode=abort, set timeout-abort-sec by hand",
		"RefreshOnReload":        "slinit's reload does not refresh credentials or extension images",
		"USBFunctionDescriptors": "slinit does not set up USB FunctionFS endpoints; write the descriptors from an ExecStartPre= script",
		"USBFunctionStrings":     "slinit does not set up USB FunctionFS endpoints; write the strings from an ExecStartPre= script",
	} {
		sdServiceNoEquivalent[k] = sdGap{why: why}
	}

	// systemd parses these into nothing itself (config_parse_warn_compat,
	// DISABLED_LEGACY), or uses them only for an operation slinit lacks.
	sdServiceIgnored["BusPolicy"] = "kdbus-era; systemd ignores it since v226"
	sdServiceIgnored["SysVStartPriority"] = "SysV ordering hint; systemd ignores it"
	sdServiceIgnored["TimeoutCleanSec"] = "bounds `systemctl clean`; slinitctl clean removes the directories itself, without a time limit"

	registerService("RestartSteps", sdRule{custom: func(cfg *SystemdConfig, _, val string) []SystemdWarning {
		lcStateOf(cfg).restartSteps = strings.TrimSpace(val)
		return nil
	}})
	registerService("RestartMaxDelaySec", sdRule{custom: func(cfg *SystemdConfig, _, val string) []SystemdWarning {
		lcStateOf(cfg).restartMaxDelay = strings.TrimSpace(val)
		return nil
	}})
	registerService("StabilitySec", sdRule{custom: func(cfg *SystemdConfig, _, val string) []SystemdWarning {
		st := lcStateOf(cfg)
		if strings.TrimSpace(val) == "" {
			st.stability = "" // the default for the type again
			return nil
		}
		s, ok := parseSystemdSeconds(val, "infinity")
		if !ok {
			return []SystemdWarning{{"WARN", "StabilitySec=" + val + " is no time span — ignored, as systemd does"}}
		}
		st.stability = s
		return nil
	}})
	registerService("RestartMaxConsecutive", sdRule{custom: func(cfg *SystemdConfig, _, val string) []SystemdWarning {
		st := lcStateOf(cfg)
		v := strings.TrimSpace(val)
		if v == "" || v == "infinity" {
			st.maxConsecutive = ""
			return nil
		}
		n, err := strconv.ParseUint(v, 10, 31)
		if err != nil {
			return []SystemdWarning{{"WARN", "RestartMaxConsecutive=" + val + " is no number of restarts — ignored, as systemd does"}}
		}
		st.maxConsecutive = strconv.FormatUint(n, 10)
		return nil
	}})
	// The socket units to read with the service (systemd_socket.go).
	registerService("Sockets", sdRule{custom: func(cfg *SystemdConfig, _, val string) []SystemdWarning {
		// No reset by an empty value, and a name that is no socket unit
		// costs only itself (config_parse_service_sockets).
		var warns []SystemdWarning
		for _, n := range strings.Fields(val) {
			if !strings.HasSuffix(n, ".socket") {
				warns = append(warns, SystemdWarning{"WARN", "Sockets=" + n + " is not a .socket unit — ignored, as systemd does"})
				continue
			}
			if !slices.Contains(cfg.socketUnits, n) {
				cfg.socketUnits = append(cfg.socketUnits, n)
			}
		}
		return warns
	}})
	registerFinisher(lcFinish)
}

// lcExitList records one RestartPreventExitStatus= / SuccessExitStatus=
// assignment in its own list. The words systemd would log and skip are
// reported here, where the line is.
func lcExitList(cfg *SystemdConfig, key, val string) []SystemdWarning {
	st := lcStateOf(cfg)
	v := strings.TrimSpace(trimQuotes(val))
	if key == "SuccessExitStatus" {
		if v == "" {
			st.success = nil
			return nil
		}
		out, warns, _ := lcStatusList(key, true)(v)
		st.success = append(st.success, strings.Fields(out)...)
		return warns
	}
	if v == "" {
		st.prevent = nil
		return nil
	}
	out, warns, _ := lcStatusList(key, false)(v)
	st.prevent = append(st.prevent, strings.Fields(out)...)
	return warns
}

// lcRuntimeMaxRule records RuntimeMaxSec=; lcFinish decides whether it
// can be carried. A value systemd refuses keeps the earlier one.
func lcRuntimeMaxRule(cfg *SystemdConfig, key, val string) []SystemdWarning {
	v := strings.TrimSpace(trimQuotes(val))
	out, _, err := lcRuntimeMax(v)
	if err == nil && out != "0" {
		err = validateSlinitSetting("runtime-max-sec", out)
	}
	if err != nil {
		return []SystemdWarning{{"WARN", fmt.Sprintf("[Service] %s=%s ignored: %v", key, val, err)}}
	}
	st := lcStateOf(cfg)
	if out == "0" {
		st.runtimeMax, st.runtimeMaxRaw = "", "" // infinity: no limit
	} else {
		st.runtimeMax, st.runtimeMaxRaw = out, v
	}
	return nil
}

// lcAllSignals is every standard signal by name, for normal-exit; the
// realtime ones have no name there (a number is an exit code).
var lcAllSignals = []string{"SIGHUP", "SIGINT", "SIGQUIT", "SIGILL", "SIGTRAP", "SIGABRT", "SIGBUS", "SIGFPE",
	"SIGKILL", "SIGUSR1", "SIGSEGV", "SIGUSR2", "SIGPIPE", "SIGALRM", "SIGTERM", "SIGSTKFLT", "SIGCHLD", "SIGCONT",
	"SIGSTOP", "SIGTSTP", "SIGTTIN", "SIGTTOU", "SIGURG", "SIGXCPU", "SIGXFSZ", "SIGVTALRM", "SIGPROF", "SIGWINCH",
	"SIGIO", "SIGPWR", "SIGSYS"}

// lcFinish settles the lifecycle mappings that depend on more than one
// line of the unit.
func lcFinish(cfg *SystemdConfig) []SystemdWarning {
	st := lcStateOf(cfg)
	var warns []SystemdWarning

	// Restart=on-abnormal and on-abort restart after an unclean signal
	// (on-abnormal after a timeout or the watchdog too), never after an
	// exit code (service_shall_restart). Restart= maps them to
	// on-failure, which restarts after a non-zero exit code as well;
	// every exit code in normal-exit takes that back, and leaves the
	// exit a failure, as it is to systemd. RestartForceExitStatus= still
	// forces a restart, in both. A Type=forking daemon is not slinit's
	// child, so its end has no exit status (Vanished) and normal-exit
	// cannot tell an exit code from a signal: nothing is added for it.
	prevent := st.prevent
	//
	// Restart=on-watchdog restarts after the watchdog only: every exit
	// code and every signal slinit can name goes in normal-exit, which
	// leaves the restart slinit decides where the watchdog fires (and
	// where runtime-max-sec ends the run), which normal-exit does not
	// gate.
	if r := cfg.restartRaw; cfg.svcType != "scripted" && (r == "on-abnormal" || r == "on-abort" || r == "on-watchdog") {
		// slinit's clean signals (restartableFailure in pkg/service):
		// HUP, INT, USR1, USR2, TERM; systemd's: HUP, INT, TERM, PIPE.
		const signals = "SIGPIPE restarts it and SIGUSR1 or SIGUSR2 does not (slinit takes HUP, INT, TERM, USR1 " +
			"and USR2 for clean ends, systemd HUP, INT, TERM and PIPE)"
		var msg string
		switch {
		case cfg.svcType == "bgprocess":
			msg = "Restart=" + r + " → restart = on-failure: a Type=forking daemon is not slinit's child, so how it " +
				"ended is not known, and unlike systemd it is restarted after any end, an exit code included"
		case r == "on-watchdog":
			msg = "Restart=on-watchdog → restart = on-failure with every exit code 1-255 and every named signal in " +
				"normal-exit: as in systemd, restarted after the watchdog fired and not after an exit code or a " +
				"signal; unlike systemd, also after runtime-max-sec ended it, and after a realtime signal, which " +
				"normal-exit cannot name"
		case r == "on-abnormal":
			msg = "Restart=on-abnormal → restart = on-failure with every exit code 1-255 in normal-exit: as in " +
				"systemd, not restarted after an exit code, and restarted after an unclean signal, the watchdog or " +
				"runtime-max-sec; unlike systemd, not after a start timeout (slinit restarts only a service that " +
				"had started), and " + signals
		default:
			msg = "Restart=on-abort → restart = on-failure with every exit code 1-255 in normal-exit: as in " +
				"systemd, not restarted after an exit code or a start timeout, and restarted after an unclean " +
				"signal; unlike systemd, also after the watchdog or runtime-max-sec, and " + signals
		}
		if cfg.svcType != "bgprocess" {
			prevent = slices.Clone(prevent)
			for c := 1; c <= 255; c++ {
				prevent = append(prevent, strconv.Itoa(c))
			}
			if r == "on-watchdog" {
				prevent = append(prevent, lcAllSignals...)
			}
		}
		warns = append(warns, SystemdWarning{"NOTE", msg})
	}

	// A status in both lists is not restarted in systemd, which asks
	// RestartPreventExitStatus= first; slinit asks restart-force-exit-status
	// first.
	if v, ok := cfg.hasMapped("restart-force-exit-status"); ok && len(st.prevent) > 0 {
		keep := slices.DeleteFunc(strings.Fields(v), func(w string) bool { return slices.Contains(st.prevent, w) })
		if len(keep) == 0 {
			cfg.dropMapped("restart-force-exit-status")
		} else {
			cfg.setMapped("restart-force-exit-status", strings.Join(keep, " "))
		}
	}

	// Each list to its own setting, each status once.
	for _, l := range []struct {
		key   string
		words []string
	}{{"normal-exit", prevent}, {"success-exit-status", st.success}} {
		var list []string
		seen := map[string]bool{}
		for _, w := range l.words {
			if !seen[w] {
				seen[w] = true
				list = append(list, w)
			}
		}
		if len(list) == 0 {
			continue
		}
		v := strings.Join(list, " ")
		if err := validateSlinitSetting(l.key, v); err != nil {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s = %s ignored: %v", l.key, v, err)})
		} else {
			cfg.setMapped(l.key, v)
		}
	}

	// A Type=forking unit without PIDFile=: systemd looks for the main
	// process itself (GuessMainPID=, on by default), and without one runs
	// the unit all the same; slinit needs to know which process to follow.
	if cfg.svcType == "bgprocess" && cfg.pidFile == "" {
		switch v, ok := cfg.hasMapped("guess-main-pid"); {
		case !ok:
			cfg.setMapped("guess-main-pid", "yes")
		case v == "no" && !cfg.remainAfterExit:
			warns = append(warns, SystemdWarning{"WARN", "GuessMainPID=no with no PIDFile= on a Type=forking service: " +
				"slinit does not start it, not knowing which process to follow. Add a PIDFile="})
		}
	}

	// RestartForceExitStatus= on a oneshot: systemd runs a failed one
	// again, and never one that succeeded, so 0 says nothing there; slinit
	// does not retry a start that failed.
	if v, ok := cfg.hasMapped("restart-force-exit-status"); ok && cfg.svcType == "scripted" &&
		slices.ContainsFunc(strings.Fields(v), func(f string) bool { return f != "0" }) {
		warns = append(warns, SystemdWarning{"WARN", "RestartForceExitStatus=" + v + " on a Type=oneshot service: " +
			"systemd runs it again after such an exit; slinit does not, its start has failed"})
	}

	// kill-mode is acted on by process services alone.
	if v, ok := cfg.hasMapped("kill-mode"); ok && cfg.svcType != "process" {
		warns = append(warns, SystemdWarning{"NOTE", "KillMode=" + v + " → kill-mode = " + v +
			", which slinit acts on for type = process only; this " + cfg.svcType +
			" service is stopped as without it"})
	}

	warns = append(warns, lcFinishRemain(cfg)...)
	warns = append(warns, lcFinishRuntimeMax(cfg, st)...)
	warns = append(warns, lcFinishBusName(cfg, st)...)
	warns = append(warns, lcFinishRestartSteps(cfg, st)...)
	warns = append(warns, lcFinishOneshotRestart(cfg)...)
	warns = append(warns, lcFinishStartRetry(cfg)...)
	warns = append(warns, lcFinishStability(cfg, st)...)
	return warns
}

// lcFinishStability maps StabilitySec= and RestartMaxConsecutive=. Neither
// says anything of a scripted service, which slinit does not restart by
// itself; systemd ignores StabilitySec= on
// Type=oneshot too. A unit without StabilitySec= has nothing written for
// it: slinit uses systemd's default for the type where RestartMaxConsecutive=
// is set, and without that keeps RestartSteps= growing over the runs.
func lcFinishStability(cfg *SystemdConfig, st *lcState) []SystemdWarning {
	if cfg.svcType == "scripted" {
		var warns []SystemdWarning
		if st.stability != "" {
			warns = append(warns, SystemdWarning{"NOTE", "StabilitySec= has no effect on Type=oneshot, as in systemd"})
		}
		if st.maxConsecutive != "" {
			warns = append(warns, SystemdWarning{"NOTE", "RestartMaxConsecutive= not carried: slinit does not restart a " +
				"Type=oneshot (scripted) service by itself"})
		}
		return warns
	}
	if st.stability != "" {
		cfg.setMapped("stability-sec", st.stability)
	}
	if st.maxConsecutive != "" {
		cfg.setMapped("restart-max-consecutive", st.maxConsecutive)
	}
	return nil
}

// lcFinishOneshotRestart: systemd refuses Restart=always and
// Restart=on-success on Type=oneshot (service_verify), and slinit does
// too. The other Restart= values re-run a failed oneshot in systemd;
// slinit never re-runs a scripted service's command, so the value is
// reported rather than kept with no effect.
func lcFinishOneshotRestart(cfg *SystemdConfig) []SystemdWarning {
	if cfg.svcType != "scripted" || cfg.restart == "no" {
		return nil
	}
	switch cfg.restart {
	case "yes", "on-success":
		cfg.errs = append(cfg.errs, "Restart="+cfg.restartRaw+" is not allowed for Type=oneshot; systemd refuses the unit too")
		return nil
	}
	cfg.restart = "no"
	return []SystemdWarning{{"WARN", "Restart=" + cfg.restartRaw + " not carried: slinit does not run a Type=oneshot " +
		"(scripted) service's command again when it fails"}}
}

// lcFinishStartRetry says that restart does not cover a start that fails
// (ServiceRecord.failedToStart ends the activation), where systemd takes
// Restart= for it too. Only for the types that report when they are ready
// or started, whose start can fail long after the exec. A NOTE, as nothing
// is wrong with such a unit and most daemons are one. on-success and
// on-watchdog do not retry a failed start in systemd either.
func lcFinishStartRetry(cfg *SystemdConfig) []SystemdWarning {
	switch cfg.unitType {
	case "notify", "notify-reload", "forking", "exec", "dbus":
	default:
		return nil
	}
	does := "applies Restart= to it too"
	switch cfg.restartRaw {
	case "always", "on-failure":
	case "on-abnormal":
		does = "does after an unclean signal or a timeout"
	case "on-abort":
		does = "does after an unclean signal"
	default:
		return nil
	}
	return []SystemdWarning{{"NOTE", "Restart=" + cfg.restartRaw + " on Type=" + cfg.unitType + ": slinit does not try again a start " +
		"that fails before the service is ready, nor an automatic restart that does (but for want of processes, memory or " +
		"file descriptors); systemd " + does}}
}

// lcFinishRestartSteps maps RestartSteps= and RestartMaxDelaySec= onto
// restart-steps and restart-delay-cap, the same geometric curve from
// restart-delay. They need each other, as systemd's service_verify says:
// one alone is ignored with a warning. A RestartMaxDelaySec= below
// RestartSec= lowers RestartSec= to it, as systemd does, and leaves no
// curve. Without RestartSec= the curve starts at systemd's 100ms.
func lcFinishRestartSteps(cfg *SystemdConfig, st *lcState) []SystemdWarning {
	if st.restartSteps == "" && st.restartMaxDelay == "" {
		return nil
	}
	steps := 0
	if st.restartSteps != "" {
		n, err := strconv.Atoi(st.restartSteps)
		if err != nil || n < 0 || n > 3000 {
			return []SystemdWarning{{"WARN", "RestartSteps=" + st.restartSteps + " is not 0 to 3000 — ignored, as systemd does"}}
		}
		steps = n
	}
	maxSecs := ""
	if st.restartMaxDelay != "" && st.restartMaxDelay != "infinity" {
		s, ok := parseSystemdSeconds(st.restartMaxDelay, "")
		if !ok {
			return []SystemdWarning{{"WARN", "RestartMaxDelaySec=" + st.restartMaxDelay + " is no time span — ignored, as systemd does"}}
		}
		maxSecs = s
	}
	switch {
	case steps > 0 && maxSecs == "":
		return []SystemdWarning{{"WARN", "RestartSteps= without RestartMaxDelaySec= — ignored, as systemd ignores it"}}
	case steps == 0 && maxSecs != "":
		return []SystemdWarning{{"WARN", "RestartMaxDelaySec= without RestartSteps= — ignored, as systemd ignores it"}}
	case steps == 0:
		return nil
	}
	if cfg.restartDelay == "" {
		cfg.restartDelay = "0.1" // systemd's RestartSec= default
	}
	base, _ := strconv.ParseFloat(cfg.restartDelay, 64)
	limit, _ := strconv.ParseFloat(maxSecs, 64)
	if base <= 0 {
		// systemd's backoff needs RestartSec= above 0 to grow from.
		return []SystemdWarning{{"NOTE", "RestartSteps= has no effect with RestartSec=0, as in systemd"}}
	}
	if limit <= base {
		if limit < base {
			cfg.restartDelay = maxSecs
		}
		return []SystemdWarning{{"NOTE", "RestartMaxDelaySec= is not above RestartSec=: the delay stays at " +
			cfg.restartDelay + "s, as in systemd"}}
	}
	cfg.setMapped("restart-steps", strconv.Itoa(steps))
	cfg.setMapped("restart-delay-cap", maxSecs)
	return nil
}

// lcFinishRuntimeMax: systemd ignores RuntimeMaxSec= on Type=oneshot,
// whose run is bounded by TimeoutStartSec=; Type= may come after it,
// so this is decided here. Elsewhere slinit's runtime-max-sec ends the
// run as a timeout failure, so restart= applies as Restart= does.
func lcFinishRuntimeMax(cfg *SystemdConfig, st *lcState) []SystemdWarning {
	if st.runtimeMax == "" {
		return nil
	}
	if cfg.svcType == "scripted" {
		return []SystemdWarning{{"NOTE", "RuntimeMaxSec=" + st.runtimeMaxRaw + " dropped: systemd ignores it on Type=oneshot " +
			"(TimeoutStartSec= bounds the run)"}}
	}
	cfg.setMapped("runtime-max-sec", st.runtimeMax)
	return []SystemdWarning{{"NOTE", "RuntimeMaxSec= → runtime-max-sec; when it passes slinit fails the service as timed out " +
		"and restart= applies, as in systemd"}}
}

// lcWatchdogGap is why WatchdogSec= has no slinit equivalent outside a
// notify service (see systemd_map_notify.go, which maps it there).
var lcWatchdogGap = sdGap{why: "the service is not Type=notify, so it has no channel for WATCHDOG=1 keepalives; " +
	"the service runs without a watchdog"}

// lcWord passes a value on as it is. An empty one, which slinit's setting
// takes for its default, systemd ignores (DEFINE_CONFIG_PARSE_ENUM).
func lcWord(v string) (string, []SystemdWarning, error) {
	if v == "" {
		return "", nil, errors.New("it is empty, and systemd ignores it: the value before it stays")
	}
	return v, nil, nil
}

// lcBool turns a systemd boolean into slinit's, which knows no on/off,
// y/n or t/f.
func lcBool(v string) (string, []SystemdWarning, error) {
	b, err := systemdBool(v)
	if err != nil {
		return "", nil, err
	}
	if b {
		return "yes", nil, nil
	}
	return "no", nil, nil
}

// lcNonBlocking: NonBlocking= → socket-non-blocking, for the listeners. An
// instance of an Accept=yes socket gets a connection, which slinit-inetd
// passes as it accepted it.
func lcNonBlocking(cfg *SystemdConfig, key, val string) []SystemdWarning {
	v, warns, err := lcBool(strings.TrimSpace(trimQuotes(val)))
	if err != nil {
		return []SystemdWarning{exIgnored(key, val, err)}
	}
	if cfg.acceptTmpl {
		if v == "yes" {
			warns = append(warns, SystemdWarning{"NOTE", "NonBlocking=yes not carried: with Accept=yes slinit-inetd passes " +
				"each connection in blocking mode"})
		}
		return warns
	}
	cfg.setMapped("socket-non-blocking", v)
	return warns
}

// lcSendSIGKILL: SendSIGKILL=no is survive-final-kill-signal = yes.
func lcSendSIGKILL(v string) (string, []SystemdWarning, error) {
	b, err := systemdBool(v)
	if err != nil {
		return "", nil, err
	}
	if b {
		return "no", nil, nil
	}
	return "yes", []SystemdWarning{{"NOTE", "SendSIGKILL=no → survive-final-kill-signal = yes; after the stop timeout " +
		"slinit keeps the service stopping until its process exits, where systemd lets the unit stop and leaves the process behind"}}, nil
}

// lcSeconds converts a systemd time span to slinit's decimal seconds;
// inf is what infinity becomes, or "" when the directive refuses it.
func lcSeconds(inf string) func(string) (string, []SystemdWarning, error) {
	return func(v string) (string, []SystemdWarning, error) {
		s, ok := parseSystemdSeconds(v, inf)
		if !ok {
			return "", nil, fmt.Errorf("%q is no time span slinit can take", v)
		}
		return s, nil, nil
	}
}

// lcRuntimeMax converts RuntimeMaxSec= to runtime-max-sec, which is a
// Go duration (it requires a unit) and reads 0 as no limit.
func lcRuntimeMax(v string) (string, []SystemdWarning, error) {
	s, ok := parseSystemdSeconds(v, "0")
	if !ok {
		return "", nil, fmt.Errorf("%q is no time span", v)
	}
	if v != "infinity" {
		f, err := strconv.ParseFloat(s, 64)
		switch {
		case err != nil:
			return "", nil, err
		case f == 0:
			// systemd stops such a service the moment it is running;
			// slinit would read it as no limit.
			return "", nil, fmt.Errorf("0 stops the service as soon as it runs, and slinit reads 0 as no limit")
		case f*float64(time.Second) >= float64(maxConfigDuration):
			// Longer than a time.Duration holds (about 146 years):
			// never, which is what slinit's 0 says.
			s = "0"
		}
	}
	if s == "0" {
		// infinity, systemd's default: no limit, and it undoes an
		// earlier assignment.
		return "0", nil, nil
	}
	return s + "s", nil, nil
}

// lcUnsigned is systemd's config_parse_unsigned for a decimal value.
func lcUnsigned(v string) (string, []SystemdWarning, error) {
	n, err := strconv.ParseUint(v, 10, 31)
	if err != nil {
		return "", nil, fmt.Errorf("%q is no count", v)
	}
	return strconv.FormatUint(n, 10), nil, nil
}

func lcStartLimitBurst(v string) (string, []SystemdWarning, error) {
	n, _, err := lcUnsigned(v)
	if err != nil {
		return "", nil, err
	}
	return n, []SystemdWarning{{"NOTE", "StartLimitBurst= → restart-limit-count, which counts automatic restarts only; " +
		"systemd counts every start, the first and manual ones included"}}, nil
}

// lcSignalNames is systemd's static_signal_table: the names it takes,
// with or without "SIG", case-sensitive.
var lcSignalNames = map[string]bool{
	"HUP": true, "INT": true, "QUIT": true, "ILL": true, "TRAP": true, "ABRT": true, "BUS": true,
	"FPE": true, "KILL": true, "USR1": true, "SEGV": true, "USR2": true, "PIPE": true, "ALRM": true,
	"TERM": true, "STKFLT": true, "CHLD": true, "CONT": true, "STOP": true, "TSTP": true, "TTIN": true,
	"TTOU": true, "URG": true, "XCPU": true, "XFSZ": true, "VTALRM": true, "PROF": true, "WINCH": true,
	"IO": true, "PWR": true, "SYS": true,
}

// glibc's SIGRTMIN and SIGRTMAX on Linux: NPTL keeps 32 and 33.
const lcSigRTMin, lcSigRTMax = 34, 64

// lcSignalFrom is systemd's signal_from_string: a number 1..64, a name
// with or without "SIG", or RTMIN+n / RTMAX-n. It returns slinit's
// spelling, "SIG" and the name, or the number for a realtime signal,
// which slinit has no name for.
func lcSignalFrom(v string) (string, error) {
	if n, err := strconv.Atoi(v); err == nil {
		if n < 1 || n > lcSigRTMax {
			return "", fmt.Errorf("signal %d out of range", n)
		}
		return v, nil
	}
	s := strings.TrimPrefix(v, "SIG")
	if lcSignalNames[s] {
		return "SIG" + s, nil
	}
	for _, rt := range []struct {
		prefix string
		base   int
		sign   int
	}{{"RTMIN", lcSigRTMin, 1}, {"RTMAX", lcSigRTMax, -1}} {
		rest, ok := strings.CutPrefix(s, rt.prefix)
		if !ok {
			continue
		}
		if rest == "" {
			return strconv.Itoa(rt.base), nil
		}
		want := "+"
		if rt.sign < 0 {
			want = "-"
		}
		if !strings.HasPrefix(rest, want) {
			break
		}
		n, err := strconv.Atoi(rest[1:])
		if err != nil || n < 0 || n > lcSigRTMax-lcSigRTMin {
			break
		}
		return strconv.Itoa(rt.base + rt.sign*n), nil
	}
	return "", fmt.Errorf("%q is no signal", v)
}

func lcSignal(v string) (string, []SystemdWarning, error) {
	s, err := lcSignalFrom(v)
	return s, nil, err
}

// lcExitStatusNames is systemd's exit_status_mappings: the names an
// exit status list takes for a number (src/shared/exit-status.h).
var lcExitStatusNames = map[string]int{
	"SUCCESS": 0, "FAILURE": 1,
	// LSB
	"INVALIDARGUMENT": 2, "NOTIMPLEMENTED": 3, "NOPERMISSION": 4, "NOTINSTALLED": 5,
	"NOTCONFIGURED": 6, "NOTRUNNING": 7,
	// BSD sysexits.h
	"USAGE": 64, "DATAERR": 65, "NOINPUT": 66, "NOUSER": 67, "NOHOST": 68, "UNAVAILABLE": 69,
	"SOFTWARE": 70, "OSERR": 71, "OSFILE": 72, "CANTCREAT": 73, "IOERR": 74, "TEMPFAIL": 75,
	"PROTOCOL": 76, "NOPERM": 77, "CONFIG": 78,
	// systemd's own; 223 and 234 are retired and have no name.
	"CHDIR": 200, "NICE": 201, "FDS": 202, "EXEC": 203, "MEMORY": 204, "LIMITS": 205,
	"OOM_ADJUST": 206, "SIGNAL_MASK": 207, "STDIN": 208, "STDOUT": 209, "CHROOT": 210,
	"IOPRIO": 211, "TIMERSLACK": 212, "SECUREBITS": 213, "SETSCHEDULER": 214, "CPUAFFINITY": 215,
	"GROUP": 216, "USER": 217, "CAPABILITIES": 218, "CGROUP": 219, "SETSID": 220, "CONFIRM": 221,
	"STDERR": 222, "PAM": 224, "NETWORK": 225, "NAMESPACE": 226, "NO_NEW_PRIVILEGES": 227,
	"SECCOMP": 228, "SELINUX_CONTEXT": 229, "PERSONALITY": 230, "APPARMOR": 231,
	"ADDRESS_FAMILIES": 232, "RUNTIME_DIRECTORY": 233, "CHOWN": 235, "SMACK_PROCESS_LABEL": 236,
	"KEYRING": 237, "STATE_DIRECTORY": 238, "CACHE_DIRECTORY": 239, "LOGS_DIRECTORY": 240,
	"CONFIGURATION_DIRECTORY": 241, "NUMA_POLICY": 242, "CREDENTIALS": 243, "BPF": 244, "KSM": 245,
	"MEMORY_THP": 246, "EXCEPTION": 255,
}

// lcStatusList converts one assignment of an exit status list, as
// config_parse_set_status reads it: words that are an exit status (a
// name above or 0..255) or else a signal. systemd logs a word it cannot
// parse and keeps the rest; so does this. skipZero leaves exit 0 out.
func lcStatusList(key string, skipZero bool) func(string) (string, []SystemdWarning, error) {
	return func(v string) (string, []SystemdWarning, error) {
		var out []string
		var warns []SystemdWarning
		drop := func(w, why string) {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s: %s %s — left out", key, v, w, why)})
		}
		for _, w := range strings.Fields(v) {
			code, named := lcExitStatusNames[w]
			if !named && w != "" && strings.Trim(w, "0123456789") == "" {
				n, err := strconv.ParseUint(w, 10, 8)
				if err != nil {
					drop(w, "is no exit status (0..255), and systemd ignores it")
					continue
				}
				code, named = int(n), true
			}
			if named {
				if code != 0 || !skipZero {
					out = append(out, strconv.Itoa(code))
				}
				continue
			}
			sig, err := lcSignalFrom(w)
			switch {
			case err != nil:
				drop(w, "is no exit status or signal, and systemd ignores it")
			case !strings.HasPrefix(sig, "SIG"):
				// A bare number in the list is an exit code.
				target := map[string]string{"SuccessExitStatus": "success-exit-status",
					"RestartForceExitStatus": "restart-force-exit-status"}[key]
				if target == "" {
					target = "normal-exit"
				}
				drop(w, "is a realtime signal, which "+target+" cannot name")
			default:
				out = append(out, sig)
			}
		}
		return strings.Join(out, " "), warns, nil
	}
}

// lcAction converts systemd's emergency actions to slinit's system
// actions. slinit's shutdown is always the orderly one.
func lcAction(v string) (string, []SystemdWarning, error) {
	switch v {
	case "none", "reboot", "poweroff", "halt", "soft-reboot", "kexec":
		return v, nil, nil
	case "exit":
		return v, []SystemdWarning{{"NOTE", "action exit: systemd on a host (not in a container) powers off instead; " +
			"slinit as PID 1 ignores it, and ends only a user or container instance"}}, nil
	}
	base, note := "", ""
	switch v {
	case "reboot-force", "reboot-immediate", "poweroff-force", "poweroff-immediate",
		"halt-force", "halt-immediate", "exit-force", "soft-reboot-force", "kexec-force":
		base = strings.TrimSuffix(strings.TrimSuffix(v, "-force"), "-immediate")
		note = "slinit stops the services in order first"
		if base == "exit" {
			note += "; systemd on a host powers off instead, and slinit as PID 1 ignores exit"
		}
	default:
		return "", nil, fmt.Errorf("%q is no emergency action", v)
	}
	return base, []SystemdWarning{{"NOTE", fmt.Sprintf("action %s → %s: %s", v, base, note)}}, nil
}

func lcKillMode(v string) (string, []SystemdWarning, error) {
	switch v {
	case "control-group", "mixed", "process":
		return v, nil, nil
	case "none":
		return v, []SystemdWarning{{"NOTE", "KillMode=none → kill-mode = none; unlike systemd, slinit still sends " +
			"final-kill-signal when the stop timeout passes"}}, nil
	}
	return "", nil, fmt.Errorf("%q is no kill mode", v)
}

func lcRestartMode(v string) (string, []SystemdWarning, error) {
	switch v {
	case "normal", "direct":
		return v, nil, nil
	case "debug":
		return "normal", []SystemdWarning{{"NOTE", "RestartMode=debug → restart-mode = normal; slinit has no " +
			"debug-logged restarts and sets no $DEBUG_INVOCATION"}}, nil
	}
	return "", nil, fmt.Errorf("%q is no restart mode", v)
}

func lcStopFailureMode(v string) (string, []SystemdWarning, error) {
	if v == "abort" {
		return v, []SystemdWarning{{"NOTE", "TimeoutStopFailureMode=abort: slinit waits stop-timeout after the " +
			"SIGABRT before final-kill-signal, as systemd without TimeoutAbortSec=; with it, set timeout-abort-sec by hand"}}, nil
	}
	return v, nil, nil
}

// lcFDStorePreserve: slinit's "no" keeps the store across a restart and
// releases it on a final stop, which is systemd's "restart" (its
// default). systemd's "no" releases it on every stop; slinit has none.
func lcFDStorePreserve(v string) (string, []SystemdWarning, error) {
	switch v {
	case "restart":
		return "no", nil, nil
	case "on-success":
		return v, nil, nil
	}
	b, err := systemdBool(v)
	if err != nil {
		return "", nil, fmt.Errorf("%q is none of no, yes, restart, on-success", v)
	}
	if b {
		return "yes", nil, nil
	}
	return "no", []SystemdWarning{{"NOTE", "FileDescriptorStorePreserve=" + v + " → file-descriptor-store-preserve = no, " +
		"which keeps the store across a restart; systemd releases it on every stop"}}, nil
}

// lcBusName records BusName=, whose specifiers systemd expands; Type=
// may come later, so lcFinishBusName decides.
func lcBusName(cfg *SystemdConfig, key, val string) []SystemdWarning {
	v, warns := expandSpecifiers(cfg, key, strings.TrimSpace(trimQuotes(val)))
	err := validateSlinitSetting("bus-name", v)
	if v == "" {
		// No bus name in systemd, which ignores the line; slinit
		// would read it as clearing an earlier one.
		err = fmt.Errorf("an empty bus name is invalid")
	}
	if err != nil {
		return append(warns, SystemdWarning{"WARN", fmt.Sprintf("[Service] %s=%s ignored: %v", key, val, err)})
	}
	st := lcStateOf(cfg)
	st.busName, st.busNameRaw = v, strings.TrimSpace(trimQuotes(val))
	return warns
}

// lcFinishBusName: slinit's bus-name does one thing, it holds the start
// until the name is on the bus. That is systemd's Type=dbus, which a unit with
// a BusName= and no Type= has too (defaultType). For any other
// type systemd only records the name, and a gate there would hold every
// start of the service on a bus that may not be up, so the name is not
// carried. slinit offers no option to keep the name without the gate.
func lcFinishBusName(cfg *SystemdConfig, st *lcState) []SystemdWarning {
	if st.busName == "" {
		return nil
	}
	if cfg.unitType != "dbus" {
		return []SystemdWarning{{"NOTE", "BusName=" + st.busNameRaw + " not carried: slinit's bus-name holds the start " +
			"until the name is on the bus, which systemd does for Type=dbus only"}}
	}
	cfg.setMapped("bus-name", st.busName)
	bus := "system"
	if cfg.scope.IsUser() {
		// systemd's user manager watches the user's own bus.
		bus = "session"
		cfg.setMapped("bus-name-scope", "session")
	}
	return []SystemdWarning{{"NOTE", "BusName= → bus-name; slinit counts the service started once the name is on the " +
		bus + " bus. systemd also stops it when the name is lost later, slinit does not"}}
}

// lcRebootArgument maps RebootArgument=, whose specifiers systemd
// expands. slinit expands $VAR in reboot-argument, so a $ is doubled. An
// empty one takes back an earlier one.
func lcRebootArgument(cfg *SystemdConfig, key, val string) []SystemdWarning {
	v, warns := expandSpecifiers(cfg, key, strings.TrimSpace(trimQuotes(val)))
	if v == "" {
		cfg.dropMapped("reboot-argument")
		return warns
	}
	return append(warns, cfg.applyRule("Service", key, v, sdRule{key: "reboot-argument", conv: func(v string) (string, []SystemdWarning, error) {
		return strings.ReplaceAll(v, "$", "$$"), nil, nil
	}})...)
}

// lcRemainAfterExit: Type=oneshot's mapping, slinit's scripted type, stays
// started after its command anyway; the other two have remain-after-exit
// for it. Type= may come later in the unit, so lcFinishRemain decides.
func lcRemainAfterExit(cfg *SystemdConfig, key, val string) []SystemdWarning {
	b, err := systemdBool(strings.TrimSpace(trimQuotes(val)))
	if err != nil {
		return []SystemdWarning{{"WARN", fmt.Sprintf("[Service] %s=%s ignored: %v", key, val, err)}}
	}
	cfg.remainAfterExit = b
	return nil
}

func lcFinishRemain(cfg *SystemdConfig) []SystemdWarning {
	if !cfg.remainAfterExit || cfg.svcType != "process" && cfg.svcType != "bgprocess" {
		return nil
	}
	cfg.setMapped("remain-after-exit", "yes")
	if cfg.svcType != "bgprocess" {
		success, _ := cfg.hasMapped("success-exit-status")
		listed := strings.Fields(success)
		for _, sig := range []string{"SIGHUP", "SIGINT", "SIGTERM", "SIGPIPE"} {
			if !slices.Contains(listed, sig) {
				return []SystemdWarning{{"NOTE", "RemainAfterExit=yes: slinit takes a process that SIGHUP, SIGINT, SIGTERM or " +
					"SIGPIPE ended for a failed one, and does not keep the service started then, where systemd does. " +
					"SuccessExitStatus= with the four has slinit keep it too"}}
			}
		}
		return nil
	}
	if cfg.restart != "" && cfg.restart != "no" {
		return []SystemdWarning{{"NOTE", "RemainAfterExit=yes with Restart= on Type=forking: slinit cannot tell how a daemon " +
			"ended, and restarts the service, where systemd keeps it active after a clean end"}}
	}
	if guess, _ := cfg.hasMapped("guess-main-pid"); cfg.pidFile != "" || guess == "yes" {
		return []SystemdWarning{{"NOTE", "RemainAfterExit=yes on Type=forking: slinit cannot tell how a daemon ended, and " +
			"keeps the service started also after a crash, where systemd marks it failed"}}
	}
	return nil // no daemon is followed, in systemd either
}

// lcLoneRef is a word that is one $VAR reference, which systemd splits
// into words once expanded.
var lcLoneRef = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^\$[A-Za-z_][A-Za-z0-9_]*$`) })

// lcShellCommand writes argv, in slinit's $ syntax, as the shell
// command an exec-condition runs with /bin/sh -c. Every word is single
// quoted, so the shell takes it as it is once slinit has expanded its
// variables at load (a value holding a quote would break out; they come
// from slinit's own environment); a lone $VAR is left bare, so that the
// shell splits its value as systemd does.
func lcShellCommand(argv []string) (string, bool) {
	parts := make([]string, len(argv))
	for i, w := range argv {
		if strings.ContainsAny(w, "\n\r") {
			return "", false
		}
		if lcLoneRef().MatchString(w) {
			parts[i] = w
			continue
		}
		parts[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(parts, " "), true
}

// lcExecCondition maps each ExecCondition= command to an exec-condition
// of its own: slinit checks every one, as systemd runs them in turn.
func lcExecCondition(cfg *SystemdConfig, key, val string) []SystemdWarning {
	if strings.TrimSpace(val) == "" {
		cfg.dropMapped("exec-condition")
		return nil
	}
	cmds, warns, err := parseExecLine(cfg, key, val)
	if err != nil {
		cfg.errs = append(cfg.errs, err.Error())
		return warns
	}
	for _, c := range cmds {
		argv := c.cmd.argv
		// systemd expands the variables when it runs the command, from
		// the unit's environment, EnvironmentFile= included; so does the
		// shell an exec-condition runs in, given them as "$$" (the same
		// words as ExecStart= through runtimeShellArgv).
		rt := runtimeVars(c.refs)
		var value string
		ok := true
		switch {
		case holdsNewline(argv):
			if argv, ok = newlineShellArgv(argv); ok {
				if c.ignoreFailure {
					argv = ignoreFailureArgv(argv)
				}
				value, ok = lcShellCommand(argv)
			}
		case rt:
			value = "set -f; " + shellScript(argv)
			if c.ignoreFailure {
				value += " || :"
			}
			if strings.ContainsAny(value, "\n\r") {
				ok = false
			}
			value = strings.ReplaceAll(value, "$", "$$")
		case c.ignoreFailure:
			// systemd counts any failure of a "-" command as success
			// before it looks at the exit status, so the condition holds.
			value, ok = lcShellCommand(ignoreFailureArgv(argv))
		default:
			value, ok = lcShellCommand(argv)
		}
		if !ok {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
				"%s=%s: an argument holds a newline, which an exec-condition cannot beside a variable the shell sets itself — condition dropped", key, val)})
			continue
		}
		// "+" runs it as root; so does "!", which keeps the sandbox in
		// systemd, but slinit gives a condition no sandbox either way.
		value = privPrefix(c.fullPriv || c.noSetuid) + value
		if err := validateSlinitSetting("exec-condition", value); err != nil {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s ignored: %v", key, val, err)})
			continue
		}
		warns = append(warns, warnArgv0(key, c.cmd.argv0)...)
		warns = append(warns, warnExecVarsRT(key, c.refs, c.bad, rt)...)
		cfg.mapped = append(cfg.mapped, kvPair{"exec-condition", value})
	}
	return append(warns, SystemdWarning{"NOTE", "ExecCondition=" + val + " → exec-condition, run with /bin/sh -c for at " +
		"most 10 s; any failure skips the service, where systemd fails the start on exit 255 or a signal"})
}

// lcPermissionsStartOnly reports PermissionsStartOnly=. Its effect is
// applied by parseExecLine, which writes every Exec*= command but
// ExecStart= with slinit's "+" while it is on: systemd runs those
// control commands without the sandbox and the User=/Group= switch.
func lcPermissionsStartOnly(cfg *SystemdConfig, key, val string) []SystemdWarning {
	v := strings.TrimSpace(val)
	if v == "" {
		return nil
	}
	on, err := systemdBool(v)
	if err != nil {
		return []SystemdWarning{{"WARN", fmt.Sprintf("[Service] %s=%s ignored: %v", key, val, err)}}
	}
	if !on {
		return nil
	}
	return []SystemdWarning{{"NOTE", key + "=" + val + ": systemd's deprecated form of \"+\" on every command but ExecStart= — " +
		"those are written with slinit's \"+\" (run as root, without the service's run-as and sandbox)"}}
}
