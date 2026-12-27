// The self/auto session aliases.
//
// systemd and elogind answer on two magic object paths in addition to
// the per-session ones:
//
//	/org/freedesktop/login1/session/self — the caller's own session
//	/org/freedesktop/login1/session/auto — the caller's session if it
//	  has one, otherwise that user's display session
//
// They exist because a process cannot always name its own session.
// gnome-shell is the case that forced this: its greeter runs without
// XDG_SESSION_ID in the environment (gnome-session-binary has it, the
// shell it spawns does not), so loginManager.js falls back to
// constructing a proxy on .../session/auto and reading Id off it.
// With no object there the proxy still builds, Id comes back undefined,
// and the subsequent GetSession(null) fails with "Argument string may
// not be null" — which is what left GDM showing a bare compositor with
// no login dialog, no menus and no titles.
//
// Unlike the per-session objects these cannot be a static export: the
// answer depends on who is asking. godbus injects the caller's bus name
// into any exported method whose first parameter is a dbus.Sender, so
// both the method and the property handlers resolve at call time.
package main

import (
	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// resolveAlias maps "self" or "auto" to a concrete session record for
// the calling process. Any other name is looked up verbatim.
//
// "auto" widens the search the way elogind does: if the caller is not
// itself inside a session, fall back to the display session of the
// caller's user. That is the branch gnome-shell's greeter depends on.
func (m *manager) resolveAlias(sender dbus.Sender, name string) (SessionRecord, bool) {
	switch name {
	case "self", "auto":
	default:
		var rec SessionRecord
		return rec, validSessionID(name) && readJSON(sessionFile(name), &rec)
	}

	p, err := m.callerProc(string(sender))
	if err != nil {
		return SessionRecord{}, false
	}
	defer p.Close()
	rec, ok := aliasOfProc(p, name)
	if !ok || !p.stillThere() {
		return SessionRecord{}, false
	}
	return rec, true
}

// aliasOfProc is the session name, "self" or "auto", means for p.
func aliasOfProc(p callerProc, name string) (SessionRecord, bool) {
	// The caller's own session, by cgroup then by leader pid.
	if id := findSessionByCgroup(p.pid); id != "" {
		var rec SessionRecord
		if readJSON(sessionFile(id), &rec) {
			return rec, true
		}
	}
	if id, rec := findSessionByLeaderProc(p); id != "" && rec != nil {
		return *rec, true
	}

	if name == "self" {
		return SessionRecord{}, false
	}

	// "auto": fall back to the display session of the caller's user.
	uid, ok := procUID(p.pid)
	if !ok {
		return SessionRecord{}, false
	}
	return displaySessionForUID(uid)
}

// displaySessionForUID is displaySessionIn over the sessions there are.
func displaySessionForUID(uid uint32) (SessionRecord, bool) {
	return displaySessionIn(loadSessionRecords(), uid)
}

// displaySessionIn elects the session that stands for a user, systemd's
// user_elect_display: what User.Display, DISPLAY= in the user's compat
// record (sd_uid_get_display) and the "auto" alias name. polkit judges a
// program outside any session, a service of the user's service manager,
// by it. A user's own session goes before a light one or a greeter, then
// a graphical one before a text one, then the oldest. A session nobody
// sits in front of (background, manager, user-incomplete) is never it.
//
// recs is oldest first, as loadSessionRecords returns it. There is no
// state: a session that changes its type or class is judged by what it is
// now the next time anybody asks.
func displaySessionIn(recs []SessionRecord, uid uint32) (SessionRecord, bool) {
	var best SessionRecord
	found := false
	for _, rec := range recs {
		if rec.UserID != uid || !classCanDisplay(rec.Class) {
			continue
		}
		if !found || displayRank(rec) > displayRank(best) {
			best, found = rec, true
		}
	}
	return best, found
}

// classCanDisplay is systemd's SESSION_CLASS_CAN_DISPLAY.
func classCanDisplay(class string) bool {
	switch class {
	case "", "user", "user-early", "user-light", "user-early-light", "greeter":
		return true
	}
	return false
}

// displayRank orders the candidates as elect_display_compare does, the
// class before the type; higher is preferred.
func displayRank(rec SessionRecord) int {
	rank := 0
	switch rec.Class {
	case "", "user":
		rank = 20
	case "user-early":
		rank = 10
	}
	switch rec.Type {
	case "x11", "wayland", "mir":
		rank += 3
	case "tty":
		rank += 2
	case "web":
		rank++
	}
	return rank
}

// sessionAlias serves one of the magic paths. It carries no session id
// of its own — every call resolves against the sender.
type sessionAlias struct {
	m    *manager
	name string // "self" or "auto"
}

func (a *sessionAlias) resolve(sender dbus.Sender) (*sessionObject, *dbus.Error) {
	rec, ok := a.m.resolveAlias(sender, a.name)
	if !ok {
		return nil, dbus.NewError("org.freedesktop.login1.NoSessionForPID",
			[]any{"caller is not part of any session"})
	}
	return &sessionObject{m: a.m, id: rec.ID}, nil
}

func (a *sessionAlias) Terminate(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.Terminate(sender, msg)
}

func (a *sessionAlias) Activate(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.Activate(sender, msg)
}

func (a *sessionAlias) Lock(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.Lock(sender, msg)
}

func (a *sessionAlias) Unlock(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.Unlock(sender, msg)
}

func (a *sessionAlias) SetIdleHint(sender dbus.Sender, idle bool) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.SetIdleHint(sender, idle)
}

