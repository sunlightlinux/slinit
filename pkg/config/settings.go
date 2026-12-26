// Package config implements the dinit-compatible service configuration file parser.
package config

import "strings"

// OperatorType identifies what assignment operators a setting supports.
type OperatorType uint8

const (
	OpEquals    OperatorType = 1 << iota // setting = value
	OpColon                              // setting: value
	OpPlusEqual                          // setting += value
)

// SettingInfo describes a recognized setting.
type SettingInfo struct {
	Name     string
	Operator OperatorType
}

// KnownSettings maps setting names to their allowed operators.
// This matches dinit's setting registry from load-service.cc.
var KnownSettings = map[string]OperatorType{
	// Service identity
	"type":        OpEquals,
	"description": OpEquals,
	"author":      OpEquals,
	"version":     OpEquals,
	"usage":       OpEquals,

	// Dependencies (use colon)
	"depends-on":    OpColon,
	"depends-ms":    OpColon,
	"waits-for":     OpColon,
	"wants":         OpColon,
	"prepared-by":   OpColon,
	"depends-on.d":  OpColon,
	"depends-ms.d":  OpColon,
	"waits-for.d":   OpColon,
	"prepared-by.d": OpColon,
	"before":        OpColon,
	"after":         OpColon,
	"part-of":       OpColon, // not a dependency: see service/partof.go
	"conflicts":     OpColon, // see service/conflicts.go
	"on-failure":    OpColon, // see service/onfailure.go
	"upholds":       OpColon, // see service/upholds.go
	// systemd PropagatesReloadTo= / ReloadPropagatedFrom=; see
	// service/reloadsignal.go.
	"propagates-reload-to":   OpColon,
	"on-success":             OpColon, // systemd OnSuccess=; see service/onfailure.go
	"reload-propagated-from": OpColon,
	// systemd PropagatesStopTo= / StopPropagatedFrom=; see
	// service/stopprop.go.
	"propagates-stop-to":   OpColon,
	"stop-propagated-from": OpColon,
	// s6-rc-style bundle: names a group of services this "internal"
	// service pulls up as a unit. Accepts either `=` (single-line
	// comma/space list) or repeated `:` (one name per line).
	"bundle-of": OpEquals | OpColon,
	// s6-log-style regex selection chain; see LogSelect in parser.go
	// for evaluation order. Repeatable so long chains can span lines.
	"log-select": OpEquals | OpColon,

	// Commands
	"command":        OpEquals | OpPlusEqual,
	"command-argv0":  OpEquals, // runit chpst -b: override argv[0] presented to the exec'd target
	"stop-command":   OpEquals | OpPlusEqual,
	"reload-command": OpEquals | OpPlusEqual,
	// systemd ExecReloadPost=; see service/reload.go.
	"reload-post-command": OpEquals | OpPlusEqual,

	// Working directory
	"working-dir": OpEquals,

	// Environment
	"env-file": OpEquals | OpPlusEqual,
	// plain or systemd: how the env-files are written.
	"env-file-format": OpEquals,
	// KEY=VALUE words, quoted as a command's; += adds, = replaces.
	"environment": OpEquals | OpPlusEqual,

	// Process management
	"run-as":                     OpEquals,
	"supplementary-groups":       OpEquals | OpPlusEqual,
	"dynamic-user":               OpEquals,
	"file-descriptor-store-max":  OpEquals,
	"manual":                     OpEquals,
	"refuse-manual-start":        OpEquals,
	"refuse-manual-stop":         OpEquals,
	"stop-when-unneeded":         OpEquals,
	"restart":                    OpEquals,
	"smooth-recovery":            OpEquals,
	"failure-conditions":         OpEquals,
	"no-boot-marker":             OpEquals,
	"normal-exit":                OpEquals | OpPlusEqual,
	"restart-force-exit-status":  OpEquals | OpPlusEqual,
	"success-exit-status":        OpEquals | OpPlusEqual,
	"stop-timeout":               OpEquals,
	"start-delay":                OpEquals,
	"start-when-idle":            OpEquals,
	"hook-timeout":               OpEquals,
	"start-timeout":              OpEquals,
	"timeout-sec":                OpEquals,
	"timeout-abort-sec":          OpEquals,
	"timeout-start-failure-mode": OpEquals,
	"restart-mode":               OpEquals,
	"exec-condition":             OpEquals,
	"exit-type":                  OpEquals,
	"restart-delay":              OpEquals,
	"restart-delay-step":         OpEquals,
	"restart-delay-cap":          OpEquals,
	"restart-steps":              OpEquals,
	"stability-sec":              OpEquals,
	"restart-max-consecutive":    OpEquals,
	"restart-randomized-delay":   OpEquals,
	"restart-max-delay":          OpEquals,
	"restart-limit-interval":     OpEquals,
	"restart-limit-count":        OpEquals,
	"term-signal":                OpEquals,
	"send-sighup":                OpEquals,
	"termsignal":                 OpEquals, // deprecated alias (dinit compat)
	"stopsig":                    OpEquals, // OpenRC alias
	"reload-signal":              OpEquals, // upstart-inspired: signal sent by `slinitctl reload-signal`
	"reload-notify":              OpEquals, // Type=notify-reload: the reload is over at READY=1
	"follow-pid":                 OpEquals,
	"pid-file":                   OpEquals,
	"ready-notification":         OpEquals,
	"watchdog-timeout":           OpEquals,

	// Logging
	"logfile":                    OpEquals,
	"stderr-logfile":             OpEquals,
	"stderr-logfile-max-size":    OpEquals,
	"stderr-logfile-max-files":   OpEquals,
	"stderr-logfile-rotate-time": OpEquals,
	"log-type":                   OpEquals,
	"log-buffer-size":            OpEquals,
	"logfile-permissions":        OpEquals,
	"logfile-uid":                OpEquals,
	"logfile-gid":                OpEquals,

	// Socket activation
	"socket-listen":          OpEquals | OpPlusEqual, // multiple sockets via +=
	"socket-reuseport":       OpEquals,
	"socket-protocol":        OpEquals,
	"socket-accept":          OpEquals,
	"socket-multicast-group": OpEquals,
	"socket-permissions":     OpEquals | OpPlusEqual,
	"socket-uid":             OpEquals | OpPlusEqual,
	"socket-gid":             OpEquals | OpPlusEqual,
	"socket-activation":      OpEquals, // "immediate" (default) or "on-demand"
	"socket-fdname":          OpEquals | OpPlusEqual,
	"socket-set-environment": OpEquals | OpPlusEqual,

	// Commands of the sockets (sockethook.go)
	"socket-pre-start-command":  OpEquals | OpPlusEqual,
	"socket-post-start-command": OpEquals | OpPlusEqual,
	"socket-post-stop-command":  OpEquals | OpPlusEqual,

	// Per-listener socket options (socketopts.go)
	"socket-pass-credentials":        OpEquals,
	"socket-pass-security":           OpEquals,
	"socket-pass-packet-info":        OpEquals,
	"socket-keepalive":               OpEquals,
	"socket-receive-buffer":          OpEquals,
	"socket-send-buffer":             OpEquals,
	"socket-backlog":                 OpEquals,
	"socket-directory-mode":          OpEquals | OpPlusEqual,
	"socket-priority":                OpEquals,
	"socket-timestamping":            OpEquals,
	"socket-non-blocking":            OpEquals,
	"socket-free-bind":               OpEquals,
	"socket-transparent":             OpEquals,
	"socket-bind-to-device":          OpEquals,
	"socket-broadcast":               OpEquals,
	"socket-no-delay":                OpEquals,
	"socket-pass-pidfd":              OpEquals,
	"socket-accept-file-descriptors": OpEquals,
	"socket-keepalive-time":          OpEquals,
	"socket-keepalive-interval":      OpEquals,
	"socket-keepalive-probes":        OpEquals,
	"socket-defer-accept":            OpEquals,
	"socket-ip-tos":                  OpEquals,
	"socket-ip-ttl":                  OpEquals,
	"socket-mark":                    OpEquals,
	"socket-tcp-congestion":          OpEquals,
	"socket-pipe-size":               OpEquals,
	"socket-symlinks":                OpEquals | OpPlusEqual,

	"socket-max-connections":            OpEquals,
	"socket-max-connections-per-source": OpEquals,
	"socket-accept-fds":                 OpEquals,

	// Chaining
	"chain-to": OpEquals,

	// Options (flags)
	"options": OpEquals | OpPlusEqual,

	// Alias
	"provides": OpEquals,

	// Profile subsystem (runsvchdir-inspired). Services tagged with
	// at least one profile become active only when the operator has
	// activated a matching profile via slinitctl. Services without
	// any profile tag are "global" and always eligible.
	"profile": OpEquals | OpPlusEqual,

	// Consumer (dinit uses =, slinit originally used :, accept both)
	"consumer-of":              OpEquals | OpColon,
	"shared-logger":            OpEquals, // name of shared logger service (multi-service log mux)
	"shared-logger-lossy":      OpEquals, // (on the logger svc) svlogd -L: drop lines instead of blocking producers
	"shared-logger-queue-size": OpEquals, // (on the logger svc) buffered channel depth for lossy mode

	// Load options
	"load-options": OpEquals | OpPlusEqual,

	// rlimits
	"rlimit-nofile":     OpEquals,
	"rlimit-core":       OpEquals,
	"rlimit-data":       OpEquals,
	"rlimit-as":         OpEquals,
	"rlimit-memlock":    OpEquals,
	"rlimit-cpu":        OpEquals,
	"rlimit-fsize":      OpEquals,
	"rlimit-stack":      OpEquals,
	"rlimit-rss":        OpEquals,
	"rlimit-nproc":      OpEquals,
	"rlimit-locks":      OpEquals,
	"rlimit-sigpending": OpEquals,
	"rlimit-msgqueue":   OpEquals,
	"rlimit-nice":       OpEquals,
	"rlimit-rtprio":     OpEquals,
	"rlimit-rttime":     OpEquals,
	"rlimit-addrspace":  OpEquals, // dinit compat alias for rlimit-as

	// cgroup
	"cgroup":        OpEquals,
	"slice":         OpEquals,
	"delegate":      OpEquals,
	"run-in-cgroup": OpEquals, // dinit compat alias for cgroup
	// systemd DelegateSubgroup=; see process.SpawnCgroupPath.
	"delegate-subgroup": OpEquals,

	// cgroup v2 resource limits
	"cgroup-memory-max":  OpEquals,
	"cgroup-memory-high": OpEquals,
	"cgroup-memory-min":  OpEquals,
	"cgroup-memory-low":  OpEquals,
	"cgroup-swap-max":    OpEquals,
	"cgroup-pids-max":    OpEquals,
	"cgroup-cpu-weight":  OpEquals,
	"cgroup-cpu-max":     OpEquals,
	"cgroup-io-weight":   OpEquals,

	// per-device io limits, "DEVICE VALUE" (repeatable, one per device)
	"cgroup-io-read-bandwidth-max":    OpEquals | OpPlusEqual,
	"cgroup-io-write-bandwidth-max":   OpEquals | OpPlusEqual,
	"cgroup-io-read-iops-max":         OpEquals | OpPlusEqual,
	"cgroup-io-write-iops-max":        OpEquals | OpPlusEqual,
	"cgroup-io-device-weight":         OpEquals | OpPlusEqual,
	"cgroup-io-device-latency-target": OpEquals | OpPlusEqual,

	"cgroup-cpuset-cpus": OpEquals,
	"cgroup-cpuset-mems": OpEquals,
	"cgroup-hugetlb":     OpEquals,
	"cgroup-setting":     OpEquals | OpPlusEqual, // generic: file value
	"slice-setting":      OpEquals | OpPlusEqual, // slice file value

	// nice/ioprio
	"nice":          OpEquals,
	"ioprio":        OpEquals,
	"oom-score-adj": OpEquals,

	// per-service file-creation mask
	"umask": OpEquals,

	// AppArmor confinement
	"apparmor-load":   OpEquals,
	"apparmor-switch": OpEquals,

	// systemd-style auto-managed service directories
	"runtime-directory":            OpEquals,
	"state-directory":              OpEquals,
	"cache-directory":              OpEquals,
	"logs-directory":               OpEquals,
	"configuration-directory":      OpEquals,
	"runtime-directory-mode":       OpEquals,
	"state-directory-mode":         OpEquals,
	"cache-directory-mode":         OpEquals,
	"logs-directory-mode":          OpEquals,
	"configuration-directory-mode": OpEquals,
	"runtime-directory-preserve":   OpEquals,

	// developer debug: SIGSTOP child before exec
	"debug": OpEquals,

	// path-based activation: lists, "+=" adds a path (any one fires)
	"start-on-path-make-directory":         OpEquals,
	"start-on-path-limit":                  OpEquals,
	"start-on-path-rerun":                  OpEquals,
	"start-on-path-exists":                 OpEquals | OpPlusEqual,
	"start-on-path-exists-glob":            OpEquals | OpPlusEqual,
	"start-on-path-changed":                OpEquals | OpPlusEqual,
	"start-on-path-modified":               OpEquals | OpPlusEqual,
	"start-on-directory-not-empty":         OpEquals | OpPlusEqual,
	"start-on-mount":                       OpEquals,
	"wants-mounts-for":                     OpEquals | OpPlusEqual,
	"start-on-calendar":                    OpEquals | OpPlusEqual,
	"start-on-calendar-persistent":         OpEquals,
	"start-on-calendar-wake":               OpEquals,
	"start-on-calendar-randomized-delay":   OpEquals,
	"start-on-calendar-fixed-random-delay": OpEquals,
	"start-on-calendar-randomized-offset":  OpEquals,
	"start-on-clock-change":                OpEquals,
	"start-on-timezone-change":             OpEquals,
	"start-on-boot-sec":                    OpEquals | OpPlusEqual,
	"start-on-unit-active-sec":             OpEquals,
	"start-on-active-sec":                  OpEquals | OpPlusEqual,
	"start-on-unit-inactive-sec":           OpEquals,

	// cpu affinity
	"cpu-affinity": OpEquals,

	// real-time scheduling (telco / 5G data plane)
	"sched-policy":        OpEquals,
	"sched-priority":      OpEquals,
	"sched-runtime":       OpEquals,
	"sched-deadline":      OpEquals,
	"sched-period":        OpEquals,
	"sched-reset-on-fork": OpEquals,

	// memory locking + NUMA placement (telco / 5G data plane)
	"mlockall":       OpEquals,
	"numa-mempolicy": OpEquals,
	"numa-nodes":     OpEquals,

	// capabilities
	"capabilities":            OpEquals | OpPlusEqual,
	"capability-bounding-set": OpEquals | OpPlusEqual,
	"securebits":              OpEquals | OpPlusEqual,

	// utmp
	"inittab-id":   OpEquals,
	"inittab-line": OpEquals,

	// Extra commands (OpenRC-style custom actions)
	"extra-command":         OpEquals,
	"extra-started-command": OpEquals,

	// Runit-inspired features
	"finish-command":       OpEquals | OpPlusEqual,
	"pre-start-command":    OpEquals | OpPlusEqual,
	"post-start-command":   OpEquals | OpPlusEqual,
	"ready-check-command":  OpEquals | OpPlusEqual,
	"ready-check-interval": OpEquals,
	"pre-stop-hook":        OpEquals | OpPlusEqual,
	"env-dir":              OpEquals,
	"env-generator":        OpEquals,
	"chroot":               OpEquals,
	"mount-api-vfs":        OpEquals, // systemd MountAPIVFS=
	"lock-file":            OpEquals,
	"new-session":          OpEquals,
	"namespace-pid":        OpEquals,
	"private-pids":         OpEquals, // systemd PrivatePIDs=
	"private-users":        OpEquals, // systemd PrivateUsers=
	"namespace-mount":      OpEquals,
	"namespace-net":        OpEquals,
	"namespace-uts":        OpEquals,
	"namespace-ipc":        OpEquals,
	"namespace-user":       OpEquals,
	"namespace-cgroup":     OpEquals,
	"namespace-uid-map":    OpEquals | OpPlusEqual,
	"namespace-gid-map":    OpEquals | OpPlusEqual,
	"close-stdin":          OpEquals,
	"close-stdout":         OpEquals,
	"close-stderr":         OpEquals,

	// Pre-start fail-fast path checks (OpenRC-inspired)
	"required-files": OpEquals | OpPlusEqual,
	"required-dirs":  OpEquals | OpPlusEqual,

	// systemd-style seccomp-bpf filter (#4). The filter list supports
	// '~' first-item prefix for deny mode, '@group' tokens for the
	// curated groups in pkg/seccomp, and bare syscall names. Repeatable
	// with '+='.
	"system-call-filter":        OpEquals | OpPlusEqual,
	"system-call-architectures": OpEquals | OpPlusEqual,
	"system-call-error-number":  OpEquals,
	"system-call-log":           OpEquals | OpPlusEqual,
	// io_uring operations: names, comma- or space-separated, '~' on an
	// assignment to deny rather than allow. systemd's IOUringFilter=.
	"io-uring-filter": OpEquals | OpPlusEqual,

	// systemd-style Restrict*/Protect* hardening cluster (#7 v1).
	// Each is a yes/no toggle. Some apply via an additional seccomp
	// deny filter, some via extra mount ops in the runner; several do
	// both. Combined with the user's system-call-filter via the
	// kernel's "most-restrictive of all loaded filters wins" rule.
	"protect-kernel-tunables": OpEquals,
	"protect-kernel-modules":  OpEquals,
	"protect-kernel-logs":     OpEquals,
	"protect-clock":           OpEquals,
	"protect-control-groups":  OpEquals,
	"protect-hostname":        OpEquals,
	"lock-personality":        OpEquals,
	// systemd Restrict*/MemoryDenyWriteExecute hardening — argument-
	// checking BPF fragments + one prctl. Each is yes/no. address-
	// families accepts an allow-list of AF_* tokens or empty (deny all).
	// Bucket B — legacy-safe niches. Each is a small runner-side
	// prctl / madvise / procfs write, or a stop-time cleanup on the
	// master side (remove-ipc). Grouped with the Restrict* set because
	// operators who reach for hardening tend to reach for these too.
	"coredump-filter":  OpEquals,
	"timer-slack-nsec": OpEquals,
	"memory-ksm":       OpEquals,
	"remove-ipc":       OpEquals,
	"ignore-sigpipe":   OpEquals,
	"personality":      OpEquals,
	"utmp-mode":        OpEquals,

	// Bucket C — v261/262 catch-up.
	"cpuset-partition":             OpEquals,
	"cache-directory-quota":        OpEquals,
	"logs-directory-quota":         OpEquals,
	"state-directory-quota":        OpEquals,
	"cache-directory-accounting":   OpEquals,
	"logs-directory-accounting":    OpEquals,
	"state-directory-accounting":   OpEquals,
	"startup-allowed-cpus":         OpEquals,
	"startup-allowed-memory-nodes": OpEquals,
	"startup-cpu-weight":           OpEquals,
	"startup-io-weight":            OpEquals,
	"startup-memory-high":          OpEquals,
	"startup-memory-low":           OpEquals,
	"startup-memory-max":           OpEquals,
	"startup-swap-max":             OpEquals,
	"timeout-stop-failure-mode":    OpEquals,
	"watchdog-signal":              OpEquals,
	"final-kill-signal":            OpEquals,
	"survive-final-kill-signal":    OpEquals,
	"restart-kill-signal":          OpEquals,
	"kill-mode":                    OpEquals,

	// Bucket D — env + credential pipeline.
	"pass-environment":    OpEquals | OpPlusEqual,
	"inherit-environment": OpEquals | OpPlusEqual,
	"unset-environment":   OpEquals | OpPlusEqual,
	"exec-search-path":    OpEquals,
	"standard-input-file": OpEquals,
	"standard-input-text": OpEquals | OpPlusEqual,
	"standard-input-data": OpEquals | OpPlusEqual,
	"open-file":           OpEquals | OpPlusEqual,
	"import-credential":   OpEquals | OpPlusEqual,
	"notify-access":       OpEquals,
	"guess-main-pid":      OpEquals,
	"remain-after-exit":   OpEquals,
	"sandbox-hooks":       OpEquals,

	// Bucket E (partial, "Bucket A+"): SELinux + SMACK LSM domain
	// setters. Complement apparmor-switch — a service that opted into
	// AppArmor confinement previously has no way to express the same
	// intent for SELinux/SMACK hosts. Both are small parser + runner
	// adds; the rest of Bucket E (root-image, extension-images, bpf-
	// delegate, luo-session, bus-name, usb-function, log-namespace,
	// pam-name, tty-*) is deferred with rationale in project memory.
	"selinux-context":     OpEquals,
	"smack-process-label": OpEquals,

	// Bucket E — TTY cluster for console services (getty, agetty-
	// equivalents, serial-console handlers). Every knob no-ops
	// unless tty-path is set; the others are refinements on top.
	// bus-name / bus-policy — config-parity with systemd D-Bus
	// unit files. See parser.go docstring: bus-name holds the start
	// until the name has an owner on the bus; bus-policy
	// is deprecated in systemd (removed with kdbus abandonment)
	// and slinit accepts-warns.
	"bus-name":       OpEquals,
	"bus-policy":     OpEquals,
	"bus-name-scope": OpEquals, // system|session, default system

	"tty-path":                  OpEquals,
	"tty-columns":               OpEquals,
	"tty-rows":                  OpEquals,
	"tty-vhangup":               OpEquals,
	"tty-vt-disallocate":        OpEquals,
	"tty-reset":                 OpEquals,
	"restrict-realtime":         OpEquals,
	"restrict-namespaces":       OpEquals,
	"restrict-suidsgid":         OpEquals,
	"restrict-file-systems":     OpEquals,
	"restrict-address-families": OpEquals | OpPlusEqual,
	"memory-deny-write-execute": OpEquals,

	// systemd-style filesystem sandbox (applied via slinit-runner in a
	// fresh mount namespace; CLONE_NEWNS is auto-implied)
	"private-tmp":            OpEquals,
	"private-devices":        OpEquals,
	"device-policy":          OpEquals,
	"device-allow":           OpEquals | OpPlusEqual,
	"ip-address-allow":       OpEquals | OpPlusEqual,
	"ip-address-deny":        OpEquals | OpPlusEqual,
	"socket-bind-allow":      OpEquals | OpPlusEqual,
	"socket-bind-deny":       OpEquals | OpPlusEqual,
	"bind-network-interface": OpEquals,
	"protect-system":         OpEquals,
	"read-only-paths":        OpEquals | OpPlusEqual,
	"read-write-paths":       OpEquals | OpPlusEqual,
	"protect-home":           OpEquals,
	"inaccessible-paths":     OpEquals | OpPlusEqual,
	"no-exec-paths":          OpEquals | OpPlusEqual,
	"exec-paths":             OpEquals | OpPlusEqual,
	"network-namespace-path": OpEquals,
	"ipc-namespace-path":     OpEquals,
	"protect-proc":           OpEquals,
	"proc-subset":            OpEquals,
	"bind-paths":             OpEquals | OpPlusEqual,
	"bind-read-only-paths":   OpEquals | OpPlusEqual,
	"temporary-filesystem":   OpEquals | OpPlusEqual,

	"restrict-network-interfaces": OpEquals | OpPlusEqual,

	// Virtual TTY (screen-like attach/detach)
	"vtty":            OpEquals, // true/false
	"vtty-scrollback": OpEquals, // scrollback buffer size in bytes

	// Cron-like periodic tasks
	"cron-command":            OpEquals | OpPlusEqual,
	"cron-interval":           OpEquals,
	"cron-on-unit-active":     OpEquals, // alias for cron-interval (systemd naming)
	"cron-delay":              OpEquals,
	"cron-on-active":          OpEquals, // alias for cron-delay (systemd naming)
	"cron-on-error":           OpEquals,
	"cron-calendar":           OpEquals,
	"cron-randomized-delay":   OpEquals,
	"cron-fixed-random-delay": OpEquals,
	"cron-accuracy-sec":       OpEquals,
	"cron-persistent":         OpEquals,

	// Continuous health checking
	"healthcheck-command":      OpEquals | OpPlusEqual,
	"healthcheck-interval":     OpEquals,
	"healthcheck-delay":        OpEquals,
	"healthcheck-max-failures": OpEquals,
	"unhealthy-command":        OpEquals | OpPlusEqual,

	// Platform keywords (OpenRC-compatible)
	"keyword": OpEquals,

	// Output/error logger (OpenRC OUTPUT_LOGGER / ERROR_LOGGER)
	"output-logger": OpEquals | OpPlusEqual,
	"error-logger":  OpEquals | OpPlusEqual,

	// Log rotation and filtering
	"logfile-max-size":        OpEquals,
	"logfile-max-files":       OpEquals,
	"logfile-min-files":       OpEquals, // svlogd Nmin: keep at least N old files on ENOSPC drain
	"logfile-rotate-time":     OpEquals,
	"log-processor":           OpEquals | OpPlusEqual,
	"log-include":             OpEquals,
	"log-exclude":             OpEquals,
	"log-rate-limit-interval": OpEquals,
	"log-rate-limit-burst":    OpEquals,
	"log-level-max":           OpEquals,
	"syslog-identifier":       OpEquals,
	"syslog-facility":         OpEquals,
	"syslog-level":            OpEquals,
	"syslog-level-prefix":     OpEquals,
	"log-extra-fields":        OpEquals | OpPlusEqual,
	"log-sanitize":            OpEquals, // svlogd -r: replace control chars with this single ASCII char
	"log-sanitize-extra":      OpEquals, // svlogd -R: additional bytes to treat as replaceable
	"log-max-line-length":     OpEquals, // svlogd -l: truncate lines longer than N bytes with '+' marker
	"log-timestamp":           OpEquals, // svlogd -t/-tt/-ttt: prepend timestamp to each line
	"log-line-prefix":         OpEquals, // svlogd log/config p<prefix>: static per-line prefix
	"log-read-buffer-size":    OpEquals, // svlogd -b: bytes per pipe Read call (default 4096)
	"log-forward-udp":         OpEquals, // svlogd u/U: forward each line via UDP as a syslog packet
	"log-forward-format":      OpEquals, // rfc3164 (default) or rfc5424
	"log-forward-facility":    OpEquals, // syslog facility name (default "daemon")
	"log-forward-tag":         OpEquals, // syslog tag (default = service name)
	// s6-log-style priority alert channel: high-severity lines are
	// also copied to alert-file. Independent of log-level-max (which
	// drops from the main file); a line can appear in both, only in
	// the alert channel, or only in the main file depending on the
	// two thresholds.
	"alert-file":  OpEquals,
	"alert-level": OpEquals,

	// systemd-style appliance actions
	"failure-action":             OpEquals,
	"success-action":             OpEquals,
	"failure-action-exit-status": OpEquals,
	"success-action-exit-status": OpEquals,
	"start-limit-action":         OpEquals,
	"reboot-argument":            OpEquals,
	"runtime-max-sec":            OpEquals,
	"runtime-randomized-extra":   OpEquals,
	"job-timeout-sec":            OpEquals,
	"oom-policy":                 OpEquals,

	// systemd JobTimeoutAction= / JobTimeoutRebootArgument= /
	// JobRunningTimeoutSec=.
	"job-timeout-action":          OpEquals,
	"job-timeout-reboot-argument": OpEquals,
	"job-running-timeout-sec":     OpEquals,

	// systemd-style PSI pressure watches (cgroup v2). Both keys per
	// resource are needed to arm the trigger: the *-watch key opts in,
	// the *-threshold key sets the stall duration within a 2-second
	// window. Threshold defaults to 200ms when watch=on and threshold
	// is unset (matches systemd's default).
	"memory-pressure-watch":     OpEquals,
	"memory-pressure-threshold": OpEquals,
	"cpu-pressure-watch":        OpEquals,
	"cpu-pressure-threshold":    OpEquals,
	"io-pressure-watch":         OpEquals,
	"io-pressure-threshold":     OpEquals,
	// systemd MemoryPressureWatch= & co.: the service watches its own
	// pressure, told how through $*_PRESSURE_WATCH/_WRITE.
	"memory-pressure-export": OpEquals,
	"cpu-pressure-export":    OpEquals,
	"io-pressure-export":     OpEquals,
	// systemd ManagedOOM*=: slinit's managed-oom monitor (oomd.go).
	"managed-oom-memory-pressure":          OpEquals,
	"managed-oom-memory-pressure-limit":    OpEquals,
	"managed-oom-memory-pressure-duration": OpEquals,
	"managed-oom-swap":                     OpEquals,
	"managed-oom-preference":               OpEquals,

	// systemd MemoryTHP= — Transparent Huge Pages policy per service.
	// Applied child-side by slinit-runner via PR_SET_THP_DISABLE.
	"memory-thp": OpEquals,
	// systemd KeyringMode= — the service's session keyring.
	"keyring-mode": OpEquals,

	// systemd FileDescriptorStorePreserve= — whether the fd-store
	// (introduced with file-descriptor-store-max) is retained across
	// stop/restart. Values: yes | no | on-success.
	"file-descriptor-store-preserve": OpEquals,

	// systemd-style per-service credentials
	"load-credential": OpEquals | OpPlusEqual,
	"set-credential":  OpEquals | OpPlusEqual,
}

