package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// Session.SetType, SetClass, SetDisplay and SetTTY: a session changing
// what it is after it was opened.
//
// The common case is a login on a text console that then starts a
// Wayland compositor: the session was opened as "tty", and the
// compositor, having taken control, calls SetType("wayland") so that it
// counts as graphical — for idle tracking, for the user's Display, for
// whatever a desktop component asks of it. A greeter-less display
// manager opens a "user-incomplete" session and upgrades it with
// SetClass("user") once the user is known. All four answered
// UnknownMethod.
//
// The rules are systemd's (logind-session-dbus.c): Type, Display and TTY
// are the session controller's to set, the one that called TakeControl;
// Class is the owner's, and only from user-incomplete to user.

// classCanTakeDevice is systemd's SESSION_CLASS_CAN_TAKE_DEVICE, which
// is also SESSION_CLASS_CAN_CHANGE_TYPE: a session someone sits in
// front of, or the greeter or lock screen shown to them.
func classCanTakeDevice(class string) bool {
	switch class {
	case "", "user", "user-early", "user-light", "user-early-light", "greeter", "lock-screen":
		return true
	}
	return false
}

// isControllerFn is isController, a variable for the tests.
var isControllerFn = isController

// sessionTypes are systemd's session types.
var sessionTypes = map[string]bool{
	"unspecified": true, "tty": true, "x11": true, "wayland": true, "mir": true, "web": true,
}

// updateSession applies edit to the session's record, persists it with
// the compat file, and refreshes everything derived from it. edit
// returning an error leaves the record as it was.
func (m *manager) updateSession(id string, edit func(*SessionRecord) *dbus.Error) *dbus.Error {
	if !validSessionID(id) {
		return errBadSessionID(id)
	}
	sessionMu.Lock()
	defer sessionMu.Unlock()
	return m.updateSessionLocked(id, edit)
}

// updateSessionLocked is updateSession with sessionMu held.
func (m *manager) updateSessionLocked(id string, edit func(*SessionRecord) *dbus.Error) *dbus.Error {
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) {
		return dbus.NewError("org.freedesktop.login1.NoSuchSession", []any{id})
	}
	if err := edit(&rec); err != nil {
		return err
	}
	if err := writeJSONAtomic(sessionFile(id), rec); err != nil {
		return errnoError(err, "session record")
	}
	for name, v := range map[string]any{
		"Type": rec.Type, "Class": rec.Class, "Display": rec.Display, "TTY": rec.TTY,
		"CanIdle": classCanIdle(rec.Class), "CanLock": classCanLock(rec.Class),
	} {
		m.setSessionPropIfChanged(id, name, v)
	}
	m.refreshActiveLocked() // compat files, the user's Display, idleness
	return nil
}

// errNotControllerTo is systemd's refusal of a setter to anyone but the
// controller: NotInControl, as for the device calls.
func errNotControllerTo(what string) *dbus.Error {
	return dbus.NewError("org.freedesktop.login1.NotInControl",
		[]any{"You must be in control of this session to set " + what})
}

func (s *sessionObject) SetType(sender dbus.Sender, typ string) *dbus.Error {
	if !sessionTypes[typ] {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
			[]any{fmt.Sprintf("Invalid session type '%s'", typ)})
	}
	// SESSION_CLASS_CAN_CHANGE_TYPE, before the caller, as systemd's
	// method_set_type: not a background or manager session, which
	// nobody sits in front of.
	notSupported := dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
		[]any{"Session class doesn't support changing type."})
	var rec SessionRecord
	if readJSON(sessionFile(s.id), &rec) && !classCanTakeDevice(rec.Class) {
		return notSupported
	}
	if !isControllerFn(s.id, string(sender)) {
		return errNotControllerTo("type")
	}
	return s.m.updateSession(s.id, func(r *SessionRecord) *dbus.Error {
		if !classCanTakeDevice(r.Class) { // the class read above may be stale
			return notSupported
		}
		if !r.TypeChanged {
			r.OriginalType, r.TypeChanged = r.Type, true
		}
		r.Type = typ
		return nil
	})
}

// restoreTypeLocked sets a session's type back to what it was before its
// controller changed it, once control is released, as systemd's
// session_drop_controller does: a text login whose compositor has exited
// is a text session again, idle by its terminal, not by the last hint
// the compositor left. The record of a session gone meanwhile is left.
//
// sessionMu is held from before the controller is dropped until the
// type is back (controllerLeft, ReleaseControl): a compositor taking control in
// between can only set its type after the restore, never have it undone.
func (m *manager) restoreTypeLocked(id string) {
	_ = m.updateSessionLocked(id, func(r *SessionRecord) *dbus.Error {
		r.Controller, r.ControllerPIDFDID, r.VTBack = "", 0, 0
		if r.TypeChanged {
			r.Type, r.OriginalType, r.TypeChanged = r.OriginalType, "", false
		}
		return nil
	})
}

