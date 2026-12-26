package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/util"
)

// The sleep handshake.
//
// Writing /sys/power/state is one line; doing it safely is this file. A
// laptop that suspends without telling anyone wakes with an unlocked
// desktop, because the screen locker never heard it was going to sleep.
// Every locker — gnome-screensaver, xfce4-screensaver, the swaylock
// wrappers — waits for PrepareForSleep(true) and locks in response. So
// the order is fixed:
//
//  1. refuse outright if a block lock covers "sleep";
//  2. announce PrepareForSleep(true), which is what makes lockers lock;
//  3. wait for delay locks to clear, bounded by InhibitDelayMaxSec;
//  4. ask PID 1 to do it, so the sleep hook brackets the kernel write in
//     the one place that write happens;
//  5. announce PrepareForSleep(false) once the kernel has returned,
//     which for suspend-to-RAM is after the machine has woken.
//
// Step 4 is a deliberate divergence from writing sysfs here. There were
// two independent writers of /sys/power/state — this daemon and
// `slinitctl suspend` through PID 1 — and neither knew about the other,
// so which door you came through decided whether anything ran. Routing
// through PID 1 leaves one.

// sleepVerb names the slinitctl state token for each login1 method, so
// the error messages and the hook argument agree with what was asked
// for.
type sleepVerb struct {
	method string // the D-Bus method name, for error text
	state  string // the kernel token passed to slinitctl suspend

	// ignoreBlock: a key or the lid set to *IgnoreInhibited=yes goes
	// through a block lock on sleep.
	ignoreBlock bool

	// caller, for a D-Bus call that passed authorization: the lock check
	// here is redone with its uid (a polkit prompt may have been open a
	// long time, and a lock taken meanwhile counts, as systemd re-checks
	// on the polkit reply), weak locks judged as authorizePower judges
	// them. Keys and the lid have no caller: every block lock counts.
	caller *sleepCaller
}

type sleepCaller struct {
	uid       uint32
	rootCheck bool
}

// busy reports a sleep or a shutdown under way.
func (m *manager) busy() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sleeping || m.preparingForShutdown
}

// sleep runs the handshake for one sleep operation.
//
// One at a time: a request made while another sleep is in flight is
// refused with OperationInProgress, as systemd-logind refuses it. Both
// used to run, so two sleeps reached PID 1 back to back and the first
// one's PrepareForSleep(false) was announced while the second was still
// under way.
func (m *manager) sleep(v sleepVerb) *dbus.Error {
	if !m.sleepConf().sleepAllowed(v.method) {
		return dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
			[]any{fmt.Sprintf("Sleep verb %q is disabled by configuration", v.method)})
	}
	if v.state == "" || (v.state == sthState && m.sleepConf().suspendState() == "") {
		// SuspendState= named nothing but "disk", which finish drops:
		// systemd's "No sleep states configured", not PID 1's default.
		return dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
			[]any{fmt.Sprintf("No sleep states configured for %s", v.method)})
	}
	in := m.inhibitors.blockedBy("sleep")
	if v.caller != nil && in != nil {
		var strong bool
		in, strong = m.inhibitors.blockedFor("sleep", v.caller.uid)
		if in != nil && !strong && !(v.caller.uid == 0 && v.caller.rootCheck) {
			in = nil // a weak lock this caller was allowed past
		}
	}
	if in != nil && !v.ignoreBlock {
		return dbus.NewError("org.freedesktop.login1.BlockedByInhibitorLock",
			[]interface{}{fmt.Sprintf(
				"%s is inhibited by %q (pid %d, uid %d): %s",
				v.method, in.Who, in.PID, in.UID, util.EscapeLine(in.Why))})
	}
	m.mu.Lock()
	busy := m.sleeping || m.preparingForShutdown
	if !busy {
		m.sleeping = true
	}
	m.mu.Unlock()
	if busy {
		return dbus.NewError("org.freedesktop.login1.OperationInProgress",
			[]interface{}{fmt.Sprintf(
				"A shutdown or sleep operation is already in progress, refusing requested %s operation.",
				v.method)})
	}
	// The operation ends with its announcement (announceSleep), on the
	// one way out below. Not again on return: by then a sleep asked for
	// on that announcement may hold the flag. Only a panic on the way,
	// which a Varlink connection survives (varlinkServer.handle), ends
	// it here, or no sleep or shutdown would be accepted again.
	announced := false
	defer func() {
		if !announced {
			m.mu.Lock()
			m.sleeping = false
			m.mu.Unlock()
		}
	}()

	// InhibitDelayMaxSec, or inhibitDelayMax when logind.conf has none.
	delayMax := m.buttonCfg().InhibitDelayMax
	deadline := time.Now().Add(delayMax)
	m.awaitAnnounced(m.announceSleep(true), "PrepareForSleep", v.method, delayMax)
	if m.inhibitors.waitForDelays("sleep", time.Until(deadline)) && m.debug.Load() {
		// Proceeding anyway is the right call: a locker that crashed
		// holding a delay lock must not keep a lid-shut laptop awake.
		fmt.Fprintf(os.Stderr, "slinit-logind: delay inhibitors still held after %s; "+
			"proceeding with %s\n", delayMax, v.method)
	}

	err := m.prepareSleepModes(v.state)
	switch {
	case err != nil:
	case v.state == sthState:
		err = m.suspendThenHibernate(m.sleepConf().suspendState(), m.sleepConf().HibernateDelay, v.uid())
	default:
		err = m.sleepViaInit(v.state, v.uid())
	}

	// The machine is awake again: the lid is left alone for the
	// holdoff, whoever asked for the sleep (systemd arms it for every
	// action it runs), or a lid that reads closed would put it straight
	// back to sleep (button_linux.go's recheckLid).
	if w := m.lidWatcher.Load(); w != nil {
		w.armHoldoff()
	}

	// Always announced, even when the request failed, so a locker that
	// locked on the way in is not left believing a sleep is still
	// pending. The announcement ends the operation too (announceSleep).
	m.announceSleep(false)
	announced = true
	sleepAnnouncedOver()
	return err
}