func (a *sessionAlias) SetLockedHint(sender dbus.Sender, locked bool) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.SetLockedHint(sender, locked)
}

func (a *sessionAlias) Kill(sender dbus.Sender, msg dbus.Message, who string, sig int32) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.Kill(sender, msg, who, sig)
}

func (a *sessionAlias) TakeControl(sender dbus.Sender, force bool) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.TakeControl(sender, force)
}

func (a *sessionAlias) ReleaseControl(sender dbus.Sender) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.ReleaseControl(sender)
}

func (a *sessionAlias) TakeDevice(sender dbus.Sender, major, minor uint32) (dbus.UnixFD, bool, *dbus.Error) {
	so, err := a.resolve(sender)
	if err != nil {
		return 0, false, err
	}
	return so.TakeDevice(sender, major, minor)
}

func (a *sessionAlias) ReleaseDevice(sender dbus.Sender, major, minor uint32) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.ReleaseDevice(sender, major, minor)
}

func (a *sessionAlias) PauseDeviceComplete(sender dbus.Sender, major, minor uint32) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.PauseDeviceComplete(sender, major, minor)
}

// aliasProps serves org.freedesktop.DBus.Properties on an alias path,
// resolving the session per caller. Mirrors propsWrapper's tolerance of
// an empty interface name, which is how loginctl enumerates.
type aliasProps struct{ a *sessionAlias }

func (p *aliasProps) values(sender dbus.Sender) (map[string]dbus.Variant, *dbus.Error) {
	rec, ok := p.a.m.resolveAlias(sender, p.a.name)
	if !ok {
		return nil, dbus.NewError("org.freedesktop.login1.NoSessionForPID",
			[]any{"caller is not part of any session"})
	}
	out := map[string]dbus.Variant{}
	for name, val := range sessionPropValues(rec) {
		out[name] = dbus.MakeVariant(val)
	}
	// The hints live in the real object's table, not in the record;
	// read them there, or the alias says "not idle, not locked" whatever
	// the session reported.
	p.a.m.mu.RLock()
	props := p.a.m.sessionProps[rec.ID]
	p.a.m.mu.RUnlock()
	if props != nil {
		for name := range sessionMutableProps {
			if v, err := props.Get(sessionIface, name); err == nil {
				out[name] = v
			}
		}
	}
	now := idleNow()
	idle, since := p.a.m.sessionIdle(rec, now)
	for name, v := range idlePropValues(idle, since) {
		out[name] = dbus.MakeVariant(v)
	}
	return out, nil
}

