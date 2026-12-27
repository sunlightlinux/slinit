// slinitctl is the control CLI for the slinit service manager.
// It communicates with a running slinit instance via a Unix domain socket.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/sunlightlinux/slinit/internal/statefile"
	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/dinitwire"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/platform"
	"github.com/sunlightlinux/slinit/pkg/posixglob"
	"github.com/sunlightlinux/slinit/pkg/rusage"
	"github.com/sunlightlinux/slinit/pkg/service"
	"github.com/sunlightlinux/slinit/pkg/shutdown"
)

const (
	defaultSystemSocket = "/run/slinit.socket"
	defaultUserSocket   = ".slinitctl"
)

// version is injected at build time via:
//
//	go build -ldflags "-X main.version=v1.10.10" ./cmd/slinitctl
//
// Local builds without ldflags report "dev".
var version = "dev"

// quiet suppresses informational output (set by --quiet/-q).
var quiet bool

// peerCPVersion captures the server's declared protocol version after
// versionHandshake. Individual command paths (e.g. cmdEnable) consult
// it to pick a newer wire variant when both sides support it — for
// v7 that means CmdEnableServiceV7, which returns the target's status
// on the same round-trip and avoids a follow-up SERVICESTATUS query.
var peerCPVersion uint16

// waitTimeout is the reply timeout in seconds set by -w / --wait. 0
// disables the CLI-side cap (server-side timeouts still apply). This
// is a package-level so command functions don't have to plumb it
// through their signatures — matching the existing pattern for quiet.
var waitTimeout time.Duration

// stdout is where a command's result goes: main fails when it was lost.
// Not through it: what info says, for the action was done, and the words
// of the is-* queries, whose exit status is the answer.
var stdout util.Stdout

func main() {
	runCommand()
	stdout.Exit("slinitctl", 0)
}

// runCommand reads the command line and runs it; it returns when that
// worked.
func runCommand() {
	args := os.Args[1:]

	// Parse global flags
	var (
		socketPath  string
		systemMode  bool
		userMode    bool
		noWait      bool
		pinFlag     bool
		forceFlag   bool
		ignoreUnst  bool
		offlineMode bool
		servicesDir string
		fromSvc     string
		dinitCompat bool
		useCFD      bool
		quietMode   bool
		waitSecs    int // sv -w SEC: per-invocation reply timeout, 0 = no CLI-side cap
		// early are the command's own options given before it, as
		// systemctl takes them.
		early []string
	)
	for len(args) > 0 {
		switch {
		case args[0] == "--socket-path" || args[0] == "-p":
			if len(args) < 2 {
				usageFatal("--socket-path requires an argument")
			}
			socketPath = args[1]
			args = args[2:]
		case strings.HasPrefix(args[0], "--socket-path="):
			socketPath = strings.TrimPrefix(args[0], "--socket-path=")
			args = args[1:]
		case args[0] == "--system" || args[0] == "-s":
			systemMode = true
			args = args[1:]
		case args[0] == "--user" || args[0] == "-u":
			userMode = true
			args = args[1:]
		case args[0] == "--no-wait" || args[0] == "--no-block":
			noWait = true
			args = args[1:]
		case args[0] == "-w" || args[0] == "--wait":
			if len(args) < 2 {
				usageFatal("-w requires an argument (seconds)")
			}
			n, err := strconv.Atoi(args[1])
			if err != nil || n < 0 {
				usageFatal("-w: must be a non-negative integer (got %q)", args[1])
			}
			waitSecs = n
			args = args[2:]
		case strings.HasPrefix(args[0], "-w=") || strings.HasPrefix(args[0], "--wait="):
			val := strings.TrimPrefix(strings.TrimPrefix(args[0], "--wait="), "-w=")
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				usageFatal("-w: must be a non-negative integer (got %q)", val)
			}
			waitSecs = n
			args = args[1:]
		case args[0] == "--pin":
			pinFlag = true
			args = args[1:]
		case args[0] == "--force" || args[0] == "-f":
			forceFlag = true
			args = args[1:]
		case args[0] == "--ignore-unstarted":
			ignoreUnst = true
			args = args[1:]
		case args[0] == "--offline" || args[0] == "-o":
			offlineMode = true
			args = args[1:]
		case args[0] == "--services-dir" || args[0] == "-d":
			if len(args) < 2 {
				usageFatal("--services-dir requires an argument")
			}
			servicesDir = args[1]
			args = args[2:]
		case strings.HasPrefix(args[0], "--services-dir="):
			servicesDir = strings.TrimPrefix(args[0], "--services-dir=")
			args = args[1:]
		case args[0] == "--from":
			if len(args) < 2 {
				usageFatal("--from requires an argument")
			}
			fromSvc = args[1]
			args = args[2:]
		case strings.HasPrefix(args[0], "--from="):
			fromSvc = strings.TrimPrefix(args[0], "--from=")
			args = args[1:]
		case args[0] == "--use-passed-cfd":
			useCFD = true
			args = args[1:]
		case args[0] == "--dinit-compat":
			// Force slinitctl disable to speak the dinit-compatible
			// wire (REM_DEP_V7 + client-side symlink cleanup) instead
			// of the slinit-native atomic path (CmdDisableServiceV7).
			// Useful when slinitctl talks to a real dinit daemon that
			// doesn't know CmdDisableServiceV7.
			dinitCompat = true
			args = args[1:]
		case args[0] == "--quiet" || args[0] == "-q":
			quietMode = true
			args = args[1:]
		case args[0] == "--help" || args[0] == "-h":
			printUsage(&stdout)
			stdout.Exit("slinitctl", 0)
		case args[0] == "--version":
			fmt.Fprintf(&stdout, "slinitctl version %s\n", version)
			stdout.Exit("slinitctl", 0)
		case isGlobalNoOp(args[0]):
			args = args[1:]
		case leadingVerbOption(args) > 0:
			n := leadingVerbOption(args)
			early, args = append(early, args[:n]...), args[n:]
		default:
			goto doneFlags
		}
	}
doneFlags:

	// `systemctl --failed` and `systemctl -t service` list.
	if len(args) == 0 && slices.ContainsFunc(early, asksForList) {
		args = []string{"list"}
	}
	if len(args) == 0 {
		printUsage(os.Stderr)
		os.Exit(exitUsage)
	}

	command, cmdArgs := systemctlAlias(args[0], append(early, args[1:]...))
	if _, ok := commands[command]; !ok {
		usageFatal("Unknown command: %s", command)
	}
	// An argument that looks like an option and is not one of the
	// command's was taken as a service name, or ignored; --help after
	// the verb is the verb's help.
	va, optErr := checkOptions(command, args[0], cmdArgs)
	if va.help {
		printCommandHelp(&stdout, command)
		stdout.Exit("slinitctl", 0)
	}
	if optErr != nil {
		usageFatal("%v", optErr)
	}
	if t := tailConflict(command, va.tail); t != "" {
		usageFatal("%s: %s after -- would still be read as %s's option, not as a name", args[0], t, args[0])
	}
	// --system after the command, by systemctl habit: nothing to do when
	// the instance spoken to is the system one, or may be (a socket
	// named by -p or the environment); misleading when it is a user's.
	if va.system && (userMode || !systemMode && os.Getuid() != 0 && socketPath == "" &&
		os.Getenv("DINIT_SOCKET_PATH") == "" && os.Getenv("SLINIT_SOCKET_PATH") == "") {
		usageFatal("%s: --system after the command chooses nothing, and this slinitctl speaks to the user instance; put --system before the command", args[0])
	}
	cmdArgs = va.args
	quietMode = quietMode || va.quiet
	if msg := arityErrorN(command, cmdArgs, len(va.tail)); msg != "" {
		usageFatal("%s", msg)
	}
	signalMainOnly := false
	if command == "signal" {
		var err error
		if signalMainOnly, cmdArgs, err = killWhom(cmdArgs); err != nil {
			usageFatal("%s: %v", args[0], err)
		}
	}
	// systemctl's query verbs are mostly spelled with their flags after
	// the verb: `is-active --quiet sshd`. Taken as the service name, the
	// flag made the script conclude sshd was down. The lifecycle verbs
	// take them too, as systemctl's start and stop do (--no-block is
	// --no-wait).
	if scriptVerbs[command] || lifecycleVerbs[command] {
		var q, nb bool
		cmdArgs, q, nb = stripScriptFlags(cmdArgs)
		quietMode = quietMode || q
		noWait = noWait || nb
		if scriptVerbs[command] {
			// --no-block is systemctl's "do not wait", which silences
			// nothing there; only --quiet does.
			quiet = quietMode
		}
	}
	if lifecycleVerbs[command] {
		var nw, pin, force, ign bool
		cmdArgs, nw, pin, force, ign = stripLifecycleFlags(cmdArgs)
		noWait = noWait || nw
		pinFlag = pinFlag || pin
		forceFlag = forceFlag || force
		ignoreUnst = ignoreUnst || ign
	}
	// The operands after "--", which no flag stripping saw.
	cmdArgs = append(cmdArgs, va.tail...)

	// Commands that don't need a daemon connection
	if command == "platform" {
		cmdPlatform()
		return
	}
	if command == "help" {
		// systemctl help: here the command list, or a command's help.
		if len(cmdArgs) == 0 {
			printUsage(&stdout)
			return
		}
		verb, _ := systemctlAlias(cmdArgs[0], nil)
		if _, ok := commands[verb]; !ok {
			usageFatal("help: %s is not a command (systemctl help NAME shows a unit's documentation; slinitctl cat NAME shows a service's files)", cmdArgs[0])
		}
		printCommandHelp(&stdout, verb)
		return
	}
	if command == "completion" {
		shell := "bash"
		if len(cmdArgs) > 0 {
			shell = cmdArgs[0]
		}
		cmdCompletion(shell)
		return
	}
	if command == "analyze" && isOfflineAnalyze(cmdArgs) {
		if err := runOfflineAnalyze(&stdout, cmdArgs, time.Now()); err != nil {
			var ue usageError
			if errors.As(err, &ue) {
				usageFatal("%v", err)
			}
			fatal("Error: %v", err)
		}
		return
	}
	if command == "is-newer-than" || command == "is-older-than" {
		if len(cmdArgs) != 2 {
			usageFatal("Usage: slinitctl %s <file-a> <file-b>", command)
		}
		cmdFileCompare(command, cmdArgs[0], cmdArgs[1])
		return
	}

	if command == "wait-bus-name" {
		// The bus of the same choice as the manager's, as busctl's.
		userBus := userMode || (!systemMode && os.Getuid() != 0)
		if err := cmdWaitBusName(cmdArgs[0], userBus, time.Duration(waitSecs)*time.Second); err != nil {
			var ue usageError
			if errors.As(err, &ue) {
				usageFatal("%v", err)
			}
			fatal("Error: %v", err)
		}
		return
	}

	// is-enabled reads the waits-for.d link on disk, which is what
	// "enabled" means; it needs no daemon, so it never contacts one.
	// reboot --boot-loader-entry=help lists entries from login1 alone.
	switch command {
	case "reboot", "shutdown":
		if done, err := listBootLoaderEntriesIfAsked(cmdArgs); done {
			if err != nil {
				fatal("Error: %v", err)
			}
			return
		}
	}

	maskSearchDirs = daemonSearchDirs(servicesDir, systemMode || (!userMode && os.Getuid() == 0))
	catUserScope = !(systemMode || (!userMode && os.Getuid() == 0))
	if catUserScope {
		// A user instance's overlays are the user's (UserOverlayDir).
		overlayDir = config.UserOverlayDir()
	}
	isEnabledUnitDirs = func() []string { return config.CurrentManagerScope(catUserScope).ExistingUnitDirs() }

	if servicesDir != "" {
		// One directory of the search path: the rest is the daemon's
		// to tell, where one answers; offline it is not asked.
		searchPathWhole = false
		switch command {
		case "mask", "unmask", "is-enabled", "list-unit-files", "preset", "preset-all":
			// These read the directories and need no daemon.
			if !offlineMode {
				askSearchPath(servicesDir, resolveSocketPath(socketPath, systemMode, userMode))
			}
		}
	}

	if command == "list" || command == "ls" {
		// A -t naming no unit type is a usage error before any daemon
		// is asked, as other usage errors are.
		lf, err := parseListFilter(cmdArgs)
		if err != nil {
			usageFatal("%v", err)
		}
		if lf.helpTypes || lf.helpStates {
			printListHelp(&stdout, lf, listStateWords)
			stdout.Exit("slinitctl", 0)
		}
		// --tree draws list's own lines for every service below a root:
		// the forms that print something else, or leave services out,
		// do not go with it.
		if slices.Contains(cmdArgs, "--tree") {
			mode, _, _ := parseJSONFlag(cmdArgs)
			if mode != "" || lf.failed || len(lf.states) > 0 || lf.noneOfType {
				usageFatal("list --tree takes patterns only, not --json, --failed, --state or -t")
			}
		}
	}
	if command == "list-unit-files" {
		lf, err := parseListFilter(cmdArgs)
		if err != nil {
			usageFatal("%v", err)
		}
		if lf.helpTypes || lf.helpStates {
			printListHelp(&stdout, lf, unitFileStateWords)
			stdout.Exit("slinitctl", 0)
		}
		rc := cmdListUnitFiles(&stdout, maskSearchDirs, lf)
		stdout.Exit("slinitctl", rc)
	}

	// analyze security reads the descriptions on disk, as is-enabled
	// does; analyze verify is slinit-check's, whose checks live in its
	// main and are not callable from here.
	if command == "analyze" && len(cmdArgs) > 0 {
		switch cmdArgs[0] {
		case "security":
			stdout.Exit("slinitctl", cmdAnalyzeSecurity(&stdout, os.Stderr, cmdArgs[1:], newAnalyzeLoader(maskSearchDirs, catUserScope)))
		case "restart-delays":
			stdout.Exit("slinitctl", cmdAnalyzeRestartDelays(&stdout, os.Stderr, cmdArgs[1:], newAnalyzeLoader(maskSearchDirs, catUserScope)))
		case "verify":
			usageFatal("analyze verify: run slinit-check NAME... (-d DIR to search another directory), the offline checker")
		}
	}

	if command == "mask" || command == "unmask" {
		// mask --now, systemctl's: mask, then stop what is running.
		now := slices.Contains(cmdArgs, "--now")
		if now && command == "unmask" {
			fatal("unmask --now is not supported: start the service with slinitctl start")
		}
		if now && offlineMode {
			usageFatal("mask --now needs the daemon: offline, mask only makes the link")
		}
		cmdArgs = slices.DeleteFunc(cmdArgs, func(a string) bool { return a == "--now" })
		if len(cmdArgs) == 0 {
			usageFatal("Usage: slinitctl %s <service>...", command)
		}
		dir := offlineServicesDir(servicesDir, systemMode || (!userMode && os.Getuid() == 0))
		rc := 0
		var masked []string
		for _, name := range cmdArgs {
			var err error
			if command == "mask" {
				err = cmdMask(dir, name)
			} else {
				err = cmdUnmask(dir, name)
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "slinitctl: %v\n", err)
				rc = 1
			} else {
				masked = append(masked, name)
			}
		}
		if now && len(masked) > 0 {
			// Masked first: nothing can start them again in between.
			sock := resolveSocketPath(socketPath, systemMode, userMode)
			err := stopMasked(sock, servicesDir, masked, noWait)
			switch {
			case errors.Is(err, errForeignDir):
				info("Nothing stopped: the daemon at %s does not load from %s.\n", sock, servicesDir)
			case err != nil && !namedSocket(socketPath) && noDaemonAt(err):
				// As systemctl mask --now where no systemd runs.
				info("Nothing stopped: no daemon is running at %s.\n", sock)
			case err != nil:
				fmt.Fprintf(os.Stderr, "slinitctl: masked, but not stopped: %v\n", err)
				rc = 1
			}
		}
		os.Exit(rc)
	}

	if command == "preset" || command == "preset-all" {
		mode, names, err := parsePresetArgs(cmdArgs)
		if err != nil {
			usageFatal("%s: %v", command, err)
		}
		if all := command == "preset-all"; all != (len(names) == 0) {
			usageFatal("%s", commands[command].usage)
		}
		scope := config.CurrentManagerScope(catUserScope)
		p := &presetter{scope: scope, svcDirs: maskSearchDirs, unitDirs: scope.ExistingUnitDirs(), from: fromSvc, mode: mode}
		os.Exit(p.run(names, command == "preset-all", scope.PresetDirs()))
	}

	if command == "is-enabled" {
		// The directories the daemon loads from, in its order (as
		// list-unit-files and the mask lookup read them).
		dirs := maskSearchDirs
		// Every name, as systemctl: exit 0 when any is enabled, else 1
		// when any exists, else 4.
		rc := 4
		for _, name := range cmdArgs {
			name = withDefaultInstance(name)
			if r := cmdIsEnabled(dirs, fromSvc, name); r < rc {
				rc = r
			}
		}
		os.Exit(rc)
	}

	// Offline mode: enable/disable without connecting to daemon
	if offlineMode {
		svcDir := offlineServicesDir(servicesDir, systemMode)
		switch command {
		case "enable", "disable":
			// Only the link: there is no daemon to start or stop the
			// service. Every name (since 4.15.0).
			if slices.Contains(cmdArgs, "--now") {
				usageFatal("%s --now needs the daemon: offline, %s only changes the waits-for.d link", command, command)
			}
			names := trailingNames(cmdArgs)
			var err error
			if command == "enable" {
				// As systemctl: every name is checked before any link
				// is made, so a typo enables nothing.
				for i := range names {
					names[i] = offlineName(svcDir, names[i])
				}
				if err = checkEachServiceArg(names, func(name string) error {
					_, _, err := offlineEnableCheck(svcDir, fromSvc, name)
					return err
				}); err == nil {
					err = eachServiceArg(names, func(name string) error {
						return offlineEnable(svcDir, fromSvc, name)
					})
				}
			} else {
				for i := range names {
					names[i] = offlineName(svcDir, names[i])
				}
				err = eachServiceArg(names, func(name string) error {
					return offlineDisable(svcDir, fromSvc, name)
				})
			}
			if err != nil {
				fatal("Error: %v", err)
			}
		default:
			usageFatal("Offline mode only supports enable/disable commands")
		}
		return
	}

	// A user's reboot, poweroff, halt or kexec is the machine's, and goes
	// to the login manager (shutdownlogind.go); without one, on as before.
	// A -c first cancels the shutdown the login manager scheduled for
	// them, and --status shows it; the user's own slinit is asked after
	// it, if it runs.
	noneAtLogind := false
	if full, ok := machineShutdownArgs(command, cmdArgs, systemMode || userMode || socketPath != "" || useCFD); ok {
		if cancelsShutdown(full) {
			done, none, err := cancelViaLogind()
			if err != nil {
				fatal("Error: %v", err)
			} else if done {
				return
			}
			noneAtLogind = none
		} else if asksShutdownStatus(full) {
			shown, none := statusViaLogind(&stdout, time.Now())
			if shown {
				return
			}
			noneAtLogind = none
		} else if handled, err := shutdownViaLogind(full); err != nil {
			fatal("Error: %v", err)
		} else if handled {
			return
		}
	}

	sockPath := resolveSocketPath(socketPath, systemMode, userMode)

	var conn net.Conn
	var err error
	if useCFD {
		conn, err = connectPassedFD()
	} else if ro, explicit := readOnlyBootSocket(command, cmdArgs, socketPath, systemMode, userMode); ro != "" {
		// A user asking how the boot went means the system's boot, as
		// systemd-analyze time does; --user asks for its own instance.
		// The system's 0600 socket is closed to them, so it is asked
		// over its read-only one. A manager without one (older than
		// this slinitctl) leaves the old answer: the user's instance.
		conn, err = connectSocket(ro)
		if err == nil || explicit {
			sockPath = ro
		} else {
			conn, err = connectSocket(sockPath)
		}
	} else {
		conn, err = connectSocket(sockPath)
	}
	if err != nil {
		if useCFD {
			fatal("Failed to connect via passed fd: %v", err)
		}
		if noneAtLogind {
			// The login manager has none, and the user runs no slinit
			// of their own that could have one.
			info("No shutdown is scheduled.\n")
			return
		}
		fatal("Failed to connect to slinit at %s: %v", sockPath, err)
	}
	defer conn.Close()

	// Protocol version handshake. A dinit daemon comes back wrapped in an
	// adapter that speaks dinit's wire format underneath.
	conn, err = versionHandshake(conn)
	if err != nil {
		fatal("%v", err)
	}

	if servicesDir != "" {
		learnSearchPath(servicesDir, conn) // for the names in its messages
	}

	// Set package-level quiet flag. For the systemctl-compatible
	// script verbs --no-block (noWait) silences nothing, as there.
	quiet = quietMode || noWait && !scriptVerbs[command]
	waitTimeout = time.Duration(waitSecs) * time.Second

	switch command {
	case "list", "ls":
		var mode string
		if mode, cmdArgs, err = parseJSONFlag(cmdArgs); err != nil {
			break
		}
		// PATTERN..., -t and --state, as systemctl list-units (since
		// 4.15.0); --failed is --state=failed, in its own format when
		// no --state is given.
		var lf listFilter
		if lf, err = parseListFilter(cmdArgs); err != nil {
			break
		}
		if lf.failed && len(lf.states) > 0 {
			lf.states = append(lf.states, "failed")
		}
		switch {
		case slices.Contains(cmdArgs, "--tree"):
			err = cmdListTree(&stdout, conn, lf.patterns)
		case mode != "":
			err = cmdListJSON(&stdout, conn, mode, lf.failed && len(lf.states) == 0, lf)
		case lf.failed && len(lf.states) == 0:
			err = cmdListFailed(conn, lf)
		case lf.active():
			err = cmdListFiltered(conn, lf)
		default:
			err = cmdList(conn)
		}
	case "is-system-running":
		err = cmdIsSystemRunning(conn, cmdArgs)
	case "list-sockets":
		err = cmdListSockets(conn, cmdArgs)
	case "list-paths":
		err = cmdListPaths(conn, cmdArgs)
	case "whoami":
		err = cmdWhoami(conn, cmdArgs)
	case "list-timers":
		err = cmdListTimers(conn, cmdArgs, time.Now(), userMode || (!systemMode && os.Getuid() != 0))
	case "run":
		err = cmdRun(conn, cmdArgs)
	case "start":
		// Every name given, as systemctl does; extra names used to be
		// ignored without a word.
		err = eachServiceArg(cmdArgs, func(name string) error {
			return cmdStart(conn, name, pinFlag, noWait)
		})
	case "wake":
		// Every name given, as systemctl does; extra names used to be
		// ignored without a word.
		err = eachServiceArg(cmdArgs, func(name string) error {
			return cmdWake(conn, name)
		})
	case "stop":
		// Every name given, as systemctl does; extra names used to be
		// ignored without a word.
		err = eachServiceArg(cmdArgs, func(name string) error {
			return cmdStop(conn, name, pinFlag, forceFlag, ignoreUnst, noWait)
		})
	case "release":
		// Every name given, as systemctl does; extra names used to be
		// ignored without a word.
		err = eachServiceArg(cmdArgs, func(name string) error {
			return cmdRelease(conn, name)
		})
	case "restart":
		// Every name given, as systemctl does; extra names used to be
		// ignored without a word.
		err = eachServiceArg(cmdArgs, func(name string) error {
			return cmdRestart(conn, name, pinFlag, forceFlag, ignoreUnst, noWait)
		})
	case "status":
		// -l/--long/--full appends a Details: block from CmdServiceShow
		// so the operator can pull the full config without a second
		// invocation — same shape as `status5 -l`.
		// With no service, the system's overview, as systemctl status;
		// with several, each in turn, a blank line apart.
		statusLines, statusArgs, lerr := parseLinesFlag(cmdArgs)
		if err = lerr; err != nil {
			break
		}
		statusLong, statusArgs := extractLongFlag(statusArgs)
		var mode string
		if mode, statusArgs, err = parseJSONFlag(statusArgs); err != nil {
			break
		}
		if mode != "" {
			err = cmdStatusJSON(&stdout, conn, statusArgs, mode, statusLong,
				sockPath == control.ReadOnlySocketPath(defaultSystemSocket))
			break
		}
		if len(statusArgs) == 0 {
			err = cmdStatusOverview(conn, &stdout)
			break
		}
		for i, name := range statusArgs {
			if i > 0 {
				fmt.Fprintln(&stdout)
			}
			st := cmdStatusN
			if sockPath == control.ReadOnlySocketPath(defaultSystemSocket) {
				st = func(conn net.Conn, name string, _ bool, _ int) error { return cmdStatusReadOnly(conn, name, &stdout) }
			}
			if e := st(conn, name, statusLong, statusLines); e != nil {
				if err != nil { // the last one is said below
					fmt.Fprintf(os.Stderr, "slinitctl: Error: %v\n", err)
				}
				err = e
			}
		}
	case "show":
		// show already dumps every field, so -l is a no-op — warn to
		// stderr rather than swallow silently so a scripter using it
		// out of systemctl muscle memory notices and drops the flag.
		showLong, showArgs := extractLongFlag(cmdArgs)
		if showLong {
			fmt.Fprintln(os.Stderr, "slinitctl: warning: `show` already renders every field; -l/--long is a no-op here")
		}
		filter, showArgs := parseShowArgs(showArgs)
		// Every name, a blank line between them, as systemctl show
		// (since 4.15.0; only the first used to be shown).
		err = showEach(&stdout, conn, trailingNames(showArgs), filter)
	case "clean":
		err = cmdClean(conn, cmdArgs, &stdout)
	case "rusage":
		// launchd takes self|children only; a service name is slinit's
		// addition. A service actually named "self" or "children" is
		// unreachable here — launchd never had the clash because it
		// never took a name, and the two keywords are worth more than
		// the two names.
		err = cmdRusage(conn, cmdArgs[0])
	case "is-started":
		err = requireServiceArg(cmdArgs, func(name string) error {
			return cmdIsStarted(conn, name, false)
		})
	case "is-active":
		if len(cmdArgs) < 1 {
			usageFatal("Service name required")
		}
		os.Exit(cmdIsActive(conn, cmdArgs, quiet))
	case "try-restart", "condrestart":
		err = eachServiceArg(cmdArgs, func(name string) error {
			return cmdTryRestart(conn, name, pinFlag, forceFlag, noWait)
		})
	case "reload-or-restart", "try-reload-or-restart":
		err = eachServiceArg(cmdArgs, func(name string) error {
			return cmdReloadOrRestart(conn, name, command == "try-reload-or-restart", pinFlag, forceFlag, noWait)
		})
	case "set-environment":
		if err = checkAssignments(cmdArgs); err == nil {
			err = eachServiceArg(cmdArgs, func(kv string) error { return cmdSetEnvGlobal(conn, kv) })
		}
	case "import-environment":
		err = cmdImportEnvironment(conn, cmdArgs, os.Environ(), os.Stderr)
	case "unset-environment":
		for _, k := range cmdArgs {
			if err = cmdUnsetEnvGlobal(conn, k); err != nil {
				break
			}
		}
	case "is-failed":
		if len(cmdArgs) < 1 {
			usageFatal("Service name required")
		}
		any := false
		for _, name := range cmdArgs {
			failed, ferr := cmdIsFailedOne(conn, name)
			if ferr != nil && err == nil {
				err = ferr
			}
			any = any || failed
		}
		if err == nil && !any {
			os.Exit(1)
		}
	case "reset-failed":
		err = cmdResetFailedDispatch(conn, cmdArgs)
	case "shutdown":
		err = cmdShutdownDispatch(conn, cmdArgs)
	case "halt", "poweroff", "reboot", "kexec", "softreboot", "soft-reboot":
		// Top-level shortcuts: `slinitctl reboot` is muscle memory from
		// other init systems, and slinitctl.8 has promised them for a
		// while without anything implementing them — the dispatcher
		// answered "Unknown command". They are the shutdown command
		// with the kind already filled in, so every form works the same
		// way: `slinitctl reboot now`, `slinitctl halt --fast`.
		err = cmdShutdownDispatch(conn, append([]string{command}, cmdArgs...))
	case "switch-root", "switch_root":
		err = cmdSwitchRoot(conn, cmdArgs)
	case "suspend":
		err = cmdSuspend(conn, cmdArgs)
	case "edit":
		err = cmdEdit(conn, cmdArgs)
	case "revert":
		err = cmdRevert(conn, cmdArgs)
	case "cat":
		err = cmdCat(conn, cmdArgs, &stdout)
	case "trigger":
		// Every name (since 4.15.0; extra names used to be ignored).
		err = eachServiceArg(trailingNames(cmdArgs), func(name string) error {
			return cmdTrigger(conn, name)
		})
	case "untrigger":
		err = eachServiceArg(trailingNames(cmdArgs), func(name string) error {
			return cmdUntrigger(conn, name)
		})
	case "signal":
		if len(cmdArgs) >= 1 && (cmdArgs[0] == "--list" || cmdArgs[0] == "-l") {
			printSignalList()
			return
		}
		if len(cmdArgs) < 2 {
			usageFatal("Usage: slinitctl signal [-l|--list] <signal> <service>...")
		}
		if strings.HasPrefix(cmdArgs[1], "-") {
			usageFatal("Usage: slinitctl signal [-l|--list] [--kill-whom=main|all] <signal> <service>...")
		}
		// Every service named (since 4.15.0; extra names used to be
		// ignored). Options after the first service were ignored with
		// them, and still are: `signal CONT web -l` signals web.
		err = eachServiceArg(trailingNames(cmdArgs[1:]), func(name string) error {
			return cmdSignal(conn, name, cmdArgs[0], signalMainOnly)
		})
	case "pause":
		err = eachServiceArg(trailingNames(cmdArgs), func(name string) error {
			return cmdPause(conn, name)
		})
	case "continue", "cont":
		err = eachServiceArg(trailingNames(cmdArgs), func(name string) error {
			return cmdContinue(conn, name)
		})
	case "freeze":
		err = eachServiceArg(trailingNames(cmdArgs), func(name string) error {
			return cmdFreeze(conn, name, true)
		})
	case "thaw":
		err = eachServiceArg(trailingNames(cmdArgs), func(name string) error {
			return cmdFreeze(conn, name, false)
		})
	case "once":
		err = eachServiceArg(trailingNames(cmdArgs), func(name string) error {
			return cmdOnce(conn, name)
		})
	case "boot-time", "analyze":
		err = cmdAnalyze(conn, cmdArgs)
	case "reload":
		// Every name (since 4.15.0; extra names used to be ignored).
		err = eachServiceArg(trailingNames(cmdArgs), func(name string) error {
			return cmdReload(conn, name)
		})
	case "reload-all":
		err = cmdReloadAll(conn)
	case "log-level":
		err = cmdLogLevel(conn, cmdArgs)
	case "start-all":
		err = cmdStartAll(conn)
	case "activate-profile":
		if len(cmdArgs) < 1 {
			// Empty means "deactivate filtering" — allow no arg to be
			// treated as such by requiring an explicit "-" sentinel.
			err = fmt.Errorf("usage: activate-profile <name> (or '-' to deactivate)")
		} else {
			target := cmdArgs[0]
			if target == "-" {
				target = ""
			}
			err = cmdActivateProfile(conn, target)
		}
	case "active-profile":
		err = cmdActiveProfile(conn)
	case "list-profiles":
		err = cmdListProfiles(conn)
	case "reload-signal":
		err = eachServiceArg(trailingNames(cmdArgs), func(name string) error {
			return cmdReloadSignal(conn, name, noWait)
		})
	case "unload":
		// Every name (since 4.15.0; extra names used to be ignored).
		err = eachServiceArg(trailingNames(cmdArgs), func(name string) error {
			return cmdUnload(conn, name)
		})
	case "catlog":
		clearFlag := false
		svcName := ""
		for _, arg := range cmdArgs {
			if arg == "--clear" {
				clearFlag = true
			} else {
				svcName = arg
			}
		}
		if svcName == "" {
			usageFatal("Usage: slinitctl catlog [--clear] <service>")
		}
		err = cmdCatLog(conn, svcName, clearFlag)
	case "setenv":
		if len(cmdArgs) < 2 {
			usageFatal("Usage: slinitctl setenv <service> KEY=VALUE...")
		}
		if err = checkAssignments(cmdArgs[1:]); err == nil {
			err = eachServiceArg(cmdArgs[1:], func(kv string) error { return cmdSetEnv(conn, cmdArgs[0], kv) })
		}
	case "unsetenv":
		if len(cmdArgs) < 2 {
			usageFatal("Usage: slinitctl unsetenv <service> KEY...")
		}
		err = eachServiceArg(cmdArgs[1:], func(key string) error { return cmdUnsetEnv(conn, cmdArgs[0], key) })
	case "getallenv":
		err = requireServiceArg(cmdArgs, func(name string) error {
			return cmdGetAllEnv(conn, name)
		})
	case "reset-env":
		err = eachServiceArg(trailingNames(cmdArgs), func(name string) error {
			return cmdResetEnv(conn, name)
		})
	case "setenv-global":
		if len(cmdArgs) < 1 {
			usageFatal("Usage: slinitctl setenv-global KEY=VALUE...")
		}
		if err = checkAssignments(cmdArgs); err == nil {
			err = eachServiceArg(cmdArgs, func(kv string) error { return cmdSetEnvGlobal(conn, kv) })
		}
	case "unsetenv-global":
		if len(cmdArgs) < 1 {
			usageFatal("Usage: slinitctl unsetenv-global KEY...")
		}
		err = eachServiceArg(cmdArgs, func(key string) error { return cmdUnsetEnvGlobal(conn, key) })
	case "getallenv-global":
		err = cmdGetAllEnvGlobal(conn)
	case "add-dep":
		if len(cmdArgs) < 3 {
			usageFatal("Usage: slinitctl add-dep <from> <dep-type> <to>  (or <dep-type> <from> <to>)")
		}
		depFrom, depKind, depTo := orderDepArgs(cmdArgs[0], cmdArgs[1], cmdArgs[2])
		err = cmdAddDep(conn, depFrom, depKind, depTo)
	case "rm-dep":
		if len(cmdArgs) < 3 {
			usageFatal("Usage: slinitctl rm-dep <from> <dep-type> <to>  (or <dep-type> <from> <to>)")
		}
		depFrom, depKind, depTo := orderDepArgs(cmdArgs[0], cmdArgs[1], cmdArgs[2])
		err = cmdRmDep(conn, depFrom, depKind, depTo)
	case "unpin":
		err = eachServiceArg(trailingNames(cmdArgs), func(name string) error {
			return cmdUnpin(conn, name)
		})
	case "enable", "disable":
		// Every name (since 4.15.0; extra names used to be ignored).
		// --now, systemctl's: also start (stop) a service the enable
		// (disable) left otherwise.
		if servicesDir != "" {
			// Both change links and services of the daemon, which for
			// another tree's -d are not the ones meant.
			if err = daemonLoadsFrom(conn, servicesDir); errors.Is(err, errForeignDir) {
				err = fmt.Errorf("the daemon at %s does not load from %s: nothing %sd (--offline changes only the links, in that directory)",
					sockPath, servicesDir, command)
			}
			if err != nil {
				break
			}
		}
		now := slices.Contains(cmdArgs, "--now")
		enableNowFollows = now
		cmdArgs = slices.DeleteFunc(cmdArgs, func(a string) bool { return a == "--now" })
		names := slices.Clone(trailingNames(cmdArgs))
		for i := range names {
			names[i] = withDefaultInstance(names[i])
		}
		err = enableDisableEach(conn, command == "enable", names, now, enableOpts{from: fromSvc, dinitCompat: dinitCompat, noWait: noWait})
	case "query-name":
		err = requireServiceArg(cmdArgs, func(name string) error {
			return cmdQueryServiceName(conn, name)
		})
	case "service-dirs":
		err = cmdQueryServiceDscDir(conn)
	case "query-load-mech", "load-mech":
		err = cmdQueryLoadMech(conn)
	case "list-dependencies":
		err = cmdListDependencies(&stdout, conn, cmdArgs)
	case "set-property":
		err = cmdSetProperty(os.Stderr, conn, cmdArgs)
	case "dependents":
		if len(cmdArgs) < 1 {
			usageFatal("Usage: slinitctl dependents <service>")
		}
		err = cmdDependents(conn, cmdArgs[0])
	case "list5":
		err = cmdListServices5(conn)
	case "status5":
		// -l / --long expands the compact v5 render with every field
		// from CmdServiceShow so an operator hunting a config drift
		// doesn't have to type `slinitctl show` as a second command.
		status5Long, status5Args := extractLongFlag(cmdArgs)
		err = requireServiceArg(status5Args, func(name string) error {
			return cmdServiceStatus5(conn, name, status5Long)
		})
	case "graph":
		err = cmdGraph(conn)
	case "attach":
		if len(cmdArgs) < 1 {
			usageFatal("Usage: slinitctl attach <service>")
		}
		// attach doesn't use the control protocol — connects directly to vtty socket
		if conn != nil {
			conn.Close()
		}
		// Same instance choice as the control socket: -s / -u, else
		// root means the system instance.
		err = cmdAttach(cmdArgs[0], userMode || (!systemMode && os.Getuid() != 0))
	case "action":
		if len(cmdArgs) < 2 {
			usageFatal("Usage: slinitctl action <service> <action-name>")
		}
		err = cmdRunAction(conn, cmdArgs[0], cmdArgs[1])
	case "list-actions":
		err = requireServiceArg(cmdArgs, func(name string) error {
			return cmdListActions(conn, name)
		})
	default:
		usageFatal("Unknown command: %s", command)
	}

	if err != nil {
		var ue usageError
		if errors.As(err, &ue) {
			usageFatal("Error: %v", err)
		}
		if sockPath == control.ReadOnlySocketPath(defaultSystemSocket) {
			err = readOnlyRefusal(err, command)
		}
		fatal("Error: %v", err)
	}
}

// readOnlyRefusal explains a refusal from the read-only socket: a
// system manager older than this slinitctl answers fewer commands there
// (the service list only since 4.14.0) and replies BADREQ to the rest,
// which read "unexpected reply: 52".
func readOnlyRefusal(err error, command string) error {
	if !strings.Contains(err.Error(), fmt.Sprintf("unexpected reply: %d", control.RplyBadReq)) {
		return err
	}
	return fmt.Errorf("the system manager does not answer %s over its read-only socket (%s): it is older than this slinitctl; run it as root",
		command, control.ReadOnlySocketPath(defaultSystemSocket))
}