// sleepAnnouncedOver runs once PrepareForSleep(false) is queued; a seam
// for the tests.
var sleepAnnouncedOver = func() {}

// SendPrepareForSleep is elogind's: emit PrepareForSleep(active) for a
// sleep performed by someone else, so screen lockers lock before it and
// clients resume after (elogind's own sleep binary calls it around the
// kernel write). The signal only, as elogind's send_prepare_for: no
// handshake, no inhibitor, and the PreparingForSleep property is left to
// the sleeps this daemon performs.
//
// A forged PrepareForSleep(true) makes every locker lock and every
// client pause, so the authorization is elogind's exactly. Its vtable
// entry has no SD_BUS_VTABLE_UNPRIVILEGED, so sd-bus admits a sender
// with CAP_SYS_ADMIN, or, with the capabilities unknown, as on
// dbus-daemon where only /proc could tell them and sd-bus refuses that
// race, one of elogind's own uid: root. Here: root, by the uid the bus
// daemon reports. The bus policy does not open the method to anyone
// else either, as elogind's does not.
func (m *manager) SendPrepareForSleep(sender dbus.Sender, active bool) *dbus.Error {
	if err := m.authorize(sender, noGoodUser, "SendPrepareForSleep"); err != nil {
		return err
	}
	// Its own key on the lane that is never dropped: a sleep of this
	// daemon's under way keeps its signal and property change.
	t := m.emitCritical("sent-prepare-for-sleep", active,
		busSignal{dbus.ObjectPath(objPath), iface + ".PrepareForSleep", []any{active}})
	if !t.wait(announceFloor) {
		fmt.Fprintf(os.Stderr, "slinit-logind: SendPrepareForSleep(%v) was not written to the bus within %s\n",
			active, announceFloor)
	}
	return nil
}

// announceFloor is how long a sleep or shutdown waits for its
// PrepareFor* signal to be written whatever InhibitDelayMaxSec says: a
// bus that reads at all takes well under it.
const announceFloor = 250 * time.Millisecond

// announceSleep flips the PreparingForSleep property and emits the
// PrepareForSleep signal clients actually listen for. Both, because
// loginctl reads the property while lockers subscribe to the signal.
//
// PropertiesChanged is emitted by hand: the Manager's properties are
// served by managerProperties reading live getters, not by a
// prop.Properties table, so nothing emits the change for us.
//
// Both go on the lane that is never dropped (emitCritical), the property
// right after the signal. The ticket says when they were written.
//
// PrepareForSleep(false) ends the operation: m.sleeping is cleared with
// it, and the signal queued, under the lock a request reads the flag
// under. A locker takes its delay lock again on that signal, and a
// sleep still marked in progress would refuse it (inhibitBusy);
// cleared first and queued after, a second sleep could put its
// PrepareForSleep(true) ahead of this false. systemd does both in one
// turn of its loop (match_job_removed).
func (m *manager) announceSleep(preparing bool) *sentTicket {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.preparingForSleep = preparing
	if !preparing {
		m.sleeping = false
	}

	// Both emits are best-effort — a client that missed the signal
	// still sees the property — so a daemon with no bus yet simply
	// announces nothing rather than failing the sleep.
	if m.conn == nil {
		return nil
	}
	return m.emitCritical("sleep", preparing,
		busSignal{dbus.ObjectPath(objPath), iface + ".PrepareForSleep", []any{preparing}},
		busSignal{dbus.ObjectPath(objPath),
			"org.freedesktop.DBus.Properties.PropertiesChanged",
			[]any{iface,
				map[string]dbus.Variant{"PreparingForSleep": dbus.MakeVariant(preparing)},
				[]string{}}})
}

