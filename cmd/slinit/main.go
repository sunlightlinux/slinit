// slinit is a service manager and init system inspired by dinit, written in Go.
package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/nss"
	"github.com/sunlightlinux/slinit/internal/statefile"
	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/bootmode"
	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/eventloop"
	"github.com/sunlightlinux/slinit/pkg/hooks"
	etchostname "github.com/sunlightlinux/slinit/pkg/hostname"
	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/metrics"
	"github.com/sunlightlinux/slinit/pkg/mountwatch"
	"github.com/sunlightlinux/slinit/pkg/network"
	"github.com/sunlightlinux/slinit/pkg/pathwatch"
	"github.com/sunlightlinux/slinit/pkg/persist"
	"github.com/sunlightlinux/slinit/pkg/platform"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/recovery"
	"github.com/sunlightlinux/slinit/pkg/service"
	"github.com/sunlightlinux/slinit/pkg/shutdown"
	"github.com/sunlightlinux/slinit/pkg/snapshot"
	"github.com/sunlightlinux/slinit/pkg/svcdirwatch"
	"github.com/sunlightlinux/slinit/pkg/switchroot"
	"github.com/sunlightlinux/slinit/pkg/utmp"
	"github.com/sunlightlinux/slinit/pkg/watchdog"
	"golang.org/x/sys/unix"
)

// version is injected at build time via:
//
//	go build -ldflags "-X main.version=v1.10.10" ./cmd/slinit
//
// Local builds without ldflags report "dev".
var version = "dev"

const (
	defaultSystemServiceDir = "/etc/slinit.d"
	defaultUserServiceDir   = ".config/slinit.d"
	defaultBootService      = "boot"
	defaultSystemSocket     = "/run/slinit.socket"
	defaultUserSocket       = ".slinitctl"
)

// bootHostnameToSet returns the name PID 1 gives the kernel from
// /etc/hostname, or "" to leave cur alone. The first name line is
// normalised as systemd does: the whole file used to be passed, so a
// comment above the name became the hostname, and "host.example.com."
// kept its dot. The name as written is compared first: a container
// runtime sets the UTS name to the file's content verbatim, and a name
// systemd would normalise (my_host) must not be renamed under it.
func bootHostnameToSet(cur string) string {
	if etchostname.ReadStaticRaw() == cur {
		return ""
	}
	if h := etchostname.ReadStatic(); h != cur {
		return h
	}
	return ""
}

// maxOSThreads replaces the Go runtime's default limit of 10000 OS
// threads, past which it kills the process ("fatal error: thread
// exhaustion"). slinit holds one thread per running child: os/exec
// waits for a child in a blocking waitid, which parks a thread for as
// long as the child lives. So about 9900 running services were enough
// to kill PID 1 the moment the next one started, taking the machine
// with it. This is the kernel's own ceiling on tasks (PID_MAX_LIMIT on
// 64-bit), so the runtime no longer refuses a thread that the kernel
// would have given; a system out of tasks makes the next fork fail,
// which is a failed service start, not a dead init.
const maxOSThreads = 4 * 1024 * 1024

func init() {
	debug.SetMaxThreads(maxOSThreads)
}

// stringSlice implements flag.Value for repeated -t/--service flags.
type stringSlice []string