// globalOpts are the options given before the command, as --help and
// the completion scripts list them; main's loop parses them.
var globalOpts = []cmdOpt{
	{names: "-p, --socket-path", arg: "PATH", help: "Control socket path"},
	{names: "-s, --system", help: "Connect to system service manager"},
	{names: "-u, --user", help: "Connect to user service manager"},
	{names: "--no-wait, --no-block", help: "Do not wait for command completion"},
	{names: "-w, --wait", arg: "SEC", help: "Fail after SEC seconds if the daemon does not reply (0 = no cap)"},
	{names: "--pin", help: "Pin service in started/stopped state (start/stop)"},
	{names: "-f, --force", help: "Force stop even with dependents (stop/restart)"},
	{names: "--ignore-unstarted", help: "Exit 0 if service already stopped (stop/restart)"},
	{names: "-o, --offline", help: "Offline mode (enable/disable without daemon)"},
	{names: "-d, --services-dir", arg: "DIR", help: "Service directory (offline mode)"},
	{names: "--from", arg: "SERVICE", help: "Source service for enable/disable"},
	{names: "--use-passed-cfd", help: "Use fd from SLINIT_CS_FD env var"},
	{names: "--dinit-compat", help: "disable over the dinit protocol (for a dinit daemon)"},
	{names: "-q, --quiet", help: "Suppress informational output"},
	{names: "-h, --help", help: "Show this help (COMMAND --help for a command)"},
	{names: "--version", help: "Show version"},
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, "Usage: slinitctl [options] <command> [args...]\n\nOptions:\n")
	printOpts(w, globalOpts)
	fmt.Fprintf(w, `
Commands:
  list [--failed] [--state=STATE] [-t TYPE] [PATTERN...]
                           List the loaded services, or only the failed ones,
                           those in a state or whose name matches a pattern
  list-timers [PATTERN...]
                           Loaded services started on a calendar, by next run
  list-sockets [PATTERN...]
                           The socket-listen listeners of loaded services
  list-paths [PATTERN...]  The start-on-path-* watches of loaded services
  whoami [PID...]          The service each process belongs to (default: slinitctl's own)
  wait-bus-name NAME       Wait until a D-Bus name has an owner (needs no daemon)
  start <service>...       Start services (marks active)
  run [flags] -- CMD [ARGS...]
                           Start CMD as a transient one-shot service (systemd-run)
  wake <service>...        Start without marking active
  stop <service>...        Stop services
  release <service>...     Remove active mark (stop if unrequired)
  restart <service>...     Restart services (stop + start)
  status [<service>...]    Show detailed service status; with none, the system's
                           overview
  show <service>...        Dump every configured field as Key=Value (scripting),
                           and systemd's ActiveState, SubState, Result, ...
  clean [--what=KIND] <service>...
                           Remove a stopped service's directories and fd store
                           (KIND: runtime, state, cache, logs, configuration,
                           fdstore, all; default runtime,cache,fdstore)
  rusage self|children|<service>
                           Resource usage: slinit's own, all reaped children,
                           or one running service's main process
  is-started <service>     Exit 0 if started, 1 otherwise
  is-active <service>...   systemctl's: active/inactive/failed/..., exit 0 if one is active, else 3
  is-failed <service>      Exit 0 if failed, 1 otherwise
  reset-failed [<service>...|--all]
                           Clear the start-failed mark (all loaded services with
                           --all or no service)
  is-enabled <service>     Exit 0 if enabled to start at boot, 1 otherwise
  is-system-running [--wait]
                           starting|running|degraded|stopping; exit 0 if running
  try-restart <service>    Restart only if started (alias: condrestart)
  reload-or-restart <svc>  Reload if it has a reload, else restart (start if stopped)
  try-reload-or-restart <svc>  The same, only if started (alias: force-reload)
  set-environment K=V...   Set global environment (unset-environment K...)
  import-environment [VAR...]
                           Copy variables (names or globs) from this shell's
                           environment into the global one
  (systemctl's daemon-reload, show-environment, hibernate, hybrid-sleep and
   kill [-s SIG] are reload-all, getallenv-global, suspend disk, suspend
   hybrid and signal SIG)
  shutdown [type] [time]   Shutdown: type=halt|poweroff|reboot|kexec|softreboot
                           time=+N (min)|HH:MM, or 'now' to kill services
                           instead of waiting out their stop-timeouts
  shutdown [type] --fast   No teardown at all: sync + the syscall
  shutdown [type] --superfast
                           The syscall alone — no sync either (careful:
                           unwritten data is lost)
  halt | poweroff | reboot | kexec | softreboot
                           Shortcut for "shutdown <that kind>", taking
                           the same time argument and flags
  reboot --firmware-setup | --boot-loader-menu=SEC | --boot-loader-entry=NAME|help
         | --reboot-argument=ARG
                           Where the next boot goes, asked of login1 first
  shutdown -c              Cancel scheduled shutdown
  shutdown --status        Show pending shutdown info
  suspend [-i] [STATE]     Put the system to sleep (STATE: mem, freeze, standby,
                           disk, hybrid; default mem)
  suspend --no-coordination [--using=PROGRAM]... [STATE]
                           Ask PID 1 directly, running PROGRAM instead of
                           the kernel write
  switch-root NEWROOT [INIT]
                           From an initramfs, hand PID 1 to the real root
  trigger <service>...     Trigger a triggered service
  untrigger <service>      Reset trigger state
  signal [-l] <sig> <svc>...
                           Send signal to service process (-l to list)
  pause <service>          Pause (SIGSTOP) a running service
  continue <service>       Continue (SIGCONT) a paused service
  freeze <service>         Freeze the service's cgroup (cgroup v2 cgroup.freeze)
  thaw <service>           Thaw a frozen service
  once <service>           Start service but don't restart on exit
  action <svc> <action>    Run a custom extra-command action
  list-actions <service>   List available extra-command actions
  reload <service>...      Re-read the description from disk; the process is
                           not told (systemctl's reload is reload-signal, or
                           reload-or-restart)
  edit [--overlay] <service>
                           Edit its description (or, with --overlay, an
                           /etc/slinit.conf.d overlay) in $VISUAL/$EDITOR;
                           installed and reloaded only if it parses
  revert <service>         Remove the overlay edit --overlay made, and reload
  reload-all               Reload every loaded service from disk (asks a busy
                           one, as in a transition, again for up to a second)
  start-all                Start every service not already STARTED (skips
                           transitional, manual=yes, refuse-manual-start,
                           stop-pinned)
  reload-signal <service>  Send service's configured reload-signal to its process
  unload <service>...      Unload a stopped service from memory
  boot-time                Show boot timing analysis
  analyze [time|blame|critical-chain [<svc>]|dot|plot]
                           Boot analysis, as systemd-analyze: times, the chain
                           a service waited on, a DOT graph or an SVG plot
  analyze calendar EXPR... | analyze timespan SPAN...
                           Check a start-on-calendar expression (normalized,
                           next elapses) or a time span, without a daemon
  analyze security [NAME...]
                           How exposed a service is, from its hardening
                           settings on disk, as systemd-analyze security
  analyze restart-delays NAME...
                           How long each automatic restart of a service that
                           keeps failing waits, and the limit that ends them
  analyze verify           Points to slinit-check, the offline checker
  log-level [LEVEL]       Print or set the daemon's log level (debug, info,
                           notice, warn, error)
  catlog [--clear] <svc>   Show buffered service output
  cat <svc>                Show the service's files: description, overrides,
                           drop-ins, and what a systemd unit reads as
  setenv <svc> KEY=VALUE   Set environment variable for service
  unsetenv <svc> KEY       Remove environment variable
  getallenv <svc>          List all runtime environment variables
  reset-env <svc>          Clear all runtime setenv mutations on <svc>
  setenv-global KEY=VALUE  Set global environment variable
  unsetenv-global KEY      Remove global environment variable
  getallenv-global         List all global environment variables
  add-dep <from> <type> <to>  Add runtime dependency
  rm-dep <from> <type> <to>   Remove runtime dependency
  unpin <service>          Remove start/stop pins from a service
  activate-profile <name>|-
                           Switch the active profile ('-' clears the filter)
  active-profile           Print the active profile
  list-profiles            List the profiles loaded services declare
  enable [--now] <service>...
                           Enable service (add waits-for to boot + start);
                           -o enable only makes the link
  disable [--now] <service>...
                           Disable service (remove waits-for from boot + stop);
                           -o disable only removes the link
  preset [--preset-mode=MODE] <service>...
                           Enable or disable services as systemd's preset files
                           say, from the next boot on (no daemon needed)
  preset-all [--preset-mode=MODE]
                           The same for every systemd unit there is
  graph                    Export dependency graph in DOT format (Graphviz)
  dependents <service>     List services that depend on a service
  list-dependencies <service> [--reverse] [--depth N]
                           Tree of what a service needs (--reverse: what needs it)
  list-unit-files [--state=STATE] [--no-legend] [PATTERN...]
                           The service descriptions on disk and whether each is enabled
  mask [--now] <service>...
                           Refuse every start of a service until unmasked (no
                           daemon needed, but for --now, which also stops it)
  unmask <service>...      Remove a mask
  set-property <service> PROP=VAL...
                           Change a running service's resource limits now (MemoryMax=1G, ...)
  query-name <service>     Query the canonical name of a service handle
  service-dirs             List configured service directories
  load-mech                Query loader mechanism info
  list5                    List services (protocol v5, detailed)
  status5 <service>        Show service status (protocol v5, detailed)
  attach <service>         Attach to service virtual terminal
  platform                 Detect and display virtualization/container platform
  is-newer-than <a> <b>    Exit 0 if path a is newer than b (is-older-than: older)
  completion [shell]       Output shell completion script (bash|zsh|fish)
  help [COMMAND]           This list, or COMMAND's options (as COMMAND --help)
`)
}

func fatal(format string, args ...interface{}) {
	fmt.Fprintf(os.Stderr, "slinitctl: "+format+"\n", args...)
	os.Exit(1)
}

// exitUsage is the exit status for a usage error — a bad flag, an
// unknown command, a missing or malformed argument. STABILITY.md promises
// it apart from 1 (the command failed), so a script can tell "I called it
// wrong" from "it did not work".
const exitUsage = 2

// usageFatal reports a usage error and exits with exitUsage.
func usageFatal(format string, args ...interface{}) {
	fmt.Fprintf(os.Stderr, "slinitctl: "+format+"\n", args...)
	os.Exit(exitUsage)
}

// usageError marks an error a subcommand returns because of how it was
// invoked, so main exits with exitUsage for it rather than 1.
type usageError struct{ error }

func usagef(format string, args ...interface{}) error {
	return usageError{fmt.Errorf(format, args...)}
}

// cmdArity is how many positional arguments a command takes, after its
// own flags are set aside. It is checked before connecting, so a call
// missing an argument is a usage error even when no daemon is running;
// the values themselves are still checked once connected. max < 0 means
// no upper bound: most commands ignore extra arguments, and only the
// ones that already rejected them enforce a maximum here.
type cmdArity struct {
	min, max int
	usage    string   // printed when the count is wrong
	opts     []cmdOpt // the command's own options, not counted
}

var (
	noArgs  = cmdArity{max: -1}
	svcArg  = cmdArity{min: 1, max: -1, usage: "Service name required"}
	longArg = cmdArity{min: 1, max: -1, usage: "Service name required", opts: longOpts}
	// kind, time and wall message are all optional
	shutdownArgs = cmdArity{max: -1, opts: shutdownOpts}

	// The systemctl-compatible verbs take -q/--quiet and --no-block after
	// the verb as well (stripScriptFlags).
	scriptOpts = []cmdOpt{
		{names: "-q, --quiet", help: "Print nothing; the exit status answers"},
		{names: "--no-block", help: "Do not wait for the outcome (systemctl's --no-wait)"},
	}
	scriptSvcArg = cmdArity{min: 1, max: -1, usage: "Service name required", opts: scriptOpts}
	scriptNoArgs = cmdArity{max: -1, opts: scriptOpts}

	// lifecycleArg is start/stop/restart/wake/release: one or more
	// services, with the lifecycle flags also accepted after the verb,
	// and systemctl's -q and --no-block.
	lifecycleArg = cmdArity{min: 1, max: -1, usage: "Service name required", opts: append(slices.Clone(lifecycleOpts), scriptOpts...)}
	// restartArg is the systemctl verbs that restart: theirs, and
	// restart's --no-wait, --pin and --force.
	restartArg = cmdArity{min: 1, max: -1, usage: "Service name required", opts: append(slices.Clone(scriptOpts), lifecycleOpts[:3]...)}

	longOpts = []cmdOpt{{names: "-l, --long, --full", help: "Add every configured field, as show prints them"}}

	shutdownOpts = []cmdOpt{
		{names: "-c, --cancel", help: "Cancel a scheduled shutdown"},
		{names: "--status", help: "Show the pending shutdown"},
		{names: "--fast", help: "No teardown at all: sync and the syscall"},
		{names: "--superfast", help: "The syscall alone, no sync (unwritten data is lost)"},
		{names: "-i, --interactive", help: "Ask for the host name first"},
		{names: "-k, --warn", help: "Only send the wall message; schedule nothing"},
		{names: "-m, --message", arg: "MSG", help: "The wall message"},
		{names: "--firmware-setup", help: "Reboot into the firmware's setup"},
		{names: "--boot-loader-menu", arg: "=SEC", help: "Show the boot loader menu for SEC seconds"},
		{names: "--boot-loader-entry", arg: "=NAME", help: "Boot entry NAME next (help lists them)"},
		{names: "--reboot-argument", arg: "=ARG", help: "Pass ARG to the reboot syscall"},
	}
)

// listArgs is list's: --failed, systemctl's -t and --state (since
// 4.15.0), and --json; the operands are patterns.
var listArgs = cmdArity{max: -1, opts: append([]cmdOpt{
	{names: "--failed", help: "Only the services that failed"},
	{names: "--tree", help: "As a tree: below each service, the ones it depends on"},
	typeOpt, stateOpt,
}, jsonOpts...)}

// typeOpt and stateOpt are systemctl's list filters.
var (
	typeOpt  = cmdOpt{names: "-t, --type", arg: "TYPE[,TYPE...]", help: "service lists every one, any other unit type none"}
	stateOpt = cmdOpt{names: "--state", arg: "STATE[,STATE...]", help: "Only services in one of these states (as show's ActiveState, SubState, LoadState)"}
)

// listUnitFilesOpts are list-unit-files': its STATE column for --state.
var listUnitFilesOpts = []cmdOpt{
	typeOpt,
	{names: "--state", arg: "STATE[,STATE...]", help: "Only the files in one of these states (enabled, disabled, masked, bad)"},
	{names: "--no-legend", help: "Leave out the header and the count"},
	{names: "--legend", arg: "BOOL", help: "Print the header and the count (yes, the default) or not"},
}

// enableArg is enable's and disable's: services, and systemctl's --now
// (since 4.15.0).
var enableArg = cmdArity{min: 1, max: -1, usage: "Service name required", opts: []cmdOpt{
	{names: "--now", help: "Also start the service (disable: stop it) if it is not already"},
}}

// presetOpts are preset's and preset-all's.
var presetOpts = []cmdOpt{{names: "--preset-mode", arg: "MODE", help: "Only enable (enable-only), only disable (disable-only), or both (full, the default)"}}

// maskOpts and unmaskOpts: mask --now also stops; unmask --now is refused
// with a word on what to do instead.
var maskOpts = []cmdOpt{{names: "--now", help: "Also stop the service"}}
var unmaskOpts = []cmdOpt{{names: "--now", help: "Not supported: start the service with slinitctl start"}}

// runOpts are run's options, given before the command; what follows the
// command is the command's.
var runOpts = []cmdOpt{
	{names: "-u, --unit", arg: "NAME", help: "The transient service's name"},
	{names: "--description", arg: "TEXT", help: "Its description"},
	{names: "--type", arg: "TYPE", help: "process (the default) or scripted"},
	{names: "--service-type", arg: "TYPE", help: "systemd-run's: simple and exec are process, oneshot is scripted"},
	{names: "-r, --remain-after-exit", help: "Keep it started after its command has ended (a scripted one always is)"},
	{names: "--wait", help: "Wait until it has started (scripted: finished); not systemd-run's wait for the end"},
	{names: "-G, --collect", help: "Wait until it stops, then unload it; systemd-run's only unloads, without waiting"},
	{names: "-q, --quiet", help: "Print nothing but errors"},
	{names: "--slice", arg: "SLICE", help: "Run it in this cgroup slice"},
	{names: "--nice", arg: "N", help: "Its nice value"},
	{names: "-E, --setenv", arg: "KEY[=VALUE]", help: "Set an environment variable (repeatable); KEY alone: the caller's value"},
	{names: "--run-as", arg: "USER[:GROUP]", help: "Run as this user"},
	{names: "--uid", arg: "USER", help: "systemd-run's spelling of --run-as"},
	{names: "--gid", arg: "GROUP", help: "Run with this group"},
	{names: "--working-directory", arg: "DIR", help: "Run in DIR"},
	{names: "-d, --same-dir", help: "Run in the current directory"},
	{names: "--on-active", arg: "DURATION", help: "Start it after DURATION"},
	{names: "--on-calendar", arg: "SPEC", help: "Start it at the times SPEC names"},
	{names: "--on-boot", arg: "DURATION", help: "Start it DURATION after the boot"},
	{names: "--on-startup", arg: "DURATION", help: "The same: slinit starts with the boot"},
	{names: "--on-unit-active", arg: "DURATION", help: "Start it again DURATION after each start"},
	{names: "--on-unit-inactive", arg: "DURATION", help: "Start it again DURATION after each end"},
	{names: "--on-clock-change", help: "Start it when the clock is set"},
	{names: "--on-timezone-change", help: "Start it when the time zone changes"},
	{names: "--timer-property", arg: "NAME=VALUE", help: "A [Timer] setting, RandomizedDelaySec=1min (repeatable)"},
	{names: "--path-property", arg: "NAME=VALUE", help: "A [Path] setting, PathChanged=/etc/foo (repeatable)"},
	{names: "-p, --property", arg: "KEY=VALUE", help: "Any service setting (repeatable)"},
}

// lifecycleOpts are the global flags that only matter to the lifecycle
// verbs. Given after the verb (`slinitctl start --no-wait foo`, as
// systemctl takes its flags anywhere) they used to be taken as the
// service name; stripLifecycleFlags sets them aside instead.
var lifecycleOpts = []cmdOpt{
	{names: "--no-wait", help: "Do not wait for the outcome"},
	{names: "--pin", help: "Pin the service in the state reached"},
	{names: "-f, --force", help: "Stop even when other services depend on it"},
	{names: "--ignore-unstarted", help: "Exit 0 when the service is already stopped"},
}

// lifecycleVerbs are the commands stripLifecycleFlags applies to: the
// lifecycle verbs, and the systemctl verbs that restart, which take
// --no-wait, --pin and --force as restart does.
var lifecycleVerbs = map[string]bool{
	"start": true, "stop": true, "restart": true, "wake": true, "release": true,
	"try-restart": true, "condrestart": true,
	"reload-or-restart": true, "try-reload-or-restart": true,
}

// stripLifecycleFlags removes lifecycleOpts from a lifecycle verb's
// arguments and reports which were given. It sees only the arguments
// before "--": a name after it that looks like a flag stays a name.
func stripLifecycleFlags(args []string) (rest []string, noWait, pin, force, ignoreUnstarted bool) {
	for _, a := range args {
		switch a {
		case "--no-wait":
			noWait = true
		case "--pin":
			pin = true
		case "--force", "-f":
			force = true
		case "--ignore-unstarted":
			ignoreUnstarted = true
		default:
			rest = append(rest, a)
		}
	}
	return rest, noWait, pin, force, ignoreUnstarted
}

// scriptVerbs are the commands stripScriptFlags applies to.
var scriptVerbs = map[string]bool{
	"is-started": true, "is-active": true, "is-failed": true, "is-enabled": true,
	"try-restart": true, "condrestart": true, "is-system-running": true,
	"reload-or-restart": true, "try-reload-or-restart": true,
}

// systemctlAlias turns a systemctl verb with an exact slinitctl
// equivalent into that command, so package scripts and fingers trained
// on systemctl work: daemon-reload re-reads the service descriptions
// (reload-all), show-environment lists the global environment, and
// hibernate and hybrid-sleep are suspend to disk and to both.
func systemctlAlias(cmd string, args []string) (string, []string) {
	switch cmd {
	case "daemon-reload":
		return "reload-all", args
	case "list-units":
		return "list", args
	case "show-environment":
		return "getallenv-global", args
	case "hibernate":
		return "suspend", append(args, "disk")
	case "hybrid-sleep":
		return "suspend", append(args, "hybrid")
	case "force-reload", "condreload", "reload-or-try-restart":
		// systemctl maps all three onto ReloadOrTryRestartUnit
		// (systemctl-start-unit.c), as try-reload-or-restart.
		return "try-reload-or-restart", args
	case "check":
		// systemctl's deprecated alias of is-active.
		return "is-active", args
	case "kill":
		return "signal", killArgs(args)
	}
	return cmd, args
}

// killWhom takes --kill-whom=WHOM out of signal's arguments: main, the main
// process alone, or all, the process group, as without it.
func killWhom(args []string) (mainOnly bool, rest []string, err error) {
	for _, a := range args {
		name, whom, _ := strings.Cut(a, "=")
		if name != "--kill-whom" && name != "--kill-who" {
			rest = append(rest, a)
			continue
		}
		switch whom {
		case "main", "all":
			mainOnly = whom == "main"
		default:
			return false, nil, fmt.Errorf("--kill-whom=%s is not supported (main or all): slinitctl cannot single out a control process", whom)
		}
	}
	return mainOnly, rest, nil
}

// killArgs turns systemctl kill's [-s SIG|--signal=SIG] [--kill-whom=WHOM]
// SERVICE into signal's SIG [--kill-whom=WHOM] SERVICE (SIGTERM by
// default, as systemctl's).
func killArgs(args []string) []string {
	sig := "TERM"
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case (a == "-s" || a == "--signal") && i+1 < len(args):
			sig = args[i+1]
			i++
		case strings.HasPrefix(a, "--signal="):
			sig = strings.TrimPrefix(a, "--signal=")
		case strings.HasPrefix(a, "-s") && len(a) > 2:
			sig = a[2:]
		case (a == "--kill-whom" || a == "--kill-who") && i+1 < len(args):
			// The value as the next argument (since 4.15.0).
			rest = append(rest, a+"="+args[i+1])
			i++
		default:
			rest = append(rest, a)
		}
	}
	return append([]string{sig}, rest...)
}

// stripScriptFlags takes -q/--quiet and --no-block out of a script verb's
// arguments.
func stripScriptFlags(args []string) (rest []string, quietFlag, noBlock bool) {
	for _, a := range args {
		switch a {
		case "-q", "--quiet":
			quietFlag = true
		case "--no-block":
			noBlock = true
		default:
			rest = append(rest, a)
		}
	}
	return rest, quietFlag, noBlock
}

// commands lists every command with its arity, so an unknown command or
// a missing argument is a usage error even when no daemon is running —
// the dispatch switch only runs after connecting.
// TestCommandNamesMatchDispatch keeps it in step with the switch
// statements above.
var commands = map[string]cmdArity{
	"platform":      noArgs,
	"help":          {max: 1, usage: "Usage: slinitctl help [COMMAND]"},
	"completion":    noArgs,
	"is-newer-than": {min: 2, max: 2, usage: "Usage: slinitctl is-newer-than <file-a> <file-b>"},
	"wait-bus-name": {min: 1, max: 1, usage: "Usage: slinitctl [--system|--user] [-w SECONDS] wait-bus-name <name>"},
	"rusage":        {min: 1, max: 1, usage: "Usage: slinitctl rusage self|children|<service>"},
	"clean": {min: 1, max: -1, usage: "Usage: slinitctl clean [--what=KIND[,KIND...]] <service>...",
		opts: []cmdOpt{{names: "--what", arg: "KIND", help: "What to remove (runtime, state, cache, logs, configuration, fdstore, all)"}}},
	"is-older-than": {min: 2, max: 2, usage: "Usage: slinitctl is-older-than <file-a> <file-b>"},

	"list": listArgs, "ls": listArgs, "whoami": noArgs,
	"is-system-running": {max: -1, opts: append([]cmdOpt{{names: "--wait", help: "Wait until the system is up or failed"}}, scriptOpts...)},
	"reload-all":        noArgs, "start-all": noArgs,
	"log-level":      {max: 1, usage: "Usage: slinitctl log-level [debug|info|notice|warn|error]"},
	"active-profile": noArgs, "list-profiles": noArgs, "getallenv-global": noArgs,
	"service-dirs": noArgs, "query-load-mech": noArgs, "load-mech": noArgs,
	"list5": noArgs, "list-timers": noArgs, "list-sockets": noArgs, "list-paths": noArgs, "graph": noArgs, "analyze": {max: -1, opts: slices.Concat(analyzeCalOpts, analyzeSecOpts)}, "boot-time": noArgs,

	"start": lifecycleArg, "wake": lifecycleArg, "stop": lifecycleArg, "release": lifecycleArg,
	"restart": lifecycleArg, "is-started": scriptSvcArg, "is-failed": scriptSvcArg,
	"try-restart": restartArg, "condrestart": restartArg,
	"reload-or-restart": restartArg, "try-reload-or-restart": restartArg,
	"set-environment":    {min: 1, max: -1, usage: "Usage: slinitctl set-environment KEY=VALUE..."},
	"import-environment": {max: -1},
	"unset-environment":  {min: 1, max: -1, usage: "Usage: slinitctl unset-environment KEY..."}, "is-active": scriptSvcArg, "is-enabled": scriptSvcArg,
	"trigger": svcArg, "untrigger": svcArg, "pause": svcArg,
	"continue": svcArg, "cont": svcArg, "freeze": svcArg, "thaw": svcArg,
	"once": svcArg, "reload": svcArg, "reload-signal": svcArg,
	"unload": svcArg, "getallenv": svcArg, "reset-env": svcArg,
	"unpin": svcArg, "enable": enableArg, "disable": enableArg,
	"query-name": svcArg, "list-actions": svcArg,
	"status": {max: -1, opts: append(append(slices.Clone(longOpts), jsonOpts...),
		cmdOpt{names: "-n, --lines", arg: "N", help: "Show the last N log lines (default 10, 0 for none)"})}, "status5": longArg,
	"show": {min: 1, max: -1, usage: "Service name required", opts: append([]cmdOpt{
		{names: "-p, --property", arg: "NAME[,NAME...]", help: "Only these keys"},
		{names: "-P", arg: "NAME", help: "Only the value of this key"},
		{names: "--value", help: "Only the values, without Key="},
	}, longOpts...)},

	"shutdown": shutdownArgs, "halt": shutdownArgs, "poweroff": shutdownArgs,
	"reboot": shutdownArgs, "kexec": shutdownArgs, "softreboot": shutdownArgs,
	"soft-reboot": shutdownArgs,

	"run": {min: 1, max: -1, usage: "Error: run: no command given (expected: slinitctl run [flags] -- CMD [ARGS...])", opts: runOpts},
	"reset-failed": {max: -1,
		opts: []cmdOpt{{names: "--all", help: "Every loaded service"}}},
	"activate-profile": {min: 1, max: -1, usage: "Error: usage: activate-profile <name> (or '-' to deactivate)"},
	"switch-root":      {min: 1, max: 2, usage: "Error: usage: slinitctl switch-root NEWROOT [INIT]"},
	"switch_root":      {min: 1, max: 2, usage: "Error: usage: slinitctl switch-root NEWROOT [INIT]"},
	"suspend": {max: 1, usage: "Error: usage: slinitctl suspend [--no-coordination [--using=PROGRAM]...] [-i] [STATE]",
		opts: []cmdOpt{
			{names: "-i, --ignore-inhibitors", help: "Sleep even when a program inhibits it"},
			{names: "--no-coordination", help: "Ask PID 1 directly, not slinit-logind"},
			{names: "--using", arg: "=PROGRAM", help: "Run PROGRAM instead of the kernel write (repeatable)"},
		}},
	"edit": {min: 1, max: 1, usage: "Error: usage: slinitctl edit [--overlay] NAME", opts: []cmdOpt{
		{names: "--overlay, --drop-in", help: "Edit an /etc/slinit.conf.d overlay"},
		{names: "--full", help: "Edit the description itself (the default)"},
	}},
	"revert": {min: 1, max: 1, usage: "Error: usage: slinitctl revert NAME"},
	"cat":    {min: 1, max: 1, usage: "Error: usage: slinitctl cat NAME"},
	"signal": {min: 2, max: -1, usage: "Usage: slinitctl signal [-l|--list] [--kill-whom=main|all] <signal> <service>",
		opts: []cmdOpt{
			{names: "-l, --list", help: "List the signal names"},
			{names: "--kill-whom, --kill-who", arg: "=WHOM", help: "main: the main process alone; all: its process group (the default)"},
		}},
	"catlog": {min: 1, max: -1, usage: "Usage: slinitctl catlog [--clear] <service>",
		opts: []cmdOpt{{names: "--clear", help: "Empty the buffer after showing it"}}},
	"setenv":          {min: 2, max: -1, usage: "Usage: slinitctl setenv <service> KEY=VALUE..."},
	"unsetenv":        {min: 2, max: -1, usage: "Usage: slinitctl unsetenv <service> KEY..."},
	"setenv-global":   {min: 1, max: -1, usage: "Usage: slinitctl setenv-global KEY=VALUE..."},
	"unsetenv-global": {min: 1, max: -1, usage: "Usage: slinitctl unsetenv-global KEY..."},
	"add-dep":         {min: 3, max: -1, usage: "Usage: slinitctl add-dep <from> <dep-type> <to>  (or <dep-type> <from> <to>)"},
	"rm-dep":          {min: 3, max: -1, usage: "Usage: slinitctl rm-dep <from> <dep-type> <to>  (or <dep-type> <from> <to>)"},
	"dependents":      {min: 1, max: -1, usage: "Usage: slinitctl dependents <service>"},
	"attach":          {min: 1, max: -1, usage: "Usage: slinitctl attach <service>"},
	"action":          {min: 2, max: -1, usage: "Usage: slinitctl action <service> <action-name>"},

	"list-dependencies": {min: 1, max: -1, usage: "Usage: slinitctl list-dependencies [--reverse] [--depth N] <service>", opts: []cmdOpt{
		{names: "-r, --reverse", help: "What needs the service, not what it needs"},
		{names: "--depth, --level", arg: "N", help: "Stop N levels down (0: no limit)"},
	}},
	"set-property": {min: 2, max: -1, usage: "Usage: slinitctl set-property [--runtime] <service> PROPERTY=VALUE...",
		opts: []cmdOpt{{names: "--runtime", help: "Accepted for systemctl; every change is until the next restart"}}},
	"mask":            {min: 1, max: -1, usage: "Usage: slinitctl mask <service>...", opts: maskOpts},
	"preset":          {min: 1, max: -1, usage: "Usage: slinitctl preset [--preset-mode=MODE] <service>...", opts: presetOpts},
	"preset-all":      {max: -1, usage: "Usage: slinitctl preset-all [--preset-mode=MODE]", opts: presetOpts},
	"list-unit-files": {max: -1, opts: listUnitFilesOpts},
	"unmask":          {min: 1, max: -1, usage: "Usage: slinitctl unmask <service>...", opts: unmaskOpts},
}

// arityError returns the usage message if args has the wrong number of
// positional arguments for command, or "" if the count is fine.
// command must be in commands.
func arityError(command string, args []string) string {
	return arityErrorN(command, args, 0)
}

// arityErrorN is arityError with extra operands given after "--".
func arityErrorN(command string, args []string, extra int) string {
	a := commands[command]
	if command == "signal" && len(args) > 0 && (args[0] == "-l" || args[0] == "--list") {
		return "" // signal --list takes nothing else
	}
	if command == "reset-failed" && slices.Contains(args, "--all") {
		return "" // --all stands for the services
	}
	n := extra
	for i := 0; i < len(args); i++ {
		known, valueNext := false, false
		for _, o := range a.opts {
			if known, valueNext = o.matches(args[i]); known {
				break
			}
		}
		switch {
		case known && valueNext:
			i++ // the option's value is not an operand either
		case !known:
			n++
		}
	}
	if n < a.min || (a.max >= 0 && n > a.max) {
		return a.usage
	}
	return ""
}

// info prints an informational message unless quiet mode is active.
func info(format string, args ...interface{}) {
	if !quiet {
		fmt.Printf(format, args...)
	}
}

func requireServiceArg(args []string, fn func(string) error) error {
	if len(args) < 1 {
		usageFatal("Service name required")
	}
	return fn(args[0])
}

// eachServiceArg runs fn for every name, as systemctl's verbs act on all
// the units they are given. Each error is said as it happens, the last
// one returned for main to say, so a failure for one name is not hidden
// by another's (since 4.15.0; only the first was said). A usage error
// stops at once: it is the same for every name.
func eachServiceArg(args []string, fn func(string) error) error {
	if len(args) < 1 {
		usageFatal("Service name required")
	}
	var last error
	for _, name := range args {
		err := fn(name)
		if err == nil {
			continue
		}
		if errors.As(err, new(usageError)) {
			return err
		}
		if last != nil {
			fmt.Fprintf(os.Stderr, "slinitctl: Error: %v\n", last)
		}
		last = err
	}
	return last
}

// checkEachServiceArg runs check for every name and reports each
// failure as eachServiceArg does; nil when every name passed. With one
// name it checks nothing: the verb itself finds and reports the same
// error, as it always did.
func checkEachServiceArg(names []string, check func(string) error) error {
	if len(names) < 2 {
		return nil
	}
	return eachServiceArg(names, check)
}

// runSetenv is systemd-run's --setenv NAME[=VALUE]: a NAME alone takes
// the caller's value, the empty string when the caller has none, as
// systemd's strv_env_replace_strdup_passthrough does (since 4.15.0; a
// NAME alone used to be written to the env-file as it was, a line the
// reader skips, so the service did not get the variable at all). What
// is not a variable name is passed on unchanged, as it always was.
func runSetenv(v string) string {
	if strings.Contains(v, "=") || !envNameValid(v) {
		return v
	}
	return v + "=" + os.Getenv(v)
}

// envNameValid: a name a shell could export.
func envNameValid(n string) bool {
	if n == "" || n[0] >= '0' && n[0] <= '9' {
		return false
	}
	for _, c := range n {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// trailingNames is args, the first a service, without the options after
// it. Before 4.15.0 the verbs that now take every name read only the
// first and ignored the rest, options included; an option there keeps
// being ignored rather than turning a call that worked into an error.
func trailingNames(args []string) []string {
	if len(args) < 2 {
		return args
	}
	names := []string{args[0]}
	for _, a := range args[1:] {
		if !strings.HasPrefix(a, "-") {
			names = append(names, a)
		}
	}
	return names
}

func resolveSocketPath(flagValue string, systemMode, userMode bool) string {
	if flagValue != "" {
		return flagValue
	}
	// Environment fallback — dinit-parity: dinit-client.h reads
	// DINIT_SOCKET_PATH as the pre-mode fallback, so per-user
	// .profile exports and packaging scripts that set it work
	// unchanged under slinit. SLINIT_SOCKET_PATH accepted as the
	// slinit-native name; DINIT_ takes precedence to match dinit's
	// exact semantic when both are somehow set.
	if p := os.Getenv("DINIT_SOCKET_PATH"); p != "" {
		return p
	}
	if p := os.Getenv("SLINIT_SOCKET_PATH"); p != "" {
		return p
	}
	if systemMode {
		return defaultSystemSocket
	}
	if !userMode && os.Getuid() == 0 {
		// Auto-detect: root → system
		return defaultSystemSocket
	}
	// User mode: prefer $XDG_RUNTIME_DIR/slinitctl, fall back to $HOME/.slinitctl
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		return xdg + "/slinitctl"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return defaultUserSocket
	}
	return home + "/" + defaultUserSocket
}

// namedSocket says the user named the daemon to talk to, by -p or in the
// environment: that it is not there is then an error.
func namedSocket(flagValue string) bool {
	return flagValue != "" || os.Getenv("DINIT_SOCKET_PATH") != "" || os.Getenv("SLINIT_SOCKET_PATH") != ""
}

// noDaemonAt says a failed connect found nobody to talk to: no socket, or
// one nothing listens on. Permission refused is not that.
func noDaemonAt(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial" &&
		(errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED))
}

// readOnlyBootSocket returns the system manager's read-only socket when
// a non-root user asks the system manager for something it answers
// there, and "" otherwise:
//   - a boot-time report, asked with --system (explicit) or by default,
//     as systemd-analyze time reports the system's boot;
//   - (since 4.14.0) list, list --failed, status with no service, and
//     is-system-running without --wait, with --system only: without it
//     a user's slinitctl talks to the user's own instance, as before.
//
// Only commands built from the read-only socket's replies (boot time
// and the two service lists) qualify; it answers nothing else.
func readOnlyBootSocket(command string, args []string, socketPath string, systemMode, userMode bool) (path string, explicit bool) {
	if os.Getuid() == 0 || userMode || socketPath != "" ||
		os.Getenv("DINIT_SOCKET_PATH") != "" || os.Getenv("SLINIT_SOCKET_PATH") != "" {
		return "", false
	}
	switch command {
	case "list", "ls", "is-system-running", "status":
		if !systemMode {
			return "", false
		}
		if command != "is-system-running" {
			// --json and -j (since 4.17.0): the JSON is made from the
			// same replies as the text, so it asks nothing else.
			rest, err := stripJSONFlag(args)
			if err != nil {
				return "", false
			}
			args = rest
		}
		if command == "status" {
			// status NAME (since 4.14.0): find, state and description
			// for each, three requests of the connection's eight after
			// the handshake, so two names at most; -l needs show.
			// --json adds one list, for the type: 1 + 1 + 2*3 = 8.
			if len(args) > 2 {
				return "", false
			}
			for _, a := range args {
				if strings.HasPrefix(a, "-") {
					return "", false
				}
			}
			return control.ReadOnlySocketPath(defaultSystemSocket), true
		}
		for _, a := range args {
			// --wait outlives the read-only connection's few seconds.
			if (a != "--failed" && command != "is-system-running") || a == "--wait" {
				return "", false
			}
		}
		return control.ReadOnlySocketPath(defaultSystemSocket), true
	case "boot-time":
	case "analyze":
		if len(args) > 0 {
			switch args[0] {
			case "time", "blame", "plot":
			default:
				return "", false
			}
		}
	default:
		return "", false
	}
	return control.ReadOnlySocketPath(defaultSystemSocket), systemMode
}

func connectSocket(path string) (net.Conn, error) {
	return net.Dial("unix", path)
}