// SetClass upgrades a user-incomplete session to user, the one change
// systemd allows, and only to the session's owner or root (who used to be
// refused here, as systemd does not). A session already "user" is
// answered success, as there; anything else is InvalidArgs.
//
// The session now wants the user's service manager, which systemd's
// session_set_class starts (usermanager.go).
func (s *sessionObject) SetClass(sender dbus.Sender, class string) *dbus.Error {
	invalid := func(msg string) *dbus.Error {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{msg})
	}
	if !sessionClasses[class] {
		return invalid(fmt.Sprintf("Invalid session class '%s'", class))
	}
	if class != "user" {
		return invalid("Class may only be set to 'user'")
	}
	uid, err := senderUID(s.m, sender)
	if err != nil {
		return errAccessDenied("SetClass: cannot identify the caller")
	}
	var rec SessionRecord
	changed := false
	if derr := s.m.updateSession(s.id, func(r *SessionRecord) *dbus.Error {
		if r.Class == class {
			return nil // no change, as systemd's shortcut
		}
		if r.Class != "user-incomplete" {
			return invalid("Only sessions with class 'user-incomplete' may change class")
		}
		if uid != 0 && uid != r.UserID {
			return errAccessDenied("Only owner of session may change its class")
		}
		r.Class = class
		rec, changed = *r, true
		return nil
	}); derr != nil {
		return derr
	}
	if changed && wantsUserManager(rec.Class, rec.Type, rec.UserID) {
		s.m.startUserManager(rec.UserID, rec.UserName)
	}
	return nil
}

func (s *sessionObject) SetDisplay(sender dbus.Sender, display string) *dbus.Error {
	if !isControllerFn(s.id, string(sender)) {
		return errNotControllerTo("display")
	}
	if len(display) > 255 || strings.ContainsAny(display, "\n\x00") {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
			[]any{"Invalid display name"})
	}
	return s.m.updateSession(s.id, func(r *SessionRecord) *dbus.Error {
		if !graphicalSession(*r) {
			return dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
				[]any{"Setting display is only supported for graphical sessions"})
		}
		r.Display = display
		return nil
	})
}

// SetTTY takes a descriptor of the terminal rather than its name, as in
// systemd, so the caller has to hold the terminal it names. The
// descriptor belongs to the call (dbusservice closes it with the reply).
func (s *sessionObject) SetTTY(sender dbus.Sender, fd dbus.UnixFD) *dbus.Error {
	if !isControllerFn(s.id, string(sender)) {
		return errNotControllerTo("TTY")
	}
	// systemd's fd_vet_accmode(fd, O_RDWR): the caller holds the
	// terminal open for reading and writing, as the session on it
	// does. O_PATH proves no access at all.
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		return errnoError(err, "File descriptor")
	}
	if flags&unix.O_DIRECTORY != 0 && flags&unix.O_TMPFILE != unix.O_TMPFILE {
		return errnoError(unix.EISDIR, "File descriptor")
	}
	if flags&unix.O_PATH != 0 {
		return errnoError(unix.EBADFD, "File descriptor is O_PATH")
	}
	if flags&unix.O_ACCMODE != unix.O_RDWR {
		return errnoError(unix.EACCES, "File descriptor is not open for reading and writing")
	}
	if _, err := unix.IoctlGetTermios(int(fd), unix.TCGETS); err != nil {
		return errnoError(unix.ENOTTY, "File descriptor is not a TTY")
	}
	name, ok := ttyName(int(fd))
	if !ok {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
			[]any{"Cannot name the TTY"})
	}
	return s.m.updateSession(s.id, func(r *SessionRecord) *dbus.Error {
		r.TTY = name
		return nil
	})
}

// readFDLink is where a descriptor says its file is; a variable for the
// tests.
var readFDLink = func(fd int) (string, error) {
	return os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
}

// ttyName names the terminal open as fd, without /dev/. The name the
// kernel gives is the one in the mount namespace the terminal was opened
// in: /dev/pts/3 of a container is another terminal than the host's, whose
// name the session would then have carried. So the file here by that name
// has to be the same one, as glibc's ttyname_r checks for systemd.
func ttyName(fd int) (string, bool) {
	path, err := readFDLink(fd)
	if err != nil {
		return "", false
	}
	name, ok := strings.CutPrefix(path, "/dev/")
	var held, here unix.Stat_t
	if !ok || unix.Fstat(fd, &held) != nil || unix.Stat(path, &here) != nil ||
		held.Dev != here.Dev || held.Ino != here.Ino || held.Rdev != here.Rdev {
		return "", false
	}
	return name, true
}