func (s *stringSlice) String() string { return strings.Join(*s, ",") }
func (s *stringSlice) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func main() {
	// The child a bounded sync runs in: syncs and exits (never as PID 1).
	shutdown.RunSyncHelper(os.Args)

	bootStartTime := time.Now()

	// SysV init compatibility: when invoked as halt/poweroff/reboot (via
	// /sbin/halt → slinit symlinks), act as a thin CLI that requests the
	// shutdown via the control socket. Must run before flag.Parse so the
	// compat shim isn't confused by slinit's own flag set.
	if handleSysVCompat() {
		return
	}

	// Claim the shutdown signals before anything else runs.
	//
	// The kernel only discards a signal sent to PID 1 when PID 1 has no
	// handler for it — and the Go runtime installs handlers for
	// everything at startup, so from the kernel's side we always have
	// one. Until signal.Notify claims a signal the runtime's own
	// disposition applies, and for SIGINT/SIGTERM/SIGQUIT that
	// disposition is to die. As PID 1 that is a kernel panic.
	//
	// The event loop used to register these itself, ~1600 lines later,
	// leaving the whole of boot unprotected: Ctrl+Alt+Del (which, with
	// CAD disabled, arrives as SIGINT) panicked the machine instead of
	// rebooting it. Signals that arrive before the loop starts queue on
	// this channel and are acted on as soon as it turns.
	earlySignals := eventloop.SetupEarlySignals()
	holdFatalSignals(os.Getpid() == 1)

	// A slinit executed by its own previous image to finish a shutdown
	// (pkg/shutdown/freshimage.go). After the signals are claimed: this
	// image is PID 1 for as long as the hook, the unmounts and the sync
	// take, and a signal it has no handler for would end it. It does
	// not come back: PID 1 that cannot use the state reboots, and
	// anything else exits as for any bad argument.
	if len(os.Args) == 3 && os.Args[1] == shutdown.ResumeArg {
		resumeShutdown(os.Args[2])
	}
	// And this program is one that can be executed that way.
	shutdown.AllowFreshImage()

	// Whether our output is a terminal, decided here because the
	// catch-all logger later points fd 1 at a pipe: asking afterwards
	// always answers "no". Drives the ANSI colour in the boot console —
	// a container's stdout is the runtime's log stream, where the escape
	// sequences are noise that some viewers render as "[ OK []".
	stdoutIsTTY := isTerminal(os.Stdout.Fd())

	// Parse command-line flags
	var (
		serviceDirs     string
		socketPath      string
		ownPidFile      string
		systemMode      bool
		userMode        bool
		containerMode   bool
		bootServices    stringSlice
		showVersion     bool
		logLevel        string
		consoleLevel    string
		quietMode       bool
		autoRecovery    bool
		envFile         string
		readyFD         int
		logFile         string
		cgroupPath      string
		cpuAffinityStr  string
		restoreSnapPath string
	)

	flag.StringVar(&serviceDirs, "services-dir", "", "service description directory (comma-separated for multiple)")
	flag.StringVar(&serviceDirs, "d", "", "service description directory (comma-separated for multiple)")
	flag.StringVar(&ownPidFile, "pidfile", "", "write slinit's own PID to this file")
	flag.StringVar(&socketPath, "socket-path", "", "control socket path")
	flag.StringVar(&socketPath, "p", "", "control socket path")
	flag.BoolVar(&systemMode, "system", false, "run as system service manager")
	flag.BoolVar(&systemMode, "s", false, "run as system service manager")
	flag.BoolVar(&systemMode, "m", false, "run as system manager (even if not PID 1)")
	flag.BoolVar(&systemMode, "system-mgr", false, "run as system manager (even if not PID 1)")
	flag.BoolVar(&userMode, "user", false, "run as user service manager")
	flag.BoolVar(&userMode, "u", false, "run as user service manager")
	flag.BoolVar(&containerMode, "o", false, "run in container mode (for Docker/LXC/Podman)")
	flag.BoolVar(&containerMode, "container", false, "run in container mode (for Docker/LXC/Podman)")
	flag.Var(&bootServices, "t", "service to start at boot (can be specified multiple times)")
	flag.Var(&bootServices, "service", "service to start at boot (can be specified multiple times)")
	flag.BoolVar(&showVersion, "version", false, "show version and exit")
	flag.StringVar(&logLevel, "log-level", "info", "log level (debug, info, notice, warn, error)")
	flag.StringVar(&consoleLevel, "console-level", "", "minimum level for console output (overrides log-level for console)")
	flag.BoolVar(&quietMode, "q", false, "suppress all but error output (equivalent to --console-level error)")
	flag.BoolVar(&quietMode, "quiet", false, "suppress all but error output (equivalent to --console-level error)")
	flag.BoolVar(&autoRecovery, "r", false, "auto-run recovery service on boot failure")
	flag.BoolVar(&autoRecovery, "auto-recovery", false, "auto-run recovery service on boot failure")
	flag.StringVar(&envFile, "e", "", "environment file to load at startup")
	flag.StringVar(&envFile, "env-file", "", "environment file to load at startup")
	flag.IntVar(&readyFD, "F", -1, "file descriptor to notify when boot service is ready")
	flag.IntVar(&readyFD, "ready-fd", -1, "file descriptor to notify when boot service is ready")
	// s6-linux-init-style container entrypoint sync (inverse of --ready-fd).
	// The container manager opens this fd inside the container, performs any
	// setup work (mount injections, ns attach), then closes the fd. slinit
	// blocks reading from it until EOF before proceeding with the boot
	// cascade. -1 disables the wait.
	var waitFD int
	flag.IntVar(&waitFD, "W", -1, "block until EOF on this file descriptor before booting (Docker-style entrypoint sync)")
	flag.IntVar(&waitFD, "wait-fd", -1, "block until EOF on this file descriptor before booting (Docker-style entrypoint sync)")
	flag.StringVar(&logFile, "l", "", "log to file instead of console")
	flag.StringVar(&logFile, "log-file", "", "log to file instead of console")
	flag.StringVar(&cgroupPath, "b", "", "default cgroup base path for services")
	flag.StringVar(&cgroupPath, "cgroup-path", "", "default cgroup base path for services")
	flag.StringVar(&cpuAffinityStr, "cpu-affinity", "", "default CPU affinity for daemon and services (e.g. 0-3)")
	flag.StringVar(&cpuAffinityStr, "a", "", "default CPU affinity for daemon and services (e.g. 0-3)")
	flag.StringVar(&restoreSnapPath, "restore-from-snapshot", "",
		"replay operator intent (activations, pins, triggers, global env) from a snapshot file written by a prior slinit instance")

	var catchAllLog string
	var noCatchAll bool
	flag.StringVar(&catchAllLog, "catch-all-log", "", "catch-all log file path (default: /run/slinit/catch-all.log)")
	flag.BoolVar(&noCatchAll, "B", false, "disable catch-all logger")
	flag.BoolVar(&noCatchAll, "no-catch-all", false, "disable catch-all logger")

	var shutdownGrace string
	flag.StringVar(&shutdownGrace, "shutdown-grace", "3s", "SIGTERM→SIGKILL grace period during shutdown (e.g. 3s, 5000ms)")

	var shutdownFinalSleep string
	flag.StringVar(&shutdownFinalSleep, "shutdown-final-sleep", "0",
		"settle pause between the SIGKILL wave and umountall (e.g. 500ms, 2s); 0 disables")

	var minimumUptimeSec string
	flag.StringVar(&minimumUptimeSec, "minimum-uptime-sec", "0",
		"anti-boot-loop floor: delay shutdown/reboot until the system has been up this long (e.g. 30s); 0 disables")

	var bootBanner string
	var initUmask string
	var consoleDup bool
	var devtmpfsPath string
	var runMode string
	var kcmdlineDest string
	var syslogSocket string
	flag.StringVar(&bootBanner, "banner", "slinit booting...", "boot banner (empty to disable)")
	flag.StringVar(&initUmask, "umask", "0022", "initial umask (octal)")
	flag.BoolVar(&consoleDup, "1", false, "duplicate log output to /dev/console (when using --log-file)")
	flag.BoolVar(&consoleDup, "console-dup", false, "duplicate log output to /dev/console (when using --log-file)")
	flag.StringVar(&devtmpfsPath, "devtmpfs-path", "/dev", "mount devtmpfs at this path (empty disables the mount)")
	flag.StringVar(&runMode, "run-mode", "mount", "how to stage /run at boot (mount|remount|keep)")
	flag.StringVar(&kcmdlineDest, "kcmdline-dest", "/run/slinit/kcmdline", "snapshot /proc/cmdline to this path (empty disables)")
	flag.StringVar(&syslogSocket, "syslog-socket", journal.SyslogPath, "serve this syslog socket into the journal in system mode (empty disables)")

	var kernelEnvStorePath string
	flag.StringVar(&kernelEnvStorePath, "kernel-env-store", "",
		"extract KEY=VALUE tokens from /proc/cmdline to this env-file path "+
			"(services can `env-file =` it; empty disables the extract)")

	var timestampFormat string
	flag.StringVar(&timestampFormat, "timestamp-format", "wallclock", "log timestamp format (wallclock|iso|tai64n|none)")

	var noWall bool
	flag.BoolVar(&noWall, "no-wall", false, "disable wall broadcasts at shutdown")

	var managerSecurebits string
	flag.StringVar(&managerSecurebits, "securebits", "",
		"secure bits every service gets on top of its own (names as for the securebits directive, e.g. 'exec-restrict-file exec-restrict-file-locked')")

	var bootRlimits string
	flag.StringVar(&bootRlimits, "rlimits", "",
		"global resource limits applied to slinit and inherited by every service "+
			"(comma-separated name=soft[:hard], e.g. 'nofile=65536,core=0,stack=8388608:unlimited')")

	var parallelStartLimit int
	var parallelSlowThreshold string
	var sysOverride string
	var confDir string
	flag.IntVar(&parallelStartLimit, "parallel-start-limit", 0, "max concurrent service starts (0=unlimited)")
	flag.StringVar(&parallelSlowThreshold, "parallel-start-slow-threshold", "10s", "time before a starting service is considered slow")

	var watchdogDevice string
	var watchdogTimeoutStr string
	var watchdogIntervalStr string
	var watchdogPretimeoutStr, watchdogGovernor string
	var noWatchdog bool
	flag.StringVar(&watchdogDevice, "watchdog-device", "", "hardware watchdog character device (auto-detected when empty)")
	flag.StringVar(&watchdogTimeoutStr, "watchdog-timeout", "60s", "kernel-side watchdog timeout (e.g. 30s, 2m)")
	flag.StringVar(&watchdogIntervalStr, "watchdog-interval", "", "watchdog ping interval (default: timeout/3)")
	flag.StringVar(&watchdogPretimeoutStr, "watchdog-pretimeout", "", "how long before the watchdog resets the machine the kernel runs the pretimeout governor (default: not at all)")
	flag.StringVar(&watchdogGovernor, "watchdog-pretimeout-governor", "", "kernel governor for --watchdog-pretimeout, e.g. panic or noop (default: the kernel's current one)")
	flag.DurationVar(&rebootWatchdogTimeout, "reboot-watchdog-timeout", rebootWatchdogTimeout, "how long the final part of a reboot may take before the hardware watchdog resets the machine (0: no watchdog there)")
	flag.DurationVar(&kexecWatchdogTimeout, "kexec-watchdog-timeout", 0, "as --reboot-watchdog-timeout, for a kexec, and counting on in the new kernel (default 0: none)")
	flag.BoolVar(&noWatchdog, "no-watchdog", false, "disable hardware watchdog feeder even when running as PID 1")
	flag.StringVar(&sysOverride, "sys", "", "override platform detection (docker, lxc, podman, wsl, xen0, xenu, none)")
	flag.StringVar(&sysOverride, "S", "", "override platform detection (short for --sys)")
	flag.StringVar(&confDir, "conf-dir", "", "override conf.d overlay directories (comma-separated; 'none' disables overlays)")

	var watchServiceDirs bool
	flag.BoolVar(&watchServiceDirs, "watch-services-dir", false,
		"auto-load/unload services when files appear or disappear in services-dir (inotify-based, opt-in)")

	var sentinelDir string
	flag.StringVar(&sentinelDir, "sentinel-dir", "",
		"directory to watch for runit-compatible sentinel files (stopit/reboot/poweroff + x); empty disables (opt-in)")

	var activeProfile string
	flag.StringVar(&activeProfile, "active-profile", "",
		"activate this named profile at boot (runsvchdir analogue); services declaring 'profile = <name>' filter against this. Empty = no filter (all services eligible)")

	var persistIntentDir string
	flag.StringVar(&persistIntentDir, "persist-intent", "",
		"directory for pin-intent persistence — `slinitctl stop --pin X` writes <dir>/X so the pin survives a reboot; empty disables (opt-in). Recommended value: /var/lib/slinit/intent")

	var ringBufSize int
	flag.IntVar(&ringBufSize, "stderr-ring-buffer-size", 0,
		"capture the daemon's own recent log lines in an N-byte ring buffer that is re-emitted periodically (runsvdir rolling-buffer analogue). 0 disables (opt-in)")
	var ringBufInterval time.Duration
	flag.DurationVar(&ringBufInterval, "stderr-ring-buffer-interval", 15*time.Minute,
		"how often the ring buffer's contents are re-emitted (only meaningful with --stderr-ring-buffer-size)")

	var heartbeatInterval time.Duration
	flag.DurationVar(&heartbeatInterval, "heartbeat-interval", 0,
		"emit a one-line health summary at this interval (services active/failed/stopped, restart rate, watchdog misses, RSS). 0 disables (opt-in)")
	var heartbeatWindow time.Duration
	flag.DurationVar(&heartbeatWindow, "heartbeat-restart-window", time.Minute,
		"window over which the heartbeat's 'restarts(N)' count is computed")

	var metricsListen string
	flag.StringVar(&metricsListen, "metrics-listen", "",
		"serve Prometheus metrics on this address (TCP \"host:port\", or \"unix:/path\"); off when empty")

	var emergencyTimeout time.Duration
	flag.DurationVar(&emergencyTimeout, "emergency-timeout", 0,
		"maximum time to wait for services to stop during shutdown before force-exit (default 90s; workloads with heavy docker/systemd-style teardown may need 3-5m)")

	storedFDs := -1
	flag.IntVar(&storedFDs, process.StoredFDsOption, -1,
		"internal: the descriptor with the list of the stored fds the previous slinit passed on at a soft reboot")

	bootWords := parseArgs(flag.CommandLine, os.Args[1:], os.Getpid() == 1)

	// Before anything starts a child, which would have them too.
	var carriedFDs map[string][]process.FDStoreEntry
	var carriedErr error
	if storedFDs >= 0 {
		carriedFDs, carriedErr = process.TakeCarriedFDs(storedFDs)
	}

	// As the host's PID 1 an exit is a kernel panic ("Attempted to kill
	// init!"), so an option whose value is only checked below is
	// reported and ignored there, as scanSysArgs does for the rest. A
	// container's slinit is PID 1 of its namespace only: exiting ends
	// the container, which is the loud failure its runtime expects.
	hostPID1 := os.Getpid() == 1 && !containerMode && !looksLikeContainer(sysOverride)

	if showVersion && hostPID1 {
		fmt.Fprintf(os.Stderr, "slinit: ignoring --version as PID 1\n")
		showVersion = false
	}
	if showVersion {
		detected := platform.Detect()
		if detected == platform.None {
			fmt.Printf("slinit version %s (platform: bare-metal)\n", version)
		} else {
			fmt.Printf("slinit version %s (platform: %s)\n", version, detected)
		}
		os.Exit(0)
	}

	// Container-manager entrypoint synchronization (s6-linux-init -W).
	// Runs BEFORE any other setup: the container manager may still be
	// injecting mounts, joining namespaces, or writing files under
	// /run — proceeding before EOF risks a race where slinit boots
	// against a half-prepared environment. Fail-closed on any I/O
	// error so a mis-wired entrypoint is loud, not silent.
	if waitFD >= 0 {
		if err := waitForFDClose(waitFD); err != nil {
			fmt.Fprintf(os.Stderr, "slinit: --wait-fd %d: %v\n", waitFD, err)
			if !hostPID1 {
				os.Exit(1)
			}
		}
	}

	// Make the threads the runtime will want later while the kernel still
	// gives them out (see threadreserve.go), as many as the task limits
	// leave room for (threadbudget.go). After the flags, which say whether
	// this is a container, and after --wait-fd, once the container manager
	// has put slinit in its final cgroup; before anything that starts
	// goroutines in numbers.
	applyThreadReserve(os.Getpid() == 1 && !containerMode && !looksLikeContainer(sysOverride))

	// Likewise the descriptors that a stop and a shutdown cannot do
	// without, while there are any.
	process.HoldDescriptorReserve()

	// Determine mode
	isPID1 := os.Getpid() == 1

	// The exit status an exit failure-action / success-action asks
	// for (failure-action-exit-status & co.), -1 for none. Container
	// mode exits with it below; a user-mode slinit here, after every
	// other deferred call (registered first so it runs last: the
	// pidfile removal below among them), as systemd --user returns it.
	var actionExit atomic.Int32
	actionExit.Store(-1)
	defer func() {
		if c := actionExit.Load(); c >= 0 && !isPID1 && !containerMode {
			os.Exit(int(c))
		}
	}()

	// --pidfile: record our own PID for an external supervisor.
	//
	// Useless as PID 1, where the answer is 1, and in a container, where
	// it is 1 inside the namespace. It exists for --system-mgr and
	// --user, where slinit is an ordinary process something else may
	// want to signal without first finding the control socket. Adapted
	// from immortal's -P, which needs it because every service there
	// gets its own supervisor process.
	//
	// A write failure is reported and not fatal: the services are the
	// job, and refusing to boot because a convenience file could not be
	// created would be the larger harm.
	if ownPidFile != "" {
		if err := writeOwnPidFile(ownPidFile); err != nil {
			fmt.Fprintf(os.Stderr, "slinit: warn: pidfile %s: %v\n", ownPidFile, err)
		} else {
			defer os.Remove(ownPidFile)
		}
	}

	// Safety net: if slinit panics, catch it and perform emergency cleanup.
	// PID 1: kill all processes + force reboot. Container: exit(111).
	defer shutdown.CrashRecovery(isPID1, containerMode)
	// The same for every other goroutine and timer callback (they all
	// start through internal/crashguard, which says which of them
	// recover instead): without this a panic on any of them ends the
	// process, and with it the machine, without a sync. Only as PID 1;
	// anything else dies of a panic with its stack, as it always did.
	if isPID1 {
		crashguard.SetHandler(func(name string, value any, stack []byte) {
			shutdown.GoroutineCrashed(isPID1, containerMode, name, value, stack)
		}, nil)
	}

	// Catch-all logger: capture stdout/stderr through a pipe so that early
	// boot messages, child process output, and panics are preserved to a
	// persistent log file while still being visible on the console.
	// Inspired by s6-linux-init's catch-all logger (s6-svscan-log).
	// Enabled by default for PID 1 and container mode; use -B to disable.
	//
	// When running as PID 1 we must stage /run *before* opening the log
	// file — otherwise InitPID1 will later mount a fresh tmpfs over /run
	// and hide whatever file we opened on the initramfs's /run. StageRun
	// is idempotent, so InitPID1's own call below is a no-op.
	var cal *logging.CatchAllLogger
	if (isPID1 || containerMode) && !noCatchAll {
		// Not in container mode, where slinit is PID 1 of its
		// namespace too: /run is the runtime's (Docker's and
		// Kubernetes's /run/secrets, podman's /run/.containerenv),
		// and fd 1/2 are the runtime's log stream, not a console.
		if isPID1 && !containerMode {
			if rm, err := shutdown.ParseRunMode(runMode); err == nil {
				shutdown.SetRunMode(rm)
			}
			shutdown.StageRun(logging.New(logging.LevelError))

			// Defensive against an in-place exec from a prior slinit
			// (soft-reboot path): the previous instance dup2'd fd 1/2
			// to its catch-all pipe write end, which inherits across
			// exec but loses its reader (the prior drain goroutine is
			// gone). StartCatchAll's Dup(1) would then save that dead
			// pipe end as "console" — drain goroutine writes a couple
			// of bytes, kernel buffer fills, EPIPE, every subsequent
			// log line is silently dropped.
			//
			// Open /dev/console fresh and bind it to fd 1/2 here.
			// On a clean kernel boot this is a no-op (fd 1/2 are
			// already /dev/console); on soft-reboot it restores the
			// invariant that StartCatchAll expects.
			if cf, err := os.OpenFile("/dev/console", os.O_RDWR, 0); err == nil {
				util.Dup2(int(cf.Fd()), 1)
				util.Dup2(int(cf.Fd()), 2)
				cf.Close()
				// fd 1 is trustworthy again, so re-sample. The value
				// taken at the top of main described whatever the
				// previous instance left behind; SoftReboot now hands
				// over a console, but a soft reboot performed by an
				// older slinit still hands over its catch-all pipe,
				// which reads as "not a terminal" and costs this
				// generation the boot console's colour and the
				// clear-line before the [STOPPD] cascade.
				stdoutIsTTY = isTerminal(os.Stdout.Fd())
			}
		}
		var err error
		cal, err = logging.StartCatchAll(catchAllLog)
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinit: catch-all logger: %v (continuing without)\n", err)
			cal = nil
		} else {
			defer cal.Stop()
			// A crash that ends in an exit (a container's) writes its
			// message to fd 2, which is this logger's pipe until it
			// is stopped: unread at the exit, the message was lost.
			shutdown.CrashFlush = func() { stopCatchAllBounded(cal) }
		}
	}

	// SysV init compatibility: "init 0" → poweroff, "init 6" → reboot,
	// "init N" (N in 1..5) → start runlevel-N. OpenRC-style named
	// runlevels (single, nonetwork, default, boot, sysinit) also
	// dispatch to the corresponding runlevel-<name> service. Slinit
	// has no native runlevel concept — these are pure aliases, so the
	// admin must define runlevel-N / runlevel-<name> services for the
	// dispatch to have anything to do.
	if !isPID1 {
		args := flag.Args()
		if len(args) > 0 {
			switch args[0] {
			case "0":
				sendShutdownAndExit(socketPath, systemMode, service.ShutdownPoweroff)
			case "6":
				sendShutdownAndExit(socketPath, systemMode, service.ShutdownReboot)
			case "1", "2", "3", "4", "5":
				startServiceAndExit(socketPath, systemMode, "runlevel-"+args[0])
			case "single", "nonetwork", "default", "boot", "sysinit":
				startServiceAndExit(socketPath, systemMode, "runlevel-"+args[0])
			}
		}
	}

	// Positional args are treated as service names.
	// When running as PID 1 on Linux, the kernel passes unrecognized cmdline
	// args to init, so parseArgs has already kept only the words dinit
	// would start: "single", and every word after an -m (--system-mgr) or
	// -o (--container), which say the user wrote the line. Nothing on the
	// line may stop PID 1, so those words are not checked again here.
	if isPID1 {
		bootServices = append(bootServices, bootWords...)
	} else {
		for _, arg := range bootWords {
			if len(arg) > 0 && arg[0] == '-' {
				fmt.Fprintf(os.Stderr, "slinit: unrecognized option: %s\n", arg)
				exitFlushed(cal, 1)
			}
			bootServices = append(bootServices, arg)
		}
	}

	// Default to "boot" if no services specified
	if len(bootServices) == 0 {
		bootServices = []string{defaultBootService}
	}

	if isPID1 {
		systemMode = true
	}
	if containerMode {
		systemMode = true
	}
	if !systemMode && !userMode {
		// Default to user mode if not PID 1
		userMode = true
	}
	// A timer's stable delay and offset hash the manager's kind, as
	// systemd's (start-on-calendar-fixed-random-delay).
	service.SetUserManager(!systemMode)

	// Set up logger
	mainLogLevel := parseLogLevel(logLevel)
	consLevel := mainLogLevel
	if consoleLevel != "" {
		consLevel = parseLogLevel(consoleLevel)
	}
	if quietMode {
		consLevel = logging.LevelError
	}

	// Production boot console: in system mode, render service events as
	// clean "[ OK ] name" / "[FAIL] name" status lines and keep the console
	// quiet (warnings and errors only). The full timestamped stream still
	// flows to the main log (syslog). Disabled by --log-file, quiet mode,
	// an explicit --console-level, or a debug log level. The slinit.debug
	// kernel argument also forces it off, but that check is deferred until
	// after InitPID1 mounts /proc (see below).
	bootConsole := systemMode && !quietMode && logFile == "" && consoleLevel == "" &&
		mainLogLevel != logging.LevelDebug
	if bootConsole {
		consLevel = logging.LevelWarn
	}

	logger := logging.New(consLevel)
	crashguard.SetLogf(logger.Error)
	statefile.SetUnsyncedNote(func(path string, err error) {
		logger.Debug("%s: written, but not synced: %v", path, err)
	})
	logger.SetMainLevel(mainLogLevel)
	logger.SetConsoleIsTTY(stdoutIsTTY)
	logger.SetBootConsole(bootConsole, stdoutIsTTY && !noColor())
	if tf, err := logging.ParseTimestampFormat(timestampFormat); err == nil {
		logging.SetTimestampFormat(tf)
	} else {
		fmt.Fprintf(os.Stderr, "slinit: %v (using default wallclock)\n", err)
	}

	// STABILITY.md's deprecation rule: a deprecated directive keeps
	// working and warns, so the operator hears about the removal
	// before it lands. Wired as soon as the logger exists, which is
	// before any service description is parsed.
	config.OnDeprecatedDirective = func(svc, directive, since, replacedBy string) {
		logger.Warn("Service '%s': %s is deprecated since slinit %s (%s)",
			svc, directive, since, replacedBy)
	}

	config.OnIgnoredSetting = func(svc, setting, value, reason string) {
		logger.Warn("Service '%s': %s = %s ignored: %s", svc, setting, value, reason)
	}

	config.OnServiceWarning = func(svc, msg string) {
		logger.Warn("Service '%s': %s", svc, msg)
	}

	// A unit loaded directly has no terminal to print conversion notes
	// to, unlike slinit-systemd-convert. Route them to the log so a
	// directive with no slinit equivalent is something the operator can
	// find, rather than something that silently did not happen.
	config.OnSystemdUnitWarning = func(svc, unitPath, level, msg string) {
		if level == "WARN" {
			logger.Warn("Service '%s' (systemd unit %s): %s", svc, unitPath, msg)
		} else {
			logger.Info("Service '%s' (systemd unit %s): %s", svc, unitPath, msg)
		}
	}

	// Initialise the journal pipeline: boot-id / machine-id / hostname
	// cache + in-process ring buffer + Unix DGRAM emitter aimed at
	// /run/slinit/events.sock. Wiring runs unconditionally so every
	// state transition and captured log line lands in the journal
	// regardless of whether slinit-journald is installed. If the socket
	// has no listener (typical until slinit-journald ships), emits fall
	// back to the ring buffer only — slinit-journalctl can query that
	// via the control socket.
	//
	// Called after logger setup so any warnings emitted during init
	// use the configured log target; called before service loading so
	// the first Load / Start transitions already produce journal
	// entries.
	//
	// As PID 1 we're responsible for seeding the kernel hostname from
	// /etc/hostname BEFORE we cache it for journal entries — otherwise
	// every service-lifecycle event during early boot ships tagged
	// with the kernel default "(none)" and stays that way for the rest
	// of the boot even after a userspace service (early-setup, an
	// operator's own `hostname -F` script) sets the kernel value.
	// Best-effort: a missing/unreadable /etc/hostname just leaves the
	// kernel default in place, matching what happens without this
	// helper.
	//
	// Skipped when the kernel already has that name. A container runtime
	// writes /etc/hostname and sets the UTS hostname to the same value
	// before starting us, and without CAP_SYS_ADMIN the redundant call
	// failed, putting a WARN at the top of every container's log.
	if isPID1 {
		cur, _ := os.Hostname()
		if h := bootHostnameToSet(cur); h != "" {
			if err := unix.Sethostname([]byte(h)); err != nil {
				logger.Warn("sethostname(%q) failed: %v", h, err)
			}
		}
	}
	hostname, _ := os.Hostname()
	// A container image without /etc/machine-id is the normal case, not
	// something to complain about on every start: the identity belongs
	// to the runtime, and there is no reboot for it to stay stable
	// across. Mount one in if the journal's machine ID has to persist.
	if containerMode {
		journal.SetTransientIDWarning(false)
	}
	if err := journal.InitIDs(hostname); err != nil {
		logger.Warn("Journal ID init failed: %v (events will still work with transient IDs)", err)
	}
	journalBuf := journal.NewEventBuffer(0)
	shutdown.SetJournalTailPersister(func(logger *logging.Logger) {
		persistJournalTail(journalBuf, logger)
	})
	// A shutdown finished from a fresh image takes fd 1 and 2 with it:
	// put them back on the console first, as a soft reboot does.
	shutdown.SetBeforeFreshImage(func() { stopCatchAllForExec(cal) })
	shutdown.SetBeforeReboot(func() { cal.Flush(2 * time.Second) })
	journalEmitter := journal.NewEmitter(journalBuf, journal.SocketPath)
	journalEmitter.SetUserInstance(!systemMode)
	journal.SetGlobal(journalEmitter)
	defer journalEmitter.Close()
	// slinit's own messages go to the journal too, from here on (the few
	// lines above this point are on the console only).
	logger.SetJournal(journalLogSink(journalEmitter))
	defer logger.SetJournal(nil)

	// Kmsg reader — feeds /dev/kmsg lines into the journal with
	// Transport=kernel. Optional (systems without CAP_SYSLOG or
	// container-mode without /dev/kmsg silently skip); slinit itself
	// keeps working either way. Started before service loading so
	// early-boot kernel messages land in the same journal stream
	// operators query via `slinit-journalctl -k`.
	//
	// /dev may not be mounted yet: InitPID1 mounts devtmpfs further down,
	// and a boot straight from an initramfs has no /dev/kmsg before that.
	// The open then failed and the reader never ran for the whole boot,
	// so `-k` was empty. startKmsg is tried here and again after
	// InitPID1/InitContainer; the reader replays the kernel ring buffer
	// from its start, so the later start loses nothing.
	//
	// Not in a user instance: root's may open the device too, and its events
	// go to the system journal, where each one started added every kernel
	// message again.
	var kmsgReader *journal.KmsgReader
	startKmsg := func() {
		if !systemMode || kmsgReader != nil {
			return
		}
		if r, err := journal.NewKmsgReader(journalEmitter); err == nil {
			kmsgReader = r
			crashguard.Go1("slinit.main/Run", r.Run, context.Background())
		}
	}
	startKmsg()
	defer func() {
		if kmsgReader != nil {
			kmsgReader.Stop()
		}
	}()

	// Redirect log output to file (--log-file/-l).
	//
	// Dinit-parity (upstream 3e48a8e): a system manager (PID 1 / -m /
	// container) must NOT terminate when the requested logfile can't be
	// opened — there's critical bring-up to do and stderr is still a
	// usable fallback. User-mode slinit bails out so the operator sees
	// the bad path right away.
	var mainLogFile *os.File
	consoleDupOn := false
	if logFile != "" {
		lf, err := logging.OpenAppend(logFile, 0640)
		if err != nil {
			if isPID1 || systemMode || containerMode {
				fmt.Fprintf(os.Stderr,
					"slinit: cannot open log file '%s': %v (continuing with default log target)\n",
					logFile, err)
			} else {
				fmt.Fprintf(os.Stderr, "slinit: cannot open log file '%s': %v\n", logFile, err)
				exitFlushed(cal, 1)
			}
		} else {
			defer lf.Close()
			logger.SetOutput(lf)
			mainLogFile = lf
		}
	} else if systemMode {
		// In system mode without --log-file, use syslog as the main log
		// facility (like dinit's /dev/log connection).
		if err := logger.SetSyslog(); err != nil {
			// Syslog may not be available yet (e.g. read-only rootfs);
			// this is not fatal — we'll keep logging to console.
			logger.Debug("syslog not available: %v", err)
		} else {
			defer logger.CloseSyslog()
			exitSyslog = logger
		}
	}

	// Console duplicate: tee log output to /dev/console even when
	// --log-file redirects the primary output to a file.
	// Inspired by s6-linux-init-maker's -1 flag.
	if consoleDup {
		// OpenConsole, not os.OpenFile: the copy is written under the
		// scheduling lock, and a stopped console must not stop PID 1.
		cons, err := logging.OpenConsole("/dev/console")
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinit: --console-dup: %v (ignored)\n", err)
		} else {
			defer cons.Close()
			logger.SetConsoleDup(cons)
			consoleDupOn = true
		}
	}
	if mainLogFile != nil || cal != nil {
		shutdown.SetLogFileReleaser(func() { releaseLogFiles(logger, mainLogFile, consoleDupOn, cal) })
	}

	// Stderr ring buffer (runsvdir rolling-buffer analogue). Captures
	// the last N bytes of the daemon's own log output and re-emits
	// them on a periodic ticker so transient warnings stay visible
	// even if the operator missed the original line.
	var ringDumper *logging.RingDumper
	if ringBufSize > 0 {
		ring := logging.NewRingBuffer(ringBufSize)
		logger.SetRingBuffer(ring)
		// Sink is stderr so the dump reaches whatever the operator
		// is watching (journalctl, /dev/console, tee to a file).
		ringDumper = logging.NewRingDumper(ring, os.Stderr, ringBufInterval)
		crashguard.Go("slinit.main/Run", ringDumper.Run)
		defer ringDumper.Stop()
		logger.Info("stderr ring buffer active (%d bytes, dumping every %s)",
			ring.Capacity(), ringBufInterval)
	}

	// Apply shutdown grace period.
	if grace, err := time.ParseDuration(shutdownGrace); err == nil {
		shutdown.SetKillGracePeriod(grace)
		logger.Debug("Shutdown grace period: %v", grace)
	} else {
		logger.Error("Invalid --shutdown-grace %q: %v (using default %v)",
			shutdownGrace, err, shutdown.DefaultKillGracePeriod)
	}

	// Apply shutdown final-sleep (s6-linux-init-maker -q analogue).
	// "0" / empty are honoured as "disabled" so the default fast path
	// carries no measurable cost.
	if fs, err := time.ParseDuration(shutdownFinalSleep); err == nil {
		shutdown.SetFinalSleep(fs)
		if fs > 0 {
			logger.Debug("Shutdown final-sleep: %v", fs)
		}
	} else {
		logger.Error("Invalid --shutdown-final-sleep %q: %v (using 0)",
			shutdownFinalSleep, err)
	}

	// Apply anti-boot-loop floor (systemd v261 MinimumUptimeSec=).
	// Zero disables. Bare integers are treated as seconds so
	// "--minimum-uptime-sec 30" and "--minimum-uptime-sec 30s" both work.
	if v := strings.TrimSpace(minimumUptimeSec); v != "" && v != "0" {
		var d time.Duration
		if secs, perr := strconv.Atoi(v); perr == nil {
			d = time.Duration(secs) * time.Second
		} else if pd, perr := time.ParseDuration(v); perr == nil {
			d = pd
		} else {
			logger.Error("Invalid --minimum-uptime-sec %q: %v (using 0)",
				minimumUptimeSec, perr)
		}
		if d > 0 {
			shutdown.SetMinimumUptime(d)
			logger.Debug("Anti-boot-loop floor: %v", d)
		}
	}

	// Apply boot housekeeping settings before InitPID1.
	shutdown.SetBootBanner(bootBanner)
	if mask, err := strconv.ParseUint(initUmask, 8, 32); err == nil {
		shutdown.SetInitUmask(uint32(mask))
	} else {
		logger.Error("Invalid --umask %q: %v (using default 0022)", initUmask, err)
	}
	shutdown.SetDevtmpfsPath(devtmpfsPath)
	if rm, err := shutdown.ParseRunMode(runMode); err == nil {
		shutdown.SetRunMode(rm)
	} else {
		logger.Error("Invalid --run-mode %q: %v (using default mount)", runMode, err)
	}
	shutdown.SetKcmdlineDest(kcmdlineDest)
	shutdown.SetKernelEnvStoreDest(kernelEnvStorePath)

	// Wall broadcasts at shutdown (enabled by default, disable with --no-wall).
	shutdown.SetWallEnabled(!noWall)

	// Global rlimits: parse the --rlimits flag now so failures surface
	// immediately. The values are applied after InitPID1/InitContainer so
	// they take effect before any service starts — child processes inherit
	// them automatically on fork.
	var parsedRlimits []shutdown.BootRlimit
	if bootRlimits != "" {
		var err error
		parsedRlimits, err = shutdown.ParseBootRlimits(bootRlimits)
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinit: --rlimits: %v\n", err)
			if !hostPID1 {
				exitFlushed(cal, 1)
			}
			parsedRlimits = nil
		}
	}

	var parsedSecurebits uint32
	if managerSecurebits != "" {
		var err error
		parsedSecurebits, err = process.ParseSecurebits(managerSecurebits)
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinit: --securebits: %v\n", err)
			if !hostPID1 {
				exitFlushed(cal, 1)
			}
			parsedSecurebits = 0
		}
	}

	// Kernel-cmdline boot-mode selectors (emergency / rescue /
	// debug-shell / confirm-spawn / crash-shell / log-level). Parsed
	// once and consumed at several call sites below. Zero value =
	// "no override" which is what non-PID-1 branches want.
	var kOpts bootmode.Options

	if containerMode {
		logger.Notice("slinit starting in container mode (PID %d)", os.Getpid())
		if err := shutdown.InitContainer(logger); err != nil {
			logger.Error("Container initialization warning: %v", err)
		}
		startKmsg()
	} else if isPID1 {
		logger.Notice("slinit starting as PID 1 (init system mode)")
		if err := shutdown.InitPID1(logger); err != nil {
			logger.Error("PID 1 initialization warning: %v", err)
		}
		startKmsg() // /dev is mounted now
		// finit-parity: bring loopback up at very early boot so
		// daemons that bind to 127.0.0.1 (postgresql / redis /
		// dbus on systems configured to use the unix-abstract
		// namespace / sshd's LoginGraceTime tarpit) don't have
		// to wait for an operator-declared network service. Kernel
		// pre-populates 127.0.0.1/8 on lo; we only need to flip
		// IFF_UP via SIOCSIFFLAGS. Best-effort — logged and
		// continued on failure, matches finit's helper.
		if err := network.BringUpLoopback(); err != nil {
			logger.Warn("loopback bring-up: %v (continuing)", err)
		}
		// A Unix datagram socket takes net.unix.max_dgram_qlen when it
		// is created, and the kernel's 10 stalls every sender to
		// /dev/log on a busy machine: raise it before any socket of
		// ours or a service's is made, as systemd does. Not in a
		// container, whose sysctl may be the host's to set.
		if hostPID1 {
			if old, raised, err := shutdown.RaiseUnixDgramQlen(shutdown.UnixDgramQlenPath); err != nil {
				logger.Debug("net.unix.max_dgram_qlen: %v (left as it is)", err)
			} else if raised {
				logger.Debug("net.unix.max_dgram_qlen raised from %d to %d", old, shutdown.UnixDgramQlen)
			}
		}
		// InitPID1's setupConsole Dup2s fd 1/2 to /dev/console, which
		// breaks the catch-all redirect set up earlier. Re-attach so
		// every subsequent log line goes through the pipe — this keeps
		// timestamps strictly monotonic in print order. Without this,
		// messages logged before InitPID1 (e.g. "starting as PID 1")
		// sit buffered in the pipe and flush AFTER later direct-to-
		// console writes, producing visibly out-of-order timestamps.
		if cal != nil {
			if err := cal.ReattachStdoutErr(); err != nil {
				logger.Error("Failed to re-attach catch-all: %v", err)
			}
		}
		// Parse kernel-cmdline selectors now — /proc is mounted by
		// InitPID1 above, so this is the earliest safe point. Errors
		// are non-fatal: a missing /proc/cmdline leaves kOpts at its
		// zero value (Normal mode, no overrides), which is the safe
		// default. Parsed BEFORE the boot banner so a `splash` /
		// `slinit.quiet` cmdline can suppress the banner too — the
		// banner would otherwise punch through the plymouth
		// framebuffer via the /dev/console write.
		if o, err := bootmode.ParseFromProc(); err != nil {
			logger.Warn("bootmode: parse /proc/cmdline: %v", err)
		} else {
			kOpts = o
			if kOpts.Mode != bootmode.Normal || kOpts.DebugShell ||
				kOpts.ConfirmSpawn || kOpts.CrashShell || kOpts.LogLevel != "" {
				logger.Notice("bootmode: mode=%s debug-shell=%v confirm-spawn=%v crash-shell=%v log-level=%q",
					kOpts.Mode, kOpts.DebugShell, kOpts.ConfirmSpawn,
					kOpts.CrashShell, kOpts.LogLevel)
			}
			if kOpts.PasswordlessShell {
				recovery.AllowPasswordlessShell(true)
				logger.Notice("%s: a root shell opens without a password where sulogin is missing",
					recovery.PasswordlessShellOption)
			}
			if kOpts.RebootWatchdog {
				shutdown.SetWatchdogReboot(true)
				logger.Notice("slinit.reboot-watchdog: hardware WDT will drive final reset")
			}
			if kOpts.RebootDelaySec > 0 {
				shutdown.SetRebootDelay(time.Duration(kOpts.RebootDelaySec) * time.Second)
				logger.Notice("slinit.reboot-delay: %ds pause before reboot syscall",
					kOpts.RebootDelaySec)
			}
		}
		if hostPID1 {
			importSystemCredentials(logger)
		}
		service.BeginBoot(kOpts.FirstBoot)
		// Print the boot banner now that /proc/cmdline has been
		// parsed and we know whether the operator wants a
		// cinematic boot. Skipped under Quiet so plymouth's
		// framebuffer stays undisturbed; otherwise fires here so
		// it shows on the console and is captured in the catch-all
		// log (setupConsole in InitPID1 above pointed fd 1 at
		// /dev/console; without the ReattachStdoutErr the banner
		// would bypass the catch-all).
		if !kOpts.Quiet {
			shutdown.PrintBootBanner()
		}
		// Test hook for crash-shell (see cmd/slinit/panictest_*.go).
		// No-op in production builds; when compiled with `-tags
		// paniconce`, arms a panic timer if slinit.panic-after=<sec>
		// is on the kernel cmdline.
		maybeArmPanicTimer(logger)
		// slinit.debug on the kernel command line restores the verbose
		// timestamped log stream (the developer view).
		if bootConsole && kOpts.Debug {
			logger.SetBootConsole(false, false)
			logger.SetLevel(logging.LevelDebug)
			logger.Notice("slinit.debug: verbose console logging enabled")
		} else if kOpts.Quiet {
			// splash / slinit.quiet on the kernel command line —
			// operator asked for a cinematic boot (plymouth or
			// otherwise). Kill the [OK]/[FAIL] boot console so
			// slinit's own text output does not overwrite the
			// splash framebuffer via /dev/console. Kernel messages
			// and warnings still land in the journal and (if
			// slinit is not PID 1) on stderr; only the compact
			// boot-console renderer is suppressed. Independent of
			// --quiet / -q flag: cmdline wins even without a
			// user-set flag. Skipped when slinit.debug is on so
			// operators debugging boot get their verbose stream.
			applyKernelQuiet(logger)
		} else if kOpts.LogLevel != "" {
			// slinit.log-level=<lvl> — systemd.log_level parity.
			// Finer-grained than slinit.debug (which also flips off
			// the compact boot console); this only adjusts the log
			// verbosity threshold, boot console stays as-is.
			// Unknown level strings silently degrade to Info via
			// parseLogLevel — matches how --log-level treats them.
			logger.SetLevel(parseLogLevel(kOpts.LogLevel))
			logger.Notice("slinit.log-level=%s applied", kOpts.LogLevel)
		}
		if bootConsole && !kOpts.Debug && !consoleDup {
			// Mirror the boot console to every *other* active console so the
			// "[ OK ] name" list shows on all of them. l.output already goes
			// to /dev/console, but that is only the last console= on the
			// cmdline (typically the serial line), so the VGA screen (tty0)
			// would otherwise show kernel printk but none of slinit's service
			// list. Needs /proc, hence after InitPID1.
			if w, closers := logging.OpenSecondaryConsoles(); w != nil {
				logger.SetConsoleDup(w)
				for _, c := range closers {
					defer c.Close()
				}
			}
		}
	} else if systemMode {
		logger.Notice("slinit starting in system mode")
	} else {
		logger.Info("slinit starting in user mode")
	}

	// Syslog socket — /dev/log into the journal, Transport=syslog, so
	// what sudo, login and dhcpcd log through syslog(3) is kept on a
	// system without a syslog daemon. System mode only: /dev/log is the
	// machine's, not a user instance's. Started here, after InitPID1 has
	// mounted /dev and after SetSyslog above has tried /dev/log for
	// slinit's own main log: that attempt still finds no socket, so
	// slinit's log does not flow back into the journal a second time
	// (it gets there directly, through logger.SetJournal above; the
	// reader drops its own pid as well). A syslog daemon already
	// serving the path keeps it; one started later as a service takes
	// the path over, as they all unlink it before binding.
	var syslogReader *journal.SyslogReader
	if systemMode && syslogSocket != "" {
		if sr, err := journal.NewSyslogReader(journalEmitter, syslogSocket); err == nil {
			crashguard.Go1("slinit.main/Run", sr.Run, context.Background())
			defer sr.Stop()
			syslogReader = sr
		} else if errors.Is(err, journal.ErrSyslogActive) {
			logger.Info("%s already served by a syslog daemon; leaving it", syslogSocket)
		} else {
			logger.Warn("syslog socket: %v (syslog(3) messages will not reach the journal)", err)
		}
	}

	// Apply global rlimits to slinit itself. Every child forked from here
	// inherits these, so they act as a system-wide default that per-service
	// rlimit-* settings can further tighten.
	if len(parsedRlimits) > 0 {
		n := shutdown.ApplyBootRlimits(parsedRlimits, logger)
		logger.Info("Applied %d/%d global rlimits", n, len(parsedRlimits))
	}

	// Diagnostic pprof endpoint: opt-in via SLINIT_PPROF_SOCK env var
	// (usually set from kernel cmdline for PID 1). Listens on a Unix
	// socket chmod 0600 so only root can profile. Zero cost when unset.
	// Used for one-off leak investigations — the standard `go tool pprof`
	// works over `curl --unix-socket`.
	maybeStartPprof(logger)

	// Hardware watchdog feeder: only meaningful when we're system manager
	// (PID 1 or container PID 1). The feeder programs the kernel timer
	// and pings at a sub-timeout cadence; if slinit hangs the kernel
	// resets the box. Auto-enable when running as PID 1 with a watchdog
	// device present; disable explicitly with --no-watchdog or by
	// pointing --watchdog-device at a non-existent path.
	// The event loop that runs, or ran last. The watchdog is fed only
	// while it is alive. Not with confirm-spawn: its prompts hold the
	// scheduling lock, one after another, for as long as the operator
	// takes, and the loop may have to wait for it.
	var currentLoop atomic.Pointer[eventloop.EventLoop]
	probe := func() (uint64, bool) {
		loop := currentLoop.Load()
		if loop == nil {
			return 0, false
		}
		return loop.Probe()
	}
	if kOpts.ConfirmSpawn {
		probe = nil
	}
	wd := startWatchdog(isPID1, containerMode, noWatchdog,
		watchdogDevice, watchdogTimeoutStr, watchdogIntervalStr,
		watchdogPretimeoutStr, watchdogGovernor, probe, logger)

	if !systemMode {
		setUserHome(logger)
	}

	// Determine service directories
	dirs := resolveServiceDirs(serviceDirs, systemMode)
	logger.Info("Service directories: %v", dirs)

	// Determine socket path
	sock := resolveSocketPath(socketPath, systemMode)
	logger.Debug("Control socket: %s", sock)

	// Refuse to run beside a live instance on the same control socket,
	// before any service starts. `slinit -m` on a booted system used to
	// run the boot services a second time -- remounting filesystems,
	// starting a second udevd and dhcpcd -- then, on exit, stop them all
	// and delete the running PID 1's socket, leaving it unreachable. dinit
	// makes the same check (open_control_socket). PID 1 cannot exit
	// without panicking the kernel, so it only warns; the control server
	// still refuses to take the socket over.
	if control.SocketActive(sock) {
		if isPID1 {
			logger.Error("Control socket %s is already active (another instance already running?); "+
				"continuing without taking it over", sock)
		} else {
			logger.Error("Control socket %s is already active (another instance already running?); "+
				"not starting. To manage the running instance, use slinitctl", sock)
			exitFlushed(cal, 1)
		}
	}

	// cron-persistent keeps each timer's last-run instant on disk so a
	// missed fire is caught up after a reboot. The default lives under
	// /var/lib, which a user-mode daemon cannot write — it would log a
	// failure on every fire and silently never catch up.
	if !systemMode {
		if dir := userCronPersistDir(); dir != "" {
			service.SetCronPersistDir(dir)
			logger.Debug("Cron persistence directory: %s", dir)
		}
		// $NOTIFY_SOCKET (sd-notify readiness, fd-store) lives under
		// /run/slinit, which a user instance cannot write.
		if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
			process.SetNotifySocketRoot(filepath.Join(xdg, "slinit", "notify"))
		}
	}

	// Create service set
	serviceSet := service.NewServiceSet(logger)
	serviceSet.SetCarriedFDs(carriedFDs)
	if carriedErr != nil {
		logger.Error("Stored descriptors from before the soft reboot: %v", carriedErr)
	}
	var carried *process.Carried
	shutdown.SetCarryFDs(func() *process.Carried {
		var err error
		carried, err = process.CarryFDs(serviceSet.PreservedFDs())
		if err != nil {
			logger.Error("Stored descriptors for after the soft reboot: %v", err)
		}
		return carried
	})
	shutdown.SetBeforeExec(func() {
		if syslogReader != nil {
			syslogReader.Stop()
		}
		serviceSet.CloseStoredFDs()
		unixsock.ReleaseSockets(carried.FDs()...)
	})

	// Wire the crash-shell pause callback so pkg/shutdown.spawnCrashShell
	// can freeze the state machine before hanging up existing tty owners.
	// Prevents a restart=yes tty svc from respawning bash into the tty
	// sulogin is trying to use — the two-shell race the operator saw
	// before this fix (`ls` split into `l` in one shell and `s` in the
	// other). Package-level wiring: nil-safe on non-PID-1 modes where
	// crash-shell doesn't fire anyway.
	shutdown.CrashPauseFn = serviceSet.SetCrashPause
	if activeProfile != "" {
		// Record the intended profile before any services load so
		// the loader / boot flow can filter accordingly.
		serviceSet.SetActiveProfile(activeProfile)
		logger.Info("Active profile: %s", activeProfile)
	}

	// Periodic health heartbeat. Opt-in via --heartbeat-interval.
	// Emits a single grep-friendly summary line (state counts,
	// restart rate, watchdog misses, RSS) so an operator can
	// spot-check the supervisor without a control-socket round-trip.
	var heartbeat *service.HeartbeatReporter
	if heartbeatInterval > 0 {
		heartbeat = service.NewHeartbeatReporter(serviceSet, logger,
			heartbeatInterval, heartbeatWindow)
		crashguard.Go("slinit.main/Run", heartbeat.Run)
		defer heartbeat.Stop()
		logger.Info("heartbeat reporter active (interval=%s, window=%s)",
			heartbeatInterval, heartbeatWindow)
	}

	// Wire UTMP callbacks (keeps service pkg cgo-free)
	serviceSet.OnUtmpCreate = func(id, line, mode string, pid int) {
		utmp.CreateEntryMode(id, line, pid, mode)
	}
	serviceSet.OnUtmpClear = func(id, line string) {
		utmp.ClearEntry(id, line)
	}
	shutdown.SetUtmpFlusher(serviceSet.FlushUtmp)
	serviceSet.OnRWReady = func() {
		if utmp.LogBoot() {
			logger.Info("Boot time logged to utmp/wtmp")
		}
	}

	// Load daemon-level environment file (--env-file/-e).
	//
	// Dinit-parity (upstream bb2dea8 + 2883533): an explicit env-file
	// failure is a hard error UNLESS we're acting as a system manager.
	// System managers (PID 1, --system, --system-mgr, container mode)
	// are doing critical work and shouldn't terminate mid-boot over a
	// missing config — they log the error and continue with the empty
	// global env. User-mode slinit (no -m / not PID 1) bails out so the
	// operator finds out about the bad path immediately.
	// dinit-parity: when --env-file is not passed, fall back to the
	// well-known default `/etc/slinit/environment` (dinit reads
	// `/etc/dinit/environment` implicitly per dinit.cc:517).
	// Missing-file is non-fatal — the operator hasn't opted into it,
	// so no complaint. `/etc/dinit/environment` accepted as a
	// second-choice fallback so a dual-install migration keeps
	// working.
	//
	// A user instance has the variables of environment.d first, which an
	// env-file can then set otherwise.
	globalEnv := map[string]string{}
	if !systemMode {
		globalEnv = readEnvironmentD(environmentDirs(), os.Getenv, logger.Warn)
		if len(globalEnv) > 0 {
			logger.Info("Loaded %d variables from environment.d", len(globalEnv))
		}
	}
	effectiveEnvFile := envFile
	envFileImplicit := false
	if effectiveEnvFile == "" {
		for _, candidate := range []string{"/etc/slinit/environment", "/etc/dinit/environment"} {
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				effectiveEnvFile = candidate
				envFileImplicit = true
				break
			}
		}
	}
	if effectiveEnvFile != "" {
		fileEnv, err := process.ReadStartupEnvFile(effectiveEnvFile)
		if err != nil {
			// Implicit fallback: quietly skip on error (operator
			// didn't ask for this file explicitly). Explicit --env-file:
			// keep existing loud-error behaviour.
			if envFileImplicit {
				logger.Info("Implicit env-file '%s' unreadable: %v (skipping)", effectiveEnvFile, err)
			} else if isPID1 || systemMode || containerMode {
				logger.Error("Failed to read env-file '%s': %v (continuing)", effectiveEnvFile, err)
			} else {
				logger.Error("Failed to read env-file '%s': %v", effectiveEnvFile, err)
				exitFlushed(cal, 1)
			}
		} else {
			maps.Copy(globalEnv, fileEnv)
			logger.Info("Loaded %d variables from env-file '%s'", len(fileEnv), effectiveEnvFile)
		}
	}
	if len(globalEnv) > 0 {
		env := make([]string, 0, len(globalEnv))
		for k, v := range globalEnv {
			env = append(env, k+"="+v)
		}
		serviceSet.SetGlobalEnv(env)
	}

	// Set default cgroup base path (--cgroup-path/-b)
	if cgroupPath != "" {
		serviceSet.SetDefaultCgroupPath(cgroupPath)
		logger.Info("Default cgroup path: %s", cgroupPath)
	}
	if userMode && !systemMode {
		root, err := setCgroupRoots(serviceSet, sysCgroup{}, func() (string, error) {
			return userSliceRoot("/proc/self/cgroup", "/sys/fs/cgroup", os.Getpid(), os.Getuid())
		})
		if err != nil {
			logger.Info("No delegated cgroup (%v): slice settings are ignored, services run in this instance's cgroup", err)
		} else {
			logger.Info("Slices are made under %s", root)
		}
	} else {
		findCgroup := func() bool {
			sys := systemCgroup("/proc", cgroupMount, isPID1)
			root, err := setCgroupRoots(serviceSet, sys, nil)
			switch {
			case root == "":
				logger.Warn("No slices can be made (%v): slice settings are ignored, services run in slinit's own cgroup", err)
			case err != nil:
				logger.Info("The cgroup slinit runs in is not writable (%v): limits of services do not apply", err)
			case root != cgroupMount:
				logger.Info("Slices are made under %s", root)
			}
			if sys.left > 0 {
				logger.Warn("%d processes in cgroup %s could not be moved into init.scope: limits of services may not apply", sys.left, root)
			}
			if sys.refused != nil {
				logger.Warn("Cgroup controllers not available to services: %s",
					strings.ReplaceAll(sys.refused.Error(), "\n", "; "))
			}
			return !sys.late
		}
		if !findCgroup() {
			serviceSet.SetCgroupFinder(findCgroup)
		}
	}

	// Discover slinit-runner so services that configure mlockall(2) or
	// set_mempolicy(2) can have those syscalls applied via the helper
	// before exec'ing the real command. The discovery is best-effort:
	// if we don't find the binary, those settings silently degrade and
	// the operator gets a startup warning when services try to use them.
	if runner := findSlinitRunner(); runner != "" {
		serviceSet.SetRunnerPath(runner)
		process.SetAdhocRunner(runner)
		logger.Debug("slinit-runner discovered at %s", runner)
	} else if os.Geteuid() == 0 {
		logger.Warn("slinit-runner was not found: what runs as another user is started directly")
	}

	// Same for slinit-inetd, which services with socket-accept = yes are
	// wrapped in. Unlike the runner's settings this one does not degrade
	// — a service whose protocol is one-instance-per-connection cannot
	// be started with the bare listener instead — so the absence is an
	// error at start time rather than a warning here.
	if inetd := findSlinitInetd(); inetd != "" {
		serviceSet.SetInetdPath(inetd)
		logger.Debug("slinit-inetd discovered at %s", inetd)
	}

	// slinitctl waits for the bus-name of a service (wait-bus-name).
	if ctl := findSlinitHelper("slinitctl"); ctl != "" {
		serviceSet.SetCtlPath(ctl)
		logger.Debug("slinitctl discovered at %s", ctl)
	} else {
		logger.Info("slinitctl was not found: bus-name is looked up with dbus-send, and not waited for without it")
	}

	// Set global CPU affinity (--cpu-affinity/-a)
	if cpuAffinityStr != "" {
		cpus, err := config.ParseCPUAffinity(cpuAffinityStr)
		if err != nil {
			logger.Error("Invalid --cpu-affinity %q: %v", cpuAffinityStr, err)
		} else {
			// Apply to slinit daemon itself, every thread of it
			var cpuSet unix.CPUSet
			for _, c := range cpus {
				cpuSet.Set(int(c))
			}
			if err := setDaemonAffinity(&cpuSet); err != nil {
				logger.Error("Failed to set daemon CPU affinity: %v", err)
			} else {
				logger.Info("Daemon CPU affinity set to: %s", cpuAffinityStr)
			}
			// Set as default for all child services
			serviceSet.SetDefaultCPUAffinity(cpus)
		}
	}

	// Manager secure bits (systemd's SecureBits= in system.conf): every
	// service gets them on top of its own and cannot clear them. They
	// are applied by slinit-runner, between fork and exec, not set on
	// slinit itself: PR_SET_SECUREBITS acts on one thread, a Go PID 1
	// has many and forks from any of them, and the call that reaches
	// them all (AllThreadsSyscall) is unavailable in a cgo build, which
	// is how the distribution package builds slinit. So the bits reach
	// every service's processes, and not the commands slinit runs
	// directly (health checks, hooks, the shutdown hook, the emergency
	// shell).
	//
	// A pair already locked in what slinit inherited cannot change, and
	// asking for it would only make every service fail to start, so it
	// is kept as it is, with a notice, as systemd does.
	if parsedSecurebits != 0 {
		bits := parsedSecurebits
		if cur, err := unix.PrctlRetInt(unix.PR_GET_SECUREBITS, 0, 0, 0, 0); err == nil {
			bits = process.SecurebitsKeepLocked(uint32(cur), parsedSecurebits)
			if bits != parsedSecurebits {
				logger.Notice("Some configured secure bits are locked differently already, applying %q instead",
					process.SecurebitsString(bits))
			}
		}
		serviceSet.SetManagerSecurebits(bits)
		logger.Info("Manager secure bits for every service: %s", process.SecurebitsString(bits))
		checkManagerSecurebits(serviceSet.RunnerPath(), bits, logger)
	}

	// finit-parity system-up hook: operator scripts under
	// /etc/slinit/hooks.d/system-up/* run once the boot service
	// reaches STARTED (all bootstrap services are up). Composes
	// with the --ready-fd notification below if both are wired:
	// the wrapper here fires the hook first, then delegates to
	// whatever was previously assigned to OnBootReady.
	if isPID1 || systemMode {
		prev := serviceSet.OnBootReady
		serviceSet.OnBootReady = func() {
			wd.BootReady()
			service.EndBoot()
			// A first boot without /etc/hostname gets its name from a
			// service: events said (none) until the next boot.
			journal.RefreshHostname()

			// Mute the catch-all's console tee once boot completes.
			// During boot, mirroring every service's stdout to the
			// console gives the operator a visible progress stream;
			// during runtime it swamps the serial line and races the
			// interactive tty for terminal echo. File tee keeps the
			// full log in /run/slinit/catch-all.log for post-hoc
			// inspection.
			//
			// Not in container mode: there the console is the
			// runtime's log stream (`docker logs`) and the only way
			// to see anything, with no getty or serial line to
			// protect. Muting it made slinit silent from boot-ready
			// onwards — a service crash-looping to its restart limit
			// produced no output at all, and /run/slinit/catch-all.log
			// goes away with the container.
			if !containerMode {
				// Blank line so a getty "login:" banner, which shares
				// the serial console device with the "[ OK ]" output,
				// starts below the last marker instead of overwriting
				// its tail. Emitted before the mute so it passes through
				// the tee in order after the final "[ OK ]".
				logger.FinishBootConsole()
				if cal != nil {
					cal.SetConsoleMuted(true)
				}
			}
			hooks.Run("system-up", logger)
			// finit-parity Debian/BusyBox network integration:
			// if /etc/network/interfaces exists AND `ifup` is on
			// PATH, fork+exec `ifup -a` at end-of-boot. Silent
			// no-op when either prerequisite is missing. Fires
			// before rc.local so a legacy script inheriting the
			// "network is up" invariant sees it.
			if err := network.RunIfup(true, logger); err != nil {
				logger.Warn("ifup: %v (continuing)", err)
			}
			// Legacy SysV/Debian/Alpine/Slackware compat: /etc/rc.local
			// + /etc/rc.local.d/* fire at end-of-boot when executable.
			// Zero config required — matches Finit's "no setting in
			// finit.conf" contract. Ordering: hooks.d/system-up/*
			// first (modern operator escape hatch), rc.local.d/*
			// second, rc.local monolithic script last.
			hooks.RunRcLocal(logger)
			if prev != nil {
				prev()
			}
		}
	}

	// Set ready notification fd (--ready-fd/-F)
	// dinit writes the control socket path to this fd; we do the same.
	if readyFD >= 0 {
		// Validate the fd is actually open (like dinit's fcntl check)
		if readyFD == 0 {
			logger.Error("ready-fd cannot be stdin (fd 0)")
		} else if _, err := unix.FcntlInt(uintptr(readyFD), unix.F_GETFD, 0); err != nil {
			logger.Error("ready-fd %d is not open: %v", readyFD, err)
		} else {
			// Set FD_CLOEXEC to prevent leaking to child processes
			if readyFD > 2 {
				unix.CloseOnExec(readyFD)
			}
			serviceSet.SetReadyFD(readyFD)
			readySock := sock // capture resolved socket path
			// Chained with the system-up wrapper above (watchdog,
			// console mute, hooks, ifup, rc.local), which replacing
			// it would switch off. The notification goes first: dinit
			// reports readiness when boot is STARTED, and the hooks,
			// ifup and rc.local can take minutes; the control socket
			// already listens by now.
			prev := serviceSet.OnBootReady
			serviceSet.OnBootReady = func() {
				f := os.NewFile(uintptr(readyFD), "ready-fd")
				// Write socket path + null terminator (dinit compat)
				if _, err := f.Write(append([]byte(readySock), 0)); err != nil {
					logger.Error("Failed to write to ready-fd %d: %v", readyFD, err)
				}
				f.Close()
				logger.Info("Readiness notification sent on fd %d (socket: %s)", readyFD, readySock)
				if prev != nil {
					prev()
				}
			}
		}
	}

	// Configure parallel start limiter
	if parallelStartLimit > 0 {
		slowThresh, err := time.ParseDuration(parallelSlowThreshold)
		if err != nil {
			logger.Error("Invalid --parallel-start-slow-threshold: %v, using 10s", err)
			slowThresh = 10 * time.Second
		}
		serviceSet.SetStartLimiter(parallelStartLimit, slowThresh)
		logger.Info("Parallel start limit: %d (slow threshold: %v)", parallelStartLimit, slowThresh)
	}

	// Record boot timing (use first service as the boot timing target)
	serviceSet.SetBootStartTime(bootStartTime)
	serviceSet.SetBootServiceName(bootServices[0])
	if uptime, err := readKernelUptime(); err == nil {
		// On a fresh boot the two are the same reading. After a soft
		// reboot applySnapshot replaces the kernel figure with the one
		// carried from the original boot and leaves this one alone,
		// because this one is the honest answer to "how long had the
		// machine been up when this generation started".
		serviceSet.SetKernelUptime(uptime)
		serviceSet.SetStartUptime(uptime)
	}

	// Detect or override platform for keyword-based service filtering
	var detectedPlatform platform.Type
	if sysOverride != "" {
		if sysOverride == "none" {
			detectedPlatform = platform.None
		} else if platform.IsValid(sysOverride) {
			detectedPlatform = platform.Type(strings.ToLower(sysOverride))
			logger.Info("Platform override: %s", detectedPlatform)
		} else {
			logger.Error("Invalid --sys value %q (valid: docker, lxc, podman, wsl, xen0, xenu, openvz, vserver, systemd-nspawn, uml, rkt, none)", sysOverride)
			if !hostPID1 {
				exitFlushed(cal, 1)
			}
			detectedPlatform = platform.Detect()
		}
	} else {
		detectedPlatform = platform.Detect()
		if detectedPlatform != platform.None {
			logger.Info("Detected platform: %s", detectedPlatform)
		}
	}

	// Create and configure the loader
	loader := config.NewDirLoader(serviceSet, dirs)
	loader.SetPlatform(detectedPlatform)
	loader.SetHoldsDaemon(process.CgroupHoldsSelf)
	loader.SetVTTYDir(service.VTTYSocketDir(!systemMode))

	// Configure conf.d overlay directories.
	// Default (--conf-dir not passed) keeps built-in /etc/slinit.conf.d,
	// for a user instance the user's own (config.UserOverlayDir).
	// --conf-dir=none disables overlays; otherwise comma-separated list.
	if confDir == "" && !systemMode {
		if d := config.UserOverlayDir(); d != "" {
			loader.SetOverlayDirs([]string{d})
		} else {
			loader.SetOverlayDirs(nil)
		}
	}
	if confDir != "" {
		if confDir == "none" {
			loader.SetOverlayDirs(nil)
		} else {
			parts := strings.Split(confDir, ",")
			cleaned := parts[:0]
			for _, p := range parts {
				if p = strings.TrimSpace(p); p != "" {
					cleaned = append(cleaned, p)
				}
			}
			loader.SetOverlayDirs(cleaned)
		}
	}

	// init.d and systemd .service fallbacks, for this instance's scope:
	// a user instance searches the user unit directories and resolves
	// specifiers and *-directory roots against the user's XDG
	// directories (slinit-check sets up the same, so it judges a
	// configuration as this loader will).
	loader.EnableDefaultFallbackDirs(config.CurrentManagerScope(!systemMode))

	serviceSet.SetLoader(loader)
	shutdown.SetBeforeSweep(serviceSet.StopLoadScripts)

	// Path-based activation: wire an inotify watcher for services that
	// declare a start-on-path-* stanza. Hooked via OnServiceLoaded so
	// both the initial boot load and dynamic `slinitctl load` produce
	// armed watches. Re-arm on EventStopped via a per-service listener
	// gives the systemd path-unit one-shot semantics (fires once per
	// service-stopped cycle).
	pathWatcher, pwErr := pathwatch.New(logger)
	if pwErr != nil {
		logger.Warn("Path activation disabled: %v", pwErr)
	} else {
		crashguard.Go("slinit.main/Run", pathWatcher.Run)
		defer pathWatcher.Close()

		// The boot's services are loaded, and their paths watched, before
		// it mounts /var or /srv over directories on the way to them,
		// which inotify does not report: look again once it has. systemd
		// has a path unit wait for the mounts its paths are on.
		serviceSet.WhenBooted(func() {
			for _, svc := range serviceSet.ListServices() {
				var specs []pathwatch.Spec
				var mode uint32
				serviceSet.WithGraphLock(func() {
					if mode = svc.Record().StartOnPathMkdir(); mode != 0 {
						specs = pathSpecs(svc)
					}
				})
				makePathDirs(svc.Name(), specs, mode, logger)
			}
			pathWatcher.Recheck()
		})

		// The rearm listener each loaded record carries, so the unloaded
		// hook can take it off again: a reload reports the record
		// unloaded and then loaded, and a second listener would re-arm
		// the watch twice per stop.
		var pathRearmsMu sync.Mutex
		pathRearms := make(map[service.Service]*pathRearmListener)

		serviceSet.OnServiceLoaded = func(svc service.Service) {
			specs := pathSpecs(svc)
			if len(specs) == 0 {
				return
			}
			name := svc.Name()
			makePathDirs(name, specs, svc.Record().StartOnPathMkdir(), logger)
			var reg *pathwatch.Registration
			var err error
			registered := make(chan struct{}) // reg is set
			reg, err = pathWatcher.RegisterLimited(name, specs, pathwatch.Limit(svc.Record().StartOnPathLimit()), func(spec pathwatch.Spec) {
				// The whole body goes on a goroutine, not just the
				// start. pathwatch calls fire() -> fn() synchronously,
				// from three places that must not run arbitrary work:
				//
				//   * arm(), during Add() — i.e. inside the loader's
				//     OnServiceLoaded hook, for a trigger whose
				//     condition already holds (a non-empty directory on
				//     every boot). The load now holds the graph lock.
				//   * Rearm(), from pathRearmListener.ServiceEvent's
				//     goroutine. It ran under the state machine's lock
				//     once, and a direct StartService self-deadlocked
				//     the moment the trigger path still existed when
				//     the service stopped; nothing should rely on
				//     where Rearm runs.
				//   * dispatch(), on the inotify read loop. Anything
				//     slow here stops events being read at all, so a
				//     later trigger is simply never seen.
				crashguard.Go("slinit.main path activation start", func() {
					// By name: a reload that changes the type replaces
					// the record this watch was added for.
					s := serviceSet.FindService(name, false)
					if s == nil {
						return
					}
					// Not once a shutdown has begun: the shutdown's
					// own stop of the service re-arms the watch, which
					// fires at once while the path is still there.
					if !serviceSet.StartOnPath(s, spec.Path, func() {
						<-registered
						reg.RearmNext()
					}) {
						logger.Debug("Service '%s': path activation (%s on %s) ignored, shutting down",
							name, spec.Trigger, spec.Path)
					}
				})
			})
			if err != nil {
				logger.Warn("Service '%s': path activation disabled: %v", name, err)
				return
			}
			close(registered)
			l := &pathRearmListener{reg: reg}
			svc.Record().AddListener(l)
			pathRearmsMu.Lock()
			old := pathRearms[svc]
			pathRearms[svc] = l
			pathRearmsMu.Unlock()
			if old != nil {
				// Loaded again without an unload in between: the
				// earlier registration must not outlive its listener.
				old.reg.Remove()
				svc.Record().RemoveListener(old)
			}
		}
		// The registration travels with the listener, so unloading
		// removes this service's watch and no other's, whatever paths
		// other services name.
		serviceSet.OnServiceUnloaded = func(svc service.Service) {
			pathRearmsMu.Lock()
			l := pathRearms[svc]
			delete(pathRearms, svc)
			pathRearmsMu.Unlock()
			if l != nil {
				l.reg.Remove()
				svc.Record().RemoveListener(l)
			}
		}
		// A type-change reload with the watch unchanged keeps it armed
		// (the trigger finds the service by name); only the rearm
		// listener moves to the new record.
		serviceSet.OnServiceReplaced = func(oldSvc, newSvc service.Service) {
			pathRearmsMu.Lock()
			l := pathRearms[oldSvc]
			delete(pathRearms, oldSvc)
			if l != nil {
				pathRearms[newSvc] = l
			}
			pathRearmsMu.Unlock()
			if l != nil {
				oldSvc.Record().RemoveListener(l)
				newSvc.Record().AddListener(l)
			}
		}
	}

	// Mount-based activation: start a service when a filesystem is
	// mounted (launchd StartOnMount). This cannot go through pathwatch —
	// a mount creates no directory entry, so inotify reports nothing for
	// it; see pkg/mountwatch.
	//
	// The hooks below CHAIN onto whatever path activation installed
	// rather than replacing it. OnServiceLoaded / OnServiceUnloaded are
	// single function fields, so assigning over them would silently
	// disable every start-on-path-* stanza on the system — a failure
	// with no error and no log.
	mountWatcher, mwErr := mountwatch.New(logger)
	if mwErr != nil {
		logger.Warn("Mount activation disabled: %v", mwErr)
	} else {
		defer mountWatcher.Close()

		prevLoaded := serviceSet.OnServiceLoaded
		serviceSet.OnServiceLoaded = func(svc service.Service) {
			if prevLoaded != nil {
				prevLoaded(svc)
			}
			mp := svc.Record().StartOnMount()
			if mp == "" {
				return
			}
			name := svc.Name()
			if err := mountWatcher.Add(mp, name, func() {
				// On a goroutine for the same reason path activation
				// does it: Add fires synchronously for an already
				// mounted path, from inside OnServiceLoaded, which the
				// loader calls holding the dependency-graph lock that
				// StartService also takes.
				crashguard.Go("slinit.main mount activation start", func() {
					// By name, as path activation does: a reload may
					// have replaced the record.
					s := serviceSet.FindService(name, false)
					if s == nil {
						return
					}
					if !serviceSet.StartOnMount(s, mp) {
						logger.Debug("Service '%s': mount activation (%s) ignored, shutting down",
							name, mp)
					}
				})
			}); err != nil {
				logger.Warn("Service '%s': start-on-mount disabled: %v", name, err)
			}
		}

		prevUnloaded := serviceSet.OnServiceUnloaded
		serviceSet.OnServiceUnloaded = func(svc service.Service) {
			if prevUnloaded != nil {
				prevUnloaded(svc)
			}
			if mp := svc.Record().StartOnMount(); mp != "" {
				mountWatcher.Remove(mp, svc.Name())
			}
		}
	}

	// start-on-calendar: one timer per service, armed when it loads.
	calStarter := service.NewCalendarStarter(serviceSet, logger)
	defer calStarter.Close()
	// Its times are wall-clock times: armed again when the clock is
	// stepped or the time zone changes.
	clockWatcher := service.NewClockWatcher(logger)
	// start-on-clock-change / start-on-timezone-change: told which.
	clockWatcher.SubscribeEvents(calStarter.ClockEvent)
	clockWatcher.Subscribe(service.WallClockChanged) // cron-calendar
	clockWatcher.Subscribe(logging.SetZone)          // console timestamps
	clockWatcher.Run()
	defer clockWatcher.Close()
	// start-on-boot-sec / start-on-unit-active-sec: the monotonic timers.
	monoStarter := service.NewMonoStarter(serviceSet, logger)
	defer monoStarter.Close()
	if containerMode {
		// The kernel booted long before the container: OnBootSec=
		// counts from the manager's start there, as in systemd.
		monoStarter.CountFromStart()
	}
	{
		prevLoaded := serviceSet.OnServiceLoaded
		serviceSet.OnServiceLoaded = func(svc service.Service) {
			if prevLoaded != nil {
				prevLoaded(svc)
			}
			clock, zone := svc.Record().StartOnClockChange()
			if svc.Record().StartOnCalendar() != nil || clock || zone {
				calStarter.Add(svc)
			}
			if boot, active := svc.Record().StartOnMonotonic(); boot > 0 || active > 0 ||
				svc.Record().StartOnActiveSec() > 0 || svc.Record().StartOnUnitInactiveSec() > 0 {
				monoStarter.Add(svc)
			}
		}
		prevUnloaded := serviceSet.OnServiceUnloaded
		serviceSet.OnServiceUnloaded = func(svc service.Service) {
			if prevUnloaded != nil {
				prevUnloaded(svc)
			}
			calStarter.Remove(svc.Name())
			monoStarter.Remove(svc.Name())
		}
		prevRemoved := serviceSet.OnServiceRemoved
		serviceSet.OnServiceRemoved = func(svc service.Service) {
			if prevRemoved != nil {
				prevRemoved(svc)
			}
			monoStarter.Forget(svc.Name())
		}
		prevReplaced := serviceSet.OnServiceReplaced
		serviceSet.OnServiceReplaced = func(oldSvc, newSvc service.Service) {
			if prevReplaced != nil {
				prevReplaced(oldSvc, newSvc)
			}
			monoStarter.Replace(oldSvc, newSvc)
		}
		// A reload that changed only the timers re-arms them alone:
		// Add replaces a timer in place (and removes one a reload took
		// away), keeping a run caught inside its randomized delay.
		serviceSet.OnServiceTimersChanged = func(svc service.Service) {
			calStarter.Add(svc)
			monoStarter.Add(svc)
		}
	}

	// Services-dir auto-watch (opt-in via --watch-services-dir): drop a
	// file in a watched dir → the service is loaded automatically (but
	// NOT auto-started, matching dinit's explicit-start model); remove
	// a file → the service is unloaded, but only if currently STOPPED
	// (running services are left alone with a warning). Modified files
	// are logged; slinit's existing "(modified since loaded)" marker
	// still surfaces the change via `status`. Inspired by runsvdir's
	// inotify-based rescan in runit 2.3.1+.
	if watchServiceDirs {
		sdw, err := svcdirwatch.New(logger, svcdirwatch.Handler{
			Appeared: func(name string) {
				logger.Info("svcdirwatch: '%s' appeared, loading", name)
				// Under the graph lock: this runs on the watcher's own
				// goroutine, and a load installs dependency edges that
				// the state machine may be walking. Disappeared needs no
				// wrapper — UnloadService takes the lock itself.
				var err error
				serviceSet.PrepareLoad(name, false)
				serviceSet.WithGraphLock(func() {
					_, err = serviceSet.LoadService(name)
				})
				if err != nil {
					logger.Warn("svcdirwatch: load '%s' failed: %v", name, err)
				}
			},
			Disappeared: func(name string) {
				// The control server is created further down; until
				// it exists no client can hold a handle.
				unload := func(svc service.Service) bool {
					if srv := watcherCtrlServer.Load(); srv != nil {
						return srv.UnloadIfLone(svc)
					}
					return serviceSet.UnloadServiceIfLone(svc, nil)
				}
				switch unloadDisappeared(serviceSet, name, unload) {
				case dirUnloadRunning:
					logger.Warn("svcdirwatch: '%s' file removed but service is running; leaving loaded",
						name)
				case dirUnloadReferenced:
					logger.Warn("svcdirwatch: '%s' file removed but a dependent, a client or a command of its sockets still holds it; leaving loaded",
						name)
				case dirUnloadDone:
					logger.Info("svcdirwatch: '%s' disappeared, unloaded", name)
				}
			},
			Modified: func(name string) {
				logger.Info("svcdirwatch: '%s' modified (run `slinitctl reload %s` to apply)",
					name, name)
			},
		}, svcdirwatch.Options{})
		if err != nil {
			logger.Warn("svcdirwatch disabled: %v", err)
		} else {
			for _, d := range dirs {
				if err := sdw.AddDir(d); err != nil {
					logger.Warn("svcdirwatch: %v", err)
				} else {
					logger.Info("svcdirwatch: watching %s", d)
				}
			}
			crashguard.Go("slinit.main/Run", sdw.Run)
			defer sdw.Close()
		}
	}

	// Rescue / emergency mode: kernel cmdline picks it up (slinit.rescue,
	// slinit.emergency, bare "rescue", bare "emergency", or sysvinit
	// "single" / "s" / "1"). Skips the normal service graph entirely
	// but keeps the control socket + event loop running (systemd
	// rescue.target parity) so slinitctl commands work from inside
	// the rescue shell. The actual shell spawn happens later, after
	// ctrlServer.Start + eventloop.Run wiring — see rescueMode
	// dispatch below the boot loop setup.
	//
	// systemd parity: Rescue runs `mount -a` first so /etc/fstab is
	// honoured and the operator has /home, /var, etc. Emergency stays
	// filesystem-agnostic (except the kernel-mounted root) — the whole
	// point is a shell even when fstab is broken or a critical mount
	// hangs.
	rescueMode := systemMode && (kOpts.Mode == bootmode.Rescue || kOpts.Mode == bootmode.Emergency)

	// Boot debugger: raw-mode reader on /dev/console that pops an
	// interactive menu on Ctrl-B during boot. Only meaningful under
	// PID 1 + system mode (need an exclusive /dev/console). Stops
	// when the boot service reaches STARTED — at that point login
	// prompts are up, getty owns /dev/console, and further reads
	// from us would compete with login input (see Phase 2 follow-up
	// for the `slinitctl debug` / SIGUSR1 path that gives post-boot
	// access without the tty race).
	//
	// Mutually exclusive with slinit.confirm-spawn: both would want
	// exclusive read on /dev/console, and two readers on the same
	// tty race for each byte. Confirm-spawn is more intrusive so it
	// wins — operator explicitly asked for per-service prompts.
	// Also skipped in rescue/emergency mode — no boot services to
	// debug, and the rescue shell owns /dev/console.
	//
	// And skipped in container mode. Its reboot/poweroff actions go
	// through shutdown.Execute, the bare-metal path (kill -1, unmount,
	// reboot(2)), which bypasses the container exit code and results
	// directory. Without a tty there is no /dev/console at all, and the
	// failed open put a WARN in every container's log.
	var bootDebugger *recovery.Debugger
	if isPID1 && systemMode && !containerMode && !kOpts.ConfirmSpawn && !rescueMode {
		bootDebugger = recovery.NewDebugger(recovery.DebuggerOptions{
			Timeout: 60 * time.Second,
			StatusFn: func() recovery.StatusSnapshot {
				active := serviceSet.GetActiveServiceInfo()
				snap := recovery.StatusSnapshot{}
				for _, si := range active {
					if si.State != service.StateStarting && si.State != service.StateStopping {
						continue
					}
					info := recovery.ServiceInfo{
						Name:  si.Name,
						State: si.State.String(),
					}
					if si.PID > 0 {
						info.Note = fmt.Sprintf("PID=%d", si.PID)
						snap.InProgress = append(snap.InProgress, info)
					} else {
						// Aggregate services (type=internal, or bundle
						// deps with no command) show as Starting until
						// every dep resolves. Force-failing them would
						// cascade the whole tree and trigger
						// BOOT COLLAPSE — surface them separately so
						// [f] cannot accidentally target them.
						snap.Waiting = append(snap.Waiting, info)
					}
				}
				return snap
			},
			ForceFailFn: debuggerForceFail(serviceSet),
			RebootFn: func() {
				watchdogForShutdown(wd, service.ShutdownReboot, containerMode, logger)
				shutdown.Execute(service.ShutdownReboot, logger)
			},
			PoweroffFn: func() {
				closeWatchdog(wd, logger)
				shutdown.Execute(service.ShutdownPoweroff, logger)
			},
			Logger: logger,
			// Silence the compact "[ OK ] name" boot console while
			// the menu is open so services finishing in parallel
			// don't shatter the boxed layout. Snapshot in the menu
			// already reflects live state per render.
			PauseBootConsoleFn:  logger.PauseBootConsole,
			ResumeBootConsoleFn: logger.ResumeBootConsole,
		})
		if err := bootDebugger.Start(); err != nil {
			logger.Warn("Boot debugger disabled: %v", err)
			bootDebugger = nil
		} else {
			defer bootDebugger.Stop()
			// Detach BEFORE a runs-on-console service opens /dev/console:
			// a login shell (bash --login) reads termios once at startup
			// and reuses it between commands, so a post-start restore
			// would come too late (echo stays off after the first
			// command). ServiceSet fires this from ProcessService.BringUp
			// right before the child inherits /dev/console. Stop is
			// idempotent, so restarts of the tty service (smooth-recovery)
			// fire it again harmlessly. BringUp holds the scheduling
			// lock, so an open menu is not waited for: StopOrDefer then
			// detaches once the menu closes (see its doc for the cost).
			serviceSet.OnConsoleAcquire = bootDebugger.StopOrDefer
		}
	}

	// Persistent debug shell on /dev/tty9 (systemd.debug-shell parity).
	// Independent of the Ctrl-B debugger: this one is post-boot always-on,
	// on a dedicated VT so it never competes with getty on /dev/console.
	// Enable via kernel cmdline `slinit.debug-shell`. Goroutine runs for
	// the lifetime of PID 1 — no cleanup needed on shutdown because slinit
	// exits ceremoniously via shutdown.Execute which doesn't return here.
	if isPID1 && systemMode && kOpts.DebugShell {
		crashguard.Go("slinit.main debug shell", func() {
			runDebugShellRespawnLoop("/dev/tty9", logger, make(chan struct{}))
		})
	}

	// Confirm-spawn (systemd.confirm_spawn parity). Prompts on
	// /dev/console before each service is brought up; operator answers
	// [y] to proceed or [n] to skip. Mutually exclusive with the boot
	// debugger (both want exclusive read on /dev/console). Only PID 1
	// system mode — user-mode has no /dev/console concept. Skipped in
	// rescue mode — no services will be spawned.
	if isPID1 && systemMode && kOpts.ConfirmSpawn && !rescueMode {
		serviceSet.OnConfirmSpawn = makeConfirmSpawnPrompt(logger, "/dev/console", confirmSpawnTimeout)
		logger.Notice("confirm-spawn: enabled — will prompt [y/n] before each service start")
	}

	// Start control socket server. Before the boot services, as dinit
	// does: --ready-fd reports the socket as soon as the boot service
	// is up, which an internal one is at once, and a boot service may
	// use slinitctl itself.
	ctx := context.Background()
	ctrlServer := control.NewServer(serviceSet, sock, logger)
	// Users read the system's boot report (slinitctl boot-time) over a
	// second, read-only socket; a user instance has no one to serve.
	if systemMode {
		ctrlServer.ROSockPath = control.ReadOnlySocketPath(sock)
	}

	// Wire pin-intent persistence when the operator opted in with
	// --persist-intent. Empty dir means "disabled" and every hook
	// site short-circuits — no runtime cost when the feature isn't
	// in use.
	pinStore := persist.NewPinStore(persistIntentDir)
	ctrlServer.Pins = pinStore
	watcherCtrlServer.Store(ctrlServer)

	// The event loop a shutdown is handed to is set up after the boot
	// services are started. A request arriving before that is held
	// and handed over then, rather than acknowledged and dropped. Every
	// hook the server calls is set here, before Start, and not changed
	// afterwards: its connection goroutines read them without a lock.
	shutdownGate := newShutdownGate(logger.Warn)
	ctrlServer.ShutdownFunc = shutdownGate.Request
	// Whether a switch-root is being carried out: see switchRootBusy.
	var switchRootActive atomic.Bool
	// shellThenReboot gives the console a shell, and reboots when it is
	// left. Not when a switch-root asked for in it has ended it: that one
	// goes on, or ends in a shell of its own.
	var switchRoots atomic.Int32 // those that came to stop the services
	shellThenReboot := func(label string) {
		before := switchRoots.Load()
		runRescueShell(label, logger)
		if switchRoots.Load() != before {
			return
		}
		// Through the gate: after a remain, the loop there was is no
		// longer the one running.
		shutdownGate.Request(service.ShutdownReboot, 0)
	}
	// The boot-failure menus run with no event loop and no services
	// up: a request held while one is up is carried out here, as the
	// menu's own reboot / poweroff choices are.
	runHeldShutdown := func() {
		st, flags, ok := shutdownGate.Take()
		if !ok {
			return
		}
		if st == service.ShutdownRemain {
			// Nothing is running to stop, and no event loop to
			// remain in.
			logger.Warn("Shutdown (remain) requested with no event loop running; ignored")
			return
		}
		logger.Notice("Carrying out the shutdown (%s) requested over the control socket", st)
		ctrlServer.CloseSchedule()
		watchdogForShutdown(wd, st, containerMode, logger)
		switch routeShutdown(st, flags, isPID1, containerMode) {
		case routeImmediate:
			shutdown.ExecuteImmediate(st, logger)
		case routeForce:
			shutdown.ExecuteForce(st, logger)
		default:
			handlePID1Shutdown(st, cal, logger)
		}
	}
	ctrlServer.WallFunc = func(st service.ShutdownType, delay time.Duration, cancelled bool, msg string) {
		if cancelled {
			shutdown.WallShutdownCancelled(st, logger)
			return
		}
		shutdown.WallShutdownNoticeMsg(st, delay, msg, logger)
	}
	ctrlServer.WallReminderFunc = func(st service.ShutdownType, remaining time.Duration, msg string) {
		shutdown.WallShutdownReminder(st, remaining, msg, logger)
	}
	ctrlServer.WallNoticeFunc = func(msg string) {
		shutdown.Wall(msg, logger)
	}
	// A scheduled shutdown refuses new logins in its last five
	// minutes through pam_nologin. Only the system manager owns
	// /run/nologin; a user instance must not lock out the machine.
	if isPID1 || systemMode {
		ctrlServer.NologinPath = "/run/nologin"
	}
	// finit-parity: suspend hook wired unconditionally — writing
	// /sys/power/state does not require PID 1 (a user manager
	// on a laptop can suspend just as well) and the kernel
	// rejects the write when the caller lacks CAP_SYS_ADMIN.
	ctrlServer.ScheduleRefused = func() error { return scheduleRefused(currentLoop.Load()) }
	shutdown.SetSuspendBusy(func() error { return suspendBusy(currentLoop.Load()) })
	ctrlServer.SuspendFunc = func(state string) error {
		logger.Notice("suspend: writing %q to /sys/power/state", state)
		return shutdown.Suspend(state, logger)
	}
	ctrlServer.SuspendUsingFunc = func(state string, using []string) error {
		logger.Notice("suspend: %q, by running %s", state, strings.Join(using, " or "))
		return shutdown.SuspendUsing(state, using, logger)
	}

	// switch-root wire-up. Only enabled when slinit runs as PID 1
	// (the switchroot package rejects non-PID-1 callers anyway,
	// but leaving the hook nil here surfaces a cleaner "not
	// supported" reply to the client instead of walking to the
	// PID check). finit-parity: initctl switch_root NEWROOT [INIT].
	if isPID1 {
		// The switch stops the services through the event loop, which
		// does not exist yet while the boot services are being started
		// nor once it has returned (a boot-failure menu).
		ctrlServer.SwitchRootReady = func(newroot, newinit string) error {
			if !shutdownGate.Ready() {
				return errors.New("switch-root: not ready, no event loop is running (boot still starting, or boot failed)")
			}
			if err := switchRootBusy(switchRootActive.Load(), currentLoop.Load()); err != nil {
				return err
			}
			// Before the ACK, so that the client is told of a wrong
			// path. The switch checks again: it may come a little later.
			_, err := switchroot.Precheck(newroot, newinit)
			return err
		}
		ctrlServer.SwitchRootFunc = func(newroot, newinit string) error {
			if !switchRootActive.CompareAndSwap(false, true) {
				err := switchRootBusy(true, nil)
				logger.Error("%v", err)
				return err
			}
			resolved, err := switchroot.Precheck(newroot, newinit)
			if err != nil {
				switchRootActive.Store(false)
				logger.Error("switch-root: precheck: %v", err)
				return err
			}
			stopped := false
			err = switchroot.Do(newroot, resolved, logger, func() error {
				// Stop-services hook: reuse the existing shutdown
				// path's service teardown so the ordering is
				// identical to a normal shutdown, minus the
				// reboot(2) call. ShutdownRemain stops every
				// service and clears the state machine without
				// triggering a reboot.
				loop := currentLoop.Load()
				switchRoots.Add(1)
				shutdownGate.Request(service.ShutdownRemain, 0)
				// A shutdown that was there first goes ahead; the
				// remain was ignored.
				if st := loop.GetShutdownType(); st != service.ShutdownRemain {
					return fmt.Errorf("not started, another shutdown (%s) came first", st)
				}
				stopped = true
				// Wait for the stop cascade. 3s is far past a
				// typical stop (services stop in ms) but a hard
				// upper bound so a wedged service doesn't stall the
				// switch.
				for end := time.Now().Add(3 * time.Second); serviceSet.CountActiveServices() > 0 && time.Now().Before(end); {
					time.Sleep(20 * time.Millisecond)
				}
				// The stop may not have begun yet, behind slow hooks.
				serviceSet.StopLoadScripts()
				// A remain keeps the watchdog fed now; the new
				// init may not, and the exec drops the fd armed.
				closeWatchdog(wd, logger)
				return nil
			}, func() error { return shutdown.SettleForExec(logger) })
			// Still here: it failed. The client was answered long ago,
			// so the log is the only place left to say why, and with
			// every service stopped and every process killed the
			// console is the only way back in.
			logger.Error("%v", err)
			switchRootActive.Store(false) // the shell may ask for another
			if stopped {
				// Closed for the exec (SettleForExec). The shell may ask
				// for a reboot over it.
				if err := ctrlServer.Reopen(); err != nil {
					logger.Error("Failed to reopen control socket: %v", err)
				}
				logger.Error("switch-root failed: shell on /dev/console (exit shell to reboot)")
				shellThenReboot("switch-root")
			}
			return err
		}
	}
	if err := ctrlServer.Start(ctx); err != nil {
		logger.Error("Failed to start control socket: %v", err)
		// Non-fatal: continue without control socket
	} else {
		defer stopControlServer(ctrlServer)
		exitCtrlServer = ctrlServer
	}

	// Wire pass-cs-fd: when a service creates a socketpair, the server end
	// becomes a control connection handled by the control server. Before
	// the boot services start, or theirs is closed unserved.
	serviceSet.OnPassCSFD = func(conn net.Conn) {
		ctrlServer.HandlePassCSFD(conn)
	}

	// Load and start boot services (-t svc1 -t svc2 ... or positional args).
	// Wrapped in a retry loop so the rescue menu's "continue" action
	// (operator dropped to shell, fixed a typo) can re-attempt without
	// re-execing slinit — see recovery.Present.
	//
	// Skipped in rescue/emergency mode — those paths spawn the rescue
	// shell below and don't touch the service
	// graph. Nothing to load or restart.
	var startedAny bool
	var loadErrors []string
	var bootLoadErrs []bootLoadErr
	for retry := 0; !rescueMode; retry++ {
		startedAny = false
		loadErrors = loadErrors[:0]
		bootLoadErrs = bootLoadErrs[:0]
		for _, svcName := range bootServices {
			// Locked: by the second iteration of the retry loop, earlier
			// services are running and their monitor goroutines take the
			// same lock to report exits.
			var svc service.Service
			var err error
			serviceSet.PrepareLoad(svcName, false)
			serviceSet.WithGraphLock(func() {
				svc, err = serviceSet.LoadService(svcName)
			})
			if err != nil {
				msg := fmt.Sprintf("load '%s': %v", svcName, err)
				logger.Error("Failed to %s", msg)
				loadErrors = append(loadErrors, msg)
				bootLoadErrs = append(bootLoadErrs, bootLoadErr{svcName, err})
				continue
			}
			// Profile filter: a profile-tagged boot service outside the
			// active profile is loaded (so it's inspectable via
			// slinitctl) but not started. Global services (no profile
			// tag) are unaffected. This lets an operator ship one set
			// of boot targets and select between them at boot via
			// --active-profile without editing the service files.
			if !serviceSet.ProfileAllows(svc.Record().Profiles()) {
				logger.Info("Boot service '%s' skipped (outside active profile)", svcName)
				continue
			}
			serviceSet.StartService(svc)
			// "activation requested", not "STARTED": StartService only
			// schedules the start; the service may still be STARTING (or
			// blocked on a trigger / dependency / waits-for) when this
			// returns. The actual STARTED transition is logged by
			// ServiceLogger.ServiceStarted from the state machine.
			logger.Info("Boot service '%s' activation requested", svcName)
			startedAny = true
			// Boot-debugger auto-detach: when this boot service reaches
			// STARTED, all its dependencies (including getty on the
			// console-owner tty svc) are up. From that moment further
			// Ctrl-B reads compete with login-prompt input, so stop
			// the reader. Idempotent — safe if fired multiple times.
			if bootDebugger != nil {
				svc.Record().AddListener(&debuggerStopOnStart{dbg: bootDebugger})
			}
		}
		if startedAny {
			break
		}
		if containerMode {
			logger.Error("No boot services could be loaded, exiting (container mode)")
			closeWatchdog(wd, logger)
			exitFlushed(cal, 1)
		}
		if !isPID1 {
			closeWatchdog(wd, logger)
			exitFlushed(cal, 1)
		}
		// PID 1 boot failure: present the interactive rescue menu
		// instead of a blind 10-second reboot loop. Operator gets
		// reboot / poweroff / shell (edit /etc/slinit.d, then Ctrl-D)
		// / retry-loading options. Auto-reboots after 60s if no input
		// (headless-safety).
		logger.Error("No boot services could be started; entering rescue menu (auto-reboot in 60s)")
		// Stop the boot debugger before opening the rescue menu: both
		// read /dev/console in raw mode, and two concurrent readers on
		// the same tty race for every byte the operator types. That
		// race is what produces truncated commands ("stty" → "ty"),
		// spurious empty-line prompts ("bash-5.3# " repeated), and
		// occasionally Ctrl-B interpreted mid-word. Stopping here is
		// safe: the debugger's use case is "peek at what's still
		// starting" during a normal boot, and by the time we're
		// entering the rescue menu the boot has definitively failed.
		if bootDebugger != nil {
			bootDebugger.Stop()
			bootDebugger = nil
		}
		runHeldShutdown()
		stopSigWatch := rebootOnSignalWhileBlocked(logger)
		action := recovery.Present(recovery.Options{
			Errors: append([]string{
				bootFailureHeadline(dirs, bootLoadErrs),
				fmt.Sprintf("(bootService=%q)", bootServices[0]),
			}, loadErrors...),
			// The menu owns the console while it is up; an
			// unmuted log line lands inside its box.
			PauseBootConsoleFn:  logger.PauseBootConsole,
			ResumeBootConsoleFn: logger.ResumeBootConsole,
			// A shutdown sent over the control socket while the
			// menu is up. It was acknowledged and then dropped, and
			// the menu's timeout rebooted: a poweroff became a
			// reboot a minute later.
			Interrupt: shutdownGate.Wake(),
		})
		stopSigWatch()
		logger.Notice("Rescue menu chose: %s", action)
		if action == recovery.ActionInterrupted || action == recovery.ActionTimeout {
			runHeldShutdown()
		}
		switch action {
		case recovery.ActionInterrupted:
			// Not expected: only Take clears the wake. Retry, which
			// comes back to the menu if loading still fails.
			continue
		case recovery.ActionRetry:
			// Loop back — operator likely fixed a typo in a shell.
			// Reset serviceSet? Only the last load errored; the
			// LoadService path re-scans dirs each call, so a retry
			// is safe. Loop and try again from scratch.
			continue
		case recovery.ActionPoweroff:
			closeWatchdog(wd, logger)
			shutdown.Execute(service.ShutdownPoweroff, logger)
		case recovery.ActionReboot, recovery.ActionTimeout:
			fallthrough
		default:
			watchdogForShutdown(wd, service.ShutdownReboot, containerMode, logger)
			shutdown.Execute(service.ShutdownReboot, logger)
		}
		// Unreachable — shutdown.Execute doesn't return on PID 1.
		exitFlushed(cal, 1)
	}

	// Replay operator intent from a prior slinit instance if requested.
	// Boot services are already activated by this point; snapshot adds
	// additional intent (manual activations, pins, triggers, global env)
	// that the boot graph alone cannot reconstruct.
	if restoreSnapPath != "" {
		applySnapshot(restoreSnapPath, serviceSet, logger)
	}
	loadCarriedFDServices(serviceSet, logger)

	// Watch for a wedged scheduling lock. Every transition happens with
	// that lock held, so a transition that cannot finish takes the whole
	// machine with it: nothing starts or stops, and control connections
	// that need the lock block — a system that is up, idle and answers
	// nothing. That is how the path-activation stall presented, and after
	// twelve minutes of it there was nothing to read but an empty
	// console. The watchdog does not prevent a stall; it makes one name
	// itself and leaves every goroutine's stack in a file.
	//
	// System instance only. A stall in a user instance is a bug too, but
	// /run is not its to write to and nothing else depends on it.
	if isPID1 || containerMode {
		stopStallWatch := serviceSet.WatchForStalls(service.StallDumpPath)
		defer stopStallWatch()
	}

	// --metrics-listen: a Prometheus endpoint, off unless asked for.
	// Non-fatal on failure — an address already in use is a reason to
	// lose the metrics, not the boot.
	if metricsListen != "" {
		if ln, err := listenMetrics(metricsListen); err != nil {
			logger.Error("Metrics endpoint disabled: %v", err)
		} else {
			logger.Notice("Metrics on %s/metrics", metricsListen)
			served := make(chan struct{})
			crashguard.Go("slinit.main/Serve", func() {
				defer close(served)
				metrics.Serve(ln, serviceSet, version, logger.Debug)
			})
			defer metrics.Stop(ln, served)
		}
	}

	// Replay any persisted pins. This runs after the boot services
	// were started, so a pinned-stopped service that boot pulled in has
	// already come up and keeps running with the stop pin set; applying
	// pins earlier would let a pin on something boot needs fail the
	// boot (tried and reverted, a565515). Errors from the store are
	// logged; a broken file for one service doesn't gate the whole
	// restore.
	restorePins(pinStore, serviceSet, loader.ServiceSuffixTarget, rescueMode, logger)

	// Boot loop: runs the event loop, handles boot failures with recovery
	remaining := false // a shutdown remain has stopped every service
	for {
		loop := eventloop.New(serviceSet, logger)

		// Hand over the channel claimed at the top of main, once. Run
		// closes it via StopSignals when it returns, so a second pass
		// of this retry loop lets the loop register a fresh one.
		if earlySignals != nil {
			loop.AdoptSignals(earlySignals)
			earlySignals = nil
		}

		if containerMode {
			loop.SetContainerMode(true)
			loop.SetPID1Mode(true) // enable boot failure detection
		} else if isPID1 {
			loop.SetPID1Mode(true)
		}
		// Rescue/emergency loads no boot services, so the loop must not
		// read an empty service set as a collapse. Nor, after a remain,
		// is one.
		loop.SetRescueMode(rescueMode || remaining)

		// --emergency-timeout override. Zero passes through to the
		// event loop's built-in default (90s); the setter handles the
		// fallback so we don't hard-code the default twice.
		loop.SetEmergencyTimeout(emergencyTimeout)

		// Per-service failure-action / success-action: route the
		// requested system action through the same shutdown path
		// operators trigger from slinitctl. ActionExit terminates
		// slinit itself — only sensible in user/container mode where
		// PID 1 abandonment isn't a kernel panic; in PID1 mode we
		// downgrade it to a warning to keep the system bootable. A
		// container's PID 1 exits at the end anyway, so there it is
		// honoured (it used to be refused as "PID 1"), as systemd
		// honours exit in a container. exitStatus, when not -1, is
		// the status slinit then exits with.
		// rebootArg (the service's reboot-argument) goes to the kernel
		// with the reboot, through LINUX_REBOOT_CMD_RESTART2.
		// Wired just before loop.Run (SetOnSystemAction below), once
		// every loop hook is set: it also runs the actions fired
		// before, a boot service that failed at once among them.
		onSystemAction := func(act service.SystemAction, rebootArg string, exitStatus int) {
			if act == service.ActionExit {
				if isPID1 && !containerMode {
					logger.Error("ignoring failure-action=exit: cannot exit as PID 1")
					return
				}
				// As systemd's emergency_action: a status replaces
				// any earlier one (the last action's stands); a
				// failure with none to pass on must not report
				// success, so it is 255 unless one is already set.
				switch {
				case exitStatus >= 0:
					actionExit.Store(int32(exitStatus))
				case exitStatus == service.ExitStatusNoneOnFailure:
					if actionExit.Load() <= 0 {
						actionExit.Store(255)
					}
				}
				logger.Info("action exit: terminating slinit")
				loop.InitiateShutdown(service.ShutdownRemain)
				return
			}
			// The argument goes with this action's shutdown only: set
			// when this request is the one that starts it, so a failing
			// service cannot turn a shutdown already under way into a
			// reboot with its own argument.
			st := act.AsShutdownType()
			setArg := func() {
				if rebootArg != "" && st == service.ShutdownReboot {
					logger.Info("system-action reboot with argument %q", rebootArg)
					shutdown.SetRebootArgument(rebootArg)
				}
			}
			shutdownGate.Ask(func() {
				loop.InitiateShutdownWith(st, setArg)
				if shutdownGate.holdPastRemain(loop.GetShutdownType(), st, 0, &switchRootActive) {
					setArg()
				}
			})
		}
		loop.OnReopenSocket = func() {
			if err := ctrlServer.Reopen(); err != nil {
				logger.Error("Failed to reopen control socket: %v", err)
			}
		}

		// Unmute the catch-all's console tee at the very start of
		// shutdown, before the "Shutting down slinit (...)" WARN
		// prints. Symmetric to the mute set at OnBootReady: boot →
		// mute on, runtime silent, shutdown → mute off again so
		// operators see the announcement + [STOPPD] cascade.
		loop.OnShutdownAnnounce = func() {
			if cal != nil {
				cal.SetConsoleMuted(false)
			}
		}

		// Capture operator-visible intent for soft-reboot. The new
		// slinit binary picks this up via --restore-from-snapshot
		// (appended to argv inside SoftReboot below).
		loop.OnPreShutdown = func(st service.ShutdownType) {
			// A crash from here on ends the way this shutdown would.
			shutdown.NoteShutdown(st)
			// Snapshot first: the loop stops waiting for this callback
			// after the emergency timeout, and a snapshot taken after
			// that would record services half torn down.
			if st == service.ShutdownSoftReboot {
				saveSoftRebootSnapshot(snapshot.SoftRebootPath, serviceSet, logger)
			}
			// finit-parity system-down hook: fires BEFORE the state-
			// machine teardown, so scripts see the system in a
			// coherent "still up" state (services running,
			// filesystems mounted, network reachable). Best-effort;
			// script failures don't gate the shutdown. Runs before
			// SetShutdownConsole flips the console renderer so the
			// hook's stdout lands in the operational log format
			// operators expect, not the [STOPPD] teardown format.
			hooks.Run("system-down", logger)
			// Symmetric to the boot-time ifup: bring interfaces
			// down cleanly if the operator's config-file setup
			// used the ifupdown pipeline. Runs after the operator
			// hooks so their scripts see the network still up.
			if err := network.RunIfup(false, logger); err != nil {
				logger.Warn("ifdown: %v (continuing)", err)
			}
			// Switch the production boot console to teardown markers
			// ("[STOPPD] name") for the stop phase. No-op when the boot
			// console is disabled (verbose mode / not system mode).
			// Catch-all unmute happens earlier via OnShutdownAnnounce
			// (fires before the "Shutting down slinit" WARN), so by
			// now the console tee is already back on.
			logger.SetShutdownConsole(true)
		}

		// /etc/slinit/shutdown.allow access control: only engage when
		// running as PID 1 (the only situation where CAD-style signal
		// escalation from local users is a concern). Containers and
		// user-mode slinit don't need this — their shutdown paths are
		// already gated by the runtime or by filesystem permissions.
		if isPID1 && !containerMode {
			allowPath := shutdown.FindShutdownAllow(shutdown.DefaultShutdownAllowPaths)
			if allowPath != "" {
				logger.Notice("Shutdown access control enabled via %s", allowPath)
				loop.SignalShutdownGate = func(sigName string) bool {
					allowed, _ := shutdown.CheckShutdownAllow(allowPath, logger)
					return allowed
				}
			}
		}

		// Sentinel-file IPC: opt-in via --sentinel-dir. Watches a
		// small set of runit-compatible filenames (stopit/reboot/
		// poweroff + x) and drives the same InitiateShutdown path
		// operators normally reach via slinitctl. Kept optional so
		// the 99% of users who prefer the socket-only surface pay
		// zero inotify overhead. Handler audit lines land in the
		// daemon log with owner UID + mtime for compliance use.
		var sentinelWatcher *shutdown.SentinelWatcher
		if sentinelDir != "" {
			sw, err := shutdown.NewSentinelWatcher(sentinelDir, logger, shutdown.SentinelHandler{
				OnShutdown: func(act shutdown.SentinelAction, audit shutdown.SentinelAudit) {
					var st service.ShutdownType
					switch act {
					case shutdown.SentinelHalt:
						st = service.ShutdownHalt
					case shutdown.SentinelReboot:
						st = service.ShutdownReboot
					case shutdown.SentinelPoweroff:
						st = service.ShutdownPoweroff
					default:
						return
					}
					shutdownGate.Request(st, 0)
				},
			})
			if err != nil {
				logger.Error("sentinel: disabled (%v)", err)
			} else {
				sw.InitialScan()
				crashguard.Go("slinit.main/Run", sw.Run)
				sentinelWatcher = sw
				logger.Info("sentinel: watching %s", sentinelDir)
			}
		}

		// Rescue / emergency dispatch: spawn the shell on /dev/console
		// in a goroutine BEFORE Run() blocks, so ctrlServer + event
		// loop are already accepting requests when the operator lands
		// in the shell. `slinitctl shutdown` from inside the rescue
		// shell then routes through loop.InitiateShutdown just like a
		// normal boot. Shell exit is treated as an explicit reboot
		// request. Runs on the first (and only) iteration of the boot
		// retry loop since rescueMode short-circuits the boot-services
		// load block above.
		if rescueMode && !remaining {
			if kOpts.Mode == bootmode.Rescue {
				mountLocalFsBestEffort(logger)
			}
			// Warn, not Notice: the boot console shows warnings and
			// errors only, and this line is the operator's one hint at
			// why there is a bare shell prompt and that leaving it
			// reboots. At Notice an operator who booted `single` got
			// "slinit booting..." and a prompt, nothing else.
			if _, err := recovery.FindShell(); err == nil {
				logger.Warn("bootmode=%s: shell active on /dev/console (exit shell or `slinitctl shutdown` to reboot)", kOpts.Mode)
			}
			label := fmt.Sprintf("bootmode=%s", kOpts.Mode)
			crashguard.Go("slinit.main rescue shell", func() { shellThenReboot(label) })
		}

		currentLoop.Store(loop)
		shutdownGate.HandOver(func(st service.ShutdownType, flags uint8) {
			switch routeShutdown(st, flags, isPID1, containerMode) {
			case routeImmediate:
				// `--superfast`: straight to the syscall. No teardown,
				// no unmount, and no sync either — whatever is still in
				// the page cache is gone. The operator asked for it.
				logger.Warn("Immediate shutdown requested (%s): no sync, unwritten data will be lost", st)
				watchdogForShutdown(wd, st, containerMode, logger)
				shutdown.ExecuteImmediate(st, logger)
			case routeForce:
				// `--fast`: no teardown, no unmount — sync and the
				// syscall, the same path `reboot -f` takes.
				logger.Warn("Fast shutdown requested (%s): skipping service teardown", st)
				watchdogForShutdown(wd, st, containerMode, logger)
				shutdown.ExecuteForce(st, logger)
			case routeKill:
				shutdownGate.passToLoop(loop, st, flags, true, &switchRootActive)
			default:
				shutdownGate.passToLoop(loop, st, flags, false, &switchRootActive)
			}
		})
		serviceSet.SetOnSystemAction(onSystemAction)

		if err := loop.Run(ctx); err != nil {
			if err == context.Canceled {
				logger.Info("Event loop cancelled")
			} else {
				logger.Error("Event loop error: %v", err)
			}
		}
		// This loop is done. Until the next one, and while a menu below
		// is up, a request is held instead of sent where nothing reads
		// it.
		shutdownGate.Reclaim()
		// So is an action: held until the next loop wires its own,
		// where it went to this finished loop and was lost (a
		// recovery service started below, a remain).
		serviceSet.SetOnSystemAction(nil)

		if sentinelWatcher != nil {
			sentinelWatcher.Close()
			sentinelWatcher = nil
		}

		shutdownType := loop.GetShutdownType()

		// Container mode: write results and exit with appropriate code.
		// Inspired by s6-linux-init's container-results directory.
		if containerMode {
			exitCode := 0
			if shutdownType != service.ShutdownNone {
				// Normal shutdown — collect exit code from boot service.
				exitCode, _ = containerBootOutcome(serviceSet, bootServices)
				logger.Info("Container shutdown complete (exit code %d, type %s)",
					exitCode, shutdownType)
			} else if code, terminated := containerBootOutcome(serviceSet, bootServices); terminated {
				// The workload ran and finished. Its code is the
				// container's, including 0: a batch job that succeeds
				// must not be reported as a failure. This used to exit 1
				// for a workload that exited 0, so a Kubernetes Job that
				// did its work landed in Failed.
				exitCode = code
				shutdownType = service.ShutdownPoweroff
				if code == 0 {
					logger.Info("Workload finished (container mode, exit code 0)")
				} else {
					logger.Error("Workload failed (container mode, exit code %d)", code)
				}
			} else if serviceSet.OperatorStopRequested() {
				// Nothing terminated on its own, but someone asked for a
				// stop and it cascaded until nothing was left. That is a
				// teardown, not a collapse: `slinitctl stop` on the
				// workload used to end the container with "boot failure"
				// and exit 1, which in Kubernetes is a Failed pod for
				// something the operator asked for.
				exitCode = 0
				shutdownType = service.ShutdownHalt
				logger.Notice("All services stopped on request (container mode, exit code 0)")
			} else {
				// Nothing ever terminated and nobody asked: the services
				// stopped without running to completion, so there is no
				// workload result to report and this is a boot failure.
				exitCode = 1
				shutdownType = service.ShutdownPoweroff
				logger.Error("Boot failure detected (container mode, exit code 1)")
			}
			if c := actionExit.Load(); c >= 0 {
				// An exit action's status: the configured one, or
				// the triggering service's (systemd's
				// *ActionExitStatus=).
				exitCode = int(c)
				logger.Info("Container exit code %d from an exit action", exitCode)
			}
			if err := shutdown.WriteContainerResults(exitCode, shutdownType); err != nil {
				logger.Debug("Failed to write container results: %v", err)
			}
			closeWatchdog(wd, logger)
			exitFlushed(cal, exitCode)
		}

		// Normal shutdown (non-PID1 or explicit shutdown requested)
		if !isPID1 {
			break
		}
		if shutdownType != service.ShutdownNone {
			if shutdownType != service.ShutdownRemain {
				watchdogForShutdown(wd, shutdownType, containerMode, logger)
				ctrlServer.CloseSchedule()
			}
			handlePID1Shutdown(shutdownType, cal, logger)
			// handlePID1Shutdown returns only for a remain: back to an
			// event loop, as dinit does, with nothing running and the
			// watchdog still fed.
			remaining = true
			continue
		}

		// Boot failure detected: all services stopped without shutdown
		logger.Error("Boot failure detected")
		// Minimize data loss; in a child, so that a sync that hangs
		// neither keeps PID 1 from the recovery below nor holds up a
		// later soft reboot.
		shutdown.SyncInChild(logger)

		if autoRecovery {
			logger.Notice("Auto-recovery enabled, attempting to start 'recovery' service")
			if tryStartService("recovery", serviceSet, loader, logger) {
				serviceSet.ResetBootTiming()
				continue // re-enter boot loop
			}
			logger.Error("Failed to start recovery service, rebooting")
			watchdogForShutdown(wd, service.ShutdownReboot, containerMode, logger)
			shutdown.Execute(service.ShutdownReboot, logger)
		}

		// Interactive prompt (no -r flag). Same UX shape as the
		// load-fail rescue menu (cbreak, tcflush, single-key +
		// Ctrl-B/Ctrl-D, 60s auto-reboot safety net) via
		// pkg/recovery. Distinct action set — no "drop to shell"
		// here; instead 's' restarts the boot sequence and 'e'
		// starts the recovery service.
		runHeldShutdown()
		stopCollapseSigWatch := rebootOnSignalWhileBlocked(logger)
		collapseAction := recovery.PresentCollapse(recovery.CollapseOptions{
			PauseBootConsoleFn:  logger.PauseBootConsole,
			ResumeBootConsoleFn: logger.ResumeBootConsole,
			Interrupt:           shutdownGate.Wake(),
		})
		stopCollapseSigWatch()
		if collapseAction == recovery.CollapseInterrupted || collapseAction == recovery.CollapseTimeout {
			runHeldShutdown()
		}
		switch collapseAction {
		case recovery.CollapseInterrupted:
			// Not expected: only Take clears the wake. Reboot, as
			// on a timeout.
			logger.Error("Collapse menu interrupted with no shutdown held, rebooting")
			watchdogForShutdown(wd, service.ShutdownReboot, containerMode, logger)
			shutdown.Execute(service.ShutdownReboot, logger)
		case recovery.CollapseReboot:
			logger.Notice("User chose reboot")
			watchdogForShutdown(wd, service.ShutdownReboot, containerMode, logger)
			shutdown.Execute(service.ShutdownReboot, logger)
		case recovery.CollapseRecoverySvc:
			logger.Notice("User chose recovery")
			if tryStartService("recovery", serviceSet, loader, logger) {
				serviceSet.ResetBootTiming()
				continue
			}
			logger.Error("Failed to start recovery service, rebooting")
			watchdogForShutdown(wd, service.ShutdownReboot, containerMode, logger)
			shutdown.Execute(service.ShutdownReboot, logger)
		case recovery.CollapseRestartBoot:
			logger.Notice("User chose restart boot sequence")
			if tryStartServices(bootServices, serviceSet, loader, logger) {
				serviceSet.ResetBootTiming()
				continue
			}
			logger.Error("Failed to restart boot services, rebooting")
			watchdogForShutdown(wd, service.ShutdownReboot, containerMode, logger)
			shutdown.Execute(service.ShutdownReboot, logger)
		case recovery.CollapsePoweroff:
			logger.Notice("User chose poweroff")
			closeWatchdog(wd, logger)
			shutdown.Execute(service.ShutdownPoweroff, logger)
		case recovery.CollapseTimeout:
			logger.Notice("No input within timeout, rebooting")
			watchdogForShutdown(wd, service.ShutdownReboot, containerMode, logger)
			shutdown.Execute(service.ShutdownReboot, logger)
		}
	}

	closeWatchdog(wd, logger)
	logger.Info("slinit shutdown complete")
}

