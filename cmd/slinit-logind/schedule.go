package main

import (
	"encoding/binary"
	"fmt"
	"net"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/dbusservice"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// ScheduleShutdown, CancelScheduledShutdown and the ScheduledShutdown
// property, served by PID 1's scheduler.
//
// systemd-logind keeps the timer for a scheduled shutdown itself. slinit
// already has one, in PID 1: `slinitctl shutdown reboot +10` and the
// shutdown(8) shim schedule there, and PID 1 walls the countdown, writes
// /run/nologin five minutes ahead and answers `slinitctl shutdown
// --status`. A second timer here would be a second truth — a shutdown
// scheduled from the terminal invisible to the desktop, one cancelled on
// the bus still firing. So these calls are a client of PID 1's: the
// property reports whatever is scheduled, whoever scheduled it, and a
// cancel cancels it.

// controlSocketPath is PID 1's control socket. A variable for the tests.
var controlSocketPath = "/run/slinit.socket"

// pid1Timeout bounds a whole exchange with PID 1. A property read waits
// on it, and a desktop reads properties synchronously; a PID 1 too busy
// to answer within it is reported as nothing scheduled rather than
// freezing the caller.
const pid1Timeout = 2 * time.Second

// scheduleKinds maps ScheduleShutdown's type argument to PID 1's types.
// The names are systemd's (handle_action_to_string), and so are the ones
// ScheduledShutdown reports back.
var scheduleKinds = map[string]service.ShutdownType{
	"poweroff":    service.ShutdownPoweroff,
	"reboot":      service.ShutdownReboot,
	"halt":        service.ShutdownHalt,
	"kexec":       service.ShutdownKexec,
	"soft-reboot": service.ShutdownSoftReboot,
}

func scheduleKindName(st service.ShutdownType) string {
	for name, t := range scheduleKinds {
		if t == st {
			return name
		}
	}
	return ""
}

// pid1Request sends one command to PID 1 and returns its reply,
// skipping any information packet sent ahead of it.
func pid1Request(cmd uint8, payload []byte) (uint8, []byte, error) {
	conn, err := net.DialTimeout("unix", controlSocketPath, pid1Timeout)
	if err != nil {
		return 0, nil, fmt.Errorf("cannot reach PID 1: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(pid1Timeout))

	if err := control.WritePacket(conn, control.CmdQueryVersion, nil); err != nil {
		return 0, nil, err
	}
	rply, vp, err := control.ReadPacket(conn)
	if err != nil {
		return 0, nil, err
	}
	if rply != control.RplyCPVersion || len(vp) < 2 {
		return 0, nil, fmt.Errorf("PID 1 answered the version query with %d", rply)
	}
	if err := control.WritePacket(conn, cmd, payload); err != nil {
		return 0, nil, err
	}
	for {
		rply, p, err := control.ReadPacket(conn)
		if err != nil {
			return 0, nil, err
		}
		if rply < control.InfoServiceEvent {
			return rply, p, nil
		}
	}
}

// ScheduleShutdown asks PID 1 to shut down at usec, microseconds since
// the epoch (CLOCK_REALTIME, as systemd takes it). A time already past
// is a shutdown now, and for poweroff, reboot and halt takes the
// announced path PowerOff and the rest take. Scheduling replaces what was
// scheduled before, in PID 1 as in systemd.
//
// The dry-* types — systemd's `shutdown -k`, which walls the countdown
// and then does nothing — are refused: PID 1's scheduler has no such
// mode, and pretending would mean either shutting down or not walling.
// `slinitctl shutdown -k` is the warning-only command here.
func (m *manager) ScheduleShutdown(sender dbus.Sender, msg dbus.Message, kind string, usec uint64) *dbus.Error {
	st, ok := scheduleKinds[kind]
	if !ok {
		if len(kind) > 4 && kind[:4] == "dry-" {
			return dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
				[]any{"Dry-run shutdowns are not supported; use slinitctl shutdown -k to only warn"})
		}
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
			[]any{fmt.Sprintf("Unsupported shutdown type %q", kind)})
	}
	// The type is the verb authorizePower decides by (kexec and
	// soft-reboot as reboot, as systemd's handle actions have them).
	verb := kind
	if err := m.authorizePower(sender, verb, dbusservice.MayPrompt(msg, false), false); err != nil {
		return err
	}

	// UINT64_MAX is systemd's "the next maintenance window"
	// (DesignatedMaintenanceTime=), or a minute from now without one.
	if usec == ^uint64(0) {
		next, err := nextMaintenanceWindow(m.buttonCfg().maintenanceCalendar, time.Now())
		if err != nil {
			return err
		}
		usec = uint64(next.UnixMicro())
		if m.buttonCfg().maintenanceCalendar != nil {
			m.dbgf("scheduled %s at the maintenance window %s", kind, next.Format(time.RFC3339))
		}
	}
	at := time.UnixMicro(int64(min(usec, uint64(1<<62))))
	delay := time.Until(at)
	if delay < time.Second {
		if _, announced := shutdownKind[verb]; announced {
			m.noteUserPower(sender, verb)
			return m.shutdown(verb)
		}
		delay = time.Second
	}
	// PID 1 is told whole seconds: rounded up, so that the shutdown is
	// not before the time asked for.
	if r := delay % time.Second; r != 0 {
		delay += time.Second - r
	}
	if delay > control.MaxShutdownDelay {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
			[]any{fmt.Sprintf("Shutdown time is too far in the future (at most %v)", control.MaxShutdownDelay)})
	}

	// PID 1 walls its own countdown whatever is set here; the message
	// is what it appends, when wall messages are enabled.
	m.mu.RLock()
	message := ""
	if m.enableWallMessages {
		message = m.wallMessage
	}
	m.mu.RUnlock()
	payload, err := control.EncodeScheduleShutdown(st, delay, message)
	if err != nil {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{err.Error()})
	}
	rply, why, err := pid1Request(control.CmdScheduleShutdown, payload)
	if err != nil {
		return dbus.NewError("org.freedesktop.DBus.Error.Failed", []any{err.Error()})
	}
	if rply == control.RplyNAK && len(why) > 0 {
		return dbus.NewError("org.freedesktop.login1.OperationInProgress",
			[]any{fmt.Sprintf("PID 1 refused to schedule the %s: %s", kind, why)})
	}
	if rply != control.RplyACK {
		return dbus.NewError("org.freedesktop.DBus.Error.Failed",
			[]any{fmt.Sprintf("PID 1 refused to schedule the %s (reply %s)", kind, control.ReplyWord(rply))})
	}
	m.noteUserPower(sender, "scheduled "+verb)
	if time.Until(at) < 0 {
		at = time.Now().Add(delay) // a type with no announcement, due at once
	}
	m.armScheduledPrepare(verb, at)
	m.scheduledShutdownChanged()
	return nil
}

