package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// The shutdown half of the handshake sleep.go runs for sleep.
//
// A desktop gets one warning before the machine goes down, and it is
// this signal: PrepareForShutdown(true). Session managers save state on
// it, chat clients sign off, a download manager closes its files — each
// of them holding a delay lock on "shutdown" so that it has the time to.
// Until now PowerOff, Reboot and Halt went straight to slinit-shutdown:
// no signal, and a delay lock taken on "shutdown" guarded nothing.
//
// The order is systemd-logind's (execute_shutdown_or_sleep):
//
//  1. a block lock refuses the call — left to authorizePower, which
//     already decides whether this caller may override it;
//  2. announce PrepareForShutdown(true), with the metadata variant
//     naming the kind of shutdown;
//  3. wait for every delay lock on "shutdown" to be released, or for
//     InhibitDelayMaxSec;
//  4. hand the request to PID 1.
//
// The method replies after step 2, as systemd's does: the caller asked
// for a shutdown, not to wait for every other client to finish saving.
// Steps 3 and 4 run in the background. If PID 1 then refuses the
// request, PrepareForShutdown(false) withdraws the warning, so nobody
// stays in "about to go down" mode on a machine that is staying up.

// shutdownKind is systemd's handle_action_to_string for each verb, the
// value of the "type" key in the metadata.
var shutdownKind = map[string]string{
	"poweroff":    "poweroff",
	"reboot":      "reboot",
	"halt":        "halt",
	"kexec":       "kexec",
	"soft-reboot": "soft-reboot",
}

// shutdown runs the handshake for one shutdown verb.
//
// One at a time, shutdown and sleep together, as systemd-logind keeps a
// single delayed action for both: a request while a shutdown is
// preparing or a sleep is under way is refused with OperationInProgress.
// Otherwise a lid closed during the shutdown's delay wait would suspend
// the machine halfway down, and a power key pressed during a sleep's
// would shut it down under the suspend.
func (m *manager) shutdown(verb string) *dbus.Error {
	kind, ok := shutdownKind[verb]
	if !ok {
		return dbus.NewError("org.freedesktop.login1.OperationInProgress",
			[]any{"unknown shutdown verb: " + verb})
	}
	// Find the binary before warning anyone: a machine that cannot shut
	// down should say so to the caller, not after the desktop has
	// started saving its state.
	bin, derr := shutdownBinary()
	if derr != nil {
		return derr
	}

	busy, _ := m.claimShutdown(kind)
	if busy {
		return dbus.NewError("org.freedesktop.login1.OperationInProgress",
			[]any{shutdownBusyText + verb + " operation."})
	}

	announced := m.announceShutdown(true, kind)
	go func() {
		if !m.finishShutdown(bin, verb, announced) {
			// A schedule PID 1 still has gets its warning (back): this
			// one took it, or its time came while this one was busy and
			// the handshake found the daemon occupied.
			m.rearmScheduledFromPID1()
		}
	}()
	return nil
}

// finishShutdown is steps 3 and 4: the wait and the hand-over. It
// reports whether PID 1 took the shutdown.
func (m *manager) finishShutdown(bin, verb string, announced *sentTicket) bool {
	m.wallShutdownMessage()
	delayMax := m.buttonCfg().InhibitDelayMax
	deadline := time.Now().Add(delayMax)
	m.awaitAnnounced(announced, "PrepareForShutdown", verb, delayMax)
	if m.inhibitors != nil && m.inhibitors.waitForDelays("shutdown", time.Until(deadline)) {
		// As for sleep: a client that died holding a delay lock must
		// not keep the machine up.
		fmt.Fprintf(os.Stderr, "slinit-logind: delay inhibitors on shutdown still held after %s; proceeding with %s\n",
			delayMax, verb)
	}
	if err := execShutdown(bin, verb); err != nil {
		fmt.Fprintf(os.Stderr, "slinit-logind: %s: %v\n", verb, err)
		// Withdrawn under sched.mu, which claimShutdown takes: another
		// shutdown let in between would announce itself first, and this
		// false would then withdraw its warning.
		m.sched.mu.Lock()
		defer m.sched.mu.Unlock()
		m.mu.Lock()
		m.preparingForShutdown = false
		m.shutdownType = ""
		m.mu.Unlock()
		m.announceShutdown(false, "")
		return false
	}
	return true
}

// wallShutdownMessage has PID 1 broadcast the message SetWallMessage
// left, when wall messages are enabled: a scheduled shutdown carries it,
// an immediate one has no place for it. PID 1 walls the shutdown itself
// once it has it. A message that cannot be sent holds nothing up.
func (m *manager) wallShutdownMessage() {
	m.mu.RLock()
	message := m.wallMessage
	enabled := m.enableWallMessages
	m.mu.RUnlock()
	if !enabled || message == "" {
		return
	}
	payload := append([]byte{byte(len(message)), byte(len(message) >> 8)}, message...)
	rply, _, err := pid1Request(control.CmdWallNotice, payload)
	if err == nil && rply != control.RplyACK {
		err = fmt.Errorf("PID 1 refused it (reply %s)", control.ReplyWord(rply))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-logind: wall message not sent: %v\n", err)
	}
}