// IsKnownSetting returns true if the setting name is recognized.
func IsKnownSetting(name string) bool {
	_, ok := KnownSettings[name]
	if ok {
		return true
	}
	// Dynamic prefix: control-command-SIGNAL (e.g., control-command-HUP)
	if strings.HasPrefix(name, "control-command-") {
		return true
	}
	// Dynamic prefix: condition-X / assert-X start predicates. The
	// suffix is validated when the predicate is parsed, so unknown
	// kinds still surface as parse errors with a useful name.
	if isPredicateSetting(name) {
		return true
	}
	return false
}

// ValidOperator checks if the given operator is valid for the setting.
// AssignOperator makes '=' and ':' interchangeable, as dinit does: its
// parser takes either on every setting ("there is currently no functional
// difference between either form of assignment", dinit-service(5)) and
// only checks '+='. A setting that takes one of them takes the other as
// that one, so `waits-for = x` reads as `waits-for: x` and `type: process`
// as `type = process`. A setting that accepts both keeps the one written
// (none of them reads the two differently).
func AssignOperator(setting string, op OperatorType) OperatorType {
	if op != OpEquals && op != OpColon {
		return op
	}
	if ValidOperator(setting, op) {
		return op
	}
	other := OpColon
	if op == OpColon {
		other = OpEquals
	}
	if ValidOperator(setting, other) {
		return other
	}
	return op
}