// CancelScheduledShutdown cancels whatever PID 1 has scheduled and says
// whether there was anything. The caller needs the right to make that
// shutdown, as in systemd: being allowed to cancel a reboot is being
// allowed to decide whether the machine reboots.
func (m *manager) CancelScheduledShutdown(sender dbus.Sender, msg dbus.Message) (bool, *dbus.Error) {
	sched, ok := queryScheduledFn()
	if !ok {
		// Nothing in PID 1 (cancelled behind this daemon's back): a
		// warning this daemon gave still goes.
		m.cancelScheduledPrepare()
		return false, nil
	}
	// No inhibitor at all: a block lock taken after the schedule must not
	// keep anyone allowed the shutdown from calling it off; systemd's
	// CancelScheduledShutdown asks polkit the plain action only.
	//
	// The answer may take as long as a prompt, and is about the type that
	// was scheduled when polkit was asked. Meanwhile that shutdown can have
	// been replaced by one of another type, which is asked about in turn
	// (a type granted is not asked twice, so this ends), or called off.
	granted := map[string]bool{}
	for !granted[sched.Type] {
		if err := m.authorizeCancel(sender, sched.Type, dbusservice.MayPrompt(msg, false)); err != nil {
			return false, err
		}
		granted[sched.Type] = true
		if sched, ok = queryScheduledFn(); !ok {
			m.cancelScheduledPrepare()
			return false, nil
		}
	}
	rply, _, err := pid1Request(control.CmdCancelShutdown, nil)
	if err != nil {
		return false, dbus.NewError("org.freedesktop.DBus.Error.Failed", []any{err.Error()})
	}
	if rply != control.RplyACK {
		return false, nil
	}
	m.cancelScheduledPrepare()
	m.scheduledShutdownChanged()
	return true, nil
}

