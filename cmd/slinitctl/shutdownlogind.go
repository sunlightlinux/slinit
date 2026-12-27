package main

import (
	"os"
	"time"

	"github.com/sunlightlinux/slinit/internal/logindpower"
	"github.com/sunlightlinux/slinit/pkg/service"
	"github.com/sunlightlinux/slinit/pkg/shutdown"
)

// `slinitctl reboot` from a user who is not root reached that user's own
// slinit, the one that runs their session's services, and stopped it; the
// machine stayed up. `systemctl reboot` from such a user reboots the
// machine: it asks the login manager, and polkit decides. So does this,
// for the commands that name what the machine is to do: halt, poweroff,
// reboot and kexec, alone or as the type of shutdown. The user's own
// slinit is still stopped with --user, and with a plain `shutdown`.
// A -c cancels what the login manager scheduled that way.

// shutdownPre says what the login manager's path has done already, for
// the socket's path when the request falls through to it.
var shutdownPre struct{ hostnameConfirmed, kexecWarned bool }

// getuid is a variable for the tests.
var getuid = os.Getuid

// machineShutdownArgs gives the arguments of the shutdown command that
// command and args are, and whether they ask the machine (and not the
// caller's own slinit) to go down: a user who is not root, who named no
// manager and no socket.
func machineShutdownArgs(command string, args []string, namedManager bool) ([]string, bool) {
	if getuid() == 0 || namedManager ||
		os.Getenv("DINIT_SOCKET_PATH") != "" || os.Getenv("SLINIT_SOCKET_PATH") != "" {
		return nil, false
	}
	var full []string
	switch command {
	case "halt", "poweroff", "reboot", "kexec":
		full = append([]string{command}, args...)
	case "shutdown":
		full = append([]string(nil), args...)
	default:
		return nil, false
	}
	for _, a := range full {
		if a == "--status" {
			return nil, false
		}
	}
	return full, true
}

// cancelsShutdown says whether the shutdown arguments are a -c, which
// cmdShutdownDispatch takes before anything else on the line.
func cancelsShutdown(args []string) bool {
	for _, a := range args {
		if a == "-c" || a == "--cancel" {
			return true
		}
		if a == "--status" {
			return false
		}
	}
	return false
}

// cancelViaLogind cancels the shutdown the login manager scheduled for a
// user (`slinitctl reboot +5`), which that user's own slinit knows
// nothing of. done is true when it cancelled one, or was refused (err);
// none is true when the login manager answered that it has none. The
// caller then asks the user's own slinit, which may have one of its own,
// as before. The login manager asks polkit only when it has a shutdown to
// cancel, so a refusal is about a shutdown that exists, and is final.
func cancelViaLogind() (done, none bool, err error) {
	handled, was, err := logindpower.Cancel()
	switch {
	case err != nil:
		return true, false, err
	case !handled:
		return false, false, nil
	case !was:
		return false, true, nil
	}
	info("Scheduled shutdown cancelled.\n")
	return true, false, nil
}

// shutdownViaLogind asks the login manager for the shutdown that args
// describe. handled is false when the request is not one for it (no type
// was named, a soft reboot, --fast, -k, a command line with a mistake,
// which the socket's path reports) or when no login manager answers; the
// caller then goes on as before. An error with handled is final.
func shutdownViaLogind(args []string) (handled bool, err error) {
	req, err := parseShutdownArgs(args)
	if err != nil || !req.typeNamed || req.warnOnly || req.fast || req.superFast || req.targets.listEntry {
		return false, nil
	}
	st, err := parseShutdownType(req.shutType)
	if err != nil || !logindpower.Handles(st) || (req.targets.any() && st != service.ShutdownReboot) {
		return false, nil
	}
	delay, err := parseShutdownTime(req.timeArg)
	if err != nil {
		return false, nil
	}
	if req.interactive && !shutdownPre.hostnameConfirmed {
		if err := shutdown.ConfirmHostname(req.shutType); err != nil {
			return true, err
		}
		shutdownPre.hostnameConfirmed = true
	}
	if st == service.ShutdownKexec && !kexecKernelLoaded() && !shutdownPre.kexecWarned {
		warnNoKexecKernel()
		shutdownPre.kexecWarned = true
	}
	// Where the next boot goes is asked of the login manager too, and
	// withdrawn if the shutdown is not taken (see cmdShutdownDispatch).
	if req.targets.any() {
		if err := applyRebootTargets(req.targets); err != nil {
			withdrawRebootTargets(req.targets)
			return true, err
		}
	}
	if delay <= 0 {
		handled, err = logindpower.Now(st, req.message, false)
	} else {
		handled, err = logindpower.Schedule(st, time.Now().Add(delay), req.message, false)
	}
	if !handled || err != nil {
		if req.targets.any() {
			withdrawRebootTargets(req.targets)
		}
		return handled, err
	}
	if delay <= 0 {
		info("Shutdown (%s) initiated.\n", req.shutType)
	} else {
		info("Shutdown (%s) scheduled in %v.\n", req.shutType, delay)
	}
	return true, nil
}
