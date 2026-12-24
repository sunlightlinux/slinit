package main

// The user/self, seat/self and seat/auto paths: systemd's convenience
// objects for the caller's own user and seat (org.freedesktop.login1(5),
// user_object_find and seat_object_find), as session/self and
// session/auto are for its session (alias.go). systemd's loginctl reads
// user/self for a bare user-status. As there, they resolve per call and
// emit no signals; the caller's user is that of the caller's session.

import (
	"fmt"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// callerSession resolves "self" or "auto" for the caller, through
// m.callerSessionFn where a test stands in for the bus daemon and /proc.
func (m *manager) callerSession(sender dbus.Sender, name string) (SessionRecord, bool) {
	if m.callerSessionFn != nil {
		return m.callerSessionFn(sender, name)
	}
	return m.resolveAlias(sender, name)
}

// callerUser is the user of the caller's session, as systemd's
// get_sender_user takes the owner of the caller's cgroup. A caller in no
// session — a lingering user's service manager, which systemd still
// finds by its user slice — is the user the bus daemon says it runs as,
// if that user is logged in or lingers, as GetUserByPID(0) falls back to
// the caller's uid. That is the caller's own uid, so nothing resolves to
// a user the caller could not have named itself.
func (m *manager) callerUser(sender dbus.Sender) (uint32, *dbus.Error) {
	if rec, ok := m.callerSession(sender, "self"); ok && fileExists(userFile(rec.UserID)) {
		return rec.UserID, nil
	}
	if uid, err := senderUID(m, sender); err == nil && fileExists(userFile(uid)) {
		return uid, nil
	}
	return 0, dbus.NewError("org.freedesktop.login1.NoUserForPID",
		[]any{"Caller does not belong to any logged in or lingering user"})
}

// callerSeat is the seat of the caller's session ("self") or of the
// session "auto" picks, as systemd's manager_get_seat_from_creds.
func (m *manager) callerSeat(sender dbus.Sender, name string) (string, *dbus.Error) {
	rec, ok := m.callerSession(sender, name)
	if !ok {
		// systemd's get_sender_session, which says more for "auto".
		msg := "Caller does not belong to any known session."
		if name == "auto" {
			msg = "Caller does not belong to any known session and doesn't own any suitable session."
		}
		return "", dbus.NewError("org.freedesktop.login1.NoSessionForPID", []any{msg})
	}
	if rec.SeatID == "" {
		return "", dbus.NewError("org.freedesktop.login1.NoSuchSeat",
			[]any{fmt.Sprintf("Session '%s' has no seat.", rec.ID)})
	}
	return rec.SeatID, nil
}

// userAlias serves /org/freedesktop/login1/user/self.
type userAlias struct{ m *manager }

func (a *userAlias) resolve(sender dbus.Sender) (*userObject, *dbus.Error) {
	uid, err := a.m.callerUser(sender)
	if err != nil {
		return nil, err
	}
	return &userObject{m: a.m, uid: uid}, nil
}

func (a *userAlias) Terminate(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	uo, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return uo.Terminate(sender, msg)
}

func (a *userAlias) Kill(sender dbus.Sender, msg dbus.Message, sig int32) *dbus.Error {
	uo, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return uo.Kill(sender, msg, sig)
}

// seatAlias serves /org/freedesktop/login1/seat/self and seat/auto.
type seatAlias struct {
	m    *manager
	name string // "self" or "auto"
}

func (a *seatAlias) resolve(sender dbus.Sender) (*seatObject, *dbus.Error) {
	id, err := a.m.callerSeat(sender, a.name)
	if err != nil {
		return nil, err
	}
	return &seatObject{m: a.m, id: id}, nil
}

func (a *seatAlias) ActivateSession(sender dbus.Sender, msg dbus.Message, sessionID string) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.ActivateSession(sender, msg, sessionID)
}

func (a *seatAlias) Terminate(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.Terminate(sender, msg)
}

func (a *seatAlias) SwitchTo(sender dbus.Sender, msg dbus.Message, vtnr uint32) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.SwitchTo(sender, msg, vtnr)
}

func (a *seatAlias) SwitchToNext(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.SwitchToNext(sender, msg)
}

func (a *seatAlias) SwitchToPrevious(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.SwitchToPrevious(sender, msg)
}

// objAliasProps serves org.freedesktop.DBus.Properties on user/self and
// the seat aliases: target finds the real object's property wrapper for
// the caller, and the call goes to it, writes with their checks.
type objAliasProps struct {
	target func(sender dbus.Sender) (*propsWrapper, *dbus.Error)
}