// readReply reads packets from the connection, skipping any unsolicited
// info/event packets (InfoServiceEvent, InfoServiceEvent5, InfoEnvEvent)
// that may arrive due to auto-subscription via allocHandle. Returns the
// first non-info packet.
//
// When waitTimeout > 0 (sv -w SEC), a read deadline is installed so a
// stuck daemon can't hang the CLI forever — a hit deadline surfaces
// as a wrapped net.Error{Timeout:true} for the caller to distinguish.
// The deadline is cleared before returning so subsequent reads on the
// same conn are not accidentally capped.
func readReply(conn net.Conn) (uint8, []byte, error) {
	if waitTimeout > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(waitTimeout))
		defer conn.SetReadDeadline(time.Time{})
	}
	for {
		rply, payload, err := control.ReadPacket(conn)
		if err != nil {
			return 0, nil, err
		}
		switch rply {
		case control.InfoServiceEvent5, control.InfoServiceEvent:
			// Push notifications are not the reply we are waiting for,
			// but they must not be thrown away: the daemon emits them
			// from the service state-machine goroutines, so a fast
			// service can report Started *before* the command reply
			// reaches us. Anything waiting on the outcome afterwards
			// would then wait forever. Stash them and carry on.
			recordServiceEvent(rply, payload)
			continue
		case control.InfoEnvEvent:
			// Nothing consults these; dropping them is fine.
			continue
		default:
			return rply, payload, nil
		}
	}
}

// isStderrTTY reports whether stderr is attached to a terminal.
// Uses TCGETS ioctl — succeeds only on real terminals.
func isStderrTTY() bool {
	var t syscall.Termios
	_, _, errno := syscall.Syscall6(syscall.SYS_IOCTL, uintptr(os.Stderr.Fd()),
		uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&t)), 0, 0, 0)
	return errno == 0
}

// progressGrace is the initial delay before any progress dots are printed.
// Commands that complete faster than this produce no visual noise.
var progressGrace = 2 * time.Second

// progressTick is the interval between progress dots.
var progressTick = 500 * time.Millisecond

// readReplyWithProgress behaves like readReply but, if stderr is a TTY and
// --quiet is not set, prints a "waiting" line followed by dots while the
// server is still computing a reply. Silent in non-TTY (scripts, logs).
func readReplyWithProgress(conn net.Conn, action string) (uint8, []byte, error) {
	if quiet || !isStderrTTY() {
		return readReply(conn)
	}

	type result struct {
		rply    uint8
		payload []byte
		err     error
	}
	done := make(chan result, 1)
	go func() {
		rply, payload, err := readReply(conn)
		done <- result{rply, payload, err}
	}()

	grace := time.NewTimer(progressGrace)
	defer grace.Stop()

	// Wait for either the reply or the grace period.
	select {
	case r := <-done:
		return r.rply, r.payload, r.err
	case <-grace.C:
	}

	// Still waiting — start printing dots.
	fmt.Fprintf(os.Stderr, "%s", action)
	ticker := time.NewTicker(progressTick)
	defer ticker.Stop()
	for {
		select {
		case r := <-done:
			fmt.Fprintln(os.Stderr)
			return r.rply, r.payload, r.err
		case <-ticker.C:
			fmt.Fprint(os.Stderr, ".")
		}
	}
}

// checkVersions is the two-way compatibility check: the server's actual
// version must reach our minimum, and ours must reach the server's.
func checkVersions(serverMin, serverActual uint16) error {
	if serverActual < control.MinCompatVersion {
		return fmt.Errorf("server protocol version %d is too old (need >= %d)", serverActual, control.MinCompatVersion)
	}
	if control.CPVersion < serverMin {
		return fmt.Errorf("client protocol version %d is too old for server (server needs >= %d)", control.CPVersion, serverMin)
	}
	return nil
}

// versionHandshake checks protocol versions with the daemon and finds out
// which daemon it is. It returns the connection to use from here on: conn
// itself for slinit, or conn wrapped in a dinitConn for dinit.
//
// slinit and dinit share command numbers but not a wire format, and neither
// announces itself. What tells them apart is how each reads the one request
// both understand. The request goes out in slinit's framing, three bytes:
// QueryVersion and a zero payload length.
//
//   - slinit answers once: the reply code, a payload length of 4, then its
//     minimum and actual versions.
//   - dinit has no length prefix, so it sees three QueryVersion commands and
//     answers three times, five bytes each: the reply code, minimum, actual.
//
// So bytes 5 and 6 of what comes back are, from slinit, its actual version,
// and from dinit the start of its second answer: the reply code again and
// the low byte of the same minimum. slinit would have to be at protocol
// version 1082 or later to look like that.
func versionHandshake(conn net.Conn) (net.Conn, error) {
	if err := control.WritePacket(conn, control.CmdQueryVersion, nil); err != nil {
		return nil, fmt.Errorf("version handshake write: %w", err)
	}

	var hd [3]byte
	if _, err := io.ReadFull(conn, hd[:]); err != nil {
		return nil, fmt.Errorf("version handshake read: %w", err)
	}
	if hd[0] != control.RplyCPVersion {
		return nil, fmt.Errorf("unexpected version reply: %d", hd[0])
	}
	n := binary.LittleEndian.Uint16(hd[1:])

	if n == 2 {
		// A v1 slinit: the payload is just its version. (A dinit whose
		// minimum compatible version were 2 would land here too and be
		// misread; dinit's minimum is 1.)
		var v [2]byte
		if _, err := io.ReadFull(conn, v[:]); err != nil {
			return nil, fmt.Errorf("version handshake read: %w", err)
		}
		ver := binary.LittleEndian.Uint16(v[:])
		if err := checkVersions(0, ver); err != nil {
			return nil, err
		}
		peerCPVersion = ver
		return conn, nil
	}

	// Either daemon has at least four more bytes for us.
	var x [4]byte
	if _, err := io.ReadFull(conn, x[:]); err != nil {
		return nil, fmt.Errorf("version handshake read: %w", err)
	}

	if x[2] == control.RplyCPVersion && x[3] == hd[1] {
		// dinit. n was its minimum version and x starts with its actual
		// one; the rest of its second answer and all of its third are
		// still to come, and must repeat the first.
		minVer, ver := n, binary.LittleEndian.Uint16(x[:])
		first := []byte{hd[0], hd[1], hd[2], x[0], x[1]}
		rest := make([]byte, 8)
		if _, err := io.ReadFull(conn, rest); err != nil {
			return nil, fmt.Errorf("version handshake read: %w", err)
		}
		got := append([]byte{x[2], x[3]}, rest...)
		if !bytes.Equal(got, append(append([]byte{}, first...), first...)) {
			return nil, fmt.Errorf("unrecognised version reply: neither slinit's nor dinit's")
		}
		if err := checkVersions(minVer, ver); err != nil {
			return nil, err
		}
		peerCPVersion = ver
		peerIsDinit = true
		return newDinitConn(conn, dinitwire.New(conn), minVer, ver), nil
	}

	if n < 4 {
		return nil, fmt.Errorf("invalid version reply payload (len=%d)", n)
	}
	// slinit: minimum, actual, and possibly more that a later version adds.
	if n > 4 {
		if _, err := io.CopyN(io.Discard, conn, int64(n-4)); err != nil {
			return nil, fmt.Errorf("version handshake read: %w", err)
		}
	}
	serverMin, serverActual := binary.LittleEndian.Uint16(x[:]), binary.LittleEndian.Uint16(x[2:])
	if err := checkVersions(serverMin, serverActual); err != nil {
		return nil, err
	}
	peerCPVersion = serverActual
	return conn, nil
}

// connectPassedFD creates a net.Conn from a file descriptor passed via
// the SLINIT_CS_FD environment variable.
func connectPassedFD() (net.Conn, error) {
	fdStr := os.Getenv("SLINIT_CS_FD")
	if fdStr == "" {
		return nil, fmt.Errorf("SLINIT_CS_FD environment variable not set")
	}
	fd, err := strconv.Atoi(fdStr)
	if err != nil {
		return nil, fmt.Errorf("invalid SLINIT_CS_FD value: %s", fdStr)
	}
	f := os.NewFile(uintptr(fd), "slinit-cs-fd")
	if f == nil {
		return nil, fmt.Errorf("invalid file descriptor: %d", fd)
	}
	conn, err := net.FileConn(f)
	f.Close()
	if err != nil {
		return nil, fmt.Errorf("FileConn failed: %w", err)
	}
	return conn, nil
}

// encodeStartStopFlags encodes handle + optional flags byte.
// Bit 0 = pin, Bit 1 = force (relevant only for stop).
// stopFlagRestarting marks a stop as the first half of a client-side restart.
const stopFlagRestarting = control.StopFlagRestarting

func encodeStartStopFlags(handle uint32, pin bool, force bool) []byte {
	var flags uint8
	if pin {
		flags |= 0x01
	}
	if force {
		flags |= 0x02
	}
	if flags == 0 {
		return control.EncodeHandle(handle)
	}
	buf := make([]byte, 5)
	binary.LittleEndian.PutUint32(buf, handle)
	buf[4] = flags
	return buf
}

// stripServiceArg returns the base name without the @argument part.
// For "svc@arg" returns "svc"; for "svc" returns "svc".
func stripServiceArg(name string) string {
	if idx := strings.IndexByte(name, '@'); idx >= 0 {
		return name[:idx]
	}
	return name
}

// offlineDesc finds and parses service name in svcDir the way the
// loader does: the full name first, then the template base name with
// the instance argument substituted.
func offlineDesc(svcDir, name string) (*config.ServiceDescription, string, error) {
	baseName := stripServiceArg(name)
	searchNames := []string{name}
	if baseName != name {
		searchNames = append(searchNames, baseName)
	}
	for _, sn := range searchNames {
		path := filepath.Join(svcDir, sn)
		f, err := os.Open(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, "", err
		}
		var desc *config.ServiceDescription
		if baseName != name {
			desc, err = config.ParseWithArg(f, name, path, name[len(baseName)+1:])
		} else {
			desc, err = config.Parse(f, name, path)
		}
		f.Close()
		if err != nil {
			return nil, "", err
		}
		return desc, path, nil
	}
	return nil, "", fmt.Errorf("service '%s' %w in %s", name, errServiceNotFound, svcDir)
}

// errServiceNotFound is offlineDesc's "no description of that name".
var errServiceNotFound = errors.New("not found")

// validateEnableName checks a name offline enable or disable will turn
// into a path: a valid service name, with no ".." element anywhere in it
// (the instance argument included), so the link it names stays inside
// the waits-for.d directory and the description inside the service dir.
// Online, the daemon's loader (findAndParse) refuses the same names.
func validateEnableName(name string) error {
	if err := config.ValidateServiceName(name); err != nil {
		return fmt.Errorf("invalid service name '%s': %w", name, err)
	}
	for _, elem := range strings.Split(name, "/") {
		if elem == ".." {
			return fmt.Errorf("invalid service name '%s': contains a '..' path element", name)
		}
	}
	return nil
}

// offlineLinkPath returns the waits-for.d symlink path for enabling to
// from from, matching the daemon's enable: from defaults to to's
// @meta enable-via, then boot, and the link goes into from's first
// waits-for.d entry, resolved against from's directory. A source with
// no waits-for.d is refused — the daemon's fallback directory is not
// one the loader reads, so offline a link there would do nothing.
// For disable (needTarget false) a missing target file is tolerated,
// so the link of a service whose file is already gone can be removed.
func offlineLinkPath(svcDir, from, to string, needTarget bool) (string, string, error) {
	if err := validateEnableName(to); err != nil {
		return "", "", err
	}
	if from != "" {
		if err := validateEnableName(from); err != nil {
			return "", "", err
		}
	}
	toDesc, _, err := offlineDesc(svcDir, to)
	if err != nil && needTarget {
		return "", "", err
	}
	if from == "" && toDesc != nil {
		from = toDesc.EnableVia
	}
	if from == "" {
		from = "boot"
	}
	return offlineLinkPathFrom(svcDir, from, to)
}

// offlineLinkPathFrom is the link enabling to from from, whose
// description is in fromDir.
func offlineLinkPathFrom(fromDir, from, to string) (string, string, error) {
	if err := validateEnableName(to); err != nil {
		return "", "", err
	}
	if err := validateEnableName(from); err != nil {
		return "", "", err
	}
	fromDesc, fromPath, err := offlineDesc(fromDir, from)
	if err != nil {
		return "", "", err
	}
	if len(fromDesc.WaitsForD) == 0 {
		return "", "", fmt.Errorf("service '%s' declares no waits-for.d directory to enable '%s' in", from, to)
	}
	waitsDir := fromDesc.WaitsForD[0]
	if !filepath.IsAbs(waitsDir) {
		waitsDir = filepath.Join(filepath.Dir(fromPath), waitsDir)
	}
	return filepath.Join(waitsDir, to), from, nil
}

// offlineServicesDir is the service directory the offline commands work
// in: --services-dir when given, else the system's or the user's.
//
// Dinit-parity (upstream 044b950): in offline mode --services-dir is
// consumed locally (waits-for.d symlink writes), so a relative path must
// be resolved against THIS process's cwd before it is used.
func offlineServicesDir(flagDir string, system bool) string {
	svcDir := flagDir
	if svcDir == "" {
		if system {
			svcDir = "/etc/slinit.d"
		} else if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
			svcDir = xdg + "/slinit.d"
		} else {
			home, err := os.UserHomeDir()
			if err != nil {
				fatal("Cannot determine home directory: %v", err)
			}
			svcDir = home + "/.config/slinit.d"
		}
	}
	if abs, err := filepath.Abs(svcDir); err == nil {
		svcDir = abs
	}
	return svcDir
}

// cmdIsEnabled prints "enabled" or "disabled" and returns the exit
// status, as systemctl is-enabled does: 0 when the service is enabled
// to start with the service it is enabled from (boot, or its
// enable-via), 1 when it is not. 4 is systemd's "no such unit", for a
// name with no service file.
//
// dirs are searched in the daemon's order: the service is the first
// file found, and the service it is enabled from likewise.
func cmdIsEnabled(dirs []string, from, name string) int {
	word, rc, err := isEnabledVerdict(dirs, from, name)
	if word != "" && !quiet {
		fmt.Println(word)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinitctl: is-enabled %s: %v\n", name, err)
	}
	return rc
}

// isEnabledVerdict is is-enabled's answer for name: the word it prints
// ("" when it prints none), its exit status, and the error it reports.
// show's UnitFileState is the same word.
func isEnabledVerdict(dirs []string, from, name string) (word string, rc int, err error) {
	name = serviceName(dirs, name) // foo.service is the service foo
	var lastErr error
	var searched []string // the directories with no such description
	for _, d := range dirs {
		if maskedName(dirs, d, name) != "" {
			return "masked", 1, nil // as systemctl, exit 1
		}
		if _, _, err := offlineDesc(d, name); err != nil {
			if errors.Is(err, errServiceNotFound) {
				searched = append(searched, d)
			} else {
				lastErr = err
			}
			// A file that is there but does not parse is still the
			// service the daemon would pick: report it, do not fall
			// through to a copy further down the list.
			if _, serr := os.Stat(filepath.Join(d, stripServiceArg(name))); serr == nil {
				return "", 4, err
			}
			continue
		}
		link, _, err := offlineLinkPathIn(dirs, d, from, name)
		if err != nil {
			return "", 4, err
		}
		if enableLinkExists(dirs, link, name) {
			return "enabled", 0, nil
		}
		return "disabled", 1, nil
	}
	// No native description: a systemd unit the daemon would load for
	// the name is enabled as a native one is, by the link enable makes
	// (from boot). It used to be "not found" although enable worked.
	found, masked := false, false
	if isEnabledUnitDirs != nil {
		found, masked = findSystemdUnit(name, isEnabledUnitDirs())
	}
	if masked {
		return "masked", 1, nil // as systemctl, exit 1
	}
	if found {
		link, _, err := offlineLinkPathIn(dirs, "", from, name)
		if err != nil {
			return "", 4, err
		}
		if enableLinkExists(dirs, link, name) {
			return "enabled", 0, nil
		}
		return "disabled", 1, nil
	}
	if lastErr == nil {
		// Every directory, not the last one only; and they are the
		// ones on disk, which -p does not change.
		lastErr = fmt.Errorf("service '%s' not found in %s (is-enabled reads these directories, not the daemon; -d DIR names another)",
			name, strings.Join(searched, ", "))
	}
	return "", 4, lastErr
}

// enableLinkExists reports the waits-for.d link of the service to
// there, under its name or with ".service": a link made when
// NAME.service was a name of its own enables the service all the same,
// for the loader reads it as the service NAME.
func enableLinkExists(dirs []string, link, to string) bool {
	if _, err := os.Lstat(link); err == nil {
		return true
	}
	if other := otherEnableLink(dirs, link, to); other != "" {
		_, err := os.Lstat(other)
		return err == nil
	}
	return false
}

// otherEnableLink is where the link of the service to, link, would be
// under its other name, to.service. "" where a real description
// to.service exists in dirs: that is a service of its own, and the link
// of that name enables it, not to.
func otherEnableLink(dirs []string, link, to string) string {
	if strings.HasSuffix(to, ".service") || serviceName(dirs, to+".service") != to {
		return ""
	}
	return link + ".service"
}

// isEnabledUnitDirs is the systemd unit search path of the instance
// slinitctl addresses (main sets it), for is-enabled.
var isEnabledUnitDirs func() []string

// findSystemdUnit reports whether a unit for the service name exists in
// dirs, as the loader's fallback finds it: the first directory holding
// the name decides, and a mask there (a link to /dev/null, or an empty
// file, systemctl mask's two forms) is masked, not a unit further down.
func findSystemdUnit(name string, dirs []string) (found, masked bool) {
	for _, unit := range config.SystemdUnitFileNames(name) {
		for _, d := range dirs {
			p := filepath.Join(d, unit)
			if _, err := os.Lstat(p); err != nil {
				continue
			}
			if config.SystemdUnitMasked(p) {
				return false, true
			}
			fi, err := os.Stat(p)
			return err == nil && fi.Mode().IsRegular(), false
		}
	}
	return false, false
}

// offlineLinkPathIn is offlineLinkPath for a service found in svcDir
// whose enabling service may be in any of dirs.
func offlineLinkPathIn(dirs []string, svcDir, from, to string) (string, string, error) {
	if from == "" {
		if d, _, err := offlineDesc(svcDir, to); err == nil && d.EnableVia != "" {
			from = d.EnableVia
		} else {
			from = "boot"
		}
	}
	var lastErr error
	for _, d := range dirs {
		if _, _, err := offlineDesc(d, from); err != nil {
			lastErr = err
			continue
		}
		return offlineLinkPathFrom(d, from, to)
	}
	return "", "", lastErr
}

// cmdTryRestart restarts a service only if it is started, as systemctl
// try-restart does: a package upgrade's hook restarts what was running
// and leaves alone what the administrator had stopped. `restart` starts
// a stopped service, which is right for a person and wrong for a hook.
// cmdReloadOrRestart is systemctl's reload-or-restart: the service's
// reload (reload-signal or reload-command) when it has one, otherwise a
// restart. try-reload-or-restart does nothing to a service that is not
// started, as try-restart.
func cmdReloadOrRestart(conn net.Conn, name string, try, pin, force, noWait bool) error {
	status, err := getServiceStatus(conn, name)
	if err != nil {
		return err
	}
	if try && status.State != service.StateStarted {
		info("Service '%s' is not started (%s); not reloading or restarting.\n", name, formatState(status.State))
		return nil
	}
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}
	keys := fetchShowKeys(conn, handle, "ReloadSignal", "ExecReload")
	if status.State == service.StateStarted && (keys["ReloadSignal"] != "" || keys["ExecReload"] != "") {
		return cmdReloadSignal(conn, name, noWait)
	}
	if status.State != service.StateStarted {
		return cmdStart(conn, name, pin, noWait)
	}
	return cmdRestart(conn, name, pin, force, false, noWait)
}

func cmdTryRestart(conn net.Conn, name string, pin, force, noWait bool) error {
	status, err := getServiceStatus(conn, name)
	if err != nil {
		return err
	}
	if status.State != service.StateStarted {
		info("Service '%s' is not started (%s); not restarting.\n", name, formatState(status.State))
		return nil
	}
	return cmdRestart(conn, name, pin, force, false, noWait)
}

// offlineEnable creates a waits-for.d symlink (offline mode).
func offlineEnable(svcDir, from, to string) error {
	link, from, err := offlineEnableCheck(svcDir, from, to)
	if err != nil {
		return err
	}
	linkDir := filepath.Dir(link)
	_, statErr := os.Lstat(linkDir)
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		return fmt.Errorf("creating waits-for.d: %w", err)
	}
	// Check if link already exists
	// The link under the other name counts where it is known to be
	// this service's (searchPathWhole).
	dirs, whole := knownPath(svcDir)
	if _, err := os.Lstat(link); err == nil || (whole && enableLinkExists(dirs, link, to)) {
		info("Service '%s' is already enabled (from '%s').\n", to, from)
		return nil
	}
	// Relative symlink to the service file (base name for templates);
	// the loader only reads the link's name.
	target := "../" + stripServiceArg(to)
	if err := os.Symlink(target, link); err != nil {
		return fmt.Errorf("creating symlink: %w", err)
	}
	// The daemon syncs its links too: one made just before a power cut
	// would be gone at the next boot.
	statefile.SyncDir(linkDir)
	if statErr != nil {
		statefile.SyncDir(filepath.Dir(linkDir))
	}
	info("Service '%s' enabled (from '%s').\n", to, from)
	return nil
}

// askSearchPath is learnSearchPath for a command that otherwise needs
// no daemon: it connects for the one question, and a daemon that is not
// there, or does not answer in a second, leaves the path unknown.
func askSearchPath(flagDir, sockPath string) {
	conn, err := connectSocket(sockPath)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	hc, err := versionHandshake(conn)
	if err != nil {
		return
	}
	learnSearchPath(flagDir, hc)
}

// offlineName is the name offline enable and disable act on for the
// name typed: the service's own (foo for foo.service) where the whole
// search path is known, else the name as typed (searchPathWhole).
func offlineName(svcDir, name string) string {
	if dirs, whole := knownPath(svcDir); whole {
		return serviceName(dirs, name)
	}
	return name
}

// offlineEnableCheck is what offlineEnable finds out before it changes
// anything: the link to make, and the service it is made in, or why
// there is none.
func offlineEnableCheck(svcDir, from, to string) (link, fromName string, err error) {
	dirs, _ := knownPath(svcDir)
	if p := maskedName(dirs, svcDir, to); p != "" {
		// As systemctl: "Unit file is masked."
		return "", "", fmt.Errorf("service '%s' is masked (%s); unmask it first", to, p)
	}
	return offlineLinkPath(svcDir, from, to, true)
}

// offlineDisable removes a waits-for.d symlink (offline mode).
func offlineDisable(svcDir, from, to string) error {
	link, from, err := offlineLinkPath(svcDir, from, to, false)
	if err != nil {
		return err
	}
	// And the link under the service's other name, if it was enabled
	// when NAME.service was a name of its own; not where that link may
	// be another service's (searchPathWhole).
	other := false
	dirs, whole := knownPath(svcDir)
	if alt := otherEnableLink(dirs, link, to); whole && alt != "" {
		if err := os.Remove(alt); err == nil {
			other = true
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("removing symlink: %w", err)
		}
	}
	if err := os.Remove(link); err != nil {
		if os.IsNotExist(err) && !other {
			info("Service '%s' is not enabled (from '%s').\n", to, from)
			return nil
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("removing symlink: %w", err)
		}
	}
	statefile.SyncDir(filepath.Dir(link))
	info("Service '%s' disabled (from '%s').\n", to, from)
	return nil
}

// loadServiceHandle sends LoadService and returns the handle.
// warnIfDescriptionChanged queries the service's load-time mod timestamp
// via protocol v6 and compares it with the current file on disk. If the file
// has been modified since it was loaded, a warning is printed to stderr.
func warnIfDescriptionChanged(conn net.Conn, handle uint32, name string) {
	// Query status6 (includes load mod time)
	if err := control.WritePacket(conn, control.CmdServiceStatus6, control.EncodeHandle(handle)); err != nil {
		return
	}
	rply, payload, err := readReply(conn)
	if err != nil || rply != control.RplyServiceStatus {
		return
	}
	status6, err := control.DecodeServiceStatus6(payload)
	if err != nil || status6.LoadModTime == 0 {
		return
	}

	// Query service description directories to find the file on disk
	if err := control.WritePacket(conn, control.CmdQueryServiceDscDir, nil); err != nil {
		return
	}
	rply, payload, err = readReply(conn)
	if err != nil || rply != control.RplyServiceDscDir || len(payload) < 2 {
		return
	}
	count := int(binary.LittleEndian.Uint16(payload))
	off := 2
	// Strip @arg for template lookup
	baseName := name
	if idx := strings.IndexByte(name, '@'); idx >= 0 {
		baseName = name[:idx]
	}
	searchNames := []string{name}
	if baseName != name {
		searchNames = append(searchNames, baseName)
	}
	for i := 0; i < count; i++ {
		if len(payload) < off+2 {
			return
		}
		dirLen := int(binary.LittleEndian.Uint16(payload[off:]))
		off += 2
		if len(payload) < off+dirLen {
			return
		}
		dir := string(payload[off : off+dirLen])
		off += dirLen
		for _, sn := range searchNames {
			fi, err := os.Stat(filepath.Join(dir, sn))
			if err != nil {
				continue
			}
			if fi.ModTime().Unix() != status6.LoadModTime {
				fmt.Fprintf(os.Stderr, "Warning: service description for '%s' has changed since it was loaded. Consider 'slinitctl reload %s'.\n", name, name)
			}
			return
		}
	}
}

// queryStatus6 asks the daemon for the v6 status: the v5 fields (stop
// reason, exec stage, si_code/si_status) and the mtime the service
// description file had at load time. ok is false when the daemon
// predates v6 or the query fails; its LoadModTime is then 0, which
// callers treat as "no stamp available".
func queryStatus6(conn net.Conn, handle uint32) (s6 control.ServiceStatusInfo6, ok bool) {
	if err := control.WritePacket(conn, control.CmdServiceStatus6, control.EncodeHandle(handle)); err != nil {
		return s6, false
	}
	rply, payload, err := readReply(conn)
	if err != nil || rply != control.RplyServiceStatus {
		return s6, false
	}
	s6, err = control.DecodeServiceStatus6(payload)
	return s6, err == nil
}

// stopReasonWords says why a service stopped, from the v5 status: ""
// for a normal stop. list --failed prints the reason's name; status
// says it in words, with the errno or exit status behind it.
func stopReasonWords(s control.ServiceStatusInfo5) string {
	// How the process ended, when it ran: si_code says which of
	// si_status's meanings applies.
	ended := ""
	switch s.SiCode {
	case 1: // CLD_EXITED
		ended = fmt.Sprintf(": exited with status %d", s.SiStatus)
	case 2: // CLD_KILLED
		ended = ": killed by " + signalNameByNum(s.SiStatus)
	case 3: // CLD_DUMPED
		ended = ": killed by " + signalNameByNum(s.SiStatus) + " (core dumped)"
	}
	switch service.StoppedReason(s.StopReason) {
	case service.ReasonNormal:
		return ""
	case service.ReasonExecFailed:
		// The stage is in ExecStage and the errno in the SiCode field.
		why := fmt.Sprintf("could not be run: %s failed with %s (%s)",
			execStageName(s.ExecStage), errnoName(s.SiCode), syscall.Errno(s.SiCode).Error())
		if hint := execErrnoHint(s.ExecStage, s.SiCode); hint != "" {
			why += "; " + hint
		}
		return why
	case service.ReasonFailed:
		return "failed to start" + ended
	case service.ReasonTerminated:
		return "exited after it had started" + ended
	case service.ReasonTimedOut:
		return "timed out while starting"
	case service.ReasonDepFailed:
		return "a dependency failed to start"
	case service.ReasonDepRestart:
		return "stopped because a dependency restarted"
	}
	return stopReasonStr(s.StopReason)
}

// sinceKey is show's timestamp of when a service entered state: ""
// for stopping, which has none.
func sinceKey(state service.ServiceState) string {
	switch state {
	case service.StateStarted:
		return "ActiveEnterTimestamp"
	case service.StateStopped:
		return "InactiveEnterTimestamp"
	case service.StateStarting:
		return "StartRequestTimestamp"
	}
	return ""
}

// sinceText is since when the service has been in state, from the
// timestamps show carries, and how long ago: "" when there is none for
// the state (a service never stopped, or stopping).
func sinceText(state service.ServiceState, keys map[string]string, now time.Time) string {
	key := sinceKey(state)
	t, err := time.Parse(time.RFC3339, keys[key])
	if key == "" || err != nil {
		return ""
	}
	ago := now.Sub(t).Truncate(time.Second)
	switch {
	case ago < 0:
		ago = 0
	case ago >= time.Minute:
		return fmt.Sprintf("%s (%s ago)", keys[key], formatUptime(ago))
	}
	return fmt.Sprintf("%s (%ds ago)", keys[key], int(ago.Seconds()))
}

// resolveServiceDescFile queries the daemon's configured service description
// dirs and returns the first path that resolves to an on-disk file for the
// given service name (falling back to the base name for `svc@arg` templates).
// The second return value reports whether the file's current mtime differs
// from loadModTime (0 disables the check — used when the v6 path was
// unavailable). Returns ok=false when no candidate file exists.
func resolveServiceDescFile(conn net.Conn, name string, loadModTime int64) (path string, modified, ok bool) {
	if err := control.WritePacket(conn, control.CmdQueryServiceDscDir, nil); err != nil {
		return "", false, false
	}
	rply, payload, err := readReply(conn)
	if err != nil || rply != control.RplyServiceDscDir || len(payload) < 2 {
		return "", false, false
	}
	count := int(binary.LittleEndian.Uint16(payload))
	off := 2
	baseName := name
	if idx := strings.IndexByte(name, '@'); idx >= 0 {
		baseName = name[:idx]
	}
	searchNames := []string{name}
	if baseName != name {
		searchNames = append(searchNames, baseName)
	}
	for i := 0; i < count; i++ {
		if len(payload) < off+2 {
			return "", false, false
		}
		dirLen := int(binary.LittleEndian.Uint16(payload[off:]))
		off += 2
		if len(payload) < off+dirLen {
			return "", false, false
		}
		dir := string(payload[off : off+dirLen])
		off += dirLen
		for _, sn := range searchNames {
			candidate := filepath.Join(dir, sn)
			fi, err := os.Stat(candidate)
			if err != nil {
				continue
			}
			mod := loadModTime != 0 && fi.ModTime().Unix() != loadModTime
			return candidate, mod, true
		}
	}
	return "", false, false
}

func loadServiceHandle(conn net.Conn, name string) (uint32, error) {
	nameData := control.EncodeServiceName(name)
	if err := control.WritePacket(conn, control.CmdLoadService, nameData); err != nil {
		return 0, fmt.Errorf("write error: %w", err)
	}

	rply, payload, err := readReply(conn)
	if err != nil {
		return 0, fmt.Errorf("read error: %w", err)
	}

	switch rply {
	case control.RplyServiceRecord:
		if len(payload) < 6 {
			return 0, fmt.Errorf("invalid service record reply")
		}
		handle := binary.LittleEndian.Uint32(payload[1:5])
		return handle, nil
	case control.RplyNoService:
		// A daemon since this release names a missing dependency in a
		// trailing block; without one, the service itself was not found.
		// The service under its own name (foo for foo.service) is not
		// something it depends on.
		if dep, _, derr := control.DecodeServiceName(payload); derr == nil && dep != "" && dep != name &&
			dep != serviceName(maskSearchDirs, name) {
			if where := maskedIn(dep); where != "" {
				return 0, fmt.Errorf("service '%s' could not be loaded: '%s', which it depends on, is masked (%s links to /dev/null)", name, dep, where)
			}
			return 0, fmt.Errorf("service '%s' could not be loaded: '%s', which it depends on, was not found", name, dep)
		}
		if where := maskedIn(name); where != "" {
			return 0, fmt.Errorf("service '%s' is masked (%s links to /dev/null; slinitctl unmask %s)", name, where,
				serviceName(maskSearchDirs, name))
		}
		return 0, fmt.Errorf("service '%s' not found", name)
	case control.RplyServiceDescErr:
		return 0, fmt.Errorf("service '%s' has a description error%s", name, loadReason(payload))
	case control.RplyServiceLoadErr2:
		return 0, fmt.Errorf("service '%s' could not be loaded%s", name, loadReason(payload))
	case control.RplyServiceLoadErr:
		return 0, fmt.Errorf("service '%s' load error%s", name, loadReason(payload))
	case control.RplyBadReq:
		// The daemon refuses a name that is no service name. The usual
		// one is a shell pattern, which systemctl would expand.
		if strings.ContainsAny(name, "*?[") {
			return 0, fmt.Errorf("'%s' is not a service name: this command takes no pattern (slinitctl list-units '%s' lists the services it matches)", name, name)
		}
		return 0, fmt.Errorf("'%s' is not a valid service name", name)
	default:
		return 0, fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
}

func cmdList(conn net.Conn) error {
	// The reply is one packet per service, which ReadPacket takes in two
	// reads each: read the stream through a buffer. Bytes it reads past
	// RplyListDone are dropped with it, and nothing reads conn after a
	// list.
	entries, err := listServiceEntries(bufferedConn{conn, bufio.NewReaderSize(conn, 64<<10)})
	if err != nil {
		return err
	}
	for _, entry := range entries {
		fmt.Fprintln(&stdout, listLine(entry, ""))
	}
	return nil
}

// listLine is a service's line in list: its state, then lead (the tree's
// branch, for list --tree) and its name.
func listLine(e control.SvcInfoEntry, lead string) string {
	return fmt.Sprintf("[%s] %s%s%s", paint(stateColor(e.State), formatIndicator(e)), lead, e.Name, formatSuffix(e))
}

// bufferedConn is a net.Conn whose reads go through r.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// formatIndicator renders the dinit-style 8-char service state indicator.
//
// Layout: 3 chars (started zone) + 2 chars (arrow zone) + 3 chars (stopped zone)
//
// Examples:
//
//	[+]       started, marked active
//	{+}       started, dependency only
//	     {-}  stopped, dependency only
//	[ ]<<     starting, marked active
//	{ }<<     starting, dependency only
//	   >>{ }  stopping, dependency only
//	   <<{ }  starting, but will stop after
//	{ }>>     stopping, but will restart
func formatIndicator(e control.SvcInfoEntry) string {
	active := e.Flags&control.StatusFlagMarkedActive != 0
	open, close := byte('{'), byte('}')
	if active {
		open, close = '[', ']'
	}

	var buf [8]byte
	for i := range buf {
		buf[i] = ' '
	}

	switch e.State {
	case service.StateStarted:
		// Symbol at left (started) position
		buf[0] = open
		buf[1] = '+'
		buf[2] = close

	case service.StateStopped:
		// Symbol at right (stopped) position
		buf[5] = open
		buf[6] = '-'
		buf[7] = close

	case service.StateStarting:
		// Arrow pointing left (<<)
		buf[3] = '<'
		buf[4] = '<'
		if e.TargetState == service.StateStarted {
			// Target bracket at left (started) position
			buf[0] = open
			buf[1] = ' '
			buf[2] = close
		} else {
			// Starting but will stop: target bracket at right (stopped) position
			buf[5] = open
			buf[6] = ' '
			buf[7] = close
		}

	case service.StateStopping:
		// Arrow pointing right (>>)
		buf[3] = '>'
		buf[4] = '>'
		if e.TargetState == service.StateStopped {
			// Target bracket at right (stopped) position
			buf[5] = open
			buf[6] = ' '
			buf[7] = close
		} else {
			// Stopping but will restart: target bracket at left (started) position
			buf[0] = open
			buf[1] = ' '
			buf[2] = close
		}
	}

	return string(buf[:])
}

// formatSuffix returns extra info like (pid: N) or (has console).
func formatSuffix(e control.SvcInfoEntry) string {
	hasPID := e.PID > 0
	hasCon := e.Flags&control.StatusFlagHasConsole != 0
	if !hasPID && !hasCon {
		return ""
	}
	var b strings.Builder
	b.WriteString(" (")
	if hasPID {
		b.WriteString("pid: ")
		b.WriteString(strconv.FormatInt(int64(e.PID), 10))
		if hasCon {
			b.WriteString(", ")
		}
	}
	if hasCon {
		b.WriteString("has console")
	}
	b.WriteByte(')')
	return b.String()
}

func cmdStart(conn net.Conn, name string, pin bool, noWait bool) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	warnIfDescriptionChanged(conn, handle, name)

	payload := encodeStartStopFlags(handle, pin, false)
	if err := control.WritePacket(conn, control.CmdStartService, payload); err != nil {
		return err
	}

	rply, _, err := readReplyWithProgress(conn, fmt.Sprintf("starting %s", name))
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		// ACK only says the request was accepted: the daemon writes it
		// straight after queueing the start, before the service has
		// gone anywhere. Wait for the outcome unless the caller opted
		// out, so `slinitctl start foo && ...` means what it reads
		// like. dinitctl has always done this; matching it is also the
		// fix for the systemd#6478 shape, where the CLI reported
		// success for a start that ended in failure.
		if noWait {
			info("Service '%s' started.\n", name)
			return nil
		}
		if err := awaitStartOutcome(conn, handle, name); err != nil {
			return err
		}
		info("Service '%s' started.\n", name)
	case control.RplyAlreadySS:
		info("Service '%s' is already started.\n", name)
	case control.RplyPinnedStopped:
		return fmt.Errorf("service '%s' is pinned stopped", name)
	case control.RplyManualRefused:
		return fmt.Errorf("service '%s' refuses manual start (refuse-manual-start = yes)", name)
	case control.RplyShuttingDown:
		return fmt.Errorf("system is shutting down")
	case control.RplyNoService:
		// A loaded service masked since (the daemon reads the mask).
		return fmt.Errorf("service '%s' is masked (%s links to /dev/null; slinitctl unmask %s)", name, maskedIn(name), serviceName(maskSearchDirs, name))
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	return nil
}

// awaitStartOutcome blocks until the service this handle refers to
// reaches a terminal state, and turns a failed start into an error so
// the process exit code carries it.
//
// The events are already on the wire: allocHandle auto-subscribes, and
// readReply has simply been discarding them. We read them directly here
// rather than through readReply for that reason.
//
// A start that is cancelled, or that ends with the service stopped,
// counts as a failure — those are the two ways "it did not come up"
// reaches us besides an explicit FailedStart.
func awaitStartOutcome(conn net.Conn, handle uint32, name string) error {
	// Events that arrived before the command reply were stashed by
	// readReply; check those first.
	if event, ok := takeServiceEvent(handle, endsStart); ok {
		return startOutcomeFor(event, name)
	}

	if waitTimeout > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(waitTimeout))
		defer conn.SetReadDeadline(time.Time{})
	}
	for {
		rply, payload, err := control.ReadPacket(conn)
		if err != nil {
			// The daemon went away mid-start, or the read deadline
			// fired. Report it rather than claiming success.
			return fmt.Errorf("waiting for '%s' to start: %w", name, err)
		}
		if rply != control.InfoServiceEvent5 && rply != control.InfoServiceEvent {
			continue
		}
		recordServiceEvent(rply, payload)
		if event, ok := takeServiceEvent(handle, endsStart); ok {
			return startOutcomeFor(event, name)
		}
	}
}