// queryScheduled asks PID 1 what is scheduled. ok is false when nothing
// is, and also when PID 1 cannot be asked or names a type this daemon
// has no name for.
func queryScheduled() (ScheduledShutdown, bool) {
	rply, p, err := pid1Request(control.CmdQueryShutdown, nil)
	if err != nil || rply != control.RplyShutdownStatus || len(p) < 5 {
		return ScheduledShutdown{}, false
	}
	name := scheduleKindName(service.ShutdownType(p[0]))
	if name == "" {
		return ScheduledShutdown{}, false
	}
	remaining := time.Duration(binary.BigEndian.Uint32(p[1:5])) * time.Second
	return ScheduledShutdown{
		Type: name,
		USec: uint64(time.Now().Add(remaining).UnixMicro()),
	}, true
}

// scheduledShutdown is the ScheduledShutdown property: what PID 1 has
// scheduled, at the time that was asked for when it was scheduled here.
// PID 1 answers the whole seconds left, which alone put the time up to two
// seconds early, and elsewhere at each look.
func (m *manager) scheduledShutdown() ScheduledShutdown {
	sched, ok := queryScheduledFn()
	if !ok {
		return ScheduledShutdown{}
	}
	m.sched.mu.Lock()
	defer m.sched.mu.Unlock()
	if m.sched.verb == sched.Type && sameSecond(sched.USec, m.sched.at) {
		sched.USec = uint64(m.sched.at.UnixMicro())
	}
	return sched
}

// scheduledShutdownChanged emits PropertiesChanged for ScheduledShutdown
// after a change made through this daemon, so a client caching the
// property (GDBusProxy) sees it. One made with slinitctl is not
// signalled.
func (m *manager) scheduledShutdownChanged() {
	if m.conn == nil {
		return
	}
	sched := m.scheduledShutdown()
	_ = m.emit(dbus.ObjectPath(objPath),
		"org.freedesktop.DBus.Properties.PropertiesChanged",
		iface, map[string]dbus.Variant{"ScheduledShutdown": dbus.MakeVariant(sched)}, []string{})
}

// setWallMessageAction is polkit's action for SetWallMessage
// (auth_admin_keep throughout: root's, without a rule of the site's).
const setWallMessageAction = "org.freedesktop.login1.set-wall-message"

// validWallMessage is systemd's wall_message_validate: at most 4096
// bytes, and no control character but newline and tab, since the text
// is written to every terminal.
func validWallMessage(s string) *dbus.Error {
	if len(s) > 4096 {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
			[]any{"Wall message too long, maximum permitted length is 4096 characters."})
	}
	for _, r := range s {
		if (r < ' ' && r != '\n' && r != '\t') || r == 0x7f {
			return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
				[]any{"Wall message contains control characters, refusing."})
		}
	}
	return nil
}

// SetWallMessage sets WallMessage and EnableWallMessages in one call, as
// systemd's method_set_wall_message does: the message is checked, a call
// that changes nothing succeeds without asking, and otherwise polkit's
// set-wall-message decides (with interaction if the header allows it),
// root without asking, and root alone when polkitd is not there. The
// message is what a ScheduleShutdown made here hands PID 1 to append to
// its broadcasts.
func (m *manager) SetWallMessage(sender dbus.Sender, msg dbus.Message, message string, enable bool) *dbus.Error {
	if err := validWallMessage(message); err != nil {
		return err
	}
	m.mu.RLock()
	same := m.wallMessage == message && m.enableWallMessages == enable
	m.mu.RUnlock()
	if same {
		return nil
	}
	if err := m.authorizeAction(sender, setWallMessageAction, "SetWallMessage", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	m.mu.Lock()
	m.wallMessage = message
	m.enableWallMessages = enable
	m.mu.Unlock()
	return nil
}

// nextMaintenanceWindow is when a shutdown "at the next maintenance
// window" runs: the next time spec names, or a minute from now with no
// DesignatedMaintenanceTime=, as systemd's logind decides. A spec with
// no time left (a past year) is systemd's
// DesignatedMaintenanceTimeNotScheduled.
func nextMaintenanceWindow(spec *service.CalendarSpec, now time.Time) (time.Time, *dbus.Error) {
	if spec == nil {
		return now.Add(time.Minute), nil
	}
	next := spec.NextAfter(now)
	if next.IsZero() {
		return time.Time{}, dbus.NewError("org.freedesktop.login1.DesignatedMaintenanceTimeNotScheduled",
			[]any{"No upcoming maintenance window scheduled"})
	}
	return next, nil
}