// awaitAnnounced waits, at most d, for a PrepareForSleep(true) or
// PrepareForShutdown(true) to be written to the bus: a locker that holds
// no delay lock would otherwise be told after the suspend, when the bus
// is slow. A bus that takes longer does not hold the machine up, as a
// delay lock held longer does not; it is logged. The wait counts against
// InhibitDelayMaxSec, as the delay locks' does: the two together last no
// longer than it.
func (m *manager) awaitAnnounced(t *sentTicket, signal, verb string, d time.Duration) {
	if m.conn == nil {
		return
	}
	// InhibitDelayMaxSec=0 asks not to wait for delay locks; it does not
	// ask to sleep before lockers are told, which 4.10.0 and before, writing the
	// signal itself, never did. A written signal returns at once.
	if d < announceFloor {
		d = announceFloor
	}
	if !t.wait(d) {
		fmt.Fprintf(os.Stderr, "slinit-logind: %s was not written to the bus within %s; proceeding with %s\n",
			signal, d, verb)
	}
}

// preparingForSleepNow reports the flag for the property getter.
func (m *manager) preparingForSleepNow() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.preparingForSleep
}

// uid is the user who asked for the sleep, 0 for root or for a key or
// the lid (HandleNvidiaSleep's VT).
func (v sleepVerb) uid() uint32 {
	if v.caller == nil {
		return 0
	}
	return v.caller.uid
}

// sleepViaInit is one kernel sleep: the NVIDIA driver told when
// sleep.conf asks for it, and PID 1 asked to sleep with the programs
// sleep.conf names for the state.
func (m *manager) sleepViaInit(state string, uid uint32) *dbus.Error {
	resume, err := m.nvidiaSuspend(state, uid)
	if err != nil {
		return err
	}
	defer resume()
	return suspendViaInit(state, m.sleepConf().using(state))
}

// suspendViaInit asks PID 1 to perform the sleep, and waits: the call
// returns when the kernel has come back, which is what makes it correct
// to announce the end of sleep afterwards.
//
// `slinitctl suspend STATE` is the existing door to CmdSuspend, and
// using it keeps this daemon free of the control-protocol wire format —
// the same reason the power methods exec slinit-shutdown rather than
// speaking the protocol themselves.
//
// using is sleep.conf's SuspendByUsing= or HibernateByUsing= for the
// state: PID 1 runs them in its place of the kernel write (slinitctl
// suspend --using, CmdSuspendUsing).
func suspendViaInit(state string, using []string) *dbus.Error {
	bin := slinitctlSuspendPath
	if bin == "" {
		p, err := exec.LookPath("slinitctl")
		if err != nil {
			return dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
				[]interface{}{"slinitctl not found, cannot reach PID 1: " + err.Error()})
		}
		bin = p
	}

	// --no-coordination: this daemon has done the coordinating (the
	// inhibitors, PrepareForSleep). Without it slinitctl routes the
	// request back through login1 — to this daemon's Suspend, which calls
	// slinitctl again, every five seconds, for as long as the bus lets the
	// calls nest. slinitctl began routing through login1 in the same
	// release (2.5.1) this call was written for the older direct default.
	args := []string{"--system", "suspend", "--no-coordination"}
	for _, u := range using {
		args = append(args, "--using="+u)
	}
	out, err := exec.Command(bin, append(args, state)...).CombinedOutput()
	if err != nil {
		return dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
			[]interface{}{fmt.Sprintf("slinitctl suspend %s: %v: %s",
				state, err, trimOutput(out))})
	}
	if len(using) > 0 && len(out) > 0 {
		// What slinitctl says on success is worth keeping only here:
		// that PID 1 is too old to run the programs and wrote the
		// state instead.
		fmt.Fprintf(os.Stderr, "slinit-logind: %s\n", trimOutput(bytes.TrimSpace(out)))
	}
	return nil
}

// trimOutput keeps an error message to one readable line.
func trimOutput(b []byte) string {
	s := string(b)
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			s = s[:i] + " " + s[i+1:]
		}
	}
	return s
}

// slinitctlSuspendPath is the control CLI the sleep path execs.
// Overridable so a test can point at a stub; unset in production for
// exec.LookPath discovery, matching slinitctlPath above.
var slinitctlSuspendPath = ""