// awaitStopOutcome blocks until the service this handle refers to has
// stopped, and turns a cancelled stop (something started it again) into an
// error, the counterpart of awaitStartOutcome.
//
// It returns on the v4 Stopped packet, never the v5 one. The daemon writes
// each transition as v5 then v4, so returning on v5 would leave the v4 on
// the wire, and restart, which goes on to wait for its start on this same
// connection, would read that as "stopped instead of starting".
func awaitStopOutcome(conn net.Conn, handle uint32, name string) error {
	if done, err := takeStopOutcome(handle, name); done {
		return err
	}
	if waitTimeout > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(waitTimeout))
		defer conn.SetReadDeadline(time.Time{})
	}
	for {
		rply, payload, err := control.ReadPacket(conn)
		if err != nil {
			return fmt.Errorf("waiting for '%s' to stop: %w", name, err)
		}
		if rply != control.InfoServiceEvent5 && rply != control.InfoServiceEvent {
			continue
		}
		recordServiceEvent(rply, payload)
		if done, err := takeStopOutcome(handle, name); done {
			return err
		}
	}
}

// takeStopOutcome consumes the recorded event that ends a stop, if there
// is one yet: a cancelled stop, or a Stopped whose v4 packet has been read.
func takeStopOutcome(handle uint32, name string) (done bool, err error) {
	for i, p := range pendingEvents {
		if p.handle != handle {
			continue
		}
		switch {
		case p.event == control.SvcEventStopCancelled:
			err = fmt.Errorf("stop of service '%s' was cancelled", name)
		case p.event == control.SvcEventStopped && p.v4:
		default:
			continue
		}
		pendingEvents = append(pendingEvents[:i], pendingEvents[i+1:]...)
		return true, err
	}
	return false, nil
}

// startOutcomeFor maps a terminal service event to the CLI's verdict.
func startOutcomeFor(event uint8, name string) error {
	switch event {
	case control.SvcEventFailedStart:
		return fmt.Errorf("service '%s' failed to start", name)
	case control.SvcEventStartCancelled:
		return fmt.Errorf("start of service '%s' was cancelled", name)
	case control.SvcEventStopped:
		return fmt.Errorf("service '%s' stopped instead of starting", name)
	default: // SvcEventStarted
		return nil
	}
}

// pendingEvents holds terminal service events seen while reading for
// something else. slinitctl is a short-lived, single-threaded CLI, so a
// package-level queue is the whole mechanism — it exists only to bridge
// the gap between readReply and a later wait on the same connection.
var pendingEvents []pendingEvent

type pendingEvent struct {
	handle uint32
	event  uint8
	v4     bool // the transition's v4 packet, its last, has been read
	again  bool // the service was to start again when it was sent
}

// endsStart reports whether a recorded event ends a start attempt. A
// Stopped does not when the service starts again after it: a start asked
// for during a stop begins once that stop is over.
func endsStart(p pendingEvent) bool {
	return isStartOutcome(p.event) && !(p.event == control.SvcEventStopped && p.again)
}

// isStartOutcome reports whether an event ends a start attempt.
// Stop-cancelled is what starting a stopping service begins with, not how
// it ends.
func isStartOutcome(event uint8) bool {
	switch event {
	case control.SvcEventStarted, control.SvcEventFailedStart,
		control.SvcEventStartCancelled, control.SvcEventStopped:
		return true
	}
	return false
}

// isOutcomeEvent reports whether an event can end a start or a stop. The
// pressure events (SvcEventPressure*) are informational and must not be
// mistaken for an outcome.
func isOutcomeEvent(event uint8) bool {
	return isStartOutcome(event) || event == control.SvcEventStopCancelled
}

func recordServiceEvent(rply uint8, payload []byte) {
	var handle uint32
	var event uint8
	var err error
	var target service.ServiceState
	if rply == control.InfoServiceEvent5 {
		var st control.ServiceStatusInfo5
		handle, event, st, err = control.DecodeServiceEvent5(payload)
		target = st.TargetState
	} else {
		var st control.ServiceStatusInfo
		handle, event, st, err = control.DecodeServiceEvent(payload)
		target = st.TargetState
	}
	if err != nil || !isOutcomeEvent(event) {
		return
	}
	v4 := rply == control.InfoServiceEvent
	// The daemon sends v5 and v4 for the same transition; one entry per
	// (handle, event) pair is enough. The last one says what comes next.
	again := target == service.StateStarted
	for i := range pendingEvents {
		if p := &pendingEvents[i]; p.handle == handle && p.event == event {
			p.v4 = p.v4 || v4
			p.again = again
			return
		}
	}
	pendingEvents = append(pendingEvents, pendingEvent{handle, event, v4, again})
}

// takeServiceEvent removes and returns the first recorded event for the
// handle that accept admits, if any.
func takeServiceEvent(handle uint32, accept func(pendingEvent) bool) (uint8, bool) {
	for i, p := range pendingEvents {
		if p.handle == handle && accept(p) {
			pendingEvents = append(pendingEvents[:i], pendingEvents[i+1:]...)
			return p.event, true
		}
	}
	return 0, false
}

func cmdWake(conn net.Conn, name string) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	if err := control.WritePacket(conn, control.CmdWakeService, control.EncodeHandle(handle)); err != nil {
		return err
	}

	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		info("Service '%s' woken.\n", name)
	case control.RplyAlreadySS:
		info("Service '%s' is already started.\n", name)
	case control.RplyNAK:
		return fmt.Errorf("service '%s' has no active dependents, cannot wake", name)
	case control.RplyShuttingDown:
		return fmt.Errorf("system is shutting down")
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	return nil
}

func cmdRelease(conn net.Conn, name string) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	if err := control.WritePacket(conn, control.CmdReleaseService, control.EncodeHandle(handle)); err != nil {
		return err
	}

	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		info("Service '%s' released.\n", name)
	case control.RplyAlreadySS:
		info("Service '%s' is already stopped.\n", name)
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	return nil
}

func cmdStop(conn net.Conn, name string, pin bool, force bool, ignoreUnstarted bool, noWait bool) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	// What depends on it and runs: a stop takes those down with it, and
	// the ones that did are named after it. Not asked with --no-wait,
	// which does not see the outcome, nor when nothing is printed.
	var running []uint32
	if !noWait && !quiet {
		running = runningDependents(conn, handle)
	}

	payload := encodeStartStopFlags(handle, pin, force)
	rply, err := sendStop(conn, handle, name, payload, force)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		// As for start: ACK only says the request was accepted, and a
		// service may take its whole stop-timeout to go. Wait, so
		// `slinitctl stop foo && ...` means what it reads like.
		if !noWait {
			if err := awaitStopOutcome(conn, handle, name); err != nil {
				return err
			}
		}
		info("Service '%s' stopped.\n", name)
		// Dependents stop before what they depend on, so by now the
		// ones taken down are stopped.
		var also []string
		for _, h := range running {
			if st, err := statusOfHandle(conn, h); err == nil && st.State == service.StateStopped {
				if n, err := handleName(conn, h); err == nil {
					also = append(also, n)
				}
			}
		}
		if len(also) > 0 {
			sort.Strings(also)
			info("Also stopped: %s\n", strings.Join(also, ", "))
		}
	case control.RplyAlreadySS:
		info("Service '%s' is already stopped.\n", name)
	case control.RplyPinnedStarted:
		return pinnedRefusal("", name, force)
	case control.RplyManualRefused:
		return fmt.Errorf("service '%s' refuses manual stop (refuse-manual-stop = yes) — use --force to override", name)
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	return nil
}

// sendStop sends a stop request and reads its reply. With --force, a
// refusal because the service is pinned started is answered as the
// operator asked for: the pin is removed (CmdUnpinService, which also
// drops the persisted intent) and the stop sent again, once. The daemon
// keeps refusing a forced stop of a pinned service, as dinit does, so
// dinitctl and the protocol are unchanged; it is slinitctl's --force
// that means "pins and all". A pin carried down from a pinned dependent
// is that dependent's and is not removed: the second refusal says so.
// runningDependents are the services that depend on handle, directly
// or through one another, by an edge of any kind, and are started or
// starting. Best effort: what was found before a query failed (a dinit
// daemon answers none).
func runningDependents(conn net.Conn, handle uint32) []uint32 {
	var out []uint32
	seen := map[uint32]bool{handle: true}
	for queue := []uint32{handle}; len(queue) > 0; queue = queue[1:] {
		deps, err := queryAllDependents(conn, queue[0])
		if err != nil {
			return out
		}
		for _, d := range deps {
			if seen[d] {
				continue
			}
			seen[d] = true
			st, err := statusOfHandle(conn, d)
			if err != nil || (st.State != service.StateStarted && st.State != service.StateStarting) {
				continue // a stopped one's dependents cannot be running on it
			}
			out = append(out, d)
			queue = append(queue, d)
		}
	}
	return out
}

// statusOfHandle is the v1 status of an already-loaded handle.
func statusOfHandle(conn net.Conn, h uint32) (control.ServiceStatusInfo, error) {
	if err := control.WritePacket(conn, control.CmdServiceStatus, control.EncodeHandle(h)); err != nil {
		return control.ServiceStatusInfo{}, err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return control.ServiceStatusInfo{}, err
	}
	if rply != control.RplyServiceStatus {
		return control.ServiceStatusInfo{}, fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	return control.DecodeServiceStatus(payload)
}

func sendStop(conn net.Conn, handle uint32, name string, payload []byte, force bool) (uint8, error) {
	if err := control.WritePacket(conn, control.CmdStopService, payload); err != nil {
		return 0, err
	}
	rply, _, err := readReplyWithProgress(conn, fmt.Sprintf("stopping %s", name))
	if err != nil || rply != control.RplyPinnedStarted || !force {
		return rply, err
	}
	if err := control.WritePacket(conn, control.CmdUnpinService, control.EncodeHandle(handle)); err != nil {
		return 0, err
	}
	if r, _, err := readReply(conn); err != nil {
		return 0, err
	} else if r != control.RplyACK {
		return rply, nil
	}
	info("Service '%s' unpinned (--force).\n", name)
	if err := control.WritePacket(conn, control.CmdStopService, payload); err != nil {
		return 0, err
	}
	rply, _, err = readReplyWithProgress(conn, fmt.Sprintf("stopping %s", name))
	return rply, err
}

// pinnedRefusal explains a PinnedStarted reply; verb is "" for stop.
func pinnedRefusal(verb, name string, force bool) error {
	prefix := ""
	if verb != "" {
		prefix = verb + ": "
	}
	if force {
		// --force removed the service's own pin and was refused again.
		return fmt.Errorf("%sservice '%s' is held by a service depending on it that is pinned started: unpin that one (see slinitctl dependents %s)", prefix, name, name)
	}
	return fmt.Errorf("%sservice '%s' is pinned started, or a service depending on it is: unpin it, or use --force", prefix, name)
}

func cmdRestart(conn net.Conn, name string, pin bool, force bool, ignoreUnstarted bool, noWait bool) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	warnIfDescriptionChanged(conn, handle, name)

	// Stop first, saying that a start follows, so that what a restart keeps is
	// kept. An older daemon ignores the flag.
	stopPayload := encodeStartStopFlags(handle, false, force)
	if len(stopPayload) < 5 {
		stopPayload = append(stopPayload, 0)
	}
	stopPayload[4] |= stopFlagRestarting
	rply, err := sendStop(conn, handle, name, stopPayload, force)
	if err != nil {
		return err
	}
	if rply != control.RplyACK && rply != control.RplyAlreadySS {
		if ignoreUnstarted && rply == control.RplyAlreadySS {
			// already stopped, proceed
		} else {
			return restartStopRefusal(name, rply, force)
		}
	}
	if rply == control.RplyACK && !noWait {
		if err := awaitStopOutcome(conn, handle, name); err != nil {
			return err
		}
	}
	// What the stop reported is over; the start's outcome comes next, and
	// a StartCancelled left from the stop must not be read as that.
	pendingEvents = nil

	// Then start
	startPayload := encodeStartStopFlags(handle, pin, false)
	if err := control.WritePacket(conn, control.CmdStartService, startPayload); err != nil {
		return err
	}
	rply, _, err = readReplyWithProgress(conn, fmt.Sprintf("starting %s", name))
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		if !noWait {
			if err := awaitStartOutcome(conn, handle, name); err != nil {
				return err
			}
		}
		info("Service '%s' restarted.\n", name)
	case control.RplyAlreadySS:
		// Something else that wants it started it after the stop.
		info("Service '%s' restarted.\n", name)
	case control.RplyShuttingDown:
		return fmt.Errorf("system is shutting down")
	case control.RplyManualRefused:
		return fmt.Errorf("service '%s' refuses manual start (refuse-manual-start = yes); it is stopped, and starts as a dependency of another service", name)
	case control.RplyPinnedStopped:
		return fmt.Errorf("service '%s' is pinned stopped", name)
	default:
		return fmt.Errorf("start failed: reply %s", control.ReplyWord(rply))
	}
	return nil
}

// extractLongFlag strips -l / --long / --full from cmdArgs and reports
// whether any of them appeared. Kept lightweight (no full flag parser)
// because slinitctl's convention is positional args + a small mixed
// bag of short flags per subcommand, not a global getopt table.
func extractLongFlag(args []string) (bool, []string) {
	long := false
	out := args[:0]
	for _, a := range args {
		switch a {
		case "-l", "--long", "--full":
			long = true
		default:
			out = append(out, a)
		}
	}
	return long, out
}

func cmdStatus(conn net.Conn, name string, long bool) error {
	return cmdStatusN(conn, name, long, defaultStatusLines)
}

// defaultStatusLines is how many log lines status shows without -n.
const defaultStatusLines = 10

// parseLinesFlag takes status's -n/--lines N out of args.
func parseLinesFlag(args []string) (n int, rest []string, err error) {
	n = defaultStatusLines
	for i := 0; i < len(args); i++ {
		a := args[i]
		var v string
		switch {
		case a == "-n" || a == "--lines":
			if i+1 >= len(args) {
				return 0, nil, usagef("status: %s requires a number of lines", a)
			}
			i++
			v = args[i]
		case strings.HasPrefix(a, "--lines="):
			v = a[len("--lines="):]
		case strings.HasPrefix(a, "-n") && len(a) > 2:
			v = a[2:]
		default:
			rest = append(rest, a)
			continue
		}
		if n, err = strconv.Atoi(v); err != nil || n < 0 {
			return 0, nil, usagef("status: -n/--lines takes a number of lines, 0 or more, not %q", v)
		}
	}
	return n, rest, nil
}

// cmdStatusN is status of one service, with the last lines log lines.
func cmdStatusN(conn net.Conn, name string, long bool, lines int) error {
	v, err := gatherStatus(conn, name)
	if err != nil {
		return err
	}
	printStatusText(&stdout, v)

	// systemctl-style extras: cgroup tree + recent journal. Both are
	// best-effort — no error is fatal because status still worked, and
	// the state/PID lines above are the authoritative wire truth.
	if v.PID != 0 {
		printProcesses(&stdout, v.PID, v.show.value("ControlGroup"), "/sys/fs/cgroup", "/proc")
	}
	// The log: the journal's, else the buffer catlog prints. A service
	// that keeps neither, and runs a process that has output to keep,
	// says so in a line, rather than leaving the operator to wonder
	// whether it printed nothing.
	if lines > 0 && !printRecentJournal(name, lines) {
		if !printBufferedLog(conn, v.handle, lines) && canBeSkipped(v.svcType) {
			fmt.Fprintln(&stdout, "  Log:     none kept for status to show (log-type = buffer, or file with logfile = /path, keeps one)")
		}
	}

	// -l/--long: append every configured field as a Details: block,
	// mirroring status5's -l behaviour so the two commands stay
	// symmetric. Uses the same CmdServiceShow wire as `slinitctl show`.
	if long {
		if body, ok := v.show.get(); ok {
			fmt.Fprintln(&stdout)
			fmt.Fprintln(&stdout, "  Details:")
			for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
				fmt.Fprintf(&stdout, "    %s\n", line)
			}
		}
	}
	return nil
}

// statusView is what status says of a service: the text renderer
// (printStatusText) and status --json read the same fields. The JSON
// names are an interface (STABILITY.md): not removed or renamed.
type statusView struct {
	Name         string `json:"name"`
	File         string `json:"file,omitempty"`
	FileModified *bool  `json:"file_modified,omitempty"` // with file only
	Description  string `json:"description,omitempty"`
	Author       string `json:"author,omitempty"`
	Version      string `json:"version,omitempty"`
	Usage        string `json:"usage,omitempty"`
	// State is is-active's word: active, inactive, failed, activating
	// or deactivating; SlinitState slinit's own (started, stopped, ...).
	State       string `json:"state"`
	SlinitState string `json:"slinit_state"`
	Target      string `json:"target"`
	Type        string `json:"type,omitempty"`  // left out when the read-only socket cannot tell (asked by an alias)
	Since       string `json:"since,omitempty"` // RFC 3339, UTC
	StopReason  string `json:"stop_reason,omitempty"`
	Reason      string `json:"reason,omitempty"`
	PID         int    `json:"pid,omitempty"`
	// What the daemon said with sd_notify, and the managed-oom kills.
	StatusText        string         `json:"status_text,omitempty"`
	StatusErrno       int            `json:"status_errno,omitempty"`
	StatusBusError    string         `json:"status_bus_error,omitempty"`
	OOMKills          uint64         `json:"oom_kills,omitempty"`
	OOMLastKill       string         `json:"oom_last_kill,omitempty"`
	OOMLastKillReason string         `json:"oom_last_kill_reason,omitempty"`
	ExitStatus        int            `json:"exit_status,omitempty"`
	BundleMembers     []bundleMember `json:"bundle_members,omitempty"`
	Skipped           *bool          `json:"skipped,omitempty"` // nil over the read-only socket: it cannot tell
	SkipReason        string         `json:"skip_reason,omitempty"`

	// For the text renderer and the extras.
	svcType   service.ServiceType
	state     service.ServiceState
	sinceText string
	handle    uint32
	show      *lazyShow
}

type bundleMember struct {
	Name  string `json:"name"`
	State string `json:"slinit_state"` // as the text prints it, "?" unknown
}

// isActiveWord is is-active's word for a service in state: activeWord,
// asking for the failure verdict only of a stopped service, the one
// state where it changes the word.
func isActiveWord(state service.ServiceState, failed func() bool) string {
	return activeWord(state, state == service.StateStopped && failed())
}

// activeWord is is-active's word for a state.
func activeWord(state service.ServiceState, failed bool) string {
	switch state {
	case service.StateStarted:
		return "active"
	case service.StateStarting:
		return "activating"
	case service.StateStopping:
		return "deactivating"
	}
	if failed {
		return "failed"
	}
	return "inactive"
}

// gatherStatus asks the daemon what status prints of name.
func gatherStatus(conn net.Conn, name string) (statusView, error) {
	v := statusView{Skipped: new(bool)}
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return v, err
	}
	// Asked for as foo.service, the service is foo: say which service
	// this is the status of, under the name every list has it.
	if strings.HasSuffix(name, ".service") {
		if n := queryHandleName(conn, handle); n != "" {
			name = n
		}
	}

	if err := control.WritePacket(conn, control.CmdServiceStatus, control.EncodeHandle(handle)); err != nil {
		return v, err
	}

	rply, payload, err := readReply(conn)
	if err != nil {
		return v, err
	}

	if rply != control.RplyServiceStatus {
		return v, fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}

	status, err := control.DecodeServiceStatus(payload)
	if err != nil {
		return v, err
	}
	// The show body, asked for once and only when a line below needs it:
	// status is timed (perf case 900). Since: needs it for every service
	// that has a timestamp: for an internal service, which asked for none
	// before, the median of `status boot` went from 1500/1399/1381us to
	// 1581/1429/1399us (three runs of 200, interleaved with the old
	// binary, private instance, 4.15.0 development), inside the spread.
	show := &lazyShow{conn: conn, handle: handle}
	v.Name, v.handle, v.show, v.state = name, handle, show, status.State

	// Fetch the v6 status separately: its load-time mod stamp renders
	// "(modified since loaded)" without giving up the PID/Type/Exit
	// columns that only ride the v1 status wire (dinit-parity a94ef73),
	// and its stop reason says why a stopped service stopped.
	s6, haveS6 := queryStatus6(conn, handle)

	// Show the description file path + modification marker, dinit-parity
	// e099aa4 + a94ef73. Skip on error so init.d/synthesized services
	// don't print a bogus "File:" line.
	if sdfPath, modified, ok := resolveServiceDescFile(conn, name, s6.LoadModTime); ok {
		v.File, v.FileModified = sdfPath, &modified
	}
	if desc, err := fetchDescription(conn, handle); err == nil {
		v.Description = desc
	}
	if author, version, usage, err := fetchMetadata(conn, handle); err == nil {
		v.Author, v.Version, v.Usage = author, version, usage
	}
	v.State = activeWord(status.State, haveS6 && control.StatusShowsFailure(s6.ServiceStatusInfo5))
	v.SlinitState = strings.ToLower(formatState(status.State))
	v.Target = formatTarget(status.TargetState)
	v.Type, v.svcType = status.SvcType.String(), status.SvcType
	stamps := show.keys("StartRequestTimestamp", "ActiveEnterTimestamp", "InactiveEnterTimestamp")
	v.sinceText = sinceText(status.State, stamps, time.Now())
	if t, err := time.Parse(time.RFC3339, stamps[sinceKey(status.State)]); err == nil {
		v.Since = t.UTC().Format(time.RFC3339)
	}
	if haveS6 && status.State == service.StateStopped {
		if why := stopReasonWords(s6.ServiceStatusInfo5); why != "" {
			v.Reason, v.StopReason = why, stopReasonStr(s6.StopReason)
		}
	}
	if status.Flags&control.StatusFlagHasPID != 0 {
		v.PID = int(status.PID)
	}
	// What the daemon said of itself with sd_notify (STATUS=, ERRNO=), as
	// systemctl status prints it: while it runs, and after it failed,
	// when the error is the point (it is kept until the next start). A
	// service stopped normally costs no round-trip.
	if status.Flags&control.StatusFlagHasPID != 0 ||
		(status.State == service.StateStopped && (status.Flags&control.StatusFlagStartFailed != 0 || status.ExitStatus != 0)) {
		keys := show.keys("StatusText", "StatusErrno", "StatusBusError",
			"ManagedOOMKills", "ManagedOOMLastKillTimestamp", "ManagedOOMLastKillReason")
		v.StatusText = keys["StatusText"]
		if e, err := strconv.Atoi(keys["StatusErrno"]); err == nil && e > 0 {
			v.StatusErrno = e
		}
		v.StatusBusError = keys["StatusBusError"]
		// The managed-oom monitor's kills, as systemctl status prints
		// systemd-oomd's: the last one, and how many there were.
		if n, err := strconv.ParseUint(keys["ManagedOOMKills"], 10, 64); err == nil && n > 0 {
			v.OOMKills, v.OOMLastKill, v.OOMLastKillReason = n, keys["ManagedOOMLastKillTimestamp"], keys["ManagedOOMLastKillReason"]
		}
	}
	// -1 is the wire's "no exit status": running, killed by a signal,
	// or never run (the Reason line says which).
	if status.ExitStatus > 0 {
		v.ExitStatus = int(status.ExitStatus)
	}

	// Bundle rendering: when the service is an s6-rc-style bundle the
	// members list is non-empty, so we fetch each member's state and
	// print a small tabular section. Non-bundle services get an empty
	// list back and this block is silent.
	if members, err := fetchBundleMembers(conn, handle); err == nil {
		for _, m := range members {
			memberState := "?"
			if s, err := getServiceStatus(conn, m); err == nil {
				memberState = formatState(s.State)
			}
			v.BundleMembers = append(v.BundleMembers, bundleMember{m, memberState})
		}
	}

	// A service skipped by an unmet condition-* reports STARTED with no
	// process, which is systemd's ConditionXxx semantics but leaves the
	// operator unable to tell it from a service that ran and finished.
	// Nothing in the status wire says "skipped", so it is read from
	// `show`.
	//
	// The type test is not belt-and-braces, it is the whole point. Only
	// process, scripted and bgprocess call CheckPredicates, so an
	// internal or triggered service can never have been skipped — and
	// every internal service is STARTED with no PID, which is exactly
	// the shape the first two conditions match. Without the type test
	// this asks `show` a question with a known answer on every
	// `slinitctl status` of a milestone: measured on ceres as 2.34ms
	// against 1.15ms for the v5 status path.
	//
	// "half of it this round-trip" is what this comment used to claim,
	// and perf case 900 has since measured it: the round-trip was worth
	// about 0.1ms, not the ~0.6ms half the gap would have been. For an
	// internal service the gap is almost entirely
	// printRecentJournal's fork+exec — 1.08ms of a 1.08ms gap, against
	// 1.16ms for that spawn timed on its own. (A service with a live
	// PID also walks the cgroup tree, which an internal one skips, but
	// three runs of case 900 put that below what it can resolve — the
	// sign did not settle, so there is no figure to quote.) This test
	// is still worth keeping, because asking a
	// question with a known answer is wrong regardless of what it
	// costs, but it is not where the time went.
	if canBeSkipped(status.SvcType) &&
		status.State == service.StateStarted &&
		status.Flags&control.StatusFlagHasPID == 0 {
		*v.Skipped, v.SkipReason = show.value("StartSkipped") == "yes", show.value("StartSkipReason")
	}
	return v, nil
}

// printStatusText is status's text, from what gatherStatus found.
func printStatusText(w io.Writer, v statusView) {
	fmt.Fprintf(w, "Service: %s\n", v.Name)
	if v.File != "" {
		if *v.FileModified {
			fmt.Fprintf(w, "  File:    %s (modified since loaded)\n", v.File)
		} else {
			fmt.Fprintf(w, "  File:    %s\n", v.File)
		}
	}
	if v.Description != "" {
		fmt.Fprintf(w, "  Description: %s\n", v.Description)
	}
	if v.Author != "" {
		fmt.Fprintf(w, "  Author:  %s\n", v.Author)
	}
	if v.Version != "" {
		fmt.Fprintf(w, "  Version: %s\n", v.Version)
	}
	if v.Usage != "" {
		fmt.Fprintf(w, "  Usage:   %s\n", v.Usage)
	}
	fmt.Fprintf(w, "  State:   %s\n", paint(stateColor(v.state), formatState(v.state)))
	fmt.Fprintf(w, "  Target:  %s\n", v.Target)
	fmt.Fprintf(w, "  Type:    %s\n", v.Type)
	if v.sinceText != "" {
		fmt.Fprintf(w, "  Since:   %s\n", v.sinceText)
	}
	if v.Reason != "" {
		fmt.Fprintf(w, "  Reason:  %s\n", v.Reason)
	}
	if v.PID != 0 {
		fmt.Fprintf(w, "  PID:     %d\n", v.PID)
	}
	if v.StatusText != "" {
		fmt.Fprintf(w, "  Status:  %q\n", v.StatusText)
	}
	if v.StatusErrno > 0 {
		fmt.Fprintf(w, "  Error:   %d (%s)\n", v.StatusErrno, syscall.Errno(v.StatusErrno).Error())
	}
	if v.StatusBusError != "" {
		fmt.Fprintf(w, "  Error:   %s\n", v.StatusBusError)
	}
	if v.OOMKills > 0 {
		fmt.Fprintf(w, "  OOM:     killed by the managed-oom monitor at %s: %s (%d time(s) since loaded)\n",
			v.OOMLastKill, v.OOMLastKillReason, v.OOMKills)
	}
	if v.ExitStatus > 0 {
		fmt.Fprintf(w, "  Exit:    %d\n", v.ExitStatus)
	}
	if len(v.BundleMembers) > 0 {
		fmt.Fprintln(w, "  Bundle members:")
		for _, m := range v.BundleMembers {
			fmt.Fprintf(w, "    - %s (%s)\n", m.Name, m.State)
		}
	}
	if v.Skipped != nil && *v.Skipped {
		if v.SkipReason != "" {
			fmt.Fprintf(w, "  Skipped: yes (%s)\n", v.SkipReason)
		} else {
			fmt.Fprintf(w, "  Skipped: yes\n")
		}
	}
}

// printRecentJournal shells out to slinit-journalctl to render the
// last n entries for the named service. Matches systemctl's own
// pattern of exec'ing journalctl for its status output. Silent when
// slinit-journalctl is absent (older installs) or when the query
// fails (no journal daemon running, permission denied, etc.) so
// status still returns cleanly.
func printRecentJournal(name string, n int) bool {
	bin, err := exec.LookPath("slinit-journalctl")
	if err != nil {
		return false
	}
	cmd := exec.Command(bin,
		"-u", name,
		"-n", strconv.Itoa(n),
		"--no-pager",
		"--output=short")
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return false
	}
	fmt.Fprintf(&stdout, "\n  Journal (last %d):\n", n)
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		fmt.Fprintf(&stdout, "    %s\n", line)
	}
	return true
}

// cmdShow prints the systemd-`show`-style Key=Value dump of a
// service. The server does all the config rendering
// (pkg/service.RenderShow); the CLI augments it with live cgroup v2
// accounting counters read from /sys/fs/cgroup at query time — the
// numbers systemd reports as MemoryCurrent / CPUUsageNSec / OOMKills.
// Output ordering is stable, so scripting via `awk -F=` or
// `grep '^KillMode='` is safe.
// cmdRusage implements launchd's `launchctl getrusage`, with a third
// scope launchd does not have: one named service.
//
// The body is printed as it arrives — the same `Key=Value` shape as
// `show`, so the same awk works on both — followed by a note naming the
// struct rusage fields Linux never fills. launchd prints those seven as
// zeros; a zero that was never measured is worse than an admission.
func cmdRusage(conn net.Conn, target string) error {
	var payload []byte
	switch target {
	case "self":
		payload = []byte{control.RusageScopeSelf}
	case "children":
		payload = []byte{control.RusageScopeChildren}
	default:
		handle, err := loadServiceHandle(conn, target)
		if err != nil {
			return err
		}
		payload = append([]byte{control.RusageScopeService},
			control.EncodeHandle(handle)...)
	}

	if err := control.WritePacket(conn, control.CmdServiceRusage, payload); err != nil {
		return err
	}
	rply, body, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply == control.RplyBadReq {
		if len(body) > 0 {
			return fmt.Errorf("rusage: %s", string(body))
		}
		return fmt.Errorf("rusage: request refused")
	}
	if rply != control.RplyServiceRusage {
		return fmt.Errorf("rusage: unexpected reply %s", control.ReplyWord(rply))
	}
	fmt.Fprint(&stdout, string(body))

	fmt.Fprintf(&stdout, "# not maintained by the Linux kernel, so not reported: %s\n",
		strings.Join(rusage.Unmaintained, "; "))
	if target != "self" && target != "children" {
		fmt.Fprintln(&stdout, "# covers the service's main process only; "+
			"use `slinitctl show` for its cgroup subtree totals")
	}
	return nil
}

// canBeSkipped reports whether this service type evaluates predicates
// at all. Only these three call CheckPredicates, so only these three
// can report a skipped start.
func canBeSkipped(t service.ServiceType) bool {
	switch t {
	case service.TypeProcess, service.TypeScripted, service.TypeBGProcess:
		return true
	}
	return false
}

// fetchShowKeys is some keys of the service's `show` dump, in one
// round-trip; a key absent, or a daemon that cannot answer, gives "".
func fetchShowKeys(conn net.Conn, handle uint32, keys ...string) map[string]string {
	out := map[string]string{}
	if err := control.WritePacket(conn, control.CmdServiceShow,
		control.EncodeHandle(handle)); err != nil {
		return out
	}
	rply, payload, err := readReply(conn)
	if err != nil || rply != control.RplyServiceShow {
		return out
	}
	for _, line := range strings.Split(string(payload), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok && slices.Contains(keys, k) {
			out[k] = v
		}
	}
	return out
}

// showFilter is show's -p/--property and --value, as systemctl show's.
type showFilter struct {
	props []string // keys to print; all when empty
	value bool     // the values alone
}

// parseShowArgs takes -p NAME[,NAME], -pNAME, --property=NAME,
// --property NAME, -P NAME (--value -p NAME) and --value out of show's
// arguments.
func parseShowArgs(args []string) (showFilter, []string) {
	var f showFilter
	var rest []string
	add := func(v string) {
		for _, p := range strings.Split(v, ",") {
			if p != "" {
				f.props = append(f.props, p)
			}
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case (a == "-p" || a == "--property" || a == "-P") && i+1 < len(args):
			add(args[i+1])
			f.value = f.value || a == "-P"
			i++
		case strings.HasPrefix(a, "--property="):
			add(strings.TrimPrefix(a, "--property="))
		case strings.HasPrefix(a, "-p") && len(a) > 2:
			add(a[2:])
		case strings.HasPrefix(a, "-P") && len(a) > 2:
			add(a[2:])
			f.value = true
		case a == "--value":
			f.value = true
		default:
			rest = append(rest, a)
		}
	}
	return f, rest
}

// apply keeps the Key=value lines f asks for, in the order show prints
// them; with value set, only the values.
func (f showFilter) apply(body string) string {
	if len(f.props) == 0 && !f.value {
		return body
	}
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || (len(f.props) > 0 && !slices.Contains(f.props, k)) {
			continue
		}
		if f.value {
			b.WriteString(v + "\n")
		} else {
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

func cmdShow(conn net.Conn, name string, f showFilter) error {
	text, err := showText(conn, name, f)
	if err != nil {
		return err
	}
	fmt.Fprint(&stdout, text)
	return nil
}

// showEach is show for every name, a blank line between two services
// shown: none before the first, none for a name that could not be.
func showEach(w io.Writer, conn net.Conn, names []string, f showFilter) error {
	shown := false
	return eachServiceArg(names, func(name string) error {
		text, err := showText(conn, name, f)
		if err != nil || text == "" {
			return err
		}
		if shown {
			fmt.Fprintln(w)
		}
		shown = true
		_, err = io.WriteString(w, text)
		return err
	})
}

// showText is what show prints for one service.
func showText(conn net.Conn, name string, f showFilter) (string, error) {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return "", err
	}
	if err := control.WritePacket(conn, control.CmdServiceShow, control.EncodeHandle(handle)); err != nil {
		return "", err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return "", err
	}
	if rply != control.RplyServiceShow {
		return "", fmt.Errorf("show: unexpected reply %s", control.ReplyWord(rply))
	}
	body := string(payload)
	var out strings.Builder
	out.WriteString(body)

	// Live cgroup v2 accounting — reads at request time so counters
	// reflect the moment the operator asked. Resolves the path from
	// the CgroupPath= line if the service configured one; otherwise
	// falls back to /proc/PID/cgroup (0:: line for v2 unified). No
	// output when the service has no cgroup or the counters are
	// unreadable (permission, cgroup v1, sysfs not populated yet).
	if cg := resolveCgroupPath(conn, handle, body); cg != "" {
		printCgroupAccounting(&out, cg)
	}
	// systemd's state keys (since 4.15.0), last so no line before them
	// moves: from the status replies, with is-active's word mapping, so
	// show and is-active cannot disagree. A daemon that does not answer
	// the v5 status (dinit) gets none of them.
	if f.wantsSystemdKeys() {
		if st5, ok := queryStatus5(conn, handle); ok {
			var pid int32
			if st1, ok := queryStatus1(conn, handle); ok {
				pid = st1.PID
			}
			id := name
			for _, line := range strings.Split(body, "\n") {
				if v, ok := strings.CutPrefix(line, "Id="); ok {
					id = v
					break
				}
			}
			unitFile, _, _ := isEnabledVerdict(maskSearchDirs, "", id)
			systemdShowLines(&out, id, st5, pid, unitFile)
			if len(f.props) == 0 || slices.Contains(f.props, "NeedDaemonReload") {
				out.WriteString(queryNeedsReload(conn, handle))
			}
		}
	}
	return f.apply(out.String()), nil
}

// resolveCgroupPath returns the absolute /sys/fs/cgroup subpath the
// service lives in. Preferred source is the CgroupPath= line from the
// show body (config-time truth); the PID-derived /proc read is a
// fallback for services placed by dbus/pam/elogind session rules that
// slinit itself didn't set.
func resolveCgroupPath(conn net.Conn, handle uint32, showBody string) string {
	for _, line := range strings.Split(showBody, "\n") {
		if strings.HasPrefix(line, "CgroupPath=") {
			p := strings.TrimPrefix(line, "CgroupPath=")
			if p != "" {
				return p
			}
		}
	}
	// Fall back to /proc/PID/cgroup for services without an explicit
	// cgroup directive. Best-effort: we only bother when the v1 status
	// exposes a PID.
	if err := control.WritePacket(conn, control.CmdServiceStatus, control.EncodeHandle(handle)); err != nil {
		return ""
	}
	r, p, err := readReply(conn)
	if err != nil || r != control.RplyServiceStatus {
		return ""
	}
	st, err := control.DecodeServiceStatus(p)
	if err != nil || st.Flags&control.StatusFlagHasPID == 0 || st.PID == 0 {
		return ""
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", st.PID))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "0::") {
			cg := strings.TrimPrefix(line, "0::")
			if cg == "" || cg == "/" {
				return ""
			}
			return "/sys/fs/cgroup" + cg
		}
	}
	return ""
}