// announceShutdown emits PrepareForShutdown and its metadata variant,
// and PropertiesChanged for the two properties that mirror them.
// Best-effort, like announceSleep: a client that misses the signal can
// still read the property.
//
// The three go on the lane that is never dropped, together; the ticket
// says when they were written.
func (m *manager) announceShutdown(preparing bool, kind string) *sentTicket {
	if m.conn == nil {
		return nil
	}
	noteAnnounced(shutdownNote, preparing)
	obj := dbus.ObjectPath(objPath)
	return m.emitCritical("shutdown", preparing,
		busSignal{obj, iface + ".PrepareForShutdownWithMetadata", []any{preparing, shutdownMetadata(kind)}},
		busSignal{obj, iface + ".PrepareForShutdown", []any{preparing}},
		busSignal{obj, "org.freedesktop.DBus.Properties.PropertiesChanged",
			[]any{iface,
				map[string]dbus.Variant{
					"PreparingForShutdown":             dbus.MakeVariant(preparing),
					"PreparingForShutdownWithMetadata": dbus.MakeVariant(preparingMetadata(preparing, kind)),
				},
				[]string{}}})
}

// shutdownMetadata is the a{sv} the PrepareForShutdownWithMetadata
// signal carries: the kind of shutdown under "type", as systemd sends it.
// Empty when a warning is withdrawn.
func shutdownMetadata(kind string) map[string]dbus.Variant {
	md := map[string]dbus.Variant{}
	if kind != "" {
		md["type"] = dbus.MakeVariant(kind)
	}
	return md
}

// preparingMetadata is the PreparingForShutdownWithMetadata property:
// the same dict plus "preparing", which the signal passes as its first
// argument instead (systemd's property_get_preparing_shutdown_with_metadata).
func preparingMetadata(preparing bool, kind string) map[string]dbus.Variant {
	md := shutdownMetadata(kind)
	md["preparing"] = dbus.MakeVariant(preparing)
	return md
}

// preparingForShutdownNow backs the PreparingForShutdown properties.
func (m *manager) preparingForShutdownNow() (bool, string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.preparingForShutdown, m.shutdownType
}

// shutdownBusyText starts the refusal of a shutdown while another
// shutdown or a sleep is under way; Varlink tells it apart by it.
const shutdownBusyText = "There's already a shutdown or sleep operation in progress, refusing requested "

// isShutdownBusy reports whether err is that refusal.
func isShutdownBusy(err *dbus.Error) bool {
	if err == nil || err.Name != "org.freedesktop.login1.OperationInProgress" || len(err.Body) == 0 {
		return false
	}
	msg, _ := err.Body[0].(string)
	return strings.HasPrefix(msg, shutdownBusyText)
}

// shutdownBinary finds slinit-shutdown, or the override tests set.
func shutdownBinary() (string, *dbus.Error) {
	if slinitctlPath != "" {
		return slinitctlPath, nil
	}
	p, err := exec.LookPath("slinit-shutdown")
	if err != nil {
		return "", dbus.NewError("org.freedesktop.login1.OperationInProgress",
			[]any{"slinit-shutdown not found: " + err.Error()})
	}
	return p, nil
}

// execShutdown runs slinit-shutdown for the verb and waits for it, so a
// refusal is seen instead of being lost the way a fire-and-forget Start
// loses it.
//
// The verb-to-flag mapping matters: slinit-shutdown parses its argv
// as short/long flags (`-r`, `--reboot`, `-p`, ...), NOT as
// systemctl-style verbs (`slinit-shutdown reboot` prints
// "Unrecognized option: reboot" and exits non-zero). An earlier
// revision passed verbs, and XFCE's Restart button logged the user out
// of a machine that stayed up.
//
// A slinit-shutdown killed by a signal is not a refusal: the teardown it
// started sends SIGTERM and SIGKILL to every process, possibly before it
// has exited. Only an exit status, or a failure to start it, counts.
func execShutdown(bin, verb string) error {
	var flag string
	switch verb {
	case "reboot":
		flag = "-r"
	case "halt":
		flag = "-h"
	case "poweroff":
		flag = "-p"
	case "kexec":
		flag = "-k"
	case "soft-reboot":
		flag = "-s"
	default:
		return fmt.Errorf("unknown shutdown verb %q", verb)
	}
	out, err := exec.Command(bin, flag).CombinedOutput()
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() < 0 {
		return nil // signalled: the teardown is under way
	}
	return fmt.Errorf("%s %s: %v: %s", bin, flag, err, trimOutput(out))
}