// bootLoadErr is a boot service that failed to load, and why.
type bootLoadErr struct {
	name string
	err  error
}

// bootFailureHeadline is the first line of the boot-failure menu. It
// said "No service files found" whatever the failure was, so a boot
// file with a syntax error, or a dependency missing or broken, sent the
// operator looking for a file that was there, with the real error
// below it cut to the menu's width. It says so only when no boot
// service has a description at all.
func bootFailureHeadline(dirs []string, errs []bootLoadErr) string {
	notFound := len(errs) > 0
	for _, e := range errs {
		var le *config.ServiceLoadError
		if !errors.As(e.err, &le) || le.ServiceName != e.name ||
			!errors.Is(le.Err, config.ErrServiceNotFound) {
			notFound = false
			break
		}
	}
	if notFound {
		return fmt.Sprintf("No service files found in %v", dirs)
	}
	return "The boot service failed to load (errors below)"
}

// debuggerForceFail is the boot debugger's [f] action. It runs on the
// menu's goroutine, which holds the debugger's menu lock, and
// ForceStopService needs the scheduling lock. A service that acquires
// the console holds the scheduling lock while it detaches the debugger,
// and that waits for the menu to close: so the stop is handed to its own
// goroutine. Run inline, [f] deadlocked PID 1 for good, the menu waiting
// for the scheduling lock and the scheduling lock waiting for the menu.
// Only the lookup can fail, and that is all the menu reports.
func debuggerForceFail(set *service.ServiceSet) func(name string) error {
	return func(name string) error {
		svc := set.FindService(name, false)
		if svc == nil {
			return fmt.Errorf("service %q not loaded", name)
		}
		crashguard.Go1("slinit.debuggerForceFail/ForceStopService", set.ForceStopService, svc)
		return nil
	}
}