// printCgroupAccounting prints the same live counters `systemctl show`
// surfaces from the unified cgroup hierarchy. Each file is best-effort:
// missing files on older kernels or unrooted controllers silently
// skip the associated key rather than emitting error noise.
func printCgroupAccounting(w io.Writer, cg string) {
	// Memory
	if v := readCgroupUint(cg + "/memory.current"); v != "" {
		fmt.Fprintln(w, "MemoryCurrent="+v)
	}
	if v := readCgroupUint(cg + "/memory.peak"); v != "" {
		fmt.Fprintln(w, "MemoryPeak="+v)
	}
	if v := readCgroupUint(cg + "/memory.swap.current"); v != "" {
		fmt.Fprintln(w, "MemorySwapCurrent="+v)
	}
	if v := readCgroupUint(cg + "/memory.swap.peak"); v != "" {
		fmt.Fprintln(w, "MemorySwapPeak="+v)
	}
	// CPU — cpu.stat is flat "key value" lines; usage_usec is what
	// systemd reports as CPUUsageNSec (× 1000).
	if kv := readCgroupFlat(cg + "/cpu.stat"); kv != nil {
		if usec, ok := kv["usage_usec"]; ok {
			fmt.Fprintln(w, "CPUUsageNSec="+mulString(usec, 1000))
		}
		if v, ok := kv["user_usec"]; ok {
			fmt.Fprintln(w, "CPUUserNSec="+mulString(v, 1000))
		}
		if v, ok := kv["system_usec"]; ok {
			fmt.Fprintln(w, "CPUSystemNSec="+mulString(v, 1000))
		}
	}
	// Tasks (thread groups + threads); pids.current when the pids
	// controller is enabled, else count entries in cgroup.procs.
	if v := readCgroupUint(cg + "/pids.current"); v != "" {
		fmt.Fprintln(w, "TasksCurrent="+v)
	} else if b, err := os.ReadFile(cg + "/cgroup.procs"); err == nil {
		fmt.Fprintf(w, "TasksCurrent=%d\n", len(strings.Fields(string(b))))
	}
	// OOM events — memory.events has "oom_kill N" among its lines.
	if kv := readCgroupFlat(cg + "/memory.events"); kv != nil {
		if v, ok := kv["oom_kill"]; ok {
			fmt.Fprintln(w, "OOMKills="+v)
		}
	}
	// I/O — io.stat is one line per device: "MAJ:MIN rbytes=… wbytes=…".
	// Sum across devices to match systemd's aggregate accounting.
	if b, err := os.ReadFile(cg + "/io.stat"); err == nil {
		var rb, wb, ro, wo uint64
		for _, line := range strings.Split(string(b), "\n") {
			for _, f := range strings.Fields(line) {
				kv := strings.SplitN(f, "=", 2)
				if len(kv) != 2 {
					continue
				}
				n, err := strconv.ParseUint(kv[1], 10, 64)
				if err != nil {
					continue
				}
				switch kv[0] {
				case "rbytes":
					rb += n
				case "wbytes":
					wb += n
				case "rios":
					ro += n
				case "wios":
					wo += n
				}
			}
		}
		if rb > 0 || wb > 0 || ro > 0 || wo > 0 {
			fmt.Fprintf(w, "IOReadBytes=%d\n", rb)
			fmt.Fprintf(w, "IOWriteBytes=%d\n", wb)
			fmt.Fprintf(w, "IOReadOperations=%d\n", ro)
			fmt.Fprintf(w, "IOWriteOperations=%d\n", wo)
		}
	}
}

// readCgroupUint reads a single uint64 out of a cgroup interface file.
// Returns "" when the file is absent, unreadable, or the special
// systemd "max" sentinel (rendered as empty rather than lying about a
// numeric ceiling that isn't set).
func readCgroupUint(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(b))
	if s == "" || s == "max" {
		return ""
	}
	if _, err := strconv.ParseUint(s, 10, 64); err != nil {
		return ""
	}
	return s
}

// readCgroupFlat parses a cgroup interface file that's laid out as
// one "key value" pair per line (cpu.stat, memory.events, io.pressure
// summaries). Returns nil when the file is absent or empty so callers
// can `if kv := readCgroupFlat(...); kv != nil` guard the render.
func readCgroupFlat(path string) map[string]string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	out := make(map[string]string, 8)
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		out[f[0]] = f[1]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// mulString multiplies a numeric string by a small factor, returning
// the result as a decimal string. Used to convert cpu.stat's
// microsecond fields into nanoseconds for the systemd-shaped output
// keys. Silently returns the input unchanged if it isn't a valid
// uint64 — the show wire is never worth failing over.
func mulString(s string, k uint64) string {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return s
	}
	return strconv.FormatUint(n*k, 10)
}

// fetchDescription queries the human-readable description for a service handle.
// Returns empty string if the server does not support the command or the
// service has no description set.
func fetchDescription(conn net.Conn, handle uint32) (string, error) {
	if err := control.WritePacket(conn, control.CmdQueryDescription, control.EncodeHandle(handle)); err != nil {
		return "", err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return "", err
	}
	if rply != control.RplyDescription {
		return "", fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	desc, _, err := control.DecodeServiceName(payload)
	return desc, err
}

// fetchBundleMembers queries the s6-rc-style member list for a bundle
// service handle. Empty list is a legitimate reply for non-bundle
// services, so callers use it as a "should I render a Members section?"
// gate rather than as an error signal.
func fetchBundleMembers(conn net.Conn, handle uint32) ([]string, error) {
	if err := control.WritePacket(conn, control.CmdQueryBundleMembers, control.EncodeHandle(handle)); err != nil {
		return nil, err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return nil, err
	}
	if rply != control.RplyBundleMembers {
		return nil, fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	members, _, err := control.DecodeStringList(payload)
	return members, err
}

// fetchMetadata queries author/version/usage strings for a service handle.
// Returns empty strings (no error) when the server does not support the
// command, or when the service has no metadata set.
func fetchMetadata(conn net.Conn, handle uint32) (author, version, usage string, err error) {
	if err := control.WritePacket(conn, control.CmdQueryMetadata, control.EncodeHandle(handle)); err != nil {
		return "", "", "", err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return "", "", "", err
	}
	if rply != control.RplyMetadata {
		return "", "", "", fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	return control.DecodeMetadata(payload)
}

// getServiceStatus fetches the status for a service via the control protocol.
func getServiceStatus(conn net.Conn, name string) (control.ServiceStatusInfo, error) {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return control.ServiceStatusInfo{}, err
	}

	if err := control.WritePacket(conn, control.CmdServiceStatus, control.EncodeHandle(handle)); err != nil {
		return control.ServiceStatusInfo{}, err
	}

	rply, payload, err := readReply(conn)
	if err != nil {
		return control.ServiceStatusInfo{}, err
	}

	if rply != control.RplyServiceStatus {
		return control.ServiceStatusInfo{}, fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}

	return control.DecodeServiceStatus(payload)
}

func cmdIsStarted(conn net.Conn, name string, silent bool) error {
	status, err := getServiceStatus(conn, name)
	if err != nil {
		return err
	}

	if !silent {
		fmt.Println(formatState(status.State))
	}

	if status.State != service.StateStarted {
		os.Exit(1)
	}
	return nil
}

// cmdIsActive is systemctl's is-active: for each service its word —
// active, activating, deactivating, failed or inactive (also for a
// service that cannot be found) — and exit 0 when at least one is
// active, 3 otherwise, as systemctl; --quiet prints nothing at all.
func cmdIsActive(conn net.Conn, names []string, quiet bool) int {
	rc := 3
	for _, name := range names {
		word := "inactive"
		if status, err := getServiceStatus(conn, name); err == nil {
			word = isActiveWord(status.State, func() bool {
				failed, _ := cmdIsFailedQuiet(conn, name)
				return failed
			})
			if word == "active" {
				rc = 0
			}
		}
		if !quiet {
			fmt.Println(word)
		}
	}
	return rc
}

// cmdIsFailedQuiet is is-failed's verdict without printing.
func cmdIsFailedQuiet(conn net.Conn, name string) (bool, error) {
	return isFailedVerdict(conn, name, false)
}

// cmdIsFailedOne prints is-failed's word for one service and reports it.
func cmdIsFailedOne(conn net.Conn, name string) (bool, error) {
	// --quiet prints nothing, as systemctl's: the exit status answers.
	return isFailedVerdict(conn, name, !quiet)
}

func isFailedVerdict(conn net.Conn, name string, print bool) (bool, error) {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return false, err
	}
	if err := control.WritePacket(conn, control.CmdServiceStatus5, control.EncodeHandle(handle)); err != nil {
		return false, err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return false, err
	}
	if rply != control.RplyServiceStatus {
		return false, fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	status, err := control.DecodeServiceStatus5(payload)
	if err != nil {
		return false, err
	}
	failed := control.StatusShowsFailure(status)
	if print {
		if failed {
			fmt.Println("FAILED")
		} else {
			fmt.Println(formatState(status.State))
		}
	}
	return failed, nil
}

// parseOnActive validates the --on-active duration value. Accepts
// the same forms Go's time.ParseDuration handles (5s, 200ms, 1h) —
// this is a superset of what slinit's config parser takes, so a pass
// here doesn't guarantee runtime acceptance, but it catches typos
// before we hit disk. A bare integer is also accepted and interpreted
// as seconds (matches how many slinit durations degrade to seconds).
func parseOnActive(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			return 0, fmt.Errorf("duration must be non-negative, got %s", s)
		}
		return d, nil
	}
	// Bare integer → seconds.
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, usagef("expected duration like 5s / 200ms / 1h or seconds integer, got %q", s)
	}
	return time.Duration(n) * time.Second, nil
}

// wrapWithSleep transforms an argv into `/bin/sh -c 'sleep N && exec "…"'`
// so the service delays N before exec'ing the target. Delivers a true
// one-shot timer via the shell without pulling slinit's periodic cron
// runner into a case it wasn't designed for. Uses single-quote wrapping
// of the shell command with escape for embedded single quotes; the
// argv tokens are re-emitted with double-quote wrapping inside so
// exec's tokenisation matches the operator's original argv.
//
// The delay is given in seconds: sleep knows neither "200ms" nor
// "1h30m", and the command ran at once after its error message. With &&,
// a delay sleep refuses for another reason fails the run instead.
func wrapWithSleep(d time.Duration, argv []string) []string {
	var sb strings.Builder
	sb.WriteString("sleep ")
	sb.WriteString(strconv.FormatFloat(d.Seconds(), 'f', -1, 64))
	sb.WriteString(" && exec")
	for _, tok := range argv {
		sb.WriteByte(' ')
		sb.WriteString(shellSingleQuote(tok))
	}
	return []string{"/bin/sh", "-c", sb.String()}
}

// shellSingleQuote wraps s in POSIX-safe single quotes: any embedded
// single quote is expanded to close, escaped-quote, reopen:
//
//	'\''
//
// Enough to safely embed arbitrary strings inside `sh -c 'blob'`.
func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, `'`, `'\''`) + "'"
}

// buildRunBody assembles the transient service description that
// cmdRun writes into the runtime service dir. Kept as a pure helper so the
// generated shape is unit-testable without touching the filesystem
// or the control socket. Each command token is double-quoted with
// its backslashes and double quotes backslash-escaped and its $ doubled,
// so the parser's $-expansion and escape handling give the service the
// token exactly as given. A token cannot carry a newline (cmdRun
// refuses one).
//
// envFilePath, when non-empty, becomes an `env-file =` reference —
// the caller writes the KEY=VAL contents separately (cmdRun does
// this alongside the description write). Kept out of the body-
// building logic so tests don't have to hit disk.
// runExtraLines checks run's systemd-run flags that become plain
// settings and returns their lines. --uid/--gid are systemd-run's
// spelling of --run-as and fold into it (both at once is a usage error);
// --working-directory must be absolute, as systemd-run wants it;
// --on-calendar is checked with the daemon's own parser, and cannot be
// combined with --on-active or with waiting for a run that has not
// started.
func runExtraLines(runAs *string, uid, gid, workDir, onCalendar, onActive string, wait bool) ([]string, error) {
	var lines []string
	for flag, v := range map[string]string{"--uid": uid, "--gid": gid, "--working-directory": workDir, "--on-calendar": onCalendar} {
		if strings.ContainsAny(v, "\n\x00") {
			return nil, usagef("run: %s must not contain a newline or NUL", flag)
		}
	}
	if uid != "" || gid != "" {
		if *runAs != "" {
			return nil, usagef("run: --run-as and --uid/--gid both name the user; give one")
		}
		if uid == "" {
			return nil, usagef("run: --gid needs --uid (run-as names the user first)")
		}
		*runAs = uid
		if gid != "" {
			*runAs += ":" + gid
		}
	}
	if workDir != "" {
		if !filepath.IsAbs(workDir) {
			return nil, usagef("run: --working-directory must be an absolute path, got %q", workDir)
		}
		lines = append(lines, "working-dir = "+runLiteralDollars(workDir))
	}
	if onCalendar != "" {
		if onActive != "" {
			return nil, usagef("run: --on-calendar and --on-active cannot be combined")
		}
		if wait {
			return nil, usagef("run: --on-calendar starts nothing now, so --wait and --collect have nothing to wait for")
		}
		if _, err := service.ParseCalendar(onCalendar); err != nil {
			return nil, usagef("run: --on-calendar: %v", err)
		}
		lines = append(lines, "start-on-calendar = "+onCalendar)
	}
	return lines, nil
}

// runRefuseLineBreaks refuses an option value that would not stay on the
// one line of the description, or of the env-file, it is written to: what
// came after a newline was read as a setting of its own, so a description
// taken from elsewhere could give the service another user or command.
func runRefuseLineBreaks(values map[string][]string) error {
	for flag, vs := range values {
		for _, v := range vs {
			if strings.ContainsAny(v, "\n\r\x00") {
				return usagef("run: %s must not contain a line break or NUL", flag)
			}
		}
	}
	return nil
}

func buildRunBody(svcType, description string, cmdParts []string, slice, niceVal, runAs, envFilePath string, properties []string) string {
	var body strings.Builder
	body.WriteString("type = " + svcType + "\n")
	if description != "" {
		body.WriteString("description = " + description + "\n")
	}
	body.WriteString("command =")
	for _, p := range cmdParts {
		body.WriteString(" \"")
		body.WriteString(runArgEscaper.Replace(p))
		body.WriteByte('"')
	}
	body.WriteByte('\n')
	body.WriteString("restart = false\n")
	if slice != "" {
		body.WriteString("slice = " + slice + "\n")
	}
	if niceVal != "" {
		body.WriteString("nice = " + niceVal + "\n")
	}
	if runAs != "" {
		body.WriteString("run-as = " + runAs + "\n")
	}
	if envFilePath != "" {
		body.WriteString("env-file = " + runLiteralDollars(envFilePath) + "\n")
	}
	// --property lines pass through as-is; the config parser
	// validates on load so a bad KEY surfaces there rather than
	// here (matches how file-based services fail).
	for _, kv := range properties {
		// A file of the caller's is read after the one --setenv made, not
		// in its place.
		if k, v, ok := strings.Cut(kv, "="); ok && envFilePath != "" && strings.TrimSpace(k) == "env-file" {
			kv = "env-file += " + strings.TrimSpace(v)
		}
		body.WriteString(kv + "\n")
	}
	return body.String()
}

// runEnvFile is the env-file run writes for --setenv. With an
// EnvironmentFile= property the service's files are read as systemd reads
// them, so the values are quoted for that.
func runEnvFile(setenvs, properties []string) string {
	quoted := false
	for _, kv := range properties {
		k, v, _ := strings.Cut(kv, "=")
		if strings.TrimSpace(k) == "env-file-format" {
			quoted = strings.TrimSpace(v) == "systemd"
		}
	}
	var b strings.Builder
	for _, kv := range setenvs {
		if k, v, ok := strings.Cut(kv, "="); ok && quoted {
			kv = k + `="` + runEnvEscaper.Replace(v) + `"`
		}
		b.WriteString(kv + "\n")
	}
	return b.String()
}

var runEnvEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`")

// runProperties sorts run's properties: systemd-run's (MemoryMax=500M,
// NoExecPaths=/) are systemd's names, CamelCase, and the .service loader
// maps them, its notes printed to w; slinit's own kebab-case keys pass
// through as they are. haveSlice drops the note that a cgroup setting
// wants a slice, which --slice gives.
func runProperties(properties []string, haveSlice bool, w io.Writer) ([]string, error) {
	var native, sdProps []string
	for _, kv := range properties {
		if k, _, ok := strings.Cut(kv, "="); !ok || k == "" {
			return nil, fmt.Errorf("property %q is not NAME=VALUE", kv)
		}
		if c := kv[0]; c >= 'A' && c <= 'Z' {
			sdProps = append(sdProps, kv)
		} else {
			native = append(native, kv)
		}
	}
	if len(sdProps) == 0 {
		return properties, nil
	}
	lines, warns, err := config.SystemdProperties(sdProps)
	if err != nil {
		return nil, err
	}
	for _, wn := range warns {
		if strings.Contains(wn.Msg, "` not mapped") {
			// Not a property systemd defines either: a typo, which
			// systemd-run refuses too ("Unknown assignment").
			return nil, fmt.Errorf("unknown property: %s", wn.Msg)
		}
	}
	for _, wn := range warns {
		if haveSlice && strings.Contains(wn.Msg, "slice=") {
			continue
		}
		fmt.Fprintf(w, "slinitctl: %s: %s\n", wn.Level, wn.Msg)
	}
	return append(native, lines...), nil
}

// hasCgroupLine reports a setting among run's properties that needs a
// cgroup of the service's own: a cgroup-* setting, or a device, IP or
// bind filter, which is attached to it (a service with one and no slice
// or cgroup does not load).
func hasCgroupLine(props []string) bool {
	for _, p := range props {
		k, v, _ := strings.Cut(p, "=")
		k, v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(k), "+")), strings.TrimSpace(v)
		switch {
		case strings.HasPrefix(k, "cgroup-"):
			return true
		case k == "device-allow", k == "ip-address-allow", k == "ip-address-deny",
			k == "socket-bind-allow", k == "socket-bind-deny",
			k == "restrict-network-interfaces", k == "bind-network-interface":
			return true
		case k == "device-policy" && v != "auto":
			return true
		}
	}
	return false
}

// runLiteralDollars is a path for a setting that expands $VAR when it is
// read: --same-dir in /srv/a$b ran the command in /srv/a.
func runLiteralDollars(p string) string { return strings.ReplaceAll(p, "$", "$$") }

// runArgEscaper undoes what the command line's parse would do to a
// token: $VAR expansion ($$ is a literal $) and backslash escapes.
var runArgEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", "$$")

// cmdRun spawns a transient one-shot service (systemd-run analogue).
// Usage: slinitctl run [flags] -- COMMAND [ARGS...]
//
//	flags:
//	  --unit NAME              transient unit name (default: run-<rand>)
//	  --description STR
//	  --type process|scripted  (default: process)
//	  --slice NAME
//	  --nice N
//	  --run-as USER[:GROUP]    drop privileges before exec (per the
//	                           existing run-as directive)
//	  --on-active DURATION     one-shot timer form: sleep DURATION
//	                           before exec'ing the target. Wraps the
//	                           argv in /bin/sh -c 'sleep N && exec …'
//	                           (systemd-run --on-active).
//	  --on-boot DURATION, --on-unit-active DURATION, --timer-property,
//	  --path-property ...      systemd-run's other timer and path options:
//	                           load only (runtrigger.go)
//	  --on-calendar SPEC       systemd-run's timer form: load only, the
//	                           description's start-on-calendar runs it
//	  --working-directory DIR  working-dir (absolute); --same-dir, -d:
//	                           the client's own directory
//	  --uid USER, --gid GROUP  systemd-run's spelling of --run-as
//	  --setenv VAR=VAL         repeatable
//	  --property KEY=VAL, -p   repeatable: a slinit setting (kebab-case
//	                           key) passed through, or a systemd [Service]
//	                           property (CamelCase, as systemd-run -p
//	                           takes it) mapped by the .service loader
//	  --wait                   block until STARTED (or STOPPED for
//	                           scripted); 60s cap
//	  --collect                block until STOPPED (a scripted unit is
//	                           stopped once its command has finished),
//	                           then unload + remove the transient
//	                           description; no cap (Ctrl-C is the
//	                           escape hatch)
//
// Note on --user: use the global slinitctl `--user` / `-u` flag to
// target the user service manager socket. `slinitctl --user run --`
// is the systemd-run --user analogue; a `run`-local --user would
// only duplicate the same routing.
//
// Writes a service description into /run/slinit.d/<name> (system) or
// $XDG_RUNTIME_DIR/slinit.d/<name> (user) — tmpfs on any real system, so
// the file evaporates at the next boot or logout without polluting the
// config dirs; see pickTransientDir. The daemon picks it up via the
// existing load-on-demand path (CmdLoadService reads every default
// service dir), so no new protocol command is needed.
func cmdRun(conn net.Conn, args []string) error {
	var (
		unitName    string
		description string
		svcType     = "process"
		waitStarted bool
		collect     bool
		slice       string
		niceVal     string   // string so unset ("") is distinguishable from --nice=0
		setenvs     []string // --setenv=X=Y, repeatable
		properties  []string // --property=key=value (slinit-native), repeatable
		runAs       string   // --run-as=user[:group]
		onActive    string   // --on-active=DURATION — one-shot timer form
		onCalendar  string   // --on-calendar=SPEC — load now, start at those times
		workDir     string   // --working-directory=DIR / --same-dir
		uid, gid    string   // --uid / --gid, systemd-run's spelling of --run-as
		serviceType string   // --service-type, systemd-run's Type=
		remain      bool     // -r / --remain-after-exit
		triggers    runTriggers
	)
	// Simple front-loaded flag parser. The `--` sentinel separates
	// slinitctl's own flags from the command to execute; anything after
	// it is the argv passed to the transient service.
	i := 0
	takeVal := func(flag string) (string, error) {
		i++
		if i >= len(args) {
			return "", usagef("run: %s requires a value", flag)
		}
		return args[i], nil
	}
	for ; i < len(args); i++ {
		switch {
		case args[i] == "--":
			i++
			goto commandStart
		case args[i] == "--wait":
			waitStarted = true
		case args[i] == "--collect" || args[i] == "-G":
			// Wait for STOPPED then unload + remove the transient
			// description file. Implies wait-for-STOPPED semantics
			// (overrides --wait's STARTED-early-return for process
			// services); most useful for scripted / short-lived
			// services since long-runners never exit on their own.
			collect = true
		case strings.HasPrefix(args[i], "--unit="):
			unitName = strings.TrimPrefix(args[i], "--unit=")
		case strings.HasPrefix(args[i], "-u") && len(args[i]) > 2:
			unitName = args[i][2:] // -uNAME
		case args[i] == "--unit" || args[i] == "-u":
			v, err := takeVal(args[i])
			if err != nil {
				return err
			}
			unitName = v
		case strings.HasPrefix(args[i], "--description="):
			description = strings.TrimPrefix(args[i], "--description=")
		case args[i] == "--description":
			v, err := takeVal("--description")
			if err != nil {
				return err
			}
			description = v
		case args[i] == "-q" || args[i] == "--quiet":
			quiet = true
		case args[i] == "-r" || args[i] == "--remain-after-exit":
			remain = true
		case strings.HasPrefix(args[i], "--service-type="):
			serviceType = strings.TrimPrefix(args[i], "--service-type=")
		case args[i] == "--service-type":
			v, err := takeVal("--service-type")
			if err != nil {
				return err
			}
			serviceType = v
		case strings.HasPrefix(args[i], "--type="):
			svcType = strings.TrimPrefix(args[i], "--type=")
		case args[i] == "--type":
			v, err := takeVal("--type")
			if err != nil {
				return err
			}
			svcType = v
		case strings.HasPrefix(args[i], "--slice="):
			slice = strings.TrimPrefix(args[i], "--slice=")
		case args[i] == "--slice":
			v, err := takeVal("--slice")
			if err != nil {
				return err
			}
			slice = v
		case strings.HasPrefix(args[i], "--nice="):
			niceVal = strings.TrimPrefix(args[i], "--nice=")
		case args[i] == "--nice":
			v, err := takeVal("--nice")
			if err != nil {
				return err
			}
			niceVal = v
		case strings.HasPrefix(args[i], "--setenv="):
			// setenv=X=Y form; the payload is passed through as-is
			// (no unquoting) so the config parser handles shell-
			// like escapes uniformly with file-based services.
			setenvs = append(setenvs, runSetenv(strings.TrimPrefix(args[i], "--setenv=")))
		case strings.HasPrefix(args[i], "-E") && len(args[i]) > 2:
			setenvs = append(setenvs, runSetenv(args[i][2:])) // -EKEY=VALUE
		case args[i] == "--setenv" || args[i] == "-E":
			v, err := takeVal(args[i])
			if err != nil {
				return err
			}
			if args[i-1] == "-E" && (v == "" || strings.HasPrefix(v, "-")) {
				// -E is new: it does not take "--" or an option as
				// the variable, which would swallow it.
				return usagef("run: -E requires NAME[=VALUE], got %q", v)
			}
			setenvs = append(setenvs, runSetenv(v))
		case strings.HasPrefix(args[i], "--run-as="):
			runAs = strings.TrimPrefix(args[i], "--run-as=")
		case args[i] == "--run-as":
			v, err := takeVal("--run-as")
			if err != nil {
				return err
			}
			runAs = v
		case strings.HasPrefix(args[i], "--on-active="):
			onActive = strings.TrimPrefix(args[i], "--on-active=")
		case args[i] == "--on-active":
			v, err := takeVal("--on-active")
			if err != nil {
				return err
			}
			onActive = v
		case strings.HasPrefix(args[i], "--on-calendar="):
			onCalendar = strings.TrimPrefix(args[i], "--on-calendar=")
		case args[i] == "--on-calendar":
			v, err := takeVal("--on-calendar")
			if err != nil {
				return err
			}
			onCalendar = v
		case strings.HasPrefix(args[i], "--working-directory="):
			workDir = strings.TrimPrefix(args[i], "--working-directory=")
		case args[i] == "--working-directory":
			v, err := takeVal("--working-directory")
			if err != nil {
				return err
			}
			workDir = v
		case args[i] == "--same-dir" || args[i] == "-d":
			wd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("run: --same-dir: %w", err)
			}
			workDir = wd
		case strings.HasPrefix(args[i], "--uid="):
			uid = strings.TrimPrefix(args[i], "--uid=")
		case args[i] == "--uid":
			v, err := takeVal("--uid")
			if err != nil {
				return err
			}
			uid = v
		case strings.HasPrefix(args[i], "--gid="):
			gid = strings.TrimPrefix(args[i], "--gid=")
		case args[i] == "--gid":
			v, err := takeVal("--gid")
			if err != nil {
				return err
			}
			gid = v
		case strings.HasPrefix(args[i], "--property="):
			// Generic escape hatch: pass any slinit config directive
			// through directly. Format: --property=key=value (slinit-
			// native kebab-case keys, not systemd CamelCase). E.g.
			// --property=restart=on-failure or --property=cgroup=/my/cg
			properties = append(properties, strings.TrimPrefix(args[i], "--property="))
		case strings.HasPrefix(args[i], "-p") && len(args[i]) > 2:
			properties = append(properties, args[i][2:]) // -pKEY=VALUE
		case args[i] == "--property" || args[i] == "-p":
			v, err := takeVal(args[i])
			if err != nil {
				return err
			}
			properties = append(properties, v)
		default:
			if ok, err := triggers.take(args[i], takeVal); err != nil {
				return err
			} else if ok {
				continue
			}
			goto commandStart
		}
	}
commandStart:
	cmdParts := args[i:]
	if len(cmdParts) == 0 {
		return usagef("run: no command given (expected: slinitctl run [flags] -- CMD [ARGS...])")
	}
	for _, p := range cmdParts {
		if strings.ContainsAny(p, "\n\x00") {
			return usagef("run: command arguments must not contain a newline or NUL")
		}
	}
	if err := runRefuseLineBreaks(map[string][]string{"--unit": {unitName}, "--description": {description}, "--slice": {slice},
		"--run-as": {runAs}, "--setenv": setenvs, "--property": properties}); err != nil {
		return err
	}
	if serviceType != "" {
		t, err := runServiceType(serviceType)
		if err != nil {
			return err
		}
		svcType = t
	}
	switch svcType {
	case "process", "scripted":
		// Accepted types for a transient one-shot. bgprocess needs a
		// pidfile which doesn't fit the "one shot from CLI" model.
	default:
		return usagef("run: --type must be process or scripted, got %q", svcType)
	}
	if unitName == "" {
		var randbuf [4]byte
		if _, err := rand.Read(randbuf[:]); err != nil {
			return fmt.Errorf("run: cannot generate unit name: %w", err)
		}
		unitName = fmt.Sprintf("run-%x", randbuf)
	}
	if strings.ContainsAny(unitName, "/\x00") {
		return usagef("run: unit name must not contain '/' or NUL")
	}

	if niceVal != "" {
		if _, err := strconv.Atoi(niceVal); err != nil {
			return usagef("run: --nice must be an integer, got %q", niceVal)
		}
	}
	extra, err := runExtraLines(&runAs, uid, gid, workDir, onCalendar, onActive, waitStarted || collect)
	if err != nil {
		return err
	}
	if triggers.given() {
		lines, err := triggers.lines(svcType == "scripted", onCalendar, onActive, waitStarted || collect, os.Stderr)
		if err != nil {
			return err
		}
		// start-on-calendar among them, with the timer's properties.
		extra = slices.DeleteFunc(extra, func(l string) bool { return strings.HasPrefix(l, "start-on-calendar = ") })
		extra = append(extra, lines...)
	}
	for _, kv := range properties {
		if !strings.Contains(kv, "=") {
			return usagef("run: --property must be KEY=VALUE, got %q", kv)
		}
	}
	// A cgroup limit needs a cgroup of the service's own: without a
	// slice it went to the daemon-wide one, shared, or nowhere. systemd-run
	// puts a transient unit in system.slice; so does run when a property
	// sets a cgroup limit and no --slice is given.
	properties, err = runProperties(properties, true, os.Stderr)
	if err != nil {
		return usagef("run: %v", err)
	}
	properties = append(properties, extra...)
	if remain && svcType == "process" { // a scripted one stays started anyway
		properties = append(properties, "remain-after-exit = yes")
	}
	if slice == "" && hasCgroupLine(properties) {
		slice = "system.slice"
	}
	// --on-active accepts durations spelled the same way parseDuration
	// on the daemon side accepts (bare integer = seconds, or the
	// unit-suffixed forms slinit's parser understands). Validate here
	// by round-tripping through time.ParseDuration first — that's a
	// superset of what the daemon accepts, so a pass here doesn't
	// guarantee the daemon takes it, but a fail here catches obvious
	// typos before we hit disk / socket.
	var activeDelay time.Duration
	if onActive != "" {
		if activeDelay, err = parseOnActive(onActive); err != nil {
			return fmt.Errorf("run: --on-active: %w", err)
		}
	}

	searched, err := queryServiceDirs(conn)
	if err != nil {
		return fmt.Errorf("run: %w", err)
	}
	dir, err := pickTransientDir(searched, os.Getenv("XDG_RUNTIME_DIR"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("run: mkdir %s: %w", dir, err)
	}
	path := filepath.Join(dir, unitName)
	if err := claimRunName(conn, unitName, path, searched); err != nil {
		return fmt.Errorf("run: %w", err)
	}
	envPath := ""
	if len(setenvs) > 0 {
		envPath = path + ".env"
		if err := os.WriteFile(envPath, []byte(runEnvFile(setenvs, properties)), 0644); err != nil {
			return fmt.Errorf("run: write %s: %w", envPath, err)
		}
	}
	// --on-active: wrap the child in `sh -c 'sleep N && exec CMD…'`.
	// Rejected the cron-command path — slinit's cron is inherently
	// periodic (interval defaults to 60s when <=0), so it would fire
	// again after the initial delay. A shell-wrap is one-shot by
	// construction and every service type inherits from it.
	if onActive != "" {
		cmdParts = wrapWithSleep(activeDelay, cmdParts)
	}
	body := buildRunBody(svcType, description, cmdParts, slice, niceVal, runAs, envPath, properties)
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		if envPath != "" {
			_ = os.Remove(envPath)
		}
		return fmt.Errorf("run: write %s: %w", path, err)
	}
	// If we later abort/return with an error before start, roll back
	// both files so a retry doesn't inherit stale state.
	cleanupOnErr := func() {
		_ = os.Remove(path)
		if envPath != "" {
			_ = os.Remove(envPath)
		}
	}

	// noWait: `run` does its own settling below, gated on --wait /
	// --collect. Letting cmdStart wait too would make a plain
	// `slinitctl run` block until the transient unit finished, which
	// for a scripted one means until the command exits — the opposite
	// of the fire-and-forget this is for.
	if onCalendar != "" || triggers.given() {
		// systemd-run --on-calendar runs nothing now: it sets up a timer.
		// Loading the description arms its start-on-calendar.
		if _, err := loadServiceHandle(conn, unitName); err != nil {
			cleanupOnErr()
			return fmt.Errorf("run: load '%s': %w", unitName, err)
		}
		if onCalendar == "" {
			info("Transient unit '%s' loaded (%s); it starts when its timer or path does.\n", unitName, path)
			return nil
		}
		next := "never"
		if spec, err := service.ParseCalendar(onCalendar); err == nil {
			if t := spec.NextAfter(time.Now()); !t.IsZero() {
				next = t.Format("Mon 2006-01-02 15:04:05 MST")
			}
		}
		info("Transient unit '%s' loaded (%s); it starts at the times %q names, next %s.\n", unitName, path, onCalendar, next)
		return nil
	}
	if err := cmdStart(conn, unitName, false, true); err != nil {
		cleanupOnErr()
		return fmt.Errorf("run: start '%s': %w", unitName, err)
	}
	if !waitStarted && !collect {
		info("Transient unit '%s' started (%s).\n", unitName, path)
		return nil
	}
	// Wait for the service to settle. --wait accepts STARTED (process
	// still running) or STOPPED (scripted svc that finished);
	// --collect ONLY accepts STOPPED and then unloads + removes the
	// on-disk description. --collect implies --wait but stays in the
	// loop through STARTED events since a process service reaches
	// STARTED first and then STOPPED later.
	//
	// Bound: --wait uses a 60s cap (a hung service shouldn't wedge
	// the CLI forever). --collect uses no cap because the caller
	// explicitly asked to wait for exit; Ctrl-C is the escape hatch.
	deadline := time.Now().Add(60 * time.Second)
	stopIssued := false
	for {
		if !collect && time.Now().After(deadline) {
			return fmt.Errorf("run: timed out waiting for '%s' to settle", unitName)
		}
		st, err := getServiceStatus(conn, unitName)
		if err != nil {
			return err
		}
		switch st.State {
		case service.StateStarted:
			if !collect {
				info("Transient unit '%s' STARTED.\n", unitName)
				return nil
			}
			// --collect: keep polling until STOPPED. A scripted unit
			// reaches STARTED when its command has finished and stays
			// there, so it never stops on its own: stop it once, as
			// its run is over. Not a process one with -r: that was
			// asked to stay until somebody stops it.
			if svcType == "scripted" && !stopIssued {
				if err := cmdStop(conn, unitName, false, false, false, true); err != nil {
					return fmt.Errorf("run: --collect: stop '%s': %w", unitName, err)
				}
				stopIssued = true
			}
		case service.StateStopped:
			if st.Flags&control.StatusFlagStartFailed != 0 {
				if collect {
					_ = unloadWithin(conn, unitName, collectPatience)
					cleanupOnErr()
				}
				return fmt.Errorf("transient unit '%s' failed to start", unitName)
			}
			if collect {
				if err := unloadWithin(conn, unitName, collectPatience); err != nil {
					return fmt.Errorf("run: --collect: unload '%s': %w", unitName, err)
				}
				cleanupOnErr()
				info("Transient unit '%s' collected.\n", unitName)
			} else {
				info("Transient unit '%s' finished cleanly.\n", unitName)
			}
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// cmdResetFailedDispatch handles `slinitctl reset-failed [SVC... | --all]`.
// The empty-payload wire form is the --all flavour, which no name at all
// also means, as for systemctl (since 4.15.0); the handle form clears
// the flag on a single service, for every name given. --all means every
// service where it always did, first; after a name it was ignored, and
// still is: `reset-failed web --all` resets web.
func cmdResetFailedDispatch(conn net.Conn, args []string) error {
	if len(args) == 0 || args[0] == "--all" {
		if err := control.WritePacket(conn, control.CmdResetFailed, nil); err != nil {
			return err
		}
		rply, _, err := readReply(conn)
		if err != nil {
			return err
		}
		if rply != control.RplyACK {
			return fmt.Errorf("reset-failed --all: unexpected reply %s", control.ReplyWord(rply))
		}
		info("Reset failed state on all services.\n")
		return nil
	}
	return eachServiceArg(trailingNames(args), func(name string) error { return resetFailedOne(conn, name) })
}

func resetFailedOne(conn net.Conn, name string) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}
	if err := control.WritePacket(conn, control.CmdResetFailed, control.EncodeHandle(handle)); err != nil {
		return err
	}
	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyACK {
		return fmt.Errorf("reset-failed '%s': unexpected reply %s", name, control.ReplyWord(rply))
	}
	info("Reset failed state on '%s'.\n", name)
	return nil
}

func warnNoKexecKernel() {
	fmt.Fprintf(os.Stderr,
		"slinitctl: warning: no kexec kernel loaded (see /sys/kernel/kexec_loaded); "+
			"the daemon will fall back to a normal reboot. "+
			"Pre-load a kernel with `kexec -l <kernel> --reuse-cmdline` first "+
			"to actually kexec.\n")
}

// shutdownRequest is a shutdown command line, read.
type shutdownRequest struct {
	shutType    string
	typeNamed   bool // the type was typed, not the default
	timeArg     string
	timeGiven   string
	interactive bool
	warnOnly    bool
	fast        bool
	superFast   bool
	message     string
	targets     rebootTargets
}

// parseShutdownArgs reads the arguments of shutdown (not -c and --status,
// which the caller takes first). It contacts nobody.
func parseShutdownArgs(args []string) (r shutdownRequest, _ error) {
	typeNamed := false
	shutType := "poweroff"
	timeArg := "now"
	var (
		interactive bool
		warnOnly    bool
		fast        bool
		superFast   bool
		message     string
	)
	// Whether a time was actually typed, and which. `now` is the
	// default when none is given, but typing it means something extra:
	// don't wait the services out, kill them.
	timeGiven := ""

	// First pass: extract flags. We do this in a dedicated loop so the
	// second pass (positional type/time/message parsing) stays simple
	// and can keep rejecting unknown tokens as typos.
	rest := args[:0]
	var targets rebootTargets
	for i := 0; i < len(args); i++ {
		a := args[i]
		if ok, err := targets.parse(a); ok {
			if err != nil {
				return r, usagef("%v", err)
			}
			continue
		}
		switch {
		case a == "-i" || a == "--interactive":
			interactive = true
		case a == "--fast":
			fast = true
		case a == "--superfast":
			superFast = true
		case a == "-k" || a == "--warn":
			// LSB shutdown -k: warn-only. Broadcast the message and
			// return without scheduling anything.
			warnOnly = true
		case a == "-m" || a == "--message":
			if i+1 >= len(args) {
				return r, fmt.Errorf("%s: missing message argument", a)
			}
			message = args[i+1]
			i++
		case strings.HasPrefix(a, "--message="):
			message = a[len("--message="):]
		default:
			rest = append(rest, a)
		}
	}
	args = rest

	// Positional args: first is type (optional), second is time
	// (optional), any remainder is joined into the wall message
	// (SysV shutdown-style). Keep type-vs-time detection from before.
	var messageTokens []string
	positionalIdx := 0
	for _, a := range args {
		switch a {
		case "halt", "poweroff", "reboot", "kexec", "softreboot", "soft-reboot":
			shutType = a
			typeNamed = true
			positionalIdx++
		default:
			if _, err := parseShutdownTime(a); err == nil {
				timeArg = a
				timeGiven = a
				positionalIdx++
				continue
			}
			// Non-type non-time positional: only valid AFTER we've
			// already accepted the leading type/time — otherwise it's
			// a typo of the shutdown type. Guard so `shutdown wobble`
			// still fails cleanly.
			if positionalIdx == 0 {
				return r, usagef("unknown shutdown type: %s (use halt, poweroff, reboot, kexec, or softreboot)", a)
			}
			// The message comes after the time, as with SysV shutdown
			// and slinit-shutdown: a word in the time's place is a
			// mistyped time, not the message of an immediate shutdown.
			// -k schedules nothing, so its words are only a message.
			if timeGiven == "" && !warnOnly {
				_, err := parseShutdownTime(a)
				return r, err
			}
			messageTokens = append(messageTokens, a)
		}
	}
	if message == "" && len(messageTokens) > 0 {
		message = strings.Join(messageTokens, " ")
	}

	return shutdownRequest{shutType, typeNamed, timeArg, timeGiven, interactive, warnOnly, fast, superFast, message, targets}, nil
}

