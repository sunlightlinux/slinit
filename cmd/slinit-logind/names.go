package main

import (
	"fmt"
	"path/filepath"

	"github.com/godbus/dbus/v5"
)

// The session, user and seat a Manager call names, as systemd's
// manager_get_session_from_creds, manager_get_user_from_creds and
// manager_get_seat_from_creds read them. What they find the caller still
// has to be authorized for.

// namedSession is the session a call names: "" and "self" are the
// caller's own, "auto" that or else its user's display session. Any other
// name is returned as it is, for the call to look up.
func (m *manager) namedSession(sender dbus.Sender, name string) (string, *dbus.Error) {
	switch name {
	case "":
		name = "self"
	case "self", "auto":
	default:
		return name, nil
	}
	rec, ok := m.callerSession(sender, name)
	if !ok {
		return "", dbus.NewError("org.freedesktop.login1.NoSessionForPID",
			[]any{"caller is not part of any session"})
	}
	return rec.ID, nil
}

// namedUser is the user a call names, UID_INVALID the caller's own. One
// that neither has a session nor lingers is refused.
func (m *manager) namedUser(sender dbus.Sender, uid uint32) (uint32, *dbus.Error) {
	if uid == ^uint32(0) {
		return m.callerUser(sender)
	}
	if !fileExists(userFile(uid)) && len(sessionsWhere(func(r SessionRecord) bool { return r.UserID == uid })) == 0 {
		return 0, dbus.NewError("org.freedesktop.login1.NoSuchUser",
			[]any{fmt.Sprintf("User ID %d is not logged in or lingering", uid)})
	}
	return uid, nil
}

// namedSeat is the seat a call names: "" and "self" the caller's
// session's, "auto" as for a session. One there is not is refused.
func (m *manager) namedSeat(sender dbus.Sender, id string) (string, *dbus.Error) {
	switch id {
	case "":
		id = "self"
		fallthrough
	case "self", "auto":
		return m.callerSeat(sender, id)
	}
	if !validSeatName(id) || !fileExists(filepath.Join(stateRoot, "seats", id+".json")) &&
		len(sessionsWhere(func(r SessionRecord) bool { return r.SeatID == id })) == 0 {
		return "", dbus.NewError("org.freedesktop.login1.NoSuchSeat",
			[]any{fmt.Sprintf("No seat '%s' known", id)})
	}
	return id, nil
}