// debuggerStopOnStart wraps recovery.Debugger.Stop into a
// ServiceListener that fires on EventStarted. Registered on the
// boot service so the debugger detaches from /dev/console the
// moment login prompts come up. sync.Once so Stop is idempotent
// even if the listener sees multiple STARTED events (start-stop
// cycles from a smooth-recovery service).
//
// Stop runs on its own goroutine. Listeners are called with the
// scheduling lock held, and Stop waits for an open debugger menu to
// close: run inline, it froze every start, stop and control command for
// as long as the operator sat in the menu, and choosing [f] there
// (ForceStopService, which needs that lock) deadlocked PID 1 for good.
type debuggerStopOnStart struct {
	dbg  interface{ Stop() }
	once sync.Once
}

func (l *debuggerStopOnStart) ServiceEvent(_ service.Service, event service.ServiceEvent) {
	if event != service.EventStarted {
		return
	}
	crashguard.Go1("slinit.ServiceEvent/Do", l.once.Do, l.dbg.Stop)
}

// makePathDirs is start-on-path-make-directory: mode 0 makes none.
func makePathDirs(name string, specs []pathwatch.Spec, mode uint32, logger *logging.Logger) {
	if mode == 0 {
		return
	}
	for _, err := range pathwatch.MakeDirectories(specs, mode) {
		logger.Warn("Service '%s': start-on-path-make-directory: %v", name, err)
	}
}