// cmdShutdownDispatch handles the shutdown command with optional time scheduling.
// Usage:
//
//	shutdown [type] [time]    - schedule or immediate shutdown
//	shutdown -c               - cancel pending shutdown
//	shutdown --status         - query pending shutdown
//
// Type: halt, poweroff (default), reboot, kexec, softreboot
// Time: now (default), +N (minutes), HH:MM (absolute time)
func cmdShutdownDispatch(conn net.Conn, args []string) error {
	// shutdownAccepted: PID 1 acknowledged the request, so the next-boot
	// targets stay (see below).
	shutdownAccepted := false
	// Check for -c / --cancel
	for _, a := range args {
		if a == "-c" || a == "--cancel" {
			return cmdCancelShutdown(conn)
		}
		if a == "--status" {
			return cmdQueryShutdown(conn)
		}
	}

	req, err := parseShutdownArgs(args)
	if err != nil {
		return err
	}
	shutType, timeArg, timeGiven := req.shutType, req.timeArg, req.timeGiven
	interactive, warnOnly, fast, superFast := req.interactive, req.warnOnly, req.fast, req.superFast
	message, targets := req.message, req.targets

	// -i / --interactive gate: prompt for hostname BEFORE contacting the
	// daemon so a mis-typed hostname doesn't consume a scheduling slot.
	if interactive && !shutdownPre.hostnameConfirmed {
		if err := shutdown.ConfirmHostname(shutType); err != nil {
			return err
		}
	}

	// -k / warning-only: broadcast the message and stop. Doesn't
	// schedule anything, doesn't require a valid shutdown type. If no
	// message was provided the daemon still walls a default warning
	// so operators aren't stuck constructing wall text every time.
	if warnOnly && targets.any() {
		return usagef("-k only warns; it takes no --firmware-setup, --boot-loader-* or --reboot-argument")
	}
	if warnOnly {
		wallMsg := message
		if wallMsg == "" {
			wallMsg = "System maintenance is planned. Please save your work."
		}
		return sendWallNotice(conn, wallMsg)
	}

	st, err := parseShutdownType(shutType)
	if err != nil {
		return err
	}

	if targets.listEntry { // main lists before connecting; kept for safety
		return applyRebootTargets(targets)
	}
	if targets.any() && st != service.ShutdownReboot {
		return usagef("--firmware-setup, --boot-loader-menu, --boot-loader-entry and --reboot-argument are for a reboot")
	}

	// Kexec preflight: warn early if no kernel is loaded so the
	// operator understands why the box will just do a normal reboot.
	// This is a courtesy check — the daemon-side path also falls
	// back to a normal reboot on EINVAL, but the operator staring
	// at slinitctl might miss that log line if they're not on the
	// console.
	if st == service.ShutdownKexec && !kexecKernelLoaded() && !shutdownPre.kexecWarned {
		warnNoKexecKernel()
	}

	delay, err := parseShutdownTime(timeArg)
	if err != nil {
		return err
	}

	if fast && superFast {
		return fmt.Errorf("--fast and --superfast are two different amounts of hurry; pick one")
	}
	if (fast || superFast) && delay > 0 {
		flag := "--fast"
		if superFast {
			flag = "--superfast"
		}
		return fmt.Errorf("%s cannot be scheduled: it skips the teardown, so it only makes sense right now", flag)
	}

	// --firmware-setup, --boot-loader-menu=, --boot-loader-entry= and
	// --reboot-argument= say where the next boot goes, so they are asked
	// of login1 once everything else about the command checked out, right
	// before the request — and withdrawn if PID 1 does not take it, or
	// they would ride along with the next, unrelated reboot.
	if targets.any() {
		if err := applyRebootTargets(targets); err != nil {
			withdrawRebootTargets(targets)
			return err
		}
		defer func() {
			if !shutdownAccepted {
				withdrawRebootTargets(targets)
			}
		}()
	}

	if delay <= 0 {
		// Immediate shutdown — use the existing CmdShutdown for compatibility.
		//
		// How much haste, in three steps:
		//   `shutdown halt`        stop the services properly
		//   `shutdown halt now`    kill them instead of waiting
		//   `shutdown halt --fast` do not stop them at all
		//
		// The flags byte is appended only when it says something, so
		// the plain form puts exactly the same bytes on the wire it
		// always has.
		var flags uint8
		switch {
		case superFast:
			flags = control.ShutdownFlagSuper
		case fast:
			flags = control.ShutdownFlagFast
		case timeGiven == "now":
			flags = control.ShutdownFlagKill
		}
		payload := []byte{uint8(st)}
		if flags != 0 {
			payload = append(payload, flags)
		}
		// The request carries no message: one that was given goes ahead
		// as a warning of its own. Not with --fast and --superfast, which
		// leave nobody the time to read it, and a refusal does not keep
		// the shutdown from being asked for.
		if message != "" && !fast && !superFast {
			if err := wallNotice(conn, shutdown.ShutdownNoticeText(st, 0, message)); err != nil {
				fmt.Fprintf(os.Stderr, "slinitctl: %v\n", err)
			}
		}
		if err := control.WritePacket(conn, control.CmdShutdown, payload); err != nil {
			return err
		}
		rply, _, err := readReply(conn)
		if err != nil {
			return err
		}
		if rply == control.RplyACK {
			shutdownAccepted = true
			switch flags {
			case control.ShutdownFlagSuper:
				info("Shutdown (%s) initiated — syscall only, no sync: unwritten data is lost.\n", shutType)
			case control.ShutdownFlagFast:
				info("Shutdown (%s) initiated — no service teardown, no unmount.\n", shutType)
			case control.ShutdownFlagKill:
				info("Shutdown (%s) initiated — killing services immediately.\n", shutType)
			default:
				info("Shutdown (%s) initiated.\n", shutType)
			}
		} else {
			return fmt.Errorf("shutdown failed: reply %s", control.ReplyWord(rply))
		}
		return nil
	}

	// Scheduled shutdown. Wire layout:
	//   [type(1)] [delay_secs(4, big-endian)]
	//   [msg_len(2, LE)] [msg_bytes...]
	// The message tail is only appended when non-empty so pre-message
	// slinitd instances still accept the packet (they treat the extra
	// bytes as ignored padding).
	payload, err := control.EncodeScheduleShutdown(st, delay, message)
	if err != nil {
		return err
	}
	if err := control.WritePacket(conn, control.CmdScheduleShutdown, payload); err != nil {
		return err
	}
	rply, why, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply == control.RplyACK {
		shutdownAccepted = true
		info("Shutdown (%s) scheduled in %v.\n", shutType, delay)
	} else if rply == control.RplyNAK && len(why) > 0 {
		return fmt.Errorf("schedule shutdown refused: %s", why)
	} else {
		return fmt.Errorf("schedule shutdown failed: reply %s", control.ReplyWord(rply))
	}
	return nil
}

// sendWallNotice powers `slinitctl shutdown -k`: hand the operator's
// message to the daemon, which walls it to every logged-in user via
// its own utmp binding.
func sendWallNotice(conn net.Conn, msg string) error {
	if err := wallNotice(conn, msg); err != nil {
		return err
	}
	info("Wall message broadcast.\n")
	return nil
}

// wallNotice has the daemon wall msg to every logged-in user.
func wallNotice(conn net.Conn, msg string) error {
	msgBytes := []byte(msg)
	if len(msgBytes) > 0xFFFF {
		msgBytes = msgBytes[:0xFFFF]
	}
	payload := make([]byte, 0, 2+len(msgBytes))
	payload = append(payload,
		byte(len(msgBytes)&0xFF), byte((len(msgBytes)>>8)&0xFF))
	payload = append(payload, msgBytes...)

	if err := control.WritePacket(conn, control.CmdWallNotice, payload); err != nil {
		return err
	}
	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyACK {
		return fmt.Errorf("wall notice failed: reply %s", control.ReplyWord(rply))
	}
	return nil
}

// cmdSwitchRoot implements `slinitctl switch-root NEWROOT [INIT]`,
// finit-parity for the initramfs → real-root transition. Only
// meaningful when slinit runs as PID 1 in an initramfs — the
// server-side handler enforces that.
func cmdSwitchRoot(conn net.Conn, args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return usagef("usage: slinitctl switch-root NEWROOT [INIT]")
	}
	newroot := args[0]
	newinit := ""
	if len(args) == 2 {
		newinit = args[1]
	}
	// Wire layout: [nr_len(2, LE)][nr_bytes][ni_len(2, LE)][ni_bytes].
	// A zero-length newinit signals "use the /sbin/init default".
	nr := []byte(newroot)
	ni := []byte(newinit)
	if len(nr) > 0xFFFF || len(ni) > 0xFFFF {
		return fmt.Errorf("switch-root: path too long (max 65535 bytes)")
	}
	payload := make([]byte, 0, 4+len(nr)+len(ni))
	payload = append(payload, byte(len(nr)&0xFF), byte((len(nr)>>8)&0xFF))
	payload = append(payload, nr...)
	payload = append(payload, byte(len(ni)&0xFF), byte((len(ni)>>8)&0xFF))
	payload = append(payload, ni...)
	if err := control.WritePacket(conn, control.CmdSwitchRoot, payload); err != nil {
		return err
	}
	rply, rest, err := readReply(conn)
	if err != nil {
		return err
	}
	switch rply {
	case control.RplyACK:
		// Server ACKed; the switch itself does not return (PID 1
		// re-execs), so the connection will die shortly. If the
		// caller cares to observe the switch itself, they should
		// watch /dev/console — this client's job is done.
		if newinit == "" {
			newinit = "/sbin/init"
		}
		info("switch-root: transitioning to %s (init=%s)\n", newroot, newinit)
		return nil
	case control.RplyBadReq:
		msg := "invalid request"
		if len(rest) > 0 {
			msg = string(rest)
		}
		return fmt.Errorf("switch-root: %s", msg)
	default:
		return fmt.Errorf("switch-root: unexpected reply %s", control.ReplyWord(rply))
	}
}

// editDescriptionPath finds the file the daemon loaded name's
// description from: the directory comes from CmdQueryServiceLoadDir
// (CmdQueryServiceDscDir is the loader's search path, not this
// service's), and the file in it is named as the loader looks for it —
// the full name, a template's base name before '@', or a systemd
// unit's NAME.service.
func editDescriptionPath(conn net.Conn, name string) (string, error) {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return "", err
	}
	dir, err := queryServiceLoadDir(conn, handle)
	if err != nil {
		return "", fmt.Errorf("edit: %s: %w", name, err)
	}
	if dir == "" {
		return "", fmt.Errorf("edit: %s has no description file (not loaded from disk)", name)
	}
	// The file is named after the service, not after the name typed: an
	// alias (dbus for dbus-broker) answers with the service's handle, and
	// looking for dbus.service in its directory could open another unit.
	if real := queryHandleName(conn, handle); real != "" {
		name = real
	}
	cands := []string{name}
	if i := strings.IndexByte(name, '@'); i >= 0 {
		cands = append(cands, name[:i])
	}
	if !strings.HasSuffix(name, ".service") {
		cands = append(cands, config.SystemdUnitFileNames(name)...)
	}
	for _, c := range cands {
		p := filepath.Join(dir, c)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p, nil
		}
	}
	return "", fmt.Errorf("edit: no description file for %s in %s", name, dir)
}

// catUserScope is set when slinitctl addresses a user instance, for
// cmdCat's reading of a systemd unit; main sets it. The scope itself is
// built only by the command that needs it, which reads the user
// databases.
var catUserScope bool

// cmdCat implements `slinitctl cat NAME`, as `systemctl cat`: the file
// the daemon loaded the service from, then each file applied on top of
// it, each under a "# path" header. For a systemd unit loaded directly,
// those are its drop-ins, and the slinit description the unit reads as
// comes last with the conversion's notes, which a live load only sends
// to the log; for a slinit description, its sibling .override and its
// overlay in the default conf.d directory.
//
// The drop-ins and the conversion are worked out here from the default
// unit directories of the instance addressed (and the unit's own), not
// asked of the daemon, so a daemon started with other directories may
// apply a different set. For a user instance those are the user unit
// directories, and the unit reads as the user's (config.ManagerScope),
// as slinit -u loads it.
func cmdCat(conn net.Conn, args []string, w io.Writer) error {
	if len(args) != 1 {
		return usagef("usage: slinitctl cat NAME")
	}
	name := args[0]
	path, err := editDescriptionPath(conn, name)
	if err != nil {
		return errors.New(strings.Replace(err.Error(), "edit:", "cat:", 1))
	}
	show := func(p string) error {
		b, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("cat: %w", err)
		}
		fmt.Fprintf(w, "# %s\n%s", p, b)
		if len(b) > 0 && b[len(b)-1] != '\n' {
			fmt.Fprintln(w)
		}
		return nil
	}
	if err := show(path); err != nil {
		return err
	}
	if !config.SystemdUnitFile(path) {
		cands := []string{path + ".override"}
		if overlayDir != "" { // none for a user instance without a home
			cands = append(cands, filepath.Join(overlayDir, name))
		}
		for _, p := range cands {
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
				fmt.Fprintln(w)
				if err := show(p); err != nil {
					return err
				}
			}
		}
		return nil
	}
	scope := config.CurrentManagerScope(catUserScope)
	dirs := scope.UnitSearchPath()
	if own := filepath.Dir(path); !slices.Contains(dirs, own) {
		dirs = append([]string{own}, dirs...)
	}
	unit := filepath.Base(path)
	if prefix, ok := strings.CutSuffix(unit, "@.service"); ok {
		// An instance, which has drop-ins and specifiers of its own.
		_, instance, _ := strings.Cut(strings.TrimSuffix(name, ".service"), "@")
		unit = prefix + "@" + instance + ".service"
	}
	dropins, _, err := config.SystemdDropins(scope, dirs, unit)
	if err != nil {
		return err
	}
	for _, p := range dropins {
		fmt.Fprintln(w)
		if err := show(p); err != nil {
			return err
		}
	}
	cfg, warns, err := config.ConvertSystemdInstanceFor(scope, path, unit, dirs)
	fmt.Fprintln(w)
	if err != nil {
		fmt.Fprintf(w, "# slinit cannot load this unit: %v\n", err)
		return nil
	}
	fmt.Fprintln(w, "# slinit reads it as:")
	for _, n := range warns {
		fmt.Fprintf(w, "# %s: %s\n", n.Level, n.Msg)
	}
	var buf bytes.Buffer
	config.EmitSlinitFile(&buf, cfg)
	for _, line := range strings.Split(strings.TrimRight(buf.String(), "\n"), "\n") {
		if strings.HasPrefix(line, "#") || line == "" {
			continue // the converter's own header comments
		}
		fmt.Fprintln(w, line)
	}
	return nil
}

// cmdSuspend implements `slinitctl suspend [STATE]`, finit-parity
// for the /sys/power/state kernel write. STATE defaults to "mem"
// (suspend-to-RAM); other kernel-recognised values are freeze,
// standby, disk. The daemon blocks until the system wakes (for
// freeze/standby/mem) so the client sees the reply post-resume.
// cmdSuspend suspends the machine, by default through slinit-logind so
// the screen gets locked first.
//
// The direct path — this command's original behaviour — asks PID 1 to
// write /sys/power/state. PID 1 runs the sleep hook either side, but it
// emits no PrepareForSleep signal and consults no inhibitor, so a screen
// locker never hears about it and the machine can wake unlocked. That is
// fine for testing a hook and wrong for everything else, so it is now
// behind --no-coordination.
//
// Falling back rather than failing when there is no bus: a container, an
// initramfs, or a system where slinit-logind is simply not installed
// still has a reason to suspend, and refusing there would make this
// command useless on exactly the systems that have no desktop to lock.
//
// --using=PROGRAM, with --no-coordination, is elogind's SuspendByUsing=
// for this one sleep: PID 1 runs the programs in turn between its hooks
// instead of writing the state, and writes it when none exits 0
// (CmdSuspendUsing). slinit-logind passes sleep.conf's this way.
func cmdSuspend(conn net.Conn, args []string) error {
	direct, ignoreInhibitors := false, false
	var rest, using []string
	for _, a := range args {
		switch {
		case a == "--no-coordination":
			direct = true
		case a == "-i" || a == "--ignore-inhibitors":
			ignoreInhibitors = true
		case strings.HasPrefix(a, "--using="):
			using = append(using, strings.TrimPrefix(a, "--using="))
		default:
			rest = append(rest, a)
		}
	}
	args = rest
	if len(args) > 1 {
		return usagef("usage: slinitctl suspend [--no-coordination [--using=PROGRAM]...] [-i] [STATE]")
	}
	if len(using) > 0 && !direct {
		// Through slinit-logind the programs are sleep.conf's: one
		// named here would be dropped without a word.
		return usagef("suspend: --using needs --no-coordination")
	}
	state := ""
	if len(args) == 1 {
		state = args[0]
	}
	if len(using) > 0 {
		switch done, err := suspendUsing(conn, state, using); {
		case err != nil:
			return err
		case done:
			return nil
		}
		// PID 1 predates CmdSuspendUsing. For hibernation the programs
		// are there because the kernel's own may not work here (uswsusp,
		// no resume= device): writing "disk" instead could lose the
		// session, so that is refused. For a suspend, write the state,
		// which is what elogind does when no program succeeds, and say
		// so.
		if state == "disk" || state == "hybrid" {
			return fmt.Errorf("suspend: this slinit cannot run %s instead of the kernel write (PID 1 is older than slinitctl); "+
				"not hibernating through the kernel in its place", strings.Join(using, " or "))
		}
		fmt.Fprintf(os.Stderr, "slinitctl: suspend: this slinit cannot run %s instead of the kernel write; "+
			"writing the state (PID 1 is older than slinitctl)\n", strings.Join(using, " or "))
	}

	if !direct {
		switch done, err := suspendViaLogind(state, ignoreInhibitors); {
		case err != nil:
			return err
		case done:
			return nil
		}
		// Not reachable through logind — carry on to the direct path.
	}

	stateBytes := []byte(state)
	if len(stateBytes) > 0xFF {
		return fmt.Errorf("suspend: state too long (max 255 bytes)")
	}
	payload := append([]byte{byte(len(stateBytes))}, stateBytes...)
	if err := control.WritePacket(conn, control.CmdSuspend, payload); err != nil {
		return err
	}
	rply, reply, err := readReply(conn)
	if err != nil {
		return err
	}
	switch rply {
	case control.RplyACK:
		if state == "" {
			state = "mem"
		}
		info("suspend: %s wake completed\n", state)
		return nil
	case control.RplyBadReq:
		msg := "invalid request"
		if len(reply) > 0 {
			msg = string(reply)
		}
		return fmt.Errorf("suspend: %s", msg)
	default:
		return fmt.Errorf("suspend: unexpected reply %s", control.ReplyWord(rply))
	}
}

// suspendUsing sends CmdSuspendUsing. done is false, with no error, when
// the daemon does not know the command: its RplyBadReq carries no text,
// where every refusal of the command's own does.
func suspendUsing(conn net.Conn, state string, using []string) (done bool, err error) {
	payload, err := control.EncodeSuspendUsing(state, using)
	if err != nil {
		return false, fmt.Errorf("suspend: %w", err)
	}
	if err := control.WritePacket(conn, control.CmdSuspendUsing, payload); err != nil {
		return false, err
	}
	rply, reply, err := readReply(conn)
	if err != nil {
		return false, err
	}
	switch rply {
	case control.RplyACK:
		if state == "" {
			state = "mem"
		}
		info("suspend: %s wake completed\n", state)
		return true, nil
	case control.RplyBadReq:
		if len(reply) == 0 {
			return false, nil
		}
		return false, fmt.Errorf("suspend: %s", reply)
	default:
		return false, fmt.Errorf("suspend: unexpected reply %s", control.ReplyWord(rply))
	}
}

func cmdCancelShutdown(conn net.Conn) error {
	if err := control.WritePacket(conn, control.CmdCancelShutdown, nil); err != nil {
		return err
	}
	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply == control.RplyACK {
		info("Scheduled shutdown cancelled.\n")
	} else {
		info("No shutdown is scheduled.\n")
	}
	return nil
}

func cmdQueryShutdown(conn net.Conn) error {
	if err := control.WritePacket(conn, control.CmdQueryShutdown, nil); err != nil {
		return err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply == control.RplyNAK {
		fmt.Fprintln(&stdout, "No shutdown is scheduled.")
		return nil
	}
	if rply != control.RplyShutdownStatus || len(payload) < 5 {
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}

	st := service.ShutdownType(payload[0])
	secs := uint32(payload[1])<<24 | uint32(payload[2])<<16 |
		uint32(payload[3])<<8 | uint32(payload[4])
	typeName := shutdownTypeToString(st)
	fmt.Fprintf(&stdout, "Shutdown (%s) scheduled in %s.\n", typeName, formatHumanDuration(time.Duration(secs)*time.Second))
	return nil
}

func parseShutdownType(s string) (service.ShutdownType, error) {
	switch s {
	case "halt":
		return service.ShutdownHalt, nil
	case "poweroff":
		return service.ShutdownPoweroff, nil
	case "reboot":
		return service.ShutdownReboot, nil
	case "kexec":
		return service.ShutdownKexec, nil
	case "softreboot", "soft-reboot":
		return service.ShutdownSoftReboot, nil
	default:
		return 0, usagef("unknown shutdown type: %s (use halt, poweroff, reboot, kexec, or softreboot)", s)
	}
}

// kexecKernelLoaded reports whether the kernel currently has a
// kexec image loaded via kexec_load / kexec_file_load. Returns false
// on any read error — the caller uses this as a courtesy preflight,
// so an unreadable sysfs (container, older kernel without kexec)
// falls through to the daemon-side EINVAL handling.
func kexecKernelLoaded() bool {
	data, err := os.ReadFile("/sys/kernel/kexec_loaded")
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(data)) == "1"
}

// parseShutdownTime reads the time operand (see control.ParseShutdownTime,
// which the shutdown command shares) and reports a bad one as a usage
// error.
func parseShutdownTime(s string) (time.Duration, error) {
	d, err := control.ParseShutdownTime(s, time.Now())
	if err != nil {
		return 0, usagef("%v", err)
	}
	return d, nil
}

func shutdownTypeToString(st service.ShutdownType) string {
	switch st {
	case service.ShutdownHalt:
		return "halt"
	case service.ShutdownPoweroff:
		return "poweroff"
	case service.ShutdownReboot:
		return "reboot"
	case service.ShutdownKexec:
		return "kexec"
	case service.ShutdownSoftReboot:
		return "softreboot"
	default:
		return "unknown"
	}
}

func formatHumanDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	if m == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}

func cmdTrigger(conn net.Conn, name string) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	payload := make([]byte, 5)
	binary.LittleEndian.PutUint32(payload, handle)
	payload[4] = 1 // trigger = true

	if err := control.WritePacket(conn, control.CmdSetTrigger, payload); err != nil {
		return err
	}

	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		info("Service '%s' triggered.\n", name)
	case control.RplyNAK:
		return fmt.Errorf("service '%s' is not a triggered service", name)
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	return nil
}

func cmdUntrigger(conn net.Conn, name string) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	payload := make([]byte, 5)
	binary.LittleEndian.PutUint32(payload, handle)
	payload[4] = 0 // trigger = false

	if err := control.WritePacket(conn, control.CmdSetTrigger, payload); err != nil {
		return err
	}

	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		info("Service '%s' untriggered.\n", name)
	case control.RplyNAK:
		return fmt.Errorf("service '%s' is not a triggered service", name)
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	return nil
}

func cmdSignal(conn net.Conn, svcName string, sigStr string, mainOnly bool) error {
	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}

	sig, err := parseSignal(sigStr)
	if err != nil {
		return err
	}

	payload := make([]byte, 8)
	binary.LittleEndian.PutUint32(payload, handle)
	binary.LittleEndian.PutUint32(payload[4:], uint32(sig))

	cmd := control.CmdSignal
	if mainOnly {
		cmd = control.CmdSignalMain
	}
	if err := control.WritePacket(conn, cmd, payload); err != nil {
		return err
	}

	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		info("Signal %s sent to service '%s'.\n", sigStr, svcName)
	case control.RplySignalNoPID:
		return fmt.Errorf("service '%s' has no running process", svcName)
	case control.RplySignalErr:
		return fmt.Errorf("failed to send signal to service '%s'", svcName)
	case control.RplyBadReq:
		if mainOnly {
			return fmt.Errorf("the running slinit cannot signal the main process alone (it predates 4.23.0); nothing was signalled")
		}
		return fmt.Errorf("the signal request was refused")
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	return nil
}

func cmdPause(conn net.Conn, svcName string) error {
	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}
	payload := make([]byte, 4)
	binary.LittleEndian.PutUint32(payload, handle)
	if err := control.WritePacket(conn, control.CmdPauseService, payload); err != nil {
		return err
	}
	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyACK {
		return fmt.Errorf("failed to pause service '%s'", svcName)
	}
	info("Service '%s' paused.\n", svcName)
	return nil
}

func cmdContinue(conn net.Conn, svcName string) error {
	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}
	payload := make([]byte, 4)
	binary.LittleEndian.PutUint32(payload, handle)
	if err := control.WritePacket(conn, control.CmdContinueService, payload); err != nil {
		return err
	}
	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyACK {
		return fmt.Errorf("failed to continue service '%s'", svcName)
	}
	info("Service '%s' continued.\n", svcName)
	return nil
}

// cmdFreeze drives the cgroup v2 freezer for a service. `freeze=true`
// suspends everything in the service's cgroup atomically (unlike the
// SIGSTOP-based `pause`, this cannot be escaped by unshare or a
// non-catchable child). `freeze=false` thaws it. Requires the daemon
// to be running on cgroup v2 with a resolvable path for the service —
// on failure the daemon logs the OS error and returns RplyNAK, which
// slinitctl surfaces here as a generic error.
func cmdFreeze(conn net.Conn, svcName string, freeze bool) error {
	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}
	payload := make([]byte, 4)
	binary.LittleEndian.PutUint32(payload, handle)
	cmd := control.CmdFreezeService
	verb := "freeze"
	past := "frozen"
	if !freeze {
		cmd = control.CmdThawService
		verb = "thaw"
		past = "thawed"
	}
	if err := control.WritePacket(conn, cmd, payload); err != nil {
		return err
	}
	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyACK {
		return fmt.Errorf("failed to %s service '%s' (check daemon log for cgroup v2 error)", verb, svcName)
	}
	info("Service '%s' %s.\n", svcName, past)
	return nil
}

// cleanKinds maps systemctl clean's --what names onto CmdCleanService's
// bits.
var cleanKinds = map[string]uint8{
	"runtime":       control.CleanRuntime,
	"state":         control.CleanState,
	"cache":         control.CleanCache,
	"logs":          control.CleanLogs,
	"configuration": control.CleanConfiguration,
	"fdstore":       control.CleanFDStore,
	"all":           control.CleanAll,
}

// parseCleanArgs reads `[--what=KIND[,KIND]]... SERVICE...`, as
// systemctl clean: --what repeats and accumulates, an empty --what=
// goes back to the default (runtime, cache and fdstore, what the next
// start rebuilds).
func parseCleanArgs(args []string) (uint8, []string, error) {
	var what uint8
	var names []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		var val string
		switch {
		case a == "--what" && i+1 < len(args):
			i++
			val = args[i]
		case strings.HasPrefix(a, "--what="):
			val = strings.TrimPrefix(a, "--what=")
		case strings.HasPrefix(a, "-"):
			return 0, nil, fmt.Errorf("clean: unknown option %q", a)
		default:
			names = append(names, a)
			continue
		}
		if val == "" {
			what = 0
			continue
		}
		for _, k := range strings.Split(val, ",") {
			bit, ok := cleanKinds[k]
			if !ok {
				return 0, nil, fmt.Errorf("clean: unknown --what %q (runtime, state, cache, logs, configuration, fdstore, all)", k)
			}
			what |= bit
		}
	}
	if len(names) == 0 {
		return 0, nil, fmt.Errorf("clean: expected a service name")
	}
	if what == 0 {
		what = control.CleanDefault
	}
	return what, names, nil
}

// cmdClean implements `slinitctl clean`, systemd's `systemctl clean`.
func cmdClean(conn net.Conn, args []string, w io.Writer) error {
	what, names, err := parseCleanArgs(args)
	if err != nil {
		return err
	}
	var failed []string
	for _, name := range names {
		handle, err := loadServiceHandle(conn, name)
		if err != nil {
			return err
		}
		payload := append(control.EncodeHandle(handle), what)
		if err := control.WritePacket(conn, control.CmdCleanService, payload); err != nil {
			return err
		}
		rply, body, err := readReply(conn)
		if err != nil {
			return err
		}
		switch rply {
		case control.RplyCleanResult:
		case control.RplyNAK:
			failed = append(failed, fmt.Sprintf("%s: %s", name, body))
			continue
		default:
			return fmt.Errorf("clean: unexpected reply %s", control.ReplyWord(rply))
		}
		if len(body) == 0 {
			if !quiet {
				fmt.Fprintf(w, "%s: nothing to clean\n", name)
			}
			continue
		}
		for _, line := range strings.Split(string(body), "\n") {
			if msg, ok := strings.CutPrefix(line, "!"); ok {
				failed = append(failed, fmt.Sprintf("%s: %s", name, msg))
			} else if !quiet {
				fmt.Fprintf(w, "%s: removed %s\n", name, line)
			}
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("clean: %s", strings.Join(failed, "; "))
	}
	return nil
}

func cmdOnce(conn net.Conn, svcName string) error {
	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}
	payload := make([]byte, 4)
	binary.LittleEndian.PutUint32(payload, handle)
	if err := control.WritePacket(conn, control.CmdOnceService, payload); err != nil {
		return err
	}
	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}
	switch rply {
	case control.RplyACK:
	case control.RplyPinnedStopped:
		return fmt.Errorf("service '%s' is pinned stopped", svcName)
	case control.RplyManualRefused:
		return fmt.Errorf("service '%s' refuses manual start (refuse-manual-start = yes)", svcName)
	case control.RplyShuttingDown:
		return fmt.Errorf("system is shutting down")
	case control.RplyNoService:
		return fmt.Errorf("service '%s' is masked (%s links to /dev/null; slinitctl unmask %s)", svcName, maskedIn(svcName), serviceName(maskSearchDirs, svcName))
	default:
		return fmt.Errorf("failed to start service '%s' once", svcName)
	}
	info("Service '%s' started once (no restart).\n", svcName)
	return nil
}

func cmdRunAction(conn net.Conn, svcName, actionName string) error {
	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}
	// Payload: handle(4) + actionNameLen(2) + actionName(N)
	actionBytes := control.EncodeServiceName(actionName)
	payload := make([]byte, 4+len(actionBytes))
	binary.LittleEndian.PutUint32(payload, handle)
	copy(payload[4:], actionBytes)

	if err := control.WritePacket(conn, control.CmdRunAction, payload); err != nil {
		return err
	}
	rply, data, err := readReply(conn)
	if err != nil {
		return err
	}
	switch rply {
	case control.RplyActionOutput:
		if len(data) > 0 {
			fmt.Fprint(&stdout, string(data))
		}
		return nil
	case control.RplyNAK:
		return fmt.Errorf("%s", string(data))
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
}

func cmdListActions(conn net.Conn, svcName string) error {
	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}
	payload := make([]byte, 4)
	binary.LittleEndian.PutUint32(payload, handle)
	if err := control.WritePacket(conn, control.CmdListActions, payload); err != nil {
		return err
	}
	rply, data, err := readReply(conn)
	if err != nil {
		return err
	}
	switch rply {
	case control.RplyActionList:
		if len(data) == 0 {
			info("No extra actions defined for '%s'.\n", svcName)
		} else {
			fmt.Fprintln(&stdout, string(data))
		}
		return nil
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
}

func cmdBootTime(conn net.Conn) error {
	info, err := fetchBootTime(conn)
	if err != nil {
		return err
	}

	kernelTime := time.Duration(info.KernelUptimeNs)
	bootReady := info.BootReadyNs > 0

	// A soft reboot leaves the kernel alone, so the daemon carries the
	// original boot's kernel figure forward instead of re-reading
	// /proc/uptime, which by then measures the machine's whole life.
	// kernelTime == 0 after a soft reboot means the figure was never
	// carried (the previous slinit predates it) — say so rather than
	// print a zero that reads like an instant boot.
	kernelKnown := kernelTime > 0 || info.SoftReboots == 0

	if bootReady {
		userspaceTime := time.Duration(info.BootReadyNs - info.BootStartNs)
		if kernelKnown {
			fmt.Fprintf(&stdout, "Startup finished in %s (kernel) + %s (userspace) = %s\n",
				formatDuration(kernelTime),
				formatDuration(userspaceTime),
				formatDuration(kernelTime+userspaceTime))
		} else {
			fmt.Fprintf(&stdout, "Startup finished in %s (userspace); kernel time not carried across the soft reboot\n",
				formatDuration(userspaceTime))
		}
		fmt.Fprintf(&stdout, "%s reached after %s in userspace.\n",
			info.BootSvcName,
			formatDuration(userspaceTime))
	} else {
		if kernelKnown {
			fmt.Fprintf(&stdout, "Startup in progress: %s (kernel) + ... (userspace)\n",
				formatDuration(kernelTime))
		} else {
			fmt.Fprintf(&stdout, "Startup in progress: kernel time not carried across the soft reboot\n")
		}
		fmt.Fprintf(&stdout, "Boot service '%s' has not yet reached STARTED.\n",
			info.BootSvcName)
	}

	if info.SoftReboots > 0 {
		line := fmt.Sprintf("Soft reboot #%d", info.SoftReboots)
		if info.StartUptimeNs > 0 {
			line += fmt.Sprintf(" — this generation started %s into machine uptime",
				formatUptime(time.Duration(info.StartUptimeNs)))
		}
		if kernelKnown {
			line += "; the kernel figure is from the original boot"
		}
		fmt.Fprintln(&stdout, line+".")
	}

	// Collect services with timing data
	var timed []control.BootTimeEntry
	for _, entry := range info.Services {
		if entry.StartupNs > 0 {
			timed = append(timed, entry)
		}
	}

	if len(timed) > 0 {
		// Sort by startup duration descending (slowest first)
		sort.Slice(timed, func(i, j int) bool {
			return timed[i].StartupNs > timed[j].StartupNs
		})

		fmt.Fprintln(&stdout)
		fmt.Fprintln(&stdout, "Service startup times:")
		for _, entry := range timed {
			dur := time.Duration(entry.StartupNs)
			suffix := ""
			if entry.PID > 0 {
				suffix = " (pid: " + strconv.FormatInt(int64(entry.PID), 10) + ")"
			}
			fmt.Fprintf(&stdout, "  %8s %s%s\n", formatDuration(dur), entry.Name, suffix)
		}
	}

	return nil
}

func formatDuration(d time.Duration) string {
	if d < time.Millisecond {
		return strconv.FormatInt(d.Microseconds(), 10) + "us"
	}
	if d < time.Second {
		return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
	}
	return strconv.FormatFloat(d.Seconds(), 'f', 3, 64) + "s"
}

// formatUptime renders a machine uptime coarsely. formatDuration is
// tuned for boot timings, where milliseconds matter and nothing runs
// for long; a box that soft-reboots to pick up upgrades can be up for
// months, and "15811200.000s" tells the operator nothing. Under a
// minute it defers to formatDuration, so short-lived test systems read
// the same as before.
func formatUptime(d time.Duration) string {
	if d < time.Minute {
		return formatDuration(d)
	}
	days := int(d / (24 * time.Hour))
	hours := int(d/time.Hour) % 24
	mins := int(d/time.Minute) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, hours, mins)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}

// cmdAnalyze is the dispatcher for `slinitctl analyze [sub]`. Extends
// the historical `slinitctl boot-time` (which showed kernel+userspace
// summary + per-svc blame in one shot) with sub-commands matching
// systemd-analyze's operator surface:
//
//	slinitctl analyze                     # same as `time` — full summary
//	slinitctl analyze time                # kernel + userspace + blame
//	slinitctl analyze blame               # alias for `time`
//	slinitctl analyze critical-chain [S]  # longest dependency chain
//	slinitctl analyze dot                 # dep graph in Graphviz DOT
//	slinitctl analyze plot                # SVG boot timeline on stdout
func cmdAnalyze(conn net.Conn, args []string) error {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	for _, a := range args {
		if isOption(a) {
			return usagef("analyze %s: %s is for analyze %s", sub, a, analyzeOptOwner(a))
		}
	}
	switch sub {
	case "", "time", "blame":
		return cmdBootTime(conn)
	case "critical-chain":
		var svc string
		if len(args) > 1 {
			svc = args[1]
		}
		return cmdAnalyzeCriticalChain(conn, svc)
	case "dot":
		return cmdGraph(conn)
	case "plot":
		return cmdAnalyzePlot(conn)
	default:
		return usagef("analyze: unknown subcommand %q (want: time, blame, "+
			"critical-chain, dot, plot, calendar, timespan, security, restart-delays, verify)", sub)
	}
}

// cmdAnalyzePlot writes an SVG boot timeline to stdout — the equivalent
// of `systemd-analyze plot`, and the picture form of what `analyze time`
// prints as a list. It needs no second round trip: the boot-time reply
// already carries every service's start instant.
//
//	slinitctl analyze plot > boot.svg
func cmdAnalyzePlot(conn net.Conn) error {
	info, err := fetchBootTime(conn)
	if err != nil {
		return err
	}

	svg, err := renderBootPlot(info)
	if err != nil {
		return err
	}
	_, err = os.Stdout.WriteString(svg)
	return err
}