func (p *aliasProps) Get(sender dbus.Sender, ifaceName, name string) (dbus.Variant, *dbus.Error) {
	if ifaceName != "" && ifaceName != sessionIface {
		return dbus.Variant{}, dbusservice.PropError(prop.ErrIfaceNotFound, ifaceName, name)
	}
	vals, err := p.values(sender)
	if err != nil {
		return dbus.Variant{}, err
	}
	v, ok := vals[name]
	if !ok {
		return dbus.Variant{}, dbusservice.PropError(prop.ErrPropNotFound, ifaceName, name)
	}
	return v, nil
}

func (p *aliasProps) GetAll(sender dbus.Sender, ifaceName string) (map[string]dbus.Variant, *dbus.Error) {
	if ifaceName != "" && ifaceName != sessionIface {
		return nil, dbusservice.PropError(prop.ErrIfaceNotFound, ifaceName, "")
	}
	return p.values(sender)
}

func (p *aliasProps) Set(sender dbus.Sender, ifaceName, name string, v dbus.Variant) *dbus.Error {
	if ifaceName != "" && ifaceName != sessionIface {
		return dbusservice.PropError(prop.ErrIfaceNotFound, ifaceName, name)
	}
	if !sessionWritableProps[name] {
		return dbusservice.PropError(prop.ErrReadOnly, ifaceName, name)
	}
	so, err := p.a.resolve(sender)
	if err != nil {
		return err
	}
	b, ok := v.Value().(bool)
	if !ok {
		return dbusservice.PropError(prop.ErrInvalidArg, ifaceName, name)
	}
	if name == "IdleHint" {
		return so.SetIdleHint(sender, b)
	}
	return so.SetLockedHint(sender, b)
}

// registerSessionAliases exports the self and auto paths. Called once
// at startup — they are not tied to any session's lifetime.
func (m *manager) registerSessionAliases() {
	for _, name := range []string{"self", "auto"} {
		a := &sessionAlias{m: m, name: name}
		path := dbus.ObjectPath(objPath + "/session/" + name)

		_ = dbusservice.Export(m.conn, a, path, sessionIface)
		_ = dbusservice.Export(m.conn, &aliasProps{a: a}, path, "org.freedesktop.DBus.Properties")

		// Introspection is built from a throwaway sessionObject so the
		// method list matches the real per-session objects; the alias
		// receiver only differs by the injected sender argument, which
		// godbus strips before it reaches the wire signature.
		props := make([]introspect.Property, 0, len(sessionPropValues(SessionRecord{})))
		for propName := range sessionPropValues(SessionRecord{}) {
			access := "read"
			if sessionWritableProps[propName] {
				access = "readwrite"
			}
			props = append(props, introspect.Property{
				Name:   propName,
				Type:   dbus.SignatureOf(sessionPropValues(SessionRecord{})[propName]).String(),
				Access: access,
			})
		}
		node := &introspect.Node{
			Name: string(path),
			Interfaces: []introspect.Interface{
				introspect.IntrospectData,
				prop.IntrospectData,
				{
					Name:       sessionIface,
					Methods:    introspect.Methods(&sessionObject{m: m}),
					Properties: props,
				},
			},
		}
		_ = dbusservice.Export(m.conn, introspect.NewIntrospectable(node), path,
			"org.freedesktop.DBus.Introspectable")
	}
}

// SetBrightness on .../session/auto is how gnome-settings-daemon's
// backlight code reaches it, so the alias has to carry it.
func (a *sessionAlias) SetBrightness(sender dbus.Sender, msg dbus.Message, subsystem, name string, brightness uint32) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.SetBrightness(sender, msg, subsystem, name, brightness)
}

func (a *sessionAlias) SetType(sender dbus.Sender, typ string) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.SetType(sender, typ)
}

func (a *sessionAlias) SetClass(sender dbus.Sender, class string) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.SetClass(sender, class)
}

func (a *sessionAlias) SetDisplay(sender dbus.Sender, display string) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.SetDisplay(sender, display)
}

func (a *sessionAlias) SetTTY(sender dbus.Sender, fd dbus.UnixFD) *dbus.Error {
	so, err := a.resolve(sender)
	if err != nil {
		return err
	}
	return so.SetTTY(sender, fd)
}