// pathSpecs is the service's start-on-path-* configuration as
// pathwatch specs; any one of them starts the service.
func pathSpecs(svc service.Service) []pathwatch.Spec {
	var specs []pathwatch.Spec
	for _, s := range svc.Record().StartOnPaths() {
		specs = append(specs, pathwatch.Spec{Path: s.Path, Trigger: pathwatch.Trigger(s.Trigger)})
	}
	return specs
}

// pathRearmListener re-arms a service's path-activation registration
// each time the service becomes STOPPED, or is STARTED with nothing
// running (service.PathRearmOn). Registered per-service by the
// OnServiceLoaded hook above; gives the watcher one-shot semantics
// (fires once per service-stopped cycle), matching systemd path units.
type pathRearmListener struct {
	reg *pathwatch.Registration
}

func (l *pathRearmListener) ServiceEvent(svc service.Service, event service.ServiceEvent) {
	if event == service.EventStarted {
		// A start the watch did not make (the operator's, or a
		// dependent's) lifts a trigger limit; one it made cannot
		// follow a refused fire. Lock only, no I/O.
		l.reg.ResetLimit()
	}
	switch service.PathRearmOn(svc, event) {
	case service.PathWatchNext:
		crashguard.Go("slinit.ServiceEvent/RearmNext", l.reg.RearmNext)
	case service.PathWatchAgain:
		// Rearm stats, reads and watches the path, and this runs under
		// the state machine's lock: a path on a hung NFS or FUSE mount
		// froze every start and stop. Order does not matter: a stale
		// Rearm at worst fires a start of a running service, a no-op.
		// A path it cannot watch is logged and retried by pathwatch.
		crashguard.Go("slinit.ServiceEvent/Rearm", l.reg.Rearm)
	}
}