// cmdAnalyzeCriticalChain walks the dependency graph from the boot
// service backwards, following the path with the largest cumulative
// startup time — the operator's answer to "what dominated boot?".
// startSvc overrides the walk root (defaults to BootTimeInfo.BootSvcName).
//
// Complexity: O(V + E) via memoized DFS. Graph fetched via the same
// list + FindService + QueryDependencies rounds cmdGraph uses; timing
// data from CmdBootTime. Both are one-shot RPCs so cost is
// proportional to number of services, not query size.
func cmdAnalyzeCriticalChain(conn net.Conn, startSvc string) error {
	// --- Timing data ---
	info, err := fetchBootTime(conn)
	if err != nil {
		return err
	}
	if info.BootReadyNs == 0 {
		return fmt.Errorf("boot service %q has not reached STARTED yet; "+
			"critical-chain requires a complete boot", info.BootSvcName)
	}
	if startSvc == "" {
		startSvc = info.BootSvcName
	}
	svcDur := make(map[string]time.Duration, len(info.Services))
	for _, s := range info.Services {
		svcDur[s.Name] = time.Duration(s.StartupNs)
	}

	// --- Dependency graph ---
	deps, err := fetchDepGraph(conn)
	if err != nil {
		return fmt.Errorf("fetch dep graph: %w", err)
	}
	if _, ok := deps[startSvc]; !ok {
		return fmt.Errorf("service %q not found in dependency graph", startSvc)
	}

	// --- Longest-path DFS with memoization ---
	// cache[svc] = (max cumulative time reachable from svc backwards, chain of svcs)
	type memo struct {
		total time.Duration
		chain []string
	}
	cache := make(map[string]memo)
	var walk func(svc string) memo
	walk = func(svc string) memo {
		if m, ok := cache[svc]; ok {
			return m
		}
		// Guard against cycles (shouldn't happen in a well-formed
		// dep graph, but a bad service file could produce one).
		cache[svc] = memo{total: 0, chain: nil}
		var best memo
		for _, dep := range deps[svc] {
			m := walk(dep)
			candidate := m.total + svcDur[dep]
			if candidate > best.total {
				best = memo{
					total: candidate,
					chain: append([]string{dep}, m.chain...),
				}
			}
		}
		cache[svc] = best
		return best
	}

	m := walk(startSvc)

	// --- Render ---
	// Each StartupNs is INCLUSIVE of its deps (time from BringUp to
	// STARTED — the parent waited on the child, so the child's time
	// is already counted inside the parent's). "Self time" is
	// parent_dur - max_child_dur — how much of the parent's wait
	// was its OWN work vs waiting on this specific child. That's
	// what actually answers "who did work" vs "who waited".
	fmt.Fprintf(&stdout, "Critical dependency chain for %q:\n\n", startSvc)
	chain := append([]string{startSvc}, m.chain...)
	for i, name := range chain {
		indent := strings.Repeat("  ", i)
		prefix := indent
		if i > 0 {
			prefix += "└─"
		} else {
			prefix += "  "
		}
		dur := svcDur[name]
		selfNote := ""
		if i < len(chain)-1 {
			childDur := svcDur[chain[i+1]]
			self := dur - childDur
			if self > 0 {
				selfNote = fmt.Sprintf("  (+%s self)", formatDuration(self))
			}
		} else {
			// Leaf: whole duration is self.
			selfNote = fmt.Sprintf("  (+%s self)", formatDuration(dur))
		}
		fmt.Fprintf(&stdout, "%s%s%s%s\n",
			prefix, padRight(name, 32-len(prefix)+2),
			formatDuration(dur), selfNote)
	}
	return nil
}

// padRight pads s with spaces so it fills exactly width columns.
// Used for column alignment in critical-chain output.
func padRight(s string, width int) string {
	if len(s) >= width {
		return s + " "
	}
	return s + strings.Repeat(" ", width-len(s))
}

// fetchDepGraph replays the list + FindService + QueryDependencies
// rounds cmdGraph uses, but returns the edges as an adjacency map
// keyed by service name (svc → the direct dependencies it waited for). Cheaper for
// callers that want to walk the graph programmatically vs. render it.
func fetchDepGraph(conn net.Conn) (map[string][]string, error) {
	// Phase 1: list all services.
	if err := control.WritePacket(conn, control.CmdListServices, nil); err != nil {
		return nil, err
	}
	type entry struct {
		name   string
		handle uint32
	}
	var entries []entry
	for {
		rply, payload, err := readReply(conn)
		if err != nil {
			return nil, err
		}
		if rply == control.RplyListDone {
			break
		}
		if rply != control.RplySvcInfo {
			return nil, fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
		}
		info, _, err := control.DecodeSvcInfo(payload)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry{name: info.Name})
	}
	// Phase 2: FindService for each.
	for i := range entries {
		if err := control.WritePacket(conn, control.CmdFindService,
			control.EncodeServiceName(entries[i].name)); err != nil {
			return nil, err
		}
		rply, payload, err := readReply(conn)
		if err != nil {
			return nil, err
		}
		if rply != control.RplyServiceRecord || len(payload) < 5 {
			continue
		}
		entries[i].handle = binary.LittleEndian.Uint32(payload[1:])
	}
	handleNames := make(map[uint32]string, len(entries))
	for _, e := range entries {
		handleNames[e.handle] = e.name
	}
	// Phase 3: QueryDependencies for each.
	deps := make(map[string][]string, len(entries))
	for _, e := range entries {
		if e.handle == 0 {
			continue
		}
		if err := control.WritePacket(conn, control.CmdQueryDependencies,
			control.EncodeHandle(e.handle)); err != nil {
			return nil, err
		}
		rply, payload, err := readReply(conn)
		if err != nil {
			return nil, err
		}
		if rply != control.RplyDependencies || len(payload) < 4 {
			continue
		}
		count := int(binary.LittleEndian.Uint32(payload))
		off := 4
		for j := 0; j < count; j++ {
			if len(payload) < off+5 {
				break
			}
			depHandle := binary.LittleEndian.Uint32(payload[off:])
			waits := service.DependencyType(payload[off+4]).Waits()
			off += 5
			if !waits {
				continue // a wants: took none of the time
			}
			depName, ok := handleNames[depHandle]
			if !ok {
				// Resolve a fresh handle inline (rare — happens
				// when a dep was allocated after our Phase 1 list).
				if err := control.WritePacket(conn, control.CmdQueryServiceName,
					control.EncodeHandle(depHandle)); err == nil {
					if rply2, payload2, err := readReply(conn); err == nil &&
						rply2 == control.RplyServiceName {
						depName, _, _ = control.DecodeServiceName(payload2)
						handleNames[depHandle] = depName
					}
				}
			}
			if depName != "" {
				deps[e.name] = append(deps[e.name], depName)
			}
		}
	}
	// Ensure every service has an entry (even leaf services with no deps),
	// so callers can distinguish "no deps" from "not in graph".
	for _, e := range entries {
		if _, ok := deps[e.name]; !ok {
			deps[e.name] = nil
		}
	}
	return deps, nil
}

func cmdReload(conn net.Conn, name string) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	if err := control.WritePacket(conn, control.CmdReloadService, control.EncodeHandle(handle)); err != nil {
		return err
	}

	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		info("Service '%s' reloaded.\n", name)
	case control.RplyNAK:
		return fmt.Errorf("could not reload service '%s'; service may be in wrong state or have incompatible changes", name)
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	return nil
}

// cmdReloadSignal sends the service's configured `reload-signal` to
// its main process. Distinct from cmdReload (which re-reads the
// service description); this is the nginx-reload / SIGHUP-style
// "tell the running process to re-read its own config" operation.
func cmdReloadSignal(conn net.Conn, name string, noWait bool) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}
	if err := control.WritePacket(conn, control.CmdReloadSignal, control.EncodeHandle(handle)); err != nil {
		return err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}
	switch rply {
	case control.RplyACK:
		info("Reload sent to '%s'.\n", name)
		if noWait {
			return nil
		}
		return waitReloadNotify(conn, handle, name)
	case control.RplyNAK:
		return fmt.Errorf("service '%s' has no reload-signal or reload-command configured", name)
	case control.RplySignalNoPID:
		return fmt.Errorf("service '%s' has no running process", name)
	case control.RplySignalErr:
		return fmt.Errorf("reload failed for '%s': %s", name, string(payload))
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
}

// reloadNotifyTimeout bounds the wait for a reload-notify service that
// never reports its reload done; -w sets another.
const reloadNotifyTimeout = 90 * time.Second

// waitReloadNotify waits, for a reload-notify service (Type=notify-reload),
// until it reports the reload done — RELOADING=1, then READY=1 — as
// systemctl reload waits. Any other service returns at once. --no-wait
// skips the wait.
func waitReloadNotify(conn net.Conn, handle uint32, name string) error {
	keys := fetchShowKeys(conn, handle, "ReloadNotify", "ReloadState")
	if keys["ReloadNotify"] != "yes" {
		return nil
	}
	limit := reloadNotifyTimeout
	if waitTimeout > 0 {
		limit = waitTimeout
	}
	deadline := time.Now().Add(limit)
	for keys["ReloadState"] != "done" {
		if time.Now().After(deadline) {
			return fmt.Errorf("'%s' did not report its reload finished (RELOADING=1, then READY=1) within %v; it is %s",
				name, limit, keys["ReloadState"])
		}
		time.Sleep(50 * time.Millisecond)
		keys = fetchShowKeys(conn, handle, "ReloadNotify", "ReloadState", "State")
		if keys["State"] != "" && keys["State"] != "STARTED" {
			return fmt.Errorf("'%s' is %s; its reload did not finish", name, keys["State"])
		}
		if keys["ReloadNotify"] != "yes" {
			return fmt.Errorf("lost track of the reload of '%s'", name)
		}
		if keys["ReloadState"] == "" {
			return fmt.Errorf("'%s' stopped or restarted before reporting its reload finished", name)
		}
	}
	info("Reload of '%s' finished.\n", name)
	return nil
}

// cmdReloadAll asks the daemon to rescan every loaded service description
// from disk. The daemon returns a summary of how many succeeded and how
// many failed; transitional services (Starting/Stopping) are skipped
// silently and counted in neither bucket. Exits non-zero if any failed.
// cmdStartAll starts every service that is not already STARTED.
//
// slinit-native: dinit has no bulk start. Named after reload-all rather
// than spelled as a flag on `start`, because it is the same shape of
// operation — one request, a summary back.
// cmdLogLevel prints the daemon's log level, or sets it: systemd's
// `systemctl log-level [LEVEL]`. A bad name is a usage error, refused
// before anything is sent. The level is printed as --log-level spells
// it; when the main log was set apart from the console (--log-level
// beside a quieter console), both are printed.
func cmdLogLevel(conn net.Conn, args []string) error {
	req := []byte{control.LogLevelQuery}
	if len(args) == 1 {
		level, ok := logging.ParseLevel(args[0])
		if !ok {
			return usagef("log-level: unknown level %q (debug, info, notice, warn, error)", args[0])
		}
		req = []byte{control.LogLevelSet, byte(level)}
	}
	if err := control.WritePacket(conn, control.CmdLogLevel, req); err != nil {
		return err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}
	switch rply {
	case control.RplyLogLevel:
		if len(payload) < 2 {
			return fmt.Errorf("log-level: short reply (%d bytes)", len(payload))
		}
		console, main := logging.Level(payload[0]), logging.Level(payload[1])
		if len(args) == 1 {
			return nil // set: silent on success, as systemctl
		}
		if console == main {
			fmt.Fprintln(&stdout, console.Name())
		} else {
			fmt.Fprintf(&stdout, "%s (main log: %s)\n", console.Name(), main.Name())
		}
		return nil
	case control.RplyBadReq:
		return fmt.Errorf("log-level: refused by the daemon (one older than this slinitctl does not have the command)")
	default:
		return fmt.Errorf("log-level: unexpected reply: %s", control.ReplyWord(rply))
	}
}

func cmdStartAll(conn net.Conn) error {
	if err := control.WritePacket(conn, control.CmdStartAll, nil); err != nil {
		return err
	}

	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyStartAllResult:
		if len(payload) < 4 {
			return fmt.Errorf("start-all: short reply (%d bytes)", len(payload))
		}
		started := binary.LittleEndian.Uint16(payload[0:2])
		skipped := binary.LittleEndian.Uint16(payload[2:4])
		// Starts are issued, not awaited: a service can still fail after
		// this returns, so say "starting" rather than claim success.
		info("Starting %d service(s); %d already running or skipped.\n", started, skipped)
		return nil
	case control.RplyShuttingDown:
		return fmt.Errorf("start-all: system is shutting down")
	case control.RplyNAK:
		return fmt.Errorf("start-all: refused")
	default:
		return fmt.Errorf("start-all: unexpected reply: %s", control.ReplyWord(rply))
	}
}

func cmdReloadAll(conn net.Conn) error {
	if err := control.WritePacket(conn, control.CmdReloadAll, nil); err != nil {
		return err
	}

	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyReloadAllResult:
		if len(payload) < 4 {
			return fmt.Errorf("reload-all: short reply (%d bytes)", len(payload))
		}
		ok := binary.LittleEndian.Uint16(payload[0:2])
		failed := binary.LittleEndian.Uint16(payload[2:4])
		if len(payload) >= 6 { // a daemon of 4.24.0
			if busy := binary.LittleEndian.Uint16(payload[4:6]); busy > 0 {
				info("%d service(s) not reloaded, as they are starting, stopping or have a hook running (see daemon log).\n", busy)
			}
		}
		if failed > 0 {
			info("Reloaded %d service(s); %d failed (see daemon log).\n", ok, failed)
			return fmt.Errorf("reload-all: %d service(s) failed", failed)
		}
		info("Reloaded %d service(s).\n", ok)
		return nil
	case control.RplyNAK:
		return fmt.Errorf("reload-all: daemon has no loader configured")
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
}

// cmdActivateProfile swaps the daemon's active profile. Reports the
// stopped/started/kept service lists so the operator can see the
// diff and reconcile any surprises.
func cmdActivateProfile(conn net.Conn, name string) error {
	if err := control.WritePacket(conn, control.CmdActivateProfile, control.EncodeServiceName(name)); err != nil {
		return err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}
	switch rply {
	case control.RplyActivateResult:
		active, stopped, started, kept, derr := control.DecodeActivateResult(payload)
		if derr != nil {
			return fmt.Errorf("activate-profile: bad reply: %w", derr)
		}
		if active == "" {
			info("Profile filter deactivated.\n")
		} else {
			info("Profile '%s' now active.\n", active)
		}
		if len(stopped) > 0 {
			info("Stopped (%d): %s\n", len(stopped), strings.Join(stopped, ", "))
		}
		if len(started) > 0 {
			info("Started (%d): %s\n", len(started), strings.Join(started, ", "))
		}
		if len(kept) > 0 && !quiet {
			info("Kept (%d): %s\n", len(kept), strings.Join(kept, ", "))
		}
		return nil
	case control.RplyNAK:
		return fmt.Errorf("activate-profile: %s", string(payload))
	case control.RplyShuttingDown:
		return fmt.Errorf("activate-profile: system is shutting down")
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
}

// cmdActiveProfile prints the currently active profile name (empty
// output when no filter is active).
func cmdActiveProfile(conn net.Conn) error {
	if err := control.WritePacket(conn, control.CmdQueryProfile, nil); err != nil {
		return err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyProfile {
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	name, _, derr := control.DecodeServiceName(payload)
	if derr != nil {
		return fmt.Errorf("active-profile: bad reply: %w", derr)
	}
	if name == "" {
		info("(no active profile)\n")
	} else {
		fmt.Fprintln(&stdout, name)
	}
	return nil
}

// cmdListProfiles prints every profile tag declared by any loaded
// service, sorted alphabetically. Empty output = no service uses
// profiles.
func cmdListProfiles(conn net.Conn) error {
	if err := control.WritePacket(conn, control.CmdListProfiles, nil); err != nil {
		return err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyProfileList {
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	profiles, _, derr := control.DecodeStringList(payload)
	if derr != nil {
		return fmt.Errorf("list-profiles: bad reply: %w", derr)
	}
	for _, p := range profiles {
		fmt.Fprintln(&stdout, p)
	}
	return nil
}

// How long unload, and run --collect for a unit that nobody comes back for,
// ask again while another client has the service.
const (
	unloadPatience  = time.Second
	collectPatience = 5 * time.Second
)

func cmdUnload(conn net.Conn, name string) error {
	return unloadWithin(conn, name, unloadPatience)
}

func unloadWithin(conn net.Conn, name string, patience time.Duration) error {
	if err := unloadService(conn, name, patience); err != nil {
		return err
	}
	info("Service '%s' unloaded.\n", name)
	return nil
}

func unloadService(conn net.Conn, name string, patience time.Duration) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	for giveUp := time.Now().Add(patience); ; time.Sleep(50 * time.Millisecond) {
		if err := control.WritePacket(conn, control.CmdUnloadService, control.EncodeHandle(handle)); err != nil {
			return err
		}

		rply, _, err := readReply(conn)
		if err != nil {
			return err
		}

		switch rply {
		case control.RplyACK:
			return nil
		case control.RplyNotStopped:
			return fmt.Errorf("could not unload service '%s'; service is not stopped", name)
		case control.RplyNAK:
			// Refused for a dependent or for another client; the daemon does
			// not say which, but without any dependent, other than one that
			// is only ordered (HasLoneRef), it is a client. One that looks
			// at every service (graph, list-timers) has it for a moment
			// only: ask again.
			holds := func(t service.DependencyType) bool { return t != service.DepBefore && t != service.DepAfter }
			if deps, err := queryDependentsBy(conn, handle, holds); err != nil || len(deps) > 0 {
				return fmt.Errorf("could not unload service '%s'; service is a dependency of another service, or another client is using it", name)
			}
			if !time.Now().Before(giveUp) {
				return fmt.Errorf("could not unload service '%s'; another client, such as slinit-monitor, is using it, or its socket-post-stop-command still runs", name)
			}
		default:
			return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
		}
	}
}

func cmdCatLog(conn net.Conn, name string, clear bool) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	payload := control.EncodeCatLogRequest(handle, clear)
	if err := control.WritePacket(conn, control.CmdCatLog, payload); err != nil {
		return err
	}

	rply, rplyPayload, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyNAK:
		return fmt.Errorf("service '%s': no log available (set log-type = buffer, or log-type = file with logfile = /path, for catlog support)", name)
	case control.RplySvcLog:
		_, logData, err := control.DecodeSvcLog(rplyPayload)
		if err != nil {
			return err
		}
		if len(logData) == 0 {
			fmt.Fprintf(os.Stderr, "(no buffered output for service '%s')\n", name)
			return nil
		}
		stdout.Write(logData)
		if logData[len(logData)-1] != '\n' {
			fmt.Fprintln(&stdout)
		}
		return nil
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
}

// signalTable is every name `signal` accepts, and exactly what
// `signal --list` prints. parseSignal and printSignalList both read it:
// they used to keep separate copies, and the list advertised 31 names
// while the parser knew 9, so `slinitctl signal WINCH svc` failed with
// "unknown signal" next to a list that offered SIGWINCH.
var signalTable = []struct {
	name string
	num  int
}{
	{"HUP", 1}, {"INT", 2}, {"QUIT", 3}, {"ILL", 4},
	{"TRAP", 5}, {"ABRT", 6}, {"BUS", 7}, {"FPE", 8},
	{"KILL", 9}, {"USR1", 10}, {"SEGV", 11}, {"USR2", 12},
	{"PIPE", 13}, {"ALRM", 14}, {"TERM", 15}, {"STKFLT", 16},
	{"CHLD", 17}, {"CONT", 18}, {"STOP", 19}, {"TSTP", 20},
	{"TTIN", 21}, {"TTOU", 22}, {"URG", 23}, {"XCPU", 24},
	{"XFSZ", 25}, {"VTALRM", 26}, {"PROF", 27}, {"WINCH", 28},
	{"IO", 29}, {"PWR", 30}, {"SYS", 31},
}

func printSignalList() {
	signals := signalTable
	for _, s := range signals {
		fmt.Fprintf(&stdout, "%2d) SIG%-8s", s.num, s.name)
		if s.num%4 == 0 {
			fmt.Fprintln(&stdout)
		}
	}
	if len(signals)%4 != 0 {
		fmt.Fprintln(&stdout)
	}
}

func parseSignal(s string) (syscall.Signal, error) {
	s = strings.TrimPrefix(strings.ToUpper(s), "SIG")
	for _, sig := range signalTable {
		if sig.name == s {
			return syscall.Signal(sig.num), nil
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, usagef("unknown signal: %s", s)
	}
	return syscall.Signal(n), nil
}

func formatState(s service.ServiceState) string {
	switch s {
	case service.StateStopped:
		return "STOPPED"
	case service.StateStarting:
		return "STARTING"
	case service.StateStarted:
		return "STARTED"
	case service.StateStopping:
		return "STOPPING"
	default:
		return fmt.Sprintf("STATE(%d)", s)
	}
}

func formatTarget(s service.ServiceState) string {
	switch s {
	case service.StateStopped:
		return "stop"
	case service.StateStarted:
		return "start"
	default:
		return fmt.Sprintf("target(%d)", s)
	}
}

// checkAssignments refuses a KEY=VALUE list with something else in it, so
// that one word too many ("A=two words") sets nothing.
func checkAssignments(args []string) error {
	for _, a := range args {
		if i := strings.IndexByte(a, '='); i <= 0 {
			return usagef("invalid format: expected KEY=VALUE, got %q", a)
		}
	}
	return nil
}

func cmdSetEnv(conn net.Conn, svcName, kvPair string) error {
	idx := strings.IndexByte(kvPair, '=')
	if idx < 0 {
		return usagef("invalid format: expected KEY=VALUE, got %q", kvPair)
	}
	key := kvPair[:idx]
	value := kvPair[idx+1:]

	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}

	payload := control.EncodeSetEnv(handle, key, value, false)
	if err := control.WritePacket(conn, control.CmdSetEnv, payload); err != nil {
		return err
	}

	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyACK {
		return fmt.Errorf("setenv failed: reply %s", control.ReplyWord(rply))
	}
	info("Service '%s': set %s=%s\n", svcName, key, value)
	return nil
}

func cmdUnsetEnv(conn net.Conn, svcName, key string) error {
	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}

	payload := control.EncodeSetEnv(handle, key, "", true)
	if err := control.WritePacket(conn, control.CmdSetEnv, payload); err != nil {
		return err
	}

	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyACK {
		return fmt.Errorf("unsetenv failed: reply %s", control.ReplyWord(rply))
	}
	info("Service '%s': unset %s\n", svcName, key)
	return nil
}

func cmdResetEnv(conn net.Conn, svcName string) error {
	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}

	if err := control.WritePacket(conn, control.CmdResetEnv, control.EncodeHandle(handle)); err != nil {
		return err
	}

	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyACK {
		return fmt.Errorf("reset-env failed: reply %s", control.ReplyWord(rply))
	}
	info("Service '%s': cleared runtime environment\n", svcName)
	return nil
}

func cmdGetAllEnv(conn net.Conn, svcName string) error {
	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}

	if err := control.WritePacket(conn, control.CmdGetAllEnv, control.EncodeHandle(handle)); err != nil {
		return err
	}

	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply == control.RplyNAK && len(payload) > 0 {
		return fmt.Errorf("getallenv: %s", payload)
	}
	if rply != control.RplyEnvList {
		return fmt.Errorf("getallenv failed: reply %s", control.ReplyWord(rply))
	}

	env, err := control.DecodeEnvList(payload)
	if err != nil {
		return err
	}

	if len(env) == 0 {
		fmt.Fprintf(&stdout, "Service '%s': no runtime environment variables set.\n", svcName)
		return nil
	}

	// Sort keys for stable output
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&stdout, "%s=%s\n", util.QuoteEnvName(k), util.QuoteEnvValue(env[k]))
	}
	return nil
}

func cmdSetEnvGlobal(conn net.Conn, kvPair string) error {
	idx := strings.IndexByte(kvPair, '=')
	if idx < 0 {
		return usagef("invalid format: expected KEY=VALUE, got %q", kvPair)
	}
	key := kvPair[:idx]
	value := kvPair[idx+1:]
	if err := setEnvGlobal(conn, key, value); err != nil {
		return err
	}
	info("Global: set %s=%s\n", key, value)
	return nil
}

// setEnvGlobal sets one variable in the daemon's global environment.
func setEnvGlobal(conn net.Conn, key, value string) error {
	payload := control.EncodeSetEnv(0, key, value, false)
	if err := control.WritePacket(conn, control.CmdSetEnv, payload); err != nil {
		return err
	}
	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyACK {
		return fmt.Errorf("setenv-global failed: reply %s", control.ReplyWord(rply))
	}
	return nil
}

func cmdUnsetEnvGlobal(conn net.Conn, key string) error {
	payload := control.EncodeSetEnv(0, key, "", true)
	if err := control.WritePacket(conn, control.CmdSetEnv, payload); err != nil {
		return err
	}

	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyACK {
		return fmt.Errorf("unsetenv-global failed: reply %s", control.ReplyWord(rply))
	}
	info("Global: unset %s\n", key)
	return nil
}

func cmdGetAllEnvGlobal(conn net.Conn) error {
	if err := control.WritePacket(conn, control.CmdGetAllEnv, control.EncodeHandle(0)); err != nil {
		return err
	}

	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply == control.RplyNAK && len(payload) > 0 {
		return fmt.Errorf("getallenv-global: %s", payload)
	}
	if rply != control.RplyEnvList {
		return fmt.Errorf("getallenv-global failed: reply %s", control.ReplyWord(rply))
	}

	env, err := control.DecodeEnvList(payload)
	if err != nil {
		return err
	}

	if len(env) == 0 {
		fmt.Fprintln(&stdout, "No global environment variables set.")
		return nil
	}

	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&stdout, "%s=%s\n", util.QuoteEnvName(k), util.QuoteEnvValue(env[k]))
	}
	return nil
}

func parseDepType(s string) (service.DependencyType, error) {
	switch s {
	case "depends-on", "regular":
		return service.DepRegular, nil
	case "waits-for", "soft":
		return service.DepWaitsFor, nil
	case "wants":
		return service.DepSoft, nil
	case "depends-ms", "milestone":
		return service.DepMilestone, nil
	case "prepared-by":
		return service.DepPreparedBy, nil
	case "before":
		return service.DepBefore, nil
	case "after":
		return service.DepAfter, nil
	default:
		return 0, usagef("unknown dependency type: %s (use depends-on, waits-for, wants, depends-ms, prepared-by, before, after)", s)
	}
}

// orderDepArgs accepts both argument orders for add-dep / rm-dep and
// returns (from, depType, to).
//
// slinitctl has always taken `<from> <dep-type> <to>`, while dinit takes
// `add-dep <type> <from> <to>` — and slinitctl(8) documented dinit's
// order, so the manual and the implementation disagreed for as long as
// both existed. Rather than break whichever set of scripts was following
// the other, both work: the dependency-type vocabulary is a closed set,
// so whichever position holds one of its names is the type.
//
// The ambiguity is a service actually named `waits-for` (or another type
// name) in the first position. The middle position wins there, because
// that is the order this CLI has always implemented and the one its own
// usage string prints.
func orderDepArgs(a, b, c string) (from, depType, to string) {
	if _, err := parseDepType(b); err == nil {
		return a, b, c // <from> <dep-type> <to> — slinitctl's own order
	}
	if _, err := parseDepType(a); err == nil {
		return b, a, c // <dep-type> <from> <to> — dinit's order
	}
	// Neither position names a type: pass the middle one through so the
	// caller reports the same "unknown dependency type" it always did.
	return a, b, c
}

func cmdAddDep(conn net.Conn, fromName, depTypeStr, toName string) error {
	depType, err := parseDepType(depTypeStr)
	if err != nil {
		return err
	}

	handleFrom, err := loadServiceHandle(conn, fromName)
	if err != nil {
		return err
	}
	handleTo, err := loadServiceHandle(conn, toName)
	if err != nil {
		return err
	}

	if handleFrom == handleTo { // the daemon refuses it too
		return fmt.Errorf("add-dep: '%s' and '%s': %w", fromName, toName, service.ErrDependencySelf)
	}

	payload := control.EncodeDepRequest(handleFrom, handleTo, uint8(depType))
	if err := control.WritePacket(conn, control.CmdAddDep, payload); err != nil {
		return err
	}

	rply, why, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply == control.RplyNAK && len(why) > 0 {
		return fmt.Errorf("add-dep %s -> %s: %s", fromName, toName, why)
	}
	if rply != control.RplyACK {
		return fmt.Errorf("add-dep failed: reply %s", control.ReplyWord(rply))
	}
	info("Added %s dependency: %s -> %s\n", depTypeStr, fromName, toName)
	return nil
}

func cmdRmDep(conn net.Conn, fromName, depTypeStr, toName string) error {
	depType, err := parseDepType(depTypeStr)
	if err != nil {
		return err
	}

	handleFrom, err := loadServiceHandle(conn, fromName)
	if err != nil {
		return err
	}
	handleTo, err := loadServiceHandle(conn, toName)
	if err != nil {
		return err
	}

	payload := control.EncodeDepRequest(handleFrom, handleTo, uint8(depType))
	// v7+ daemons answer CmdRmDepV7 with the target's status on the
	// same round-trip — mirror of CmdEnableServiceV7. Lets the caller
	// see whether the removal actually caused the target to stop,
	// closing the race where a follow-up status query might catch it
	// mid-transition. Fall back to plain CmdRmDep (ACK reply) on
	// older peers so mixed-version pairs still work.
	useV7 := peerCPVersion >= 7
	cmd := control.CmdRmDep
	if useV7 {
		cmd = control.CmdRmDepV7
	}
	if err := control.WritePacket(conn, cmd, payload); err != nil {
		return err
	}

	rply, replyPayload, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		info("Removed %s dependency: %s -> %s\n", depTypeStr, fromName, toName)
	case control.RplyServiceStatus:
		// v7 reply: [dep_exists(1B)][status_v6(22B)]. dep_exists is
		// always 0 after a successful remove; the byte is kept for
		// wire symmetry with ENABLE_SERVICE_V7.
		if !useV7 || len(replyPayload) < 1 {
			return fmt.Errorf("rm-dep: malformed status reply")
		}
		state := decodeServiceState(replyPayload[1:])
		info("Removed %s dependency: %s -> %s (target now %s)\n",
			depTypeStr, fromName, toName, state)
	case control.RplyNAK:
		return fmt.Errorf("dependency %s -> %s (%s) not found", fromName, toName, depTypeStr)
	default:
		return fmt.Errorf("rm-dep failed: reply %s", control.ReplyWord(rply))
	}
	return nil
}

// decodeServiceState returns a compact human-readable target-state
// label extracted from a status_v6 buffer. Used by cmdRmDep's v7
// path to report the after-removal state. Falls back to "unknown"
// when the buffer is too short.
func decodeServiceState(status []byte) string {
	if len(status) < 1 {
		return "unknown"
	}
	// status_v6 first byte is the current state enum (matches
	// pkg/service.ServiceState); reuse the enum's String via a small
	// map so we don't tie the CLI to pkg/service.
	switch status[0] {
	case 0:
		return "STOPPED"
	case 1:
		return "STARTING"
	case 2:
		return "STARTED"
	case 3:
		return "STOPPING"
	default:
		return fmt.Sprintf("state(%d)", status[0])
	}
}

func cmdEnable(conn net.Conn, name string, from string, noWait bool) error {
	if peerIsDinit {
		return enableDisableDinit(conn, true, name, from, noWait)
	}
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	var payload []byte
	if from != "" {
		fromHandle, err := loadServiceHandle(conn, from)
		if err != nil {
			return err
		}
		payload = make([]byte, 8)
		binary.LittleEndian.PutUint32(payload, handle)
		binary.LittleEndian.PutUint32(payload[4:], fromHandle)
	} else {
		payload = control.EncodeHandle(handle)
	}

	// v7+ daemons answer CmdEnableServiceV7 with the target's status on
	// the same round-trip — that closes the race where the target could
	// finish starting between our enable request and a follow-up status
	// query. Fall back to plain CmdEnableService (ACK reply) on older
	// peers so mixed-version pairs still work.
	useV7 := peerCPVersion >= 7
	cmd := control.CmdEnableService
	if useV7 {
		cmd = control.CmdEnableServiceV7
	}
	if err := control.WritePacket(conn, cmd, payload); err != nil {
		return err
	}

	rply, replyPayload, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		info("Service '%s' enabled.\n", name)
	case control.RplyServiceStatus:
		// v7 reply: [dep_exists(1B)][status_v6(22B)]
		if !useV7 || len(replyPayload) < 1 {
			return fmt.Errorf("enable failed: malformed status reply")
		}
		depExists := replyPayload[0] != 0
		if depExists {
			// As in dinit, it starts nothing: enabling what was stopped on
			// purpose leaves it stopped.
			info("Service '%s' already enabled.\n", name)
			return nil
		}
		info("Service '%s' enabled.\n", name)
		return awaitEnabled(conn, handle, name, replyPayload[1:], noWait)
	case control.RplyNAK:
		if len(replyPayload) > 0 {
			// The daemon says why: a persist failure, with the
			// runtime enable in place.
			return fmt.Errorf("could not enable service '%s': %s", name, replyPayload)
		}
		return fmt.Errorf("could not enable service '%s': no boot service configured", name)
	case control.RplyShuttingDown:
		return fmt.Errorf("system is shutting down")
	default:
		return fmt.Errorf("enable failed: reply %s", control.ReplyWord(rply))
	}
	return nil
}

// Status bytes in a v6 status: the service's state, then its target.
const (
	statusStopped  = 0
	statusStarted  = 2
	statusStopping = 3
)

// awaitEnabled waits for a service just enabled to start, as dinitctl does and
// as `start` does here: without it `slinitctl enable foo && ...` reported success
// for a service that then failed to start. status is the daemon's reply, taken
// after the request, so a service already there sends no event to wait for.
func awaitEnabled(conn net.Conn, handle uint32, name string, status []byte, noWait bool) error {
	if noWait || len(status) < 1 {
		return nil
	}
	switch status[0] {
	case statusStarted:
	case statusStopped:
		if len(status) > 2 && status[2]&control.StatusFlagStartFailed != 0 {
			return fmt.Errorf("service '%s' failed to start", name)
		}
		if !enableNowFollows {
			info("Note: service '%s' was not started; the service it is enabled from may not be running.\n", name)
		}
		return nil
	default:
		if err := awaitStartOutcome(conn, handle, name); err != nil {
			return err
		}
	}
	info("Service '%s' started.\n", name)
	return nil
}

// awaitDisabled waits for a service just disabled to stop, or says that it is
// not going to: something else may require it, and disabling does not take that
// down, so a script reading "disabled" should not assume it is gone.
func awaitDisabled(conn net.Conn, handle uint32, name string, status []byte, noWait bool) error {
	if noWait || len(status) < 2 {
		return nil
	}
	switch {
	case status[0] == statusStopped:
	case status[0] == statusStopping && status[1] == statusStopped:
		if err := awaitStopOutcome(conn, handle, name); err != nil {
			return err
		}
	default:
		if !enableNowFollows {
			info("Note: service '%s' is not stopping; it was started explicitly, or something else requires it. Use 'slinitctl stop' to stop it.\n", name)
		}
		return nil
	}
	info("Service '%s' stopped.\n", name)
	return nil
}

func cmdUnpin(conn net.Conn, name string) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	if err := control.WritePacket(conn, control.CmdUnpinService, control.EncodeHandle(handle)); err != nil {
		return err
	}

	rply, _, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		info("Service '%s' unpinned.\n", name)
	default:
		return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	return nil
}

// cmdDisable takes the target service name and (optional) explicit
// "from" service, and routes to one of two wires:
//
//	dinitCompat=true (or --dinit-compat flag): emits the dinit-native
//	  wire — CmdRmDepV7 removes the runtime dep, then client-side
//	  symlink cleanup uses CmdQueryServiceLoadDir to find the
//	  from-service's on-disk dir and remove waits-for.d/<target>.
//	  Wire-compatible with real dinit daemons that don't know
//	  slinit's CmdDisableService opcode. Requires the client to be
//	  on the same machine as the daemon (or on a filesystem where
//	  the symlink is reachable) for the on-disk cleanup step;
//	  runtime removal succeeds either way and the on-disk artifact
//	  is orphaned with a warning otherwise.
//
//	dinitCompat=false (default): uses CmdDisableServiceV7 when
//	  peerCPVersion >= 7 (falling back to CmdDisableService for
//	  older peers). Slinit-native atomic path — server does rm-dep +
//	  symlink cleanup + StopService in one round-trip. Works
//	  remote. V7 reply carries the target's status so we can print
//	  the resulting state ("target now STOPPED").
func cmdDisable(conn net.Conn, name string, from string, dinitCompat, noWait bool) error {
	if peerIsDinit {
		return enableDisableDinit(conn, false, name, from, noWait)
	}
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	if dinitCompat {
		return cmdDisableDinitWire(conn, name, handle, from, noWait)
	}

	// Slinit-native atomic path.
	var payload []byte
	if from != "" {
		fromHandle, err := loadServiceHandle(conn, from)
		if err != nil {
			return err
		}
		payload = make([]byte, 8)
		binary.LittleEndian.PutUint32(payload, handle)
		binary.LittleEndian.PutUint32(payload[4:], fromHandle)
	} else {
		payload = control.EncodeHandle(handle)
	}

	useV7 := peerCPVersion >= 7
	cmd := control.CmdDisableService
	if useV7 {
		cmd = control.CmdDisableServiceV7
	}
	if err := control.WritePacket(conn, cmd, payload); err != nil {
		return err
	}

	rply, replyPayload, err := readReply(conn)
	if err != nil {
		return err
	}

	switch rply {
	case control.RplyACK:
		info("Service '%s' disabled.\n", name)
	case control.RplyServiceStatus:
		// v7 reply: [dep_exists(1B)][status_v6(22B)]. dep_exists always
		// 0 on a successful disable; kept for wire symmetry.
		if !useV7 || len(replyPayload) < 2 {
			return fmt.Errorf("disable: malformed status reply")
		}
		info("Service '%s' disabled.\n", name)
		return awaitDisabled(conn, handle, name, replyPayload[1:], noWait)
	case control.RplyNAK:
		if len(replyPayload) > 0 {
			// The daemon says why: the link is still there, with the
			// runtime disable in place.
			return fmt.Errorf("could not disable service '%s': %s", name, replyPayload)
		}
		return fmt.Errorf("could not disable service '%s': no boot service configured", name)
	default:
		return fmt.Errorf("disable failed: reply %s", control.ReplyWord(rply))
	}
	return nil
}