func (p *objAliasProps) Get(sender dbus.Sender, ifaceName, name string) (dbus.Variant, *dbus.Error) {
	w, err := p.target(sender)
	if err != nil {
		return dbus.Variant{}, err
	}
	return w.Get(ifaceName, name)
}

func (p *objAliasProps) GetAll(sender dbus.Sender, ifaceName string) (map[string]dbus.Variant, *dbus.Error) {
	w, err := p.target(sender)
	if err != nil {
		return nil, err
	}
	return w.GetAll(ifaceName)
}

func (p *objAliasProps) Set(sender dbus.Sender, ifaceName, name string, v dbus.Variant) *dbus.Error {
	w, err := p.target(sender)
	if err != nil {
		return err
	}
	return w.Set(sender, ifaceName, name, v)
}

// userPropsWrapper is the property view of the user's object, as
// registerUserObject exports it.
func (m *manager) userPropsWrapper(uid uint32) (*propsWrapper, *dbus.Error) {
	m.mu.RLock()
	props := m.userProps[uid]
	m.mu.RUnlock()
	if props == nil {
		return nil, dbus.NewError("org.freedesktop.login1.NoSuchUser",
			[]any{fmt.Sprintf("User ID %d is not logged in or lingering", uid)})
	}
	return &propsWrapper{props: props, primary: userIface, m: m, idle: m.userIdle(uid)}, nil
}

// seatPropsWrapper is the property view of the seat's object, as
// ensureSeat exports it.
func (m *manager) seatPropsWrapper(id string) (*propsWrapper, *dbus.Error) {
	m.mu.RLock()
	props := m.seatProps[id]
	m.mu.RUnlock()
	if props == nil {
		return nil, dbus.NewError("org.freedesktop.login1.NoSuchSeat",
			[]any{fmt.Sprintf("No seat '%s' known", id)})
	}
	return &propsWrapper{props: props, primary: seatIface, m: m, idle: m.seatIdle(id)}, nil
}

// aliasIntrospection is the Introspectable node of an alias path: the
// methods of the object it stands for and its properties, read-only.
func aliasIntrospection(path dbus.ObjectPath, ifaceName string, recv any, spec map[string]*prop.Prop) *introspect.Node {
	props := make([]introspect.Property, 0, len(spec))
	for name, p := range spec {
		props = append(props, introspect.Property{
			Name: name, Type: dbus.SignatureOf(p.Value).String(), Access: "read",
		})
	}
	return &introspect.Node{
		Name: string(path),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{Name: ifaceName, Methods: introspect.Methods(recv), Properties: props},
		},
	}
}

// registerUserSeatAliases exports user/self, seat/self and seat/auto.
// Called once at startup, beside registerSessionAliases.
func (m *manager) registerUserSeatAliases() {
	path := dbus.ObjectPath(objPath + "/user/self")
	_ = dbusservice.Export(m.conn, &userAlias{m: m}, path, userIface)
	_ = dbusservice.Export(m.conn, &objAliasProps{target: func(s dbus.Sender) (*propsWrapper, *dbus.Error) {
		uid, err := m.callerUser(s)
		if err != nil {
			return nil, err
		}
		return m.userPropsWrapper(uid)
	}}, path, "org.freedesktop.DBus.Properties")
	_ = dbusservice.Export(m.conn, introspect.NewIntrospectable(aliasIntrospection(path, userIface, &userObject{m: m},
		m.userPropsSpec(UserRecord{})[userIface])), path, "org.freedesktop.DBus.Introspectable")

	for _, name := range []string{"self", "auto"} {
		path := dbus.ObjectPath(objPath + "/seat/" + name)
		_ = dbusservice.Export(m.conn, &seatAlias{m: m, name: name}, path, seatIface)
		_ = dbusservice.Export(m.conn, &objAliasProps{target: func(s dbus.Sender) (*propsWrapper, *dbus.Error) {
			id, err := m.callerSeat(s, name)
			if err != nil {
				return nil, err
			}
			return m.seatPropsWrapper(id)
		}}, path, "org.freedesktop.DBus.Properties")
		_ = dbusservice.Export(m.conn, introspect.NewIntrospectable(aliasIntrospection(path, seatIface, &seatObject{m: m},
			m.seatPropsSpec("seat0")[seatIface])), path, "org.freedesktop.DBus.Introspectable")
	}
}