// handlePID1Shutdown performs the appropriate system action after all services
// have stopped when running as PID 1. Called only for explicit shutdowns
// (shutdownType != ShutdownNone). This function does not return, except
// for ShutdownRemain.
func handlePID1Shutdown(shutdownType service.ShutdownType, cal *logging.CatchAllLogger, logger *logging.Logger) {
	switch shutdownType {
	case service.ShutdownSoftReboot:
		logger.Notice("Performing soft reboot")
		// cal goes along because the exec inherits fd 1/2 and the new
		// instance has to find a console there, not a dead pipe.
		if err := shutdown.SoftReboot(logger, cal); err != nil {
			logger.Error("Soft reboot failed: %v, falling back to hard reboot", err)
			shutdown.Execute(service.ShutdownReboot, logger)
		}
		// SoftReboot calls exec, should not reach here
		shutdown.InfiniteHold()

	case service.ShutdownHalt, service.ShutdownPoweroff, service.ShutdownReboot, service.ShutdownKexec:
		shutdown.Execute(shutdownType, logger)

	case service.ShutdownRemain:
		// Returns, for main to run an event loop again. Parked here,
		// PID 1 stopped reaping orphans, its signals went to a channel
		// nobody read, and a later shutdown request was held for
		// good: the machine could only be reset.
		logger.Notice("Shutdown type is REMAIN, staying up with no services")
		logger.SetShutdownConsole(false)

	default:
		logger.Error("Unknown shutdown type: %s, halting", shutdownType)
		shutdown.Execute(service.ShutdownHalt, logger)
	}
}

// confirmSpawnTimeout bounds the wait for an answer. The prompt runs in
// BringUp with the scheduling lock held, so while it waits nothing else
// starts or stops and no control command is answered; an unattended
// console must not hold that for ever. systemd asks from the forked
// child, outside its manager's loop, so it can wait without a limit;
// slinit asks from inside its own, so it gives up and proceeds. 30s is
// systemd's DEFAULT_CONFIRM_USEC, its wait for the terminal itself.
const confirmSpawnTimeout = 30 * time.Second