func ValidOperator(setting string, op OperatorType) bool {
	allowed, ok := KnownSettings[setting]
	if ok {
		return allowed&op != 0
	}
	// Dynamic prefix: control-command-SIGNAL accepts = and +=
	if strings.HasPrefix(setting, "control-command-") {
		return (OpEquals|OpPlusEqual)&op != 0
	}
	// Predicates accept '=' only — the value is a single string.
	if isPredicateSetting(setting) {
		return op&OpEquals != 0
	}
	return false
}

func isPredicateSetting(name string) bool {
	return strings.HasPrefix(name, "condition-") || strings.HasPrefix(name, "assert-")
}

// OptionFlags maps option string names to their ServiceFlags field names.
var OptionFlags = map[string]string{
	"runs-on-console":     "RunsOnConsole",
	"starts-on-console":   "StartsOnConsole",
	"shares-console":      "SharesConsole",
	"pass-cs-fd":          "PassCSFD",
	"start-interruptible": "StartInterruptible",
	"skippable":           "Skippable",
	"signal-process-only": "SignalProcessOnly",
	"always-chain":        "AlwaysChain",
	"stops-last":          "StopsLast",
	"kill-all-on-stop":    "KillAllOnStop",
	"unmask-intr":         "UnmaskIntr",
	"starts-rwfs":         "RWReady",
	"starts-log":          "LogReady",
}