// cmdDisableDinitWire implements the --dinit-compat path: remove the
// runtime dep via CmdRmDepV7 (or CmdRmDep on old peers) and then
// remove the on-disk waits-for.d symlink client-side. Falls back to
// "boot" for the "from" service when --from wasn't specified, matching
// slinit's own server-side auto-detection default.
func cmdDisableDinitWire(conn net.Conn, name string, targetHandle uint32, from string, noWait bool) error {
	if from == "" {
		from = "boot"
	}
	fromHandle, err := loadServiceHandle(conn, from)
	if err != nil {
		return fmt.Errorf("--dinit-compat: load from-service %q: %w", from, err)
	}

	// Query the from-service's on-disk directory BEFORE removing the
	// dep so a failure to answer stops us early (avoids an orphaned
	// symlink whose owning dir we can't locate afterwards).
	fromDir, err := queryServiceLoadDir(conn, fromHandle)
	if err != nil {
		// Warn but proceed — the runtime dep removal still succeeds.
		fmt.Fprintf(os.Stderr,
			"slinit: --dinit-compat: could not query load dir for %q (%v); waits-for.d symlink will be orphaned\n",
			from, err)
	}

	// Remove the waits-for dep via V7 (fallback to plain rm-dep on old
	// peers). This is the same wire dinit's disable uses.
	payload := control.EncodeDepRequest(fromHandle, targetHandle, uint8(2)) // 2 = DepWaitsFor
	useV7 := peerCPVersion >= 7
	cmd := control.CmdRmDep
	if useV7 {
		cmd = control.CmdRmDepV7
	}
	if err := control.WritePacket(conn, cmd, payload); err != nil {
		return err
	}
	rply, replyPayload, err := readReply(conn)
	if err != nil {
		return err
	}
	var status []byte
	switch rply {
	case control.RplyACK:
		// pre-V7 daemon; no inline status, so nothing to wait from
	case control.RplyServiceStatus:
		if useV7 && len(replyPayload) >= 2 {
			status = replyPayload[1:]
		}
	case control.RplyNAK:
		return fmt.Errorf("--dinit-compat: dep %s -> %s not present", from, name)
	default:
		return fmt.Errorf("--dinit-compat: unexpected reply %s", control.ReplyWord(rply))
	}

	// Client-side symlink cleanup. ENOENT is not an error (the disable
	// still succeeded runtime; someone else may have removed the file).
	if fromDir != "" {
		linkPath := compatLinkPath(fromDir, from, name)
		if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
			// As dinitctl: it comes back at the next boot.
			return fmt.Errorf("could not disable service '%s': it was disabled for now, but its link could not be removed: %w", name, err)
		}
		statefile.SyncDir(filepath.Dir(linkPath))
	}
	info("Service '%s' disabled via --dinit-compat wire.\n", name)
	return awaitDisabled(conn, targetHandle, name, status, noWait)
}

// compatLinkPath is where enable put the symlink: the directory from declares,
// and waits-for.d beside its file only when it declares none. Assuming the latter
// left the link behind on a system whose boot says waits-for.d: boot.d, where it
// goes dangling as soon as the service's file is removed.
func compatLinkPath(fromDir, from, name string) string {
	if link, _, err := offlineLinkPath(fromDir, from, name, false); err == nil {
		return link
	}
	return filepath.Join(fromDir, "waits-for.d", name)
}

// queryServiceLoadDir asks the daemon for the on-disk directory
// where the given service's description was loaded from. Wire:
// CmdQueryServiceLoadDir(handle) → RplyServiceDscDir(count(2) +
// [len(2) + path(N)]). Returns "" without error when the service
// has no on-disk dir (loaded programmatically).
func queryServiceLoadDir(conn net.Conn, handle uint32) (string, error) {
	if err := control.WritePacket(conn, control.CmdQueryServiceLoadDir, control.EncodeHandle(handle)); err != nil {
		return "", err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return "", err
	}
	if rply == control.RplyBadReq {
		return "", fmt.Errorf("bad handle")
	}
	if rply != control.RplyServiceDscDir {
		return "", fmt.Errorf("unexpected reply %s", control.ReplyWord(rply))
	}
	if len(payload) < 2 {
		return "", fmt.Errorf("truncated reply")
	}
	count := binary.LittleEndian.Uint16(payload[:2])
	if count == 0 {
		return "", nil
	}
	if len(payload) < 4 {
		return "", fmt.Errorf("truncated reply (len prefix)")
	}
	dirLen := binary.LittleEndian.Uint16(payload[2:4])
	if len(payload) < 4+int(dirLen) {
		return "", fmt.Errorf("truncated reply (dir body)")
	}
	return string(payload[4 : 4+dirLen]), nil
}

func cmdQueryServiceName(conn net.Conn, svcName string) error {
	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}

	if err := control.WritePacket(conn, control.CmdQueryServiceName, control.EncodeHandle(handle)); err != nil {
		return err
	}

	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyServiceName {
		return fmt.Errorf("query-name failed: reply %s", control.ReplyWord(rply))
	}

	name, _, err := control.DecodeServiceName(payload)
	if err != nil {
		return err
	}
	fmt.Fprintln(&stdout, name)
	return nil
}

func cmdQueryServiceDscDir(conn net.Conn) error {
	dirs, err := queryServiceDirs(conn)
	if err != nil {
		return err
	}
	for _, d := range dirs {
		fmt.Fprintln(&stdout, d)
	}
	return nil
}

// queryServiceDirs returns the directories the daemon searches for
// service descriptions, in search order.
func queryServiceDirs(conn net.Conn) ([]string, error) {
	if err := control.WritePacket(conn, control.CmdQueryServiceDscDir, nil); err != nil {
		return nil, err
	}

	rply, payload, err := readReply(conn)
	if err != nil {
		return nil, err
	}
	if rply != control.RplyServiceDscDir {
		return nil, fmt.Errorf("service-dirs failed: reply %s", control.ReplyWord(rply))
	}

	if len(payload) < 2 {
		return nil, fmt.Errorf("response too short")
	}
	count := int(binary.LittleEndian.Uint16(payload))
	off := 2
	dirs := make([]string, 0, count)
	for i := 0; i < count; i++ {
		if len(payload) < off+2 {
			return nil, fmt.Errorf("truncated response at dir %d", i)
		}
		dirLen := int(binary.LittleEndian.Uint16(payload[off:]))
		off += 2
		if len(payload) < off+dirLen {
			return nil, fmt.Errorf("truncated response at dir %d", i)
		}
		dirs = append(dirs, string(payload[off:off+dirLen]))
		off += dirLen
	}
	return dirs, nil
}

// pickTransientDir chooses where `run` writes a transient service: the
// first runtime (tmpfs) service directory the daemon actually searches —
// /run/slinit.d for a system instance, $XDG_RUNTIME_DIR/slinit.d for a
// user one. Writing anywhere else would leave a file the daemon never
// reads, so no match is an error naming what the daemon does search.
func pickTransientDir(searched []string, runtimeDir string) (string, error) {
	candidates := []string{"/run/slinit.d"}
	if runtimeDir != "" {
		candidates = append(candidates, filepath.Clean(runtimeDir)+"/slinit.d")
	}
	for _, d := range searched {
		for _, c := range candidates {
			if filepath.Clean(d) == c {
				return c, nil
			}
		}
	}
	return "", fmt.Errorf("run: the daemon searches %s, none of them a runtime directory "+
		"(/run/slinit.d, or $XDG_RUNTIME_DIR/slinit.d for a user instance); "+
		"add one to its --services-dir", strings.Join(searched, ", "))
}

func cmdDependents(conn net.Conn, name string) error {
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}

	if err := control.WritePacket(conn, control.CmdQueryDependents, control.EncodeHandle(handle)); err != nil {
		return err
	}

	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyDependents {
		return fmt.Errorf("dependents query failed: reply %s", control.ReplyWord(rply))
	}

	if len(payload) < 4 {
		return fmt.Errorf("response too short")
	}
	count := int(binary.LittleEndian.Uint32(payload))
	off := 4

	if count == 0 {
		fmt.Fprintf(&stdout, "Service '%s' has no dependents.\n", name)
		return nil
	}

	fmt.Fprintf(&stdout, "Service '%s' has %d dependent(s):\n", name, count)
	for i := 0; i < count; i++ {
		if len(payload) < off+4 {
			return fmt.Errorf("truncated response at dependent %d", i)
		}
		depHandle := binary.LittleEndian.Uint32(payload[off:])
		off += 4

		// Query the name of each dependent
		if err := control.WritePacket(conn, control.CmdQueryServiceName, control.EncodeHandle(depHandle)); err != nil {
			fmt.Fprintf(&stdout, "  handle=%d (name query failed)\n", depHandle)
			continue
		}
		rply2, payload2, err := readReply(conn)
		if err != nil || rply2 != control.RplyServiceName {
			fmt.Fprintf(&stdout, "  handle=%d\n", depHandle)
			continue
		}
		depName, _, _ := control.DecodeServiceName(payload2)
		fmt.Fprintf(&stdout, "  %s\n", depName)
	}
	return nil
}

// cmdGraph queries all services and their forward dependencies, then outputs
// a DOT-format directed graph suitable for Graphviz visualization.
//
// Usage: slinitctl graph | dot -Tpng -o services.png
//
//	slinitctl graph | dot -Tsvg -o services.svg
func cmdGraph(conn net.Conn) error {
	// Phase 1: list all services (collect names + handles)
	type svcEntry struct {
		name   string
		state  service.ServiceState
		stype  service.ServiceType
		handle uint32
	}

	if err := control.WritePacket(conn, control.CmdListServices, nil); err != nil {
		return err
	}

	var entries []svcEntry
	for {
		rply, payload, err := readReply(conn)
		if err != nil {
			return err
		}
		if rply == control.RplyListDone {
			break
		}
		if rply != control.RplySvcInfo {
			return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
		}
		entry, _, err := control.DecodeSvcInfo(payload)
		if err != nil {
			return err
		}
		entries = append(entries, svcEntry{
			name:  entry.Name,
			state: entry.State,
			stype: entry.SvcType,
		})
	}

	// Phase 2: get handle for each service
	for i := range entries {
		namePayload := control.EncodeServiceName(entries[i].name)
		if err := control.WritePacket(conn, control.CmdFindService, namePayload); err != nil {
			return err
		}
		rply, payload, err := readReply(conn)
		if err != nil {
			return err
		}
		if rply != control.RplyServiceRecord || len(payload) < 5 {
			continue
		}
		entries[i].handle = binary.LittleEndian.Uint32(payload[1:])
	}

	// Phase 3: query forward dependencies for each service
	type depEdge struct {
		from    string
		to      string
		depType service.DependencyType
	}

	handleNames := make(map[uint32]string)
	for _, e := range entries {
		handleNames[e.handle] = e.name
	}

	var edges []depEdge
	for _, e := range entries {
		if e.handle == 0 {
			continue
		}
		if err := control.WritePacket(conn, control.CmdQueryDependencies, control.EncodeHandle(e.handle)); err != nil {
			return err
		}
		rply, payload, err := readReply(conn)
		if err != nil {
			return err
		}
		if rply != control.RplyDependencies || len(payload) < 4 {
			continue
		}

		count := int(binary.LittleEndian.Uint32(payload))
		off := 4
		for j := 0; j < count; j++ {
			if len(payload) < off+5 {
				break
			}
			depHandle := binary.LittleEndian.Uint32(payload[off:])
			dt := service.DependencyType(payload[off+4])
			off += 5

			depName, ok := handleNames[depHandle]
			if !ok {
				// Resolve name for newly allocated handle
				if err := control.WritePacket(conn, control.CmdQueryServiceName, control.EncodeHandle(depHandle)); err != nil {
					continue
				}
				rply2, payload2, err := readReply(conn)
				if err != nil || rply2 != control.RplyServiceName {
					depName = fmt.Sprintf("handle_%d", depHandle)
				} else {
					depName, _, _ = control.DecodeServiceName(payload2)
				}
				handleNames[depHandle] = depName
			}

			// A before edge is held by its target (x holds the edge of
			// `a: before: x`, see service.DepBefore); drawn from the
			// service that declared it, it reads "a before x".
			if dt == service.DepBefore {
				edges = append(edges, depEdge{from: depName, to: e.name, depType: dt})
				continue
			}
			edges = append(edges, depEdge{from: e.name, to: depName, depType: dt})
		}
	}

	// Phase 4: emit DOT output
	fmt.Fprintln(&stdout, "digraph services {")
	fmt.Fprintln(&stdout, "  rankdir=LR;")
	fmt.Fprintln(&stdout, "  node [fontname=\"sans-serif\" fontsize=10];")
	fmt.Fprintln(&stdout, "  edge [fontname=\"sans-serif\" fontsize=8];")
	fmt.Fprintln(&stdout)

	// Node styling by state and type
	for _, e := range entries {
		shape := graphNodeShape(e.stype)
		color, fillcolor := graphNodeColor(e.state)
		fmt.Fprintf(&stdout, "  %q [shape=%s style=filled fillcolor=%q color=%q];\n",
			e.name, shape, fillcolor, color)
	}
	fmt.Fprintln(&stdout)

	// Edges with dep type styling
	for _, edge := range edges {
		style, color, label := graphEdgeStyle(edge.depType)
		attrs := fmt.Sprintf("style=%s color=%q", style, color)
		if label != "" {
			attrs += fmt.Sprintf(" label=%q", label)
		}
		fmt.Fprintf(&stdout, "  %q -> %q [%s];\n", edge.from, edge.to, attrs)
	}

	fmt.Fprintln(&stdout, "}")
	return nil
}

// graphNodeShape returns the DOT shape for a service type.
func graphNodeShape(t service.ServiceType) string {
	switch t {
	case service.TypeInternal:
		return "diamond"
	case service.TypeTriggered:
		return "hexagon"
	case service.TypeScripted:
		return "box"
	case service.TypeBGProcess:
		return "doubleoctagon"
	default: // TypeProcess
		return "ellipse"
	}
}

// graphNodeColor returns (border, fill) colors based on service state.
func graphNodeColor(s service.ServiceState) (string, string) {
	switch s {
	case service.StateStarted:
		return "#2e7d32", "#c8e6c9" // green
	case service.StateStarting:
		return "#f9a825", "#fff9c4" // yellow
	case service.StateStopping:
		return "#ef6c00", "#ffe0b2" // orange
	case service.StateStopped:
		return "#c62828", "#ffcdd2" // red
	default:
		return "#616161", "#eeeeee" // grey
	}
}

// graphEdgeStyle returns (style, color, label) for a dependency type.
func graphEdgeStyle(dt service.DependencyType) (string, string, string) {
	switch dt {
	case service.DepRegular:
		return "solid", "#1565c0", "" // blue solid
	case service.DepSoft:
		return "dashed", "#7b1fa2", "wants" // purple dashed
	case service.DepWaitsFor:
		return "dashed", "#00838f", "waits-for" // teal dashed
	case service.DepMilestone:
		return "bold", "#e65100", "milestone" // orange bold
	case service.DepPreparedBy:
		return "bold", "#1565c0", "prepared-by" // blue bold (hard + restart-link)
	case service.DepBefore:
		return "dotted", "#616161", "before" // grey dotted
	case service.DepAfter:
		return "dotted", "#9e9e9e", "after" // light grey dotted
	default:
		return "solid", "#000000", ""
	}
}

func cmdQueryLoadMech(conn net.Conn) error {
	if err := control.WritePacket(conn, control.CmdQueryLoadMech, nil); err != nil {
		return err
	}

	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyLoaderMech {
		return fmt.Errorf("query-load-mech failed: reply %s", control.ReplyWord(rply))
	}

	// Wire format: loaderType(1) + cwdLen(4) + cwd(N) + numDirs(4) + [dirLen(4) + dir(N)]*
	if len(payload) < 9 {
		return fmt.Errorf("response too short")
	}
	loaderType := payload[0]
	off := 1
	cwdLen := int(binary.LittleEndian.Uint32(payload[off:]))
	off += 4
	if len(payload) < off+cwdLen {
		return fmt.Errorf("truncated cwd")
	}
	cwd := string(payload[off : off+cwdLen])
	off += cwdLen

	if len(payload) < off+4 {
		return fmt.Errorf("truncated dir count")
	}
	numDirs := int(binary.LittleEndian.Uint32(payload[off:]))
	off += 4

	fmt.Fprintf(&stdout, "Loader type: %d (directory)\n", loaderType)
	fmt.Fprintf(&stdout, "Working dir: %s\n", cwd)
	fmt.Fprintf(&stdout, "Service directories (%d):\n", numDirs)
	for i := 0; i < numDirs; i++ {
		if len(payload) < off+4 {
			return fmt.Errorf("truncated dir %d", i)
		}
		dirLen := int(binary.LittleEndian.Uint32(payload[off:]))
		off += 4
		if len(payload) < off+dirLen {
			return fmt.Errorf("truncated dir %d", i)
		}
		fmt.Fprintf(&stdout, "  %s\n", string(payload[off:off+dirLen]))
		off += dirLen
	}
	return nil
}

func stopReasonStr(r uint8) string {
	switch service.StoppedReason(r) {
	case service.ReasonNormal:
		return "normal"
	case service.ReasonDepRestart:
		return "dependency-restart"
	case service.ReasonDepFailed:
		return "dependency-failed"
	case service.ReasonFailed:
		return "failed"
	case service.ReasonExecFailed:
		return "exec-failed"
	case service.ReasonTimedOut:
		return "timed-out"
	case service.ReasonTerminated:
		return "terminated"
	default:
		return fmt.Sprintf("unknown(%d)", r)
	}
}

func cmdListServices5(conn net.Conn) error {
	if err := control.WritePacket(conn, control.CmdListServices5, nil); err != nil {
		return err
	}

	for {
		rply, payload, err := readReply(conn)
		if err != nil {
			return err
		}

		if rply == control.RplyListDone {
			break
		}

		if rply != control.RplySvcInfo {
			return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
		}

		entry, _, err := control.DecodeSvcInfo5(payload)
		if err != nil {
			return err
		}

		state := service.ServiceState(entry.Status.State).String()
		target := service.ServiceState(entry.Status.TargetState).String()
		reason := stopReasonStr(entry.Status.StopReason)

		fmt.Fprintf(&stdout, "%-20s state=%-10s target=%-10s stop-reason=%-20s",
			entry.Name, state, target, reason)
		if entry.Status.Flags&control.StatusFlagHasPID != 0 {
			fmt.Fprintf(&stdout, " [has-pid]")
		}
		if entry.Status.ExecStage != 0 {
			fmt.Fprintf(&stdout, " exec-stage=%d", entry.Status.ExecStage)
		}
		fmt.Fprintln(&stdout)
	}
	return nil
}

func cmdServiceStatus5(conn net.Conn, svcName string, long bool) error {
	handle, err := loadServiceHandle(conn, svcName)
	if err != nil {
		return err
	}

	if err := control.WritePacket(conn, control.CmdServiceStatus5, control.EncodeHandle(handle)); err != nil {
		return err
	}

	rply, payload, err := readReply(conn)
	if err != nil {
		return err
	}
	if rply != control.RplyServiceStatus {
		return fmt.Errorf("status5 failed: reply %s", control.ReplyWord(rply))
	}

	status, err := control.DecodeServiceStatus5(payload)
	if err != nil {
		return err
	}

	// Piggy-back a v1 status query for Type/PID/ExitStatus — those
	// live outside the fixed 14-byte v5 wire but are cheap to fetch on
	// the same connection, and printing them here saves the operator
	// a second round-trip.
	var v1 control.ServiceStatusInfo
	var haveV1 bool
	if err := control.WritePacket(conn, control.CmdServiceStatus, control.EncodeHandle(handle)); err == nil {
		if r, p, err := readReply(conn); err == nil && r == control.RplyServiceStatus {
			if s, err := control.DecodeServiceStatus(p); err == nil {
				v1 = s
				haveV1 = true
			}
		}
	}

	state := service.ServiceState(status.State).String()
	target := service.ServiceState(status.TargetState).String()
	reason := stopReasonStr(status.StopReason)

	fmt.Fprintf(&stdout, "Service: %s\n", svcName)
	if haveV1 {
		fmt.Fprintf(&stdout, "  Type:        %s\n", v1.SvcType)
	}
	if desc, err := fetchDescription(conn, handle); err == nil && desc != "" {
		fmt.Fprintf(&stdout, "  Description: %s\n", desc)
	}
	fmt.Fprintf(&stdout, "  State:       %s\n", state)
	fmt.Fprintf(&stdout, "  Target:      %s\n", target)
	fmt.Fprintf(&stdout, "  Stop-reason: %s\n", reason)
	fmt.Fprintf(&stdout, "  Flags:       0x%02x", status.Flags)
	if status.Flags&control.StatusFlagHasPID != 0 {
		fmt.Fprintf(&stdout, " [has-pid]")
	}
	if status.Flags&control.StatusFlagMarkedActive != 0 {
		fmt.Fprintf(&stdout, " [active]")
	}
	if status.Flags&control.StatusFlagWaitingDeps != 0 {
		fmt.Fprintf(&stdout, " [waiting-deps]")
	}
	if status.Flags&control.StatusFlagHasConsole != 0 {
		fmt.Fprintf(&stdout, " [console]")
	}
	if status.Flags&control.StatusFlagStartFailed != 0 {
		fmt.Fprintf(&stdout, " [start-failed]")
	}
	fmt.Fprintln(&stdout)
	if haveV1 && status.Flags&control.StatusFlagHasPID != 0 {
		fmt.Fprintf(&stdout, "  PID:         %d\n", v1.PID)
	}
	// -1 is the sentinel for "no status": the daemon sends it while the
	// service is running, and for a process killed by a signal (the code
	// is then in si_status). Zero is a real exit code, so the guard is
	// >= 0 — `> 0` hid every clean exit, which is the one an operator
	// most often wants confirmed.
	if haveV1 && v1.ExitStatus >= 0 {
		fmt.Fprintf(&stdout, "  Exit:        %d\n", v1.ExitStatus)
	}
	// A fork-time failure puts the stage in ExecStage and the errno in
	// the SiCode field (see EncodeServiceStatus5 in
	// pkg/control/protocol.go). Which of the two layouts is on the wire
	// used to be inferred from the stage field being nonzero, and
	// StageArrangeFDs is 0 — so a failure in the very first stage fell
	// through to the else branch and printed its errno as if it were an
	// si_code: "si_code: 9 (?)" for an EBADF, with the fact that exec
	// never happened nowhere on screen.
	//
	// Two signals, because there are two wires. StatusFlagExecFailed is
	// set by exactly the condition the encoder switches on, and is the
	// authoritative answer from a slinit daemon that has it. The stop
	// reason is the fallback: dinit chooses the layout that way too
	// (fill_status_buffer in its control.cc keys on
	// stopped_reason_t::EXECFAILED), so this keeps reading an older
	// slinit, or a dinit, correctly.
	execFailed := status.Flags&control.StatusFlagExecFailed != 0 ||
		service.StoppedReason(status.StopReason) == service.ReasonExecFailed
	if execFailed {
		fmt.Fprintf(&stdout, "  Exec-stage:  %d (%s)\n", status.ExecStage, execStageName(status.ExecStage))
		fmt.Fprintf(&stdout, "  Exec-errno:  %d (%s)\n", status.SiCode, errnoName(status.SiCode))
		if hint := execErrnoHint(status.ExecStage, status.SiCode); hint != "" {
			fmt.Fprintf(&stdout, "  Exec-hint:   %s\n", hint)
		}
	} else {
		fmt.Fprintf(&stdout, "  si_code:     %d (%s)\n", status.SiCode, siCodeName(status.SiCode))
		if status.SiCode == 2 /*CLD_KILLED*/ || status.SiCode == 3 /*CLD_DUMPED*/ {
			fmt.Fprintf(&stdout, "  si_status:   %d (%s)\n", status.SiStatus, signalNameByNum(status.SiStatus))
		} else {
			fmt.Fprintf(&stdout, "  si_status:   %d\n", status.SiStatus)
		}
	}

	// -l/--long: append every configured field. Uses the same wire as
	// `slinitctl show` (CmdServiceShow) so the two commands stay in
	// lockstep — anything RenderShow adds tomorrow lands here too
	// without a second edit.
	if long {
		if err := control.WritePacket(conn, control.CmdServiceShow, control.EncodeHandle(handle)); err == nil {
			if r, p, err := readReply(conn); err == nil && r == control.RplyServiceShow {
				fmt.Fprintln(&stdout)
				fmt.Fprintln(&stdout, "  Details:")
				for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
					fmt.Fprintf(&stdout, "    %s\n", line)
				}
			}
		}
	}
	return nil
}

// siCodeName translates a wait(2) siginfo_t.si_code into the CLD_*
// symbol so an operator can grep for `si_code: ... (CLD_KILLED)` when
// hunting non-normal terminations. Zero (no wait event yet) renders
// as an explicit "(none)" so nothing implies a value that isn't set.
func siCodeName(code int32) string {
	switch code {
	case 0:
		return "none"
	case 1:
		return "CLD_EXITED"
	case 2:
		return "CLD_KILLED"
	case 3:
		return "CLD_DUMPED"
	case 4:
		return "CLD_TRAPPED"
	case 5:
		return "CLD_STOPPED"
	case 6:
		return "CLD_CONTINUED"
	}
	return "unknown"
}

// signalNameByNum resolves a signal number to its SIG* symbol. Used
// when si_code is CLD_KILLED / CLD_DUMPED and si_status is the signal
// that killed the process.
func signalNameByNum(n int32) string {
	switch n {
	case 1:
		return "SIGHUP"
	case 2:
		return "SIGINT"
	case 3:
		return "SIGQUIT"
	case 4:
		return "SIGILL"
	case 5:
		return "SIGTRAP"
	case 6:
		return "SIGABRT"
	case 7:
		return "SIGBUS"
	case 8:
		return "SIGFPE"
	case 9:
		return "SIGKILL"
	case 10:
		return "SIGUSR1"
	case 11:
		return "SIGSEGV"
	case 12:
		return "SIGUSR2"
	case 13:
		return "SIGPIPE"
	case 14:
		return "SIGALRM"
	case 15:
		return "SIGTERM"
	case 17:
		return "SIGCHLD"
	case 18:
		return "SIGCONT"
	case 19:
		return "SIGSTOP"
	case 20:
		return "SIGTSTP"
	case 24:
		return "SIGXCPU"
	case 25:
		return "SIGXFSZ"
	case 26:
		return "SIGVTALRM"
	case 27:
		return "SIGPROF"
	case 28:
		return "SIGWINCH"
	case 29:
		return "SIGIO"
	case 30:
		return "SIGPWR"
	case 31:
		return "SIGSYS"
	}
	return "signal-" + strconv.Itoa(int(n))
}

// execStageName mirrors pkg/process.ExecStage.String() but for the
// wire representation we get here (uint16 raw). Keeps the CLI free
// of an extra process-pkg import for a translation table.
func execStageName(stage uint16) string {
	stages := []string{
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
	if int(stage) < len(stages) {
		return stages[stage]
	}
	return "unknown"
}

// execErrnoHint is what an errno of a failed start means where its name
// points the wrong way: clone(2) says "no space left on device" when a
// limit on namespaces is reached. The daemon's log names the limit; the
// wire has the errno only.
func execErrnoHint(stage uint16, n int32) string {
	if execStageName(stage) == "executing command" && n == int32(syscall.ENOSPC) {
		return "a limit on namespaces may be reached, see /proc/sys/user/max_*_namespaces (or a file system is full)"
	}
	return ""
}

// errnoName resolves the top handful of errno values slinit's fork
// path is likely to surface. Falls through to numeric for anything
// else — the operator can still look it up in errno(3).
func errnoName(n int32) string {
	switch n {
	case 0:
		return "OK"
	case 1:
		return "EPERM"
	case 2:
		return "ENOENT"
	case 5:
		return "EIO"
	case 9:
		return "EBADF"
	case 12:
		return "ENOMEM"
	case 13:
		return "EACCES"
	case 14:
		return "EFAULT"
	case 17:
		return "EEXIST"
	case 20:
		return "ENOTDIR"
	case 21:
		return "EISDIR"
	case 22:
		return "EINVAL"
	case 24:
		return "EMFILE"
	case 28:
		return "ENOSPC"
	case 38:
		return "ENOSYS"
	}
	return "errno-" + strconv.Itoa(int(n))
}

// cmdCompletion outputs a shell completion script to stdout.
func cmdPlatform() {
	detected := platform.Detect()
	if detected == platform.None {
		fmt.Fprintln(&stdout, "Platform: bare-metal")
	} else {
		fmt.Fprintf(&stdout, "Platform: %s\n", detected)
	}
}

// evalFileCompare returns the exit code that cmdFileCompare would use for
// the given operation and two paths. Extracted so it can be unit-tested
// without process termination.
//
// Return codes:
//
//	0 — condition is true
//	1 — condition is false (or a path is missing)
//	2 — a genuine stat error (other than ENOENT)
func evalFileCompare(op, a, b string) (int, error) {
	statA, errA := os.Stat(a)
	statB, errB := os.Stat(b)
	if errA != nil || errB != nil {
		// Match OpenRC semantics: a missing file means the comparison is
		// false rather than a hard error. Only surface a non-fatal exit 2
		// for genuine stat errors other than ENOENT, so service scripts
		// can still branch on the result.
		if errA != nil && !os.IsNotExist(errA) {
			return 2, errA
		}
		if errB != nil && !os.IsNotExist(errB) {
			return 2, errB
		}
		return 1, nil
	}

	var result bool
	switch op {
	case "is-newer-than":
		result = statA.ModTime().After(statB.ModTime())
	case "is-older-than":
		result = statA.ModTime().Before(statB.ModTime())
	}
	if result {
		return 0, nil
	}
	return 1, nil
}

// cmdFileCompare implements the is-newer-than and is-older-than subcommands,
// mirroring OpenRC's is_newer_than(1) / is_older_than(1) helpers used by
// service scripts for conditional restarts when a config file changes.
func cmdFileCompare(op, a, b string) {
	code, err := evalFileCompare(op, a, b)
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinitctl %s: %v\n", op, err)
	}
	os.Exit(code)
}

func cmdCompletion(shell string) {
	switch shell {
	case "bash", "zsh", "fish":
		fmt.Fprint(&stdout, completionScript(shell))
	default:
		usageFatal("Unsupported shell: %s (use bash, zsh, or fish)", shell)
	}
}

// cmdAttach connects to a service's vtty Unix socket for interactive terminal access.
// Puts the local terminal in raw mode, forwards I/O bidirectionally, and
// detaches on Ctrl+] (0x1d).
func cmdAttach(svcName string, userMode bool) error {
	vttyPath := filepath.Join(service.VTTYSocketDir(userMode), fmt.Sprintf("vtty-%s.sock", svcName))

	conn, err := net.Dial("unix", vttyPath)
	if err != nil {
		return fmt.Errorf("cannot attach to '%s': %v (vtty socket: %s)", svcName, err, vttyPath)
	}
	defer conn.Close()

	// Save terminal state and set raw mode
	oldState, err := makeRaw(int(os.Stdin.Fd()))
	if err != nil {
		return fmt.Errorf("failed to set raw mode: %v", err)
	}
	defer restoreTerminal(int(os.Stdin.Fd()), oldState)

	fmt.Fprintf(os.Stderr, "\r\n[attached to %s — press Ctrl+] to detach]\r\n", svcName)

	// Forward vtty output → stdout
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		buf := make([]byte, 4096)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				os.Stdout.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()

	// Forward stdin → vtty (with Ctrl+] detach detection)
	go func() {
		buf := make([]byte, 256)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				conn.Close()
				return
			}
			for i := 0; i < n; i++ {
				if buf[i] == 0x1d { // Ctrl+]
					fmt.Fprintf(os.Stderr, "\r\n[detached from %s]\r\n", svcName)
					conn.Close()
					return
				}
			}
			conn.Write(buf[:n])
		}
	}()

	<-doneCh
	return nil
}

// makeRaw sets the terminal to raw mode and returns the old state.
func makeRaw(fd int) (*syscall.Termios, error) {
	var oldState syscall.Termios
	_, _, errno := syscall.Syscall6(syscall.SYS_IOCTL, uintptr(fd),
		uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&oldState)), 0, 0, 0)
	if errno != 0 {
		return nil, errno
	}

	newState := oldState
	// Disable canonical mode, echo, signals
	newState.Lflag &^= syscall.ICANON | syscall.ECHO | syscall.ISIG | syscall.IEXTEN
	// Disable input processing
	newState.Iflag &^= syscall.BRKINT | syscall.ICRNL | syscall.INPCK | syscall.ISTRIP | syscall.IXON
	// Disable output processing
	newState.Oflag &^= syscall.OPOST
	// Character size mask to 8 bits
	newState.Cflag &^= syscall.CSIZE | syscall.PARENB
	newState.Cflag |= syscall.CS8
	// Read at least 1 byte, no timeout
	newState.Cc[syscall.VMIN] = 1
	newState.Cc[syscall.VTIME] = 0

	_, _, errno = syscall.Syscall6(syscall.SYS_IOCTL, uintptr(fd),
		uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&newState)), 0, 0, 0)
	if errno != 0 {
		return nil, errno
	}
	return &oldState, nil
}

// restoreTerminal restores the terminal to the given state.
func restoreTerminal(fd int, state *syscall.Termios) {
	syscall.Syscall6(syscall.SYS_IOCTL, uintptr(fd),
		uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(state)), 0, 0, 0)
}

// cmdImportEnvironment is systemctl import-environment: the named
// variables of the caller's environment set in the daemon's global one,
// as a desktop session does for DISPLAY, WAYLAND_DISPLAY and the like
// before it starts its user services. A name may be a shell glob
// (XDG_*), as systemctl allows; a name not set in the caller's
// environment is skipped. With no names everything is imported, which
// systemctl still does with a warning that it is deprecated; so does
// this. Quiet on success, as systemctl is.
func cmdImportEnvironment(conn net.Conn, names []string, environ []string, warn io.Writer) error {
	vars := importedVars(names, environ)
	if len(names) == 0 {
		fmt.Fprintln(warn, "slinitctl: import-environment with no names imports the whole environment; name the variables instead")
	}
	for _, kv := range vars {
		k, v, _ := strings.Cut(kv, "=")
		if err := setEnvGlobal(conn, k, v); err != nil {
			return fmt.Errorf("import-environment %s: %w", k, err)
		}
	}
	return nil
}

// importedVars picks the KEY=VALUE entries of environ that names (exact
// names or globs) select, in environ's order; every entry for none.
func importedVars(names []string, environ []string) []string {
	var out []string
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		if len(names) == 0 {
			out = append(out, kv)
			continue
		}
		for _, n := range names {
			if posixglob.Match(n, k) || n == k {
				out = append(out, kv)
				break
			}
		}
	}
	return out
}

// queryHandleName is the name of the service a handle stands for, ""
// when the daemon does not say.
func queryHandleName(conn net.Conn, handle uint32) string {
	if err := control.WritePacket(conn, control.CmdQueryServiceName, control.EncodeHandle(handle)); err != nil {
		return ""
	}
	rply, payload, err := readReply(conn)
	if err != nil || rply != control.RplyServiceName {
		return ""
	}
	n, _, err := control.DecodeServiceName(payload)
	if err != nil {
		return ""
	}
	return n
}

// restartStopRefusal says why the stop half of a restart was refused,
// as stop's own messages do; it read "stop failed: reply 68".
func restartStopRefusal(name string, rply uint8, force bool) error {
	switch rply {
	case control.RplyPinnedStarted:
		return pinnedRefusal("restart", name, force)
	case control.RplyManualRefused:
		return fmt.Errorf("restart: service '%s' refuses a manual stop (refuse-manual-stop = yes, --force overrides) or a manual start (refuse-manual-start = yes); it was not stopped", name)
	case control.RplyShuttingDown:
		return fmt.Errorf("restart: the system is shutting down")
	}
	return fmt.Errorf("restart: stop failed: reply %s", control.ReplyWord(rply))
}

// loadReason is the reason a load-error reply carries since 4.14.0, as
// ": reason", or "" from an older daemon (see its log).
func loadReason(payload []byte) string {
	if r, _, err := control.DecodeServiceName(payload); err == nil && r != "" {
		return ": " + printable(r)
	}
	return ""
}

// cmdStatusReadOnly is status NAME for a user, over the system manager's
// read-only socket (since 4.14.0): what that socket gives - a loaded
// service's state, target, how it last stopped, and its description - as
// systemctl status shows any user. No PID, command, file or log: those
// stay with root.
func cmdStatusReadOnly(conn net.Conn, name string, w io.Writer) error {
	st, desc, err := readOnlyStatus(conn, name)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "Service: %s\n", name)
	if desc != "" {
		fmt.Fprintf(w, "  Description: %s\n", printable(desc))
	}
	fmt.Fprintf(w, "  State:   %s\n", paint(stateColor(st.State), formatState(st.State)))
	fmt.Fprintf(w, "  Target:  %s\n", formatTarget(st.TargetState))
	if st.State == service.StateStopped && st.StopReason != uint8(service.ReasonNormal) {
		fmt.Fprintf(w, "  Stopped: %s\n", stopReasonStr(st.StopReason))
	}
	if control.StatusShowsFailure(st) {
		fmt.Fprintf(w, "  Failed:  yes\n")
	}
	fmt.Fprintf(w, "  (as a user: no PID, command or log; run as root for those)\n")
	return nil
}

// readOnlyStatus asks the read-only socket what it answers of a loaded
// service: its v5 status and description, three requests.
func readOnlyStatus(conn net.Conn, name string) (control.ServiceStatusInfo5, string, error) {
	var st control.ServiceStatusInfo5
	if err := control.WritePacket(conn, control.CmdFindService, control.EncodeServiceName(name)); err != nil {
		return st, "", err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return st, "", err
	}
	switch {
	case rply == control.RplyNoService:
		return st, "", fmt.Errorf("service '%s' is not loaded (a user sees the system's loaded services only)", name)
	case rply != control.RplyServiceRecord || len(payload) < 6:
		return st, "", fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])
	if err := control.WritePacket(conn, control.CmdServiceStatus5, control.EncodeHandle(handle)); err != nil {
		return st, "", err
	}
	rply, payload, err = readReply(conn)
	if err != nil {
		return st, "", err
	}
	if rply != control.RplyServiceStatus {
		return st, "", fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
	}
	if st, err = control.DecodeServiceStatus5(payload); err != nil {
		return st, "", err
	}
	desc, _ := fetchDescription(conn, handle)
	return st, desc, nil
}

// gatherStatusReadOnly is status --json's object as the read-only
// socket answers it: what the text prints there, with the type from
// the service list (types, by name). No PID, file, timestamps or
// sd_notify text: those need the main socket.
func gatherStatusReadOnly(conn net.Conn, name string, types map[string]service.ServiceType) (statusView, error) {
	st, desc, err := readOnlyStatus(conn, name)
	if err != nil {
		return statusView{}, err
	}
	v := statusView{
		Name:        name,
		Description: desc,
		State:       activeWord(st.State, control.StatusShowsFailure(st)),
		SlinitState: strings.ToLower(formatState(st.State)),
		Target:      formatTarget(st.TargetState),
	}
	if t, ok := types[name]; ok {
		v.Type = t.String()
	}
	if st.State == service.StateStopped {
		if why := stopReasonWords(st); why != "" {
			v.Reason, v.StopReason = why, stopReasonStr(st.StopReason)
		}
	}
	return v, nil
}