// makeConfirmSpawnPrompt returns a hook suitable for
// ServiceSet.OnConfirmSpawn: opens the console at path per prompt
// (avoids holding a fd for the whole boot), writes a [y/n] question,
// waits up to timeout for one keypress, returns true iff the operator
// does NOT press n/N. No answer in time, or any error
// (console unopenable, read fails, etc.), auto-proceeds — the operator
// asked for interactivity but a broken or unattended tty shouldn't
// wedge the boot forever.
//
// Cbreak mode: ICANON off so a single keypress dispatches (no Enter
// required), ECHO kept on so the operator sees their y/n. TCIFLUSH
// before the read drops stray input the operator may have accumulated
// during a slow pre-start-command. Termios is captured + restored per
// prompt so a failure mid-boot doesn't leave the tty in raw mode.
func makeConfirmSpawnPrompt(logger *logging.Logger, path string, timeout time.Duration) func(name string) bool {
	return func(name string) bool {
		tty, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			logger.Warn("confirm-spawn: open %s: %v; auto-proceeding for %q", path, err, name)
			return true
		}
		defer tty.Close()
		fd := int(tty.Fd())
		// Written to through a descriptor that cannot block: the
		// scheduling lock is held here, and a stopped console would
		// hold it, and the boot, for good.
		out, err := logging.OpenConsole(path)
		if err != nil {
			logger.Warn("confirm-spawn: open %s: %v; auto-proceeding for %q", path, err, name)
			return true
		}
		defer out.Close()

		// Switch to cbreak. Falling back to canonical read if the fd
		// is not a tty (test harness, redirected stdin) — the operator
		// still has to press Enter but the prompt still works.
		orig, tErr := unix.IoctlGetTermios(fd, unix.TCGETS)
		if tErr == nil {
			raw := *orig
			raw.Lflag &^= unix.ICANON // keep ECHO so the y/n is visible
			raw.Cc[unix.VMIN] = 1
			raw.Cc[unix.VTIME] = 0
			_ = unix.IoctlSetTermios(fd, unix.TCSETS, &raw)
			// Drop bytes queued while the operator watched the last
			// service start so a stale Enter doesn't auto-answer.
			_ = unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH)
			defer unix.IoctlSetTermios(fd, unix.TCSETS, orig)
		}

		fmt.Fprintf(out, "\nconfirm-spawn: start service %q? [Y/n] ", name)
		buf := make([]byte, 1)
		n, err := readByteWithin(fd, buf, timeout)
		fmt.Fprintln(out) // cbreak swallows Enter, so print our own line-break
		if errors.Is(err, os.ErrDeadlineExceeded) {
			logger.Warn("confirm-spawn: no answer for %q within %v, starting it", name, timeout)
			fmt.Fprintf(out, "(no answer within %v, defaulting to yes)\n", timeout)
			return true
		}
		if err != nil || n == 0 {
			fmt.Fprintf(out, "(no input, defaulting to yes)\n")
			return true
		}
		switch buf[0] {
		case 'n', 'N':
			fmt.Fprintf(out, "-> skipped\n")
			return false
		}
		return true
	}
}

// readByteWithin reads into buf from fd, waiting at most timeout for
// input; os.ErrDeadlineExceeded when nothing came. fd is the blocking
// descriptor os.File.Fd hands out, so the wait is a poll, not a
// deadline on the file.
func readByteWithin(fd int, buf []byte, timeout time.Duration) (int, error) {
	deadline := time.Now().Add(timeout)
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return 0, os.ErrDeadlineExceeded
		}
		fds[0].Revents = 0
		n, err := unix.Poll(fds, int(left.Milliseconds())+1)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n == 0 {
			continue // re-checks the deadline
		}
		return unix.Read(fd, buf)
	}
}

// runDebugShellRespawnLoop maintains a sulogin/shell on ttyPath for the
// lifetime of slinit. Respawns on shell exit with a getty-style backoff
// so a broken tty can't CPU-burn. Analog of systemd.debug-shell.service
// on tty9 — the whole point is post-boot access to a root shell without
// competing with getty on /dev/console. Runs in its own goroutine so a
// stuck shell doesn't block the main boot.
//
// Best-effort: silently skips if ttyPath cannot be opened (headless
// system, no VT support) or no shell is available. Stops when stopCh
// closes — PID 1 slinit typically never triggers that (main.go blocks
// forever), but non-PID-1 modes with DebugShell enabled will.
func runDebugShellRespawnLoop(ttyPath string, logger *logging.Logger, stopCh <-chan struct{}) {
	shell, err := recovery.FindShell()
	if err != nil {
		logger.Warn("debug-shell: skipped: %v", err)
		return
	}
	// One-shot probe: if the tty doesn't open now it won't open later
	// either (no VT9, headless, permission problem). No point in a
	// respawn loop.
	tty, err := os.OpenFile(ttyPath, os.O_RDWR, 0)
	if err != nil {
		logger.Warn("debug-shell: open %s: %v; skipping", ttyPath, err)
		return
	}
	tty.Close()
	logger.Notice("debug-shell: enabled on %s (shell=%s, respawns on exit)", ttyPath, shell)

	for {
		select {
		case <-stopCh:
			return
		default:
		}
		start := time.Now()
		tty, err := os.OpenFile(ttyPath, os.O_RDWR, 0)
		if err != nil {
			logger.Warn("debug-shell: %s no longer openable: %v; giving up", ttyPath, err)
			return
		}
		// Prevent serial-console shell-query trap — see
		// pkg/recovery/tty_linux.go SeedWinsize / FlushInput.
		recovery.SeedWinsize(tty)
		recovery.FlushInput(tty)
		cmd := exec.Command(shell)
		cmd.Env = recovery.WithTermDumbEnv(os.Environ())
		cmd.Stdin = tty
		cmd.Stdout = tty
		cmd.Stderr = tty
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
		_ = cmd.Run() // errors are expected on operator logout
		tty.Close()
		// Respawn backoff: crash-loop guard. A shell that exits in
		// under a second (bad terminfo, sulogin can't find root pw,
		// tty flapped) gets a 1s cooldown to avoid CPU burn. Normal
		// operator logout respawns immediately for snappy UX.
		if time.Since(start) < time.Second {
			select {
			case <-stopCh:
				return
			case <-time.After(time.Second):
			}
		}
	}
}

// mountCandidates and mountAllTimeout are variables so a test can run
// mountLocalFsBestEffort against a stand-in mount.
var (
	mountCandidates = []string{"/bin/mount", "/usr/bin/mount", "/sbin/mount"}
	mountAllTimeout = 30 * time.Second
	mountAllGrace   = process.KilledChildGrace
	mountAllOutput  = process.CombinedOutputAdhoc
)

// mountLocalFsBestEffort runs `mount -a` to bring up /etc/fstab entries
// before dropping into a rescue shell. Called for Rescue mode only —
// Emergency skips this so a broken fstab / hanging network mount can't
// keep the operator away from the shell.
//
// Best-effort semantics: any non-zero exit is logged but doesn't abort
// the rescue path. A 30s timeout guards against a mount hanging on an
// unreachable NFS or iSCSI target; the shell comes up regardless. Skip
// silently when mount(8) isn't installed (minimal container image).
func mountLocalFsBestEffort(logger *logging.Logger) {
	var mount string
	for _, p := range mountCandidates {
		if _, err := os.Stat(p); err == nil {
			mount = p
			break
		}
	}
	if mount == "" {
		logger.Warn("bootmode=rescue: no mount(8) found; skipping local-fs mount")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), mountAllTimeout)
	defer cancel()
	logger.Notice("bootmode=rescue: running %s -a (%v timeout)", mount, mountAllTimeout)
	cmd := exec.CommandContext(ctx, mount, "-a")
	// The timeout kills mount itself, but a helper it forked (a
	// mount.nfs stuck on an unreachable server) still holds the
	// output pipe, and CombinedOutput would wait for that pipe for
	// ever. WaitDelay gives up on it.
	cmd.WaitDelay = 2 * time.Second
	run := mountAllOutput
	outCh := make(chan []byte, 1)
	err := process.UntilKilled(ctx, mountAllGrace, func() error {
		out, err := run(cmd)
		outCh <- out
		return err
	})
	if errors.Is(err, process.ErrUnkillable) {
		logger.Error("bootmode=rescue: mount -a, after %v: %v", mountAllTimeout, err)
		return
	}
	trimmed := strings.TrimSpace(string(<-outCh))
	if err != nil {
		if trimmed != "" {
			logger.Warn("bootmode=rescue: mount -a: %v (output: %s)", err, trimmed)
		} else {
			logger.Warn("bootmode=rescue: mount -a: %v", err)
		}
		return
	}
	if trimmed != "" {
		logger.Info("bootmode=rescue: mount -a output: %s", trimmed)
	}
}

// runRescueShell spawns a shell on /dev/console and blocks until it
// exits. recovery.FindShell picks it: sulogin, or a plain shell where
// that is missing and the kernel command line allows one. With neither,
// it says why and returns after noShellPause. This is the systemd
// rescue.target / sysvinit S mode analogue.
//
// label is the operator-visible prefix in log lines ("bootmode=rescue",
// "bootmode=emergency", etc.) so the same helper serves both boot modes
// without pretending it's always the rescue path.
//
// SIGTERM/SIGKILL/SIGHUP exits are logged as Info, not Error — those
// are how `slinitctl shutdown` / `poweroff` from inside the shell
// reach us: eventloop's shutdown reap sends the signal, cmd.Wait sees
// the child gone via signal, and complaining about a signaled exit
// during shutdown is noise.
// rebootOnSignalWhileBlocked makes a shutdown signal work while main is
// parked on an interactive recovery prompt.
//
// Both recovery menus run with the event loop stopped: the load-failure
// one before Run ever starts, the collapse one after it has returned.
// Nothing reads the signal channel in either window, so Ctrl+Alt+Del —
// delivered as SIGINT once InitPID1 has disabled CAD — just queued and
// did nothing. The operator was left with the 60s auto-reboot as the
// only way out of a prompt they were staring at.
//
// This registers its own channel, so it neither steals from nor
// interferes with the one the event loop uses. The returned function
// unregisters it; call it as soon as the prompt returns.
func rebootOnSignalWhileBlocked(logger *logging.Logger) func() {
	ch := eventloop.SetupEarlySignals()
	done := make(chan struct{})
	crashguard.Go("slinit.rebootOnSignalWhileBlocked", func() {
		select {
		case sig := <-ch:
			logger.Notice("Received %v at recovery prompt, rebooting", sig)
			shutdown.Execute(service.ShutdownReboot, logger)
		case <-done:
		}
	})
	return func() {
		signal.Stop(ch)
		close(done)
	}
}

// noShellPause leaves the reason on the console before the reboot that
// follows.
const noShellPause = 10 * time.Second

func runRescueShell(label string, logger *logging.Logger) {
	shell, err := recovery.FindShell()
	if err != nil {
		logger.Error("%s: no shell: %v; rebooting in %v", label, err, noShellPause)
		time.Sleep(noShellPause)
		return
	}
	logger.Notice("%s: exec %s (exit to reboot)", label, shell)
	cmd := exec.Command(shell)
	if tty, err := os.OpenFile("/dev/console", os.O_RDWR, 0); err == nil {
		// Prevent serial-console shell-query trap — see
		// pkg/recovery/tty_linux.go SeedWinsize / FlushInput.
		recovery.SeedWinsize(tty)
		recovery.FlushInput(tty)
		cmd.Stdin = tty
		cmd.Stdout = tty
		cmd.Stderr = tty
		defer tty.Close()
	}
	cmd.Env = recovery.WithTermDumbEnv(os.Environ())
	// setsid so the shell owns its own controlling tty.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	err = cmd.Run()
	if err == nil {
		return
	}
	// Signal-driven exit during shutdown is expected — the operator
	// asked for it via `slinitctl shutdown` or `poweroff`. Downgrade
	// to Info to avoid a spurious ERROR line right before reboot.
	if exitErr, ok := err.(*exec.ExitError); ok {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			s := ws.Signal()
			if s == syscall.SIGTERM || s == syscall.SIGKILL || s == syscall.SIGHUP {
				logger.Info("%s: shell terminated by %v (shutdown in progress)", label, s)
				return
			}
		}
	}
	logger.Error("%s: shell exited with error: %v", label, err)
}

// noColor reports whether ANSI color should be suppressed, honoring the
// de-facto NO_COLOR convention (https://no-color.org).
func noColor() bool {
	_, set := os.LookupEnv("NO_COLOR")
	return set
}

// isTerminal reports whether fd refers to a terminal, by asking for its
// terminal attributes: the ioctl only succeeds on a tty.
func isTerminal(fd uintptr) bool {
	_, err := unix.IoctlGetTermios(int(fd), unix.TCGETS)
	return err == nil
}

// parseLogLevel reads --log-level and the kernel command line's level;
// an unknown name is info, as it always was.
func parseLogLevel(s string) logging.Level {
	level, _ := logging.ParseLevel(s)
	return level
}

func resolveServiceDirs(flagValue string, systemMode bool) []string {
	if flagValue != "" {
		return strings.Split(flagValue, ",")
	}

	if systemMode {
		return []string{
			"/etc/slinit.d",
			"/run/slinit.d",
			"/usr/local/lib/slinit.d",
			"/lib/slinit.d",
		}
	}

	// User mode: multiple dirs like dinit
	home, err := os.UserHomeDir()
	if err != nil {
		return []string{defaultUserServiceDir}
	}
	dirs := []string{}
	// dinit-parity (options-processing.cc:35-83): include BOTH
	// $XDG_CONFIG_HOME/slinit.d AND $HOME/.config/slinit.d, deduping
	// only when they resolve to the same path. A user with
	// XDG_CONFIG_HOME=/custom/xdg shouldn't lose their conventional
	// ~/.config/slinit.d overrides.
	defaultUserDir := home + "/.config/slinit.d"
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		xdgDir := xdg + "/slinit.d"
		dirs = append(dirs, xdgDir)
		if xdgDir != defaultUserDir {
			dirs = append(dirs, defaultUserDir)
		}
	} else {
		dirs = append(dirs, defaultUserDir)
	}
	// The user-mode counterpart of /run/slinit.d: a per-user tmpfs that
	// `slinitctl --user run` writes transient services into, and that
	// is emptied at logout or reboot (systemd's
	// $XDG_RUNTIME_DIR/systemd/transient). It sits after the config
	// dirs, as /run/slinit.d sits after /etc/slinit.d.
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" {
		dirs = append(dirs, rt+"/slinit.d")
	}
	dirs = append(dirs,
		"/etc/slinit.d/user",
		"/usr/lib/slinit.d/user",
		"/usr/local/lib/slinit.d/user",
	)
	return dirs
}

// setUserHome gives a user instance started without a usable $HOME (none, or
// no absolute path) the user's home directory, as systemd's get_home_dir
// falls back to the user database. Without it the instance searched one
// directory for services, the relative default, and found no boot.
func setUserHome(logger *logging.Logger) {
	if filepath.IsAbs(os.Getenv("HOME")) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), userHomeWait)
	defer cancel()
	u, err := nss.UserID(ctx, strconv.Itoa(os.Getuid()))
	if err == nil && !filepath.IsAbs(u.HomeDir) {
		err = fmt.Errorf("the user's home directory is %q", u.HomeDir)
	}
	if err != nil {
		logger.Warn("HOME is not set and not known: %v", err)
		return
	}
	os.Setenv("HOME", u.HomeDir)
	logger.Info("HOME was not set: %s", u.HomeDir)
}

// userHomeWait bounds the look-up of setUserHome.
const userHomeWait = 10 * time.Second

// readKernelUptime reads /proc/uptime and returns the system uptime duration.
// This represents the time from kernel boot to when slinit started.
func readKernelUptime() (time.Duration, error) {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(data))
	if len(fields) < 1 {
		return 0, fmt.Errorf("unexpected /proc/uptime format")
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, err
	}
	return time.Duration(secs * float64(time.Second)), nil
}

func resolveSocketPath(flagValue string, systemMode bool) string {
	if flagValue != "" {
		return flagValue
	}

	if systemMode {
		return defaultSystemSocket
	}

	// User mode: prefer $XDG_RUNTIME_DIR/slinitctl (like dinit),
	// fall back to $HOME/.slinitctl
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		return xdg + "/slinitctl"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return defaultUserSocket
	}
	return home + "/" + defaultUserSocket
}

// userCronPersistDir returns the per-user location for cron last-run
// records, following the same XDG-then-$HOME shape as the control socket
// above. Returns "" when neither is available, which leaves the system
// default in place rather than guessing at a writable path.
func userCronPersistDir() string { return service.UserCronPersistDir() }

// sendShutdownAndExit connects to the running slinit instance via the control
// socket and sends a shutdown command. Used for SysV init compatibility
// (e.g. "init 0" for poweroff, "init 6" for reboot).
func sendShutdownAndExit(socketFlag string, systemFlag bool, shutType service.ShutdownType) {
	// When invoked as "init 0/6", we're typically root targeting the system instance
	sock := resolveSocketPath(socketFlag, systemFlag || os.Getuid() == 0)

	conn, err := net.Dial("unix", sock)
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit: cannot connect to %s: %v\n", sock, err)
		os.Exit(1)
	}
	defer conn.Close()

	payload := []byte{uint8(shutType)}
	if err := control.WritePacket(conn, control.CmdShutdown, payload); err != nil {
		fmt.Fprintf(os.Stderr, "slinit: shutdown request failed: %v\n", err)
		os.Exit(1)
	}

	rply, _, err := control.ReadPacket(conn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit: reading shutdown reply: %v\n", err)
		os.Exit(1)
	}

	if rply != control.RplyACK {
		fmt.Fprintf(os.Stderr, "slinit: shutdown not acknowledged (reply: %s)\n", control.ReplyWord(rply))
		os.Exit(1)
	}

	os.Exit(0)
}

// startServiceAndExit connects to the running slinit instance and asks
// it to start the named service. Used for SysV-style `init N` dispatch
// (N in 1..5) which we translate into "start the runlevel-N service".
//
// The dance mirrors slinitctl's cmdStart: load the service (→ handle),
// then issue CmdStartService. A missing service is reported as an
// actionable error so the operator knows they need to define one.
func startServiceAndExit(socketFlag string, systemFlag bool, name string) {
	sock := resolveSocketPath(socketFlag, systemFlag || os.Getuid() == 0)

	conn, err := net.Dial("unix", sock)
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit: cannot connect to %s: %v\n", sock, err)
		os.Exit(1)
	}
	defer conn.Close()

	// Load — yields a handle if the service exists.
	if err := control.WritePacket(conn, control.CmdLoadService, control.EncodeServiceName(name)); err != nil {
		fmt.Fprintf(os.Stderr, "slinit: load %s: %v\n", name, err)
		os.Exit(1)
	}
	rply, payload, err := control.ReadPacket(conn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit: reading load reply: %v\n", err)
		os.Exit(1)
	}
	if rply != control.RplyServiceRecord {
		fmt.Fprintf(os.Stderr,
			"slinit: cannot start %s (reply: %s) — define a %q service to use this runlevel alias\n",
			name, control.ReplyWord(rply), name)
		os.Exit(1)
	}
	if len(payload) < 5 {
		fmt.Fprintf(os.Stderr, "slinit: truncated load reply (%d bytes)\n", len(payload))
		os.Exit(1)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Start — flags=0 (no pin, not stop). EncodeHandle pads the 1-byte
	// flag field to match the wire format used by slinitctl.
	startPayload := make([]byte, 5)
	binary.LittleEndian.PutUint32(startPayload[0:4], handle)
	startPayload[4] = 0
	if err := control.WritePacket(conn, control.CmdStartService, startPayload); err != nil {
		fmt.Fprintf(os.Stderr, "slinit: start %s: %v\n", name, err)
		os.Exit(1)
	}
	rply, _, err = control.ReadPacket(conn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit: reading start reply: %v\n", err)
		os.Exit(1)
	}
	switch rply {
	case control.RplyACK, control.RplyAlreadySS:
		os.Exit(0)
	case control.RplyShuttingDown:
		fmt.Fprintln(os.Stderr, "slinit: system is shutting down")
		os.Exit(1)
	default:
		fmt.Fprintf(os.Stderr, "slinit: start %s not acknowledged (reply: %s)\n", name, control.ReplyWord(rply))
		os.Exit(1)
	}
}

// tryStartServices attempts to load and start all named services. Returns true
// if at least one service was successfully started.
func tryStartServices(names []string, serviceSet *service.ServiceSet, loader *config.DirLoader, logger *logging.Logger) bool {
	ok := false
	for _, name := range names {
		if tryStartService(name, serviceSet, loader, logger) {
			ok = true
		}
	}
	return ok
}

// applySnapshot reads a snapshot from path, ensures every service it
// names is loaded (so Restore can resolve it), then applies the
// operator intent. A missing snapshot file is logged and ignored —
// fresh boots without a prior soft-reboot are normal.
func applySnapshot(path string, serviceSet *service.ServiceSet, logger *logging.Logger) {
	snap, err := snapshot.Read(path)
	if err != nil {
		if os.IsNotExist(err) {
			logger.Info("No snapshot at %s — proceeding with fresh boot", path)
			return
		}
		logger.Error("Snapshot %s: %v — proceeding without restore", path, err)
		return
	}

	// Boot timing carried across the soft reboot. The kernel did not
	// restart, so this generation cannot measure how long it took to
	// boot; without the carried figure `slinitctl boot-time` would print
	// the machine's uptime under the "kernel" label, a number that grows
	// with every soft reboot. A zero means the previous slinit was too
	// old to record it — leave the field unset rather than substitute
	// the uptime, so the client can say "unknown" instead of lying.
	//
	// A snapshot from an older slinit carries no count, but reaching
	// here at all means a generation preceded this one, so floor it at
	// one rather than report a fresh boot.
	if snap.SoftReboots > 0 {
		serviceSet.SetSoftReboots(snap.SoftReboots)
	} else {
		serviceSet.SetSoftReboots(1)
	}
	serviceSet.SetKernelUptime(time.Duration(snap.KernelBootNs))

	// Pre-load any service that the snapshot names but the boot graph
	// hasn't pulled in yet. Errors are non-fatal: restore.go logs and
	// skips unresolved entries, which is the right behaviour when a
	// service file was removed between the snapshot and this boot.
	for _, e := range snap.Services {
		if e.Name == "" {
			continue
		}
		var err error
		serviceSet.PrepareLoad(e.Name, false)
		serviceSet.WithGraphLock(func() {
			_, err = serviceSet.LoadService(e.Name)
		})
		if err != nil {
			logger.Warn("Snapshot references service %q which failed to load: %v", e.Name, err)
		}
	}

	if _, err := snapshot.Restore(serviceSet, snap, logger); err != nil {
		logger.Error("Snapshot restore failed: %v", err)
		return
	}

	// Snapshot consumed. Remove it so a later restart of slinit
	// (e.g. an operator manually re-running it for diagnostics)
	// does not silently replay stale intent. The file is on tmpfs
	// for the soft-reboot path, so this is just hygiene; for an
	// operator-supplied path it is the only thing that prevents
	// accidental double-restore.
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		logger.Warn("Failed to remove consumed snapshot %s: %v", path, err)
	}
}

// loadCarriedFDServices loads the services that had descriptors stored at
// the soft reboot and that nothing has loaded since, without starting them:
// the store belongs to a loaded service. The descriptors of one that is
// gone are closed.
func loadCarriedFDServices(serviceSet *service.ServiceSet, logger *logging.Logger) {
	for _, name := range serviceSet.CarriedFDServices() {
		var err error
		serviceSet.PrepareLoad(name, false)
		serviceSet.WithGraphLock(func() {
			_, err = serviceSet.LoadService(name)
		})
		if err != nil {
			logger.Warn("Service '%s' had descriptors stored before the soft reboot and does not load, closing them: %v", name, err)
			serviceSet.DropCarriedFDs(name)
		}
	}
}

// tryStartService attempts to load and start a named service. Returns true on success.
// Used by the boot failure recovery loop to restart "boot" or "recovery" services.
func tryStartService(name string, serviceSet *service.ServiceSet, loader *config.DirLoader, logger *logging.Logger) bool {
	// Locked for the load only; StartService below takes the lock itself.
	var svc service.Service
	var err error
	serviceSet.PrepareLoad(name, false)
	serviceSet.WithGraphLock(func() {
		svc, err = serviceSet.LoadService(name)
	})
	if err != nil {
		logger.Error("Failed to load service '%s': %v", name, err)
		return false
	}
	serviceSet.StartService(svc)
	logger.Info("Service '%s' activation requested for recovery", name)
	return true
}

// startWatchdog opens the hardware watchdog, programs the kernel timeout,
// and starts a background goroutine that pings it on a ticker. Returns
// nil when the feeder is disabled, when the device is missing, or when
// programming fails — in those cases slinit continues without a feeder
// and logs a warning so the operator can spot the misconfiguration.
//
// Auto-enable rule: PID 1 or container PID 1, --no-watchdog not set,
// and a watchdog device available. User-mode invocations never arm the
// hardware watchdog (the kernel only lets one process own the device,
// and PID 1 should always be that process on a real init system).
func startWatchdog(isPID1, containerMode, noWatchdog bool,
	device, timeoutStr, intervalStr, pretimeoutStr, governor string,
	probe watchdog.Probe,
	logger *logging.Logger,
) *watchdog.Late {
	if noWatchdog {
		return nil
	}
	if !isPID1 && !containerMode {
		return nil
	}

	timeout, err := time.ParseDuration(timeoutStr)
	if err != nil {
		logger.Error("Invalid --watchdog-timeout %q: %v (watchdog disabled)", timeoutStr, err)
		return nil
	}
	var interval time.Duration
	if intervalStr != "" {
		interval, err = time.ParseDuration(intervalStr)
		if err != nil {
			logger.Error("Invalid --watchdog-interval %q: %v (watchdog disabled)", intervalStr, err)
			return nil
		}
	}

	var pretimeout time.Duration
	if pretimeoutStr != "" {
		pretimeout, err = time.ParseDuration(pretimeoutStr)
		if err != nil {
			logger.Error("Invalid --watchdog-pretimeout %q: %v (going on without one)", pretimeoutStr, err)
			pretimeout = 0
		}
	}

	wd := watchdog.NewLate(watchdog.Config{
		Device:             device,
		Timeout:            timeout,
		Interval:           interval,
		Pretimeout:         pretimeout,
		PretimeoutGovernor: governor,
	}, watchdog.LateHooks{
		Waiting: func(err error) {
			logger.Info("Hardware watchdog not found yet, will keep looking: %v", err)
		},
		Armed: func(f *watchdog.Feeder) {
			logger.Notice("Hardware watchdog armed: device=%s timeout=%s interval=%s",
				f.Device(), f.Timeout(), f.Interval())
			if f.Timeout() < timeout {
				logger.Warn("Hardware watchdog %s: timeout is %s, not the %s asked for",
					f.Device(), f.Timeout(), timeout)
			}
			if f.PretimeoutErr != nil {
				logger.Warn("%v (the watchdog is armed without one)", f.PretimeoutErr)
			} else if d, gov := f.Pretimeout(); d > 0 {
				logger.Notice("Hardware watchdog %s: governor %s runs %s before the reset", f.Device(), gov, d)
			}
			f.OnPing = func(err error) {
				if err != nil {
					logger.Error("%v; trying again every %s", err, f.Interval())
				} else {
					logger.Notice("Hardware watchdog %s takes pings again", f.Device())
				}
			}
			f.Probe = probe
			f.OnStall = func() {
				logger.Error("The main loop of slinit has stopped; the hardware watchdog is no longer fed and will reset the machine")
			}
			crashguard.Go("slinit.startWatchdog", func() {
				f.Run(context.Background())
			})
		},
		Unavailable: func(err error) {
			// Most common cause is "no device" on bare-metal kernels without
			// a watchdog driver, or in containers. Surface as Notice not
			// Error — running without a watchdog is degraded but expected
			// in many environments.
			logger.Notice("Hardware watchdog unavailable: %v (continuing without)", err)
		},
	})
	wd.Start(watchdogMayAppearLater(isPID1, containerMode, device))
	return wd
}

// watchdogMayAppearLater says whether a missing device is worth waiting for. A
// system's PID 1 starts ahead of whatever loads the driver. A container gets no
// new devices, and --watchdog-device at a missing path is the documented way
// of turning the feeder off.
func watchdogMayAppearLater(isPID1, containerMode bool, device string) bool {
	return isPID1 && !containerMode && device == ""
}

// findSlinitRunner locates the slinit-runner exec helper. Order:
//  1. Same directory as the running slinit binary (typical PID 1
//     install where everything lives in /sbin or /usr/sbin).
//  2. PATH lookup for "slinit-runner".
//  3. Hard-coded /usr/sbin and /sbin fallbacks.
//
// Returns "" when none are present — services that configure mlockall
// or NUMA will then log a warning and start without those settings.
func findSlinitRunner() string { return findSlinitHelper("slinit-runner") }

// checkManagerSecurebits runs slinit-runner once with the manager's
// secure bits on true(1), the way every service will be run. If that
// fails, every service will: the bits are applied fail-closed, and a
// kernel before 6.14 refuses the exec- pair outright. systemd treats a
// SecureBits= it cannot apply as fatal at startup; PID 1 cannot exit,
// so this says why now, once, rather than in each failed start.
func checkManagerSecurebits(runner string, bits uint32, logger *logging.Logger) {
	if runner == "" {
		logger.Error("--securebits needs slinit-runner, which was not found: every service will fail to start")
		return
	}
	truePath, err := exec.LookPath("true")
	if err != nil {
		return // nothing harmless to run; services will report it
	}
	var stderr bytes.Buffer
	cmd := exec.Command(runner, "--securebits="+strconv.FormatUint(uint64(bits), 10), "--", truePath)
	cmd.Stderr = &stderr
	if err := process.RunAdhoc(cmd); err != nil {
		hint := ""
		if bits&(process.SecbitExecRestrictFile|process.SecbitExecRestrictFileLocked|
			process.SecbitExecDenyInteractive|process.SecbitExecDenyInteractiveLocked) != 0 {
			hint = " (the exec- bits need kernel 6.14 or newer)"
		}
		logger.Error("--securebits %q cannot be applied%s, so every service will fail to start: %v %s",
			process.SecurebitsString(bits), hint, err, strings.TrimSpace(stderr.String()))
	}
}

// findSlinitInetd locates the slinit-inetd exec helper, which services
// with socket-accept = yes are wrapped in. Same search order as the
// runner.
func findSlinitInetd() string { return findSlinitHelper("slinit-inetd") }

func findSlinitHelper(name string) string {
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	// Without a PATH, as the kernel starts PID 1. slinitctl is in a bin.
	for _, dir := range []string{"/usr/sbin/", "/sbin/", "/usr/local/sbin/", "/usr/bin/", "/bin/", "/usr/local/bin/"} {
		p := dir + name
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// closeWatchdog disarms the kernel watchdog before any shutdown / reboot
// path. Idempotent: safe to call from every exit point even if the
// feeder was never opened or has already been closed.
// listenMetrics opens the listener for --metrics-listen. "unix:/path"
// gives a socket (removed first, since a crash leaves the node behind
// and bind would fail with EADDRINUSE on a file nobody is listening
// on); anything else is handed to TCP as "host:port".
//
// A unix socket is the safer default for a machine where the scraper
// runs alongside — the metrics say which services exist and when they
// restarted, which is not for everyone on the network.
func listenMetrics(addr string) (net.Listener, error) {
	if path, ok := strings.CutPrefix(addr, "unix:"); ok {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("metrics socket dir: %w", err)
		}
		_ = os.Remove(path)
		ln, err := net.Listen("unix", path)
		if err != nil {
			return nil, err
		}
		unixsock.RefuseFDs(ln.(*net.UnixListener))
		// Readable by the scraper, which does not run as root.
		if err := os.Chmod(path, 0o666); err != nil {
			ln.Close()
			return nil, fmt.Errorf("metrics socket mode: %w", err)
		}
		return ln, nil
	}
	return net.Listen("tcp", addr)
}

func closeWatchdog(wd *watchdog.Late, logger *logging.Logger) {
	if wd == nil {
		return
	}
	if err := wd.Close(); err != nil {
		logger.Error("Watchdog close: %v", err)
	}
}

// rebootWatchdogTimeout and kexecWatchdogTimeout are how long the hardware
// watchdog is left armed, and unfed, for the final shutdown of a reboot and
// of a kexec, zero for not at all: --reboot-watchdog-timeout and
// --kexec-watchdog-timeout, with the defaults of systemd's
// RebootWatchdogSec= and KExecWatchdogSec=.
var (
	rebootWatchdogTimeout = 10 * time.Minute
	kexecWatchdogTimeout  time.Duration
)

// watchdogForShutdown is closeWatchdog for the final shutdown. A reboot
// keeps the watchdog armed with rebootWatchdogTimeout, so a hang in
// the kill-all, an unmount or the sync resets the machine, which was
// about to reset anyway, instead of holding it for ever. Every other
// kind disarms it as before, as systemd does: a halted machine must
// stay halted, and a soft-rebooted slinit may not feed it. A kexec'd
// kernel may not either, so a kexec keeps it only when asked to. Nor does
// a container hand it over: its reboot ends the container, not the machine
// the device would reset.
func watchdogForShutdown(wd *watchdog.Late, st service.ShutdownType, containerMode bool, logger *logging.Logger) {
	var timeout time.Duration
	switch st {
	case service.ShutdownReboot:
		timeout = rebootWatchdogTimeout
	case service.ShutdownKexec:
		timeout = kexecWatchdogTimeout
	}
	if timeout <= 0 || containerMode {
		closeWatchdog(wd, logger)
		return
	}
	f, err := wd.Handover(timeout)
	if err != nil {
		logger.Warn("Hardware watchdog disarmed for the shutdown: %v (a shorter --%s-watchdog-timeout may do)", err, st)
		return
	}
	if f != nil {
		shutdown.HoldWatchdog(f)
		logger.Notice("Hardware watchdog left armed for %v to guard the rest of the shutdown", timeout)
	}
}

// waitForFDClose blocks reading from the given file descriptor until
// EOF (the writer end has been closed). Implements the s6-linux-init
// `-W readyfd` container entrypoint contract: the container manager
// opens fd `n` inside the container with one end held on its own side,
// performs any pre-boot setup, then closes its end — slinit sees EOF
// and proceeds. fd 0 (stdin) is rejected: if the operator has stdin,
// this is almost certainly a mis-wired flag, and blocking on a
// terminal fd would deadlock the boot cascade.
func waitForFDClose(n int) error {
	if n < 3 {
		return fmt.Errorf("wait-fd must be >= 3 (0/1/2 are reserved)")
	}
	f := os.NewFile(uintptr(n), fmt.Sprintf("wait-fd-%d", n))
	if f == nil {
		return fmt.Errorf("fd %d is not open", n)
	}
	defer f.Close()
	// Small buffer: we don't care about the bytes, only about EOF.
	// A well-behaved container manager writes nothing and just closes
	// the fd, but if a diagnostic-oriented one writes progress text we
	// drain it without dumping it into the boot log.
	buf := make([]byte, 256)
	for {
		_, err := f.Read(buf)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
	}
}

// exitSyslog is the logger whose syslog connection exitFlushed closes,
// once main has opened one.
var exitSyslog *logging.Logger

// exitCtrlServer is the control server exitFlushed stops, once main has
// started one.
var exitCtrlServer *control.Server

// exitFlushed drains the catch-all logger, then exits.
//
// os.Exit skips main's deferred cal.Stop(), and the catch-all tees
// through a pipe drained by a goroutine: whatever was still in the pipe
// never reached the console. Those were exactly the lines explaining the
// exit. In a container, a load failure printed nothing but the startup
// warnings before exiting 1, so `docker logs` could not say which
// service was missing.
//
// Bounded: Stop waits for EOF on the pipe, and an orphan that inherited
// stdout keeps the pipe open. By the time the wait gives up, what slinit
// wrote has been drained anyway; only the EOF is missing.
//
// The main log's syslog queue is flushed first, for the same reason: it
// is closed by a deferred CloseSyslog that os.Exit skips too, so the
// messages explaining the exit never reached the syslog daemon.
// CloseSyslog bounds its own wait.
//
// The control server is stopped too, which removes its socket file:
// the deferred Stop is skipped as well, and a user or container
// instance exiting because no boot service loaded left the socket
// behind. Bounded like the catch-all, as Stop waits for its
// connections.
func exitFlushed(cal *logging.CatchAllLogger, code int) {
	if exitSyslog != nil {
		exitSyslog.CloseSyslog()
	}
	if exitCtrlServer != nil {
		stopControlServer(exitCtrlServer)
	}
	stopCatchAllBounded(cal)
	os.Exit(code)
}

// How long an exit waits for the control server's connections, and then for
// what one of them is writing to the disk (an enable's link, a pin), which a
// slow disk still gets done. Vars for tests.
var (
	controlStopTimeout = 2 * time.Second
	stateWriteTimeout  = 5 * time.Second
)

// stopControlServer stops the control server, for an exit. Bounded: Stop
// waits for the commands under way, and one whose sync is on a disk that
// does not answer never ends.
func stopControlServer(srv *control.Server) {
	done := make(chan struct{})
	crashguard.Go("slinit.stopControlServer", func() {
		srv.Stop()
		close(done)
	})
	select {
	case <-done:
	case <-time.After(controlStopTimeout):
		statefile.Settle(stateWriteTimeout)
	}
}

// stopCatchAllForExec is what runs before slinit executes a copy of
// itself to finish a shutdown: fds 1 and 2 go back on the console.
// Bounded: after the sweep nothing should hold the logger's pipe, but a
// process the sweep could not end (stuck on a dead NFS mount) does, and
// the shutdown must not wait for it. The descriptors are back on the
// console at once; only the draining is given up.
func stopCatchAllForExec(cal *logging.CatchAllLogger) {
	stopCatchAllBounded(cal)
}

// stopCatchAllBounded stops the catch-all logger, which puts fds 1 and 2
// back on what they were and drains what was written to its pipe, and
// waits two seconds for the draining at most.
func stopCatchAllBounded(cal *logging.CatchAllLogger) {
	cal.StopWithin(2 * time.Second)
}

// containerBootOutcome reports what the boot services did: the exit code
// to give the container, and whether any of them actually terminated.
//
// The second value is what separates "the workload finished" from "the
// services stopped without ever producing a result". Both leave every
// service inactive, but only the first has an exit code worth handing to
// the container runtime — and a workload that exits 0 is a success, not
// the absence of one.
//
// The first boot service with a terminal status wins. A signalled
// service reports 128+signal, the shell convention container tooling
// expects.
func containerBootOutcome(ss *service.ServiceSet, bootNames []string) (int, bool) {
	terminated := false
	for _, name := range bootNames {
		svc := ss.FindService(name, false)
		if svc == nil {
			continue
		}
		es := svc.GetExitStatus()
		switch {
		case es.Signaled():
			return 128 + int(es.Signal()), true
		case es.Exited() && es.ExitCode() != 0:
			return es.ExitCode(), true
		case es.Exited():
			terminated = true
		}
	}
	return 0, terminated
}

// persistJournalTail writes this boot's events that slinit-journald did
// not persist into the journal directory, from the marker journald left
// (journald.PersistedMarker). Without a marker for this boot it writes
// nothing.
func persistJournalTail(buf *journal.EventBuffer, logger *logging.Logger) {
	m, err := journald.ReadPersistedMarker(journald.PersistedMarkerPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logger.Warn("Journal tail: %v", err)
		}
		return
	}
	events, _ := buf.Snapshot()
	n, err := journald.WriteShutdownTail(m, events, journal.BootID(), journal.MachineID(), time.Now())
	if err != nil {
		logger.Warn("Journal tail: %v", err)
	}
	if n > 0 {
		logger.Info("Journal tail: wrote %d event(s) logged after the journal daemon stopped", n)
	}
}

// restorePins applies the pins kept in store, and looks again once the boot
// is over: the store is on /var, and where that is a file system of its own
// the boot has not mounted it yet. What is found first is then what lies
// under the mount point. Not in rescue mode, which boots nothing.
func restorePins(store *persist.PinStore, set *service.ServiceSet, suffixTarget func(string) (string, bool),
	rescue bool, logger *logging.Logger) {
	if !store.Enabled() {
		return
	}
	var mu sync.Mutex
	applied := map[string]string{}
	said := map[string]bool{}
	look := func() {
		mu.Lock()
		defer mu.Unlock()
		intents, bad := store.Load()
		for _, err := range bad {
			if msg := err.Error(); !said[msg] {
				said[msg] = true
				logger.Warn("Persist: %s", msg)
			}
		}
		replayPins(intents, applied, set, suffixTarget, store, logger)
		maps.Copy(applied, intents)
	}
	look()
	if rescue {
		return
	}
	set.WhenBooted(look)
	// WhenBooted does not wait for good, and a /var that needs a
	// passphrase, or a long check, can come after it.
	set.AfterBoot(look)
}

// pinKeeper is the part of the pin store replayPins rewrites.
type pinKeeper interface {
	Set(name, intent string) error
	Clear(name string) error
}

// replayPins applies the pins recorded for loaded services. A pin
// recorded under NAME.service, from when that was a service of its own,
// is the service NAME's (suffixTarget says so): it is applied to it and
// moved to its name, where unpin looks; under the old name it was
// skipped as unknown, or came back at every boot after an unpin. One in
// applied with the same intent is left alone.
func replayPins(intents, applied map[string]string, set *service.ServiceSet, suffixTarget func(string) (string, bool),
	store pinKeeper, logger *logging.Logger) {
	for name, intent := range intents {
		svc := set.FindService(name, false)
		if target, ok := suffixTarget(name); ok {
			if svc == nil {
				svc = set.FindService(target, false)
			}
			if svc != nil && svc.Name() == target {
				if _, both := intents[target]; !both {
					if err := store.Set(target, intent); err != nil {
						logger.Warn("Persist: %v", err)
					}
				} else {
					intent = "" // the pin under the service's own name decides
				}
				if err := store.Clear(name); err != nil {
					logger.Warn("Persist: %v", err)
				}
			}
		}
		if intent != "" && applied[name] == intent {
			continue
		}
		if svc == nil {
			logger.Info("Persist: skipping unknown service %s", name)
			continue
		}
		if old := applied[name]; old != "" && intent != "" {
			// The other pin, from under the mount point.
			set.WithGraphLock(func() {
				if rec := svc.Record(); intent == persist.IntentPinnedStarted && !rec.IsStopPinned() ||
					intent == persist.IntentPinnedStopped && !rec.IsStartPinned() {
					old = "" // the operator has changed it already
				}
			})
			if old != "" {
				set.UnpinService(svc)
			}
		}
		switch intent {
		case persist.IntentPinnedStarted:
			// Not once a shutdown has begun: it has unpinned and stopped
			// everything, and would wait for this one.
			if set.StartServiceUnlessShuttingDown(svc, true) {
				logger.Info("Persist: replayed pinned-started on %s", svc.Name())
			}
		case persist.IntentPinnedStopped:
			set.PinStopService(svc)
			logger.Info("Persist: replayed pinned-stopped on %s", svc.Name())
		}
	}
}
