// Phase C — per-Session / User / Seat D-Bus objects.
//
// systemd's login1 model isn't a flat namespace on the Manager: each
// session, user and seat is a separate D-Bus object with its own
// properties + methods + signals. `loginctl show-session c1` queries
// the object at /org/freedesktop/login1/session/c1 for its property
// dict; without those objects it renders as blanks.
//
// The prop package auto-generates the DBus.Properties.Get/Set/GetAll
// handlers + introspection XML from the propsSpec below, so we only
// have to feed it the initial snapshot at register time and update
// the field whenever the record on disk changes.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

const (
	sessionIface = "org.freedesktop.login1.Session"
	userIface    = "org.freedesktop.login1.User"
	seatIface    = "org.freedesktop.login1.Seat"
)

// UserRef is the (uo) struct systemd uses for Session.User /
// User composite refs. Named type is required — passing an anonymous
// []interface{} makes godbus infer `av` (array of variant), which
// loginctl silently rejects when it expects a struct.
type UserRef struct {
	UID  uint32
	Path dbus.ObjectPath
}

// SeatRef is the (so) struct for Session.Seat / Seat.ActiveSession's
// display side.
type SeatRef struct {
	ID   string
	Path dbus.ObjectPath
}

// SessionRef is the (so) struct for User.Display / Sessions[i] /
// Seat.ActiveSession / Seat.Sessions[i].
type SessionRef struct {
	ID   string
	Path dbus.ObjectPath
}

// propsWrapper substitutes a primary interface name when the client
// passes an empty string to Get/GetAll/Set. systemd/elogind's loginctl
// calls `Properties.GetAll("")` to enumerate every property regardless
// of interface, and godbus's default prop.Properties handler responds
// with InterfaceNotFound for empty iface. Wrapping is cheaper than
// forking godbus's prop package.
type propsWrapper struct {
	props   *busProps
	primary string
	// session is set on a session's object: its writable hints are the
	// owner's to set, as SetIdleHint and SetLockedHint are.
	session string
	m       *manager
	// idle computes the object's idleness, read on every Get as
	// systemd's property getters do (idle.go).
	idle func(now time.Time) (bool, time.Time)
}

// idleProp reports whether name is one of the idle properties.
func idleProp(name string) bool {
	return name == "IdleHint" || name == "IdleSinceHint" || name == "IdleSinceHintMonotonic"
}

func (p *propsWrapper) Get(iface, property string) (dbus.Variant, *dbus.Error) {
	if iface == "" {
		iface = p.primary
	}
	if p.idle != nil && iface == p.primary && idleProp(property) {
		now := idleNow()
		idle, since := p.idle(now)
		return dbus.MakeVariant(idlePropValues(idle, since)[property]), nil
	}
	return p.props.Get(iface, property)
}

func (p *propsWrapper) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	if iface == "" {
		iface = p.primary
	}
	all, err := p.props.GetAll(iface)
	if err != nil || p.idle == nil || iface != p.primary {
		return all, err
	}
	now := idleNow()
	idle, since := p.idle(now)
	for name, v := range idlePropValues(idle, since) {
		all[name] = dbus.MakeVariant(v)
	}
	return all, nil
}

func (p *propsWrapper) Set(sender dbus.Sender, iface, property string, newVal dbus.Variant) *dbus.Error {
	if iface == "" {
		iface = p.primary
	}
	if p.session != "" {
		if err := p.m.authorizeSessionOwner(sender, p.session, "Set "+property); err != nil {
			return err
		}
		// IdleHint has rules and aggregates of its own (idle.go), and
		// LockedHint the class check of SetLockedHint; a property write
		// is the method by another name. (systemd has both read-only;
		// slinit has let them be written since before.)
		if property == "IdleHint" || property == "LockedHint" {
			b, ok := newVal.Value().(bool)
			if !ok {
				return dbusservice.PropError(prop.ErrInvalidArg, iface, property)
			}
			so := &sessionObject{m: p.m, id: p.session}
			if property == "IdleHint" {
				return so.SetIdleHint(sender, b)
			}
			return so.SetLockedHint(sender, b)
		}
	} else if err := p.m.authorize(sender, noGoodUser, "Set "+property); err != nil {
		return err
	}
	return p.props.Set(iface, property, newVal)
}

// propsHandler makes the wrapper for exportProps.
//
// session names the session the object belongs to, "" for a user or seat.
func (m *manager) propsHandler(primary, session string, idle func(time.Time) (bool, time.Time)) func(*busProps) any {
	return func(b *busProps) any {
		return &propsWrapper{props: b, primary: primary, session: session, m: m, idle: idle}
	}
}

// rememberSessionProps keeps a session's exported property table so a
// later write can update a value and emit PropertiesChanged.
// prop.Export hands the handle back once and we used to drop it, which
// froze every property at its creation-time value.
func (m *manager) rememberSessionProps(id string, props *busProps) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessionProps == nil {
		m.sessionProps = map[string]*busProps{}
	}
	m.sessionProps[id] = props
}

func (m *manager) forgetSessionProps(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessionProps, id)
}

// setSessionProp updates one property of a live session. No-op for a
// session we don't have exported — a client may well be writing to one
// that was just released.
func (m *manager) setSessionProp(id, name string, value any) {
	m.mu.RLock()
	props := m.sessionProps[id]
	m.mu.RUnlock()
	if props == nil {
		return
	}
	props.SetMust(sessionIface, name, value)
}

// sessionObject is the receiver for method calls on a session's D-Bus
// object. All methods delegate to the manager's Manager-scoped
// implementations so the per-object surface is a thin routing layer.
type sessionObject struct {
	m  *manager
	id string
}

// User object receiver — mirrors sessionObject's role.
type userObject struct {
	m   *manager
	uid uint32
}

// Seat object receiver.
type seatObject struct {
	m  *manager
	id string
}

// registerSessionObject exports the per-session D-Bus object at
// /org/freedesktop/login1/session/<id> with the standard set of
// Session properties + Terminate/Activate/Lock/Unlock/Kill methods.
// Emits SessionNew on the Manager path so subscribers get the same
// wake-up systemd delivers.
// sessionPropValues is the single source of truth for a session's
// property dict. Both the per-session object (via prop.Export) and the
// self/auto alias paths (which have to compute per caller) render from
// it, so the two can't drift apart.
func sessionPropValues(rec SessionRecord) map[string]any {
	return map[string]any{
		"Id":                     rec.ID,
		"User":                   userTuple(rec.UserID),
		"Name":                   rec.UserName,
		"Timestamp":              createdAtUS(rec.CreatedAt),
		"VTNr":                   rec.VTNr,
		"Seat":                   seatTuple(rec.SeatID),
		"TTY":                    rec.TTY,
		"Display":                rec.Display,
		"Remote":                 rec.Remote,
		"RemoteHost":             rec.RemoteHost,
		"RemoteUser":             rec.RemoteUser,
		"ExtraDeviceAccess":      append([]string{}, rec.ExtraDeviceAccess...),
		"Service":                rec.Service,
		"Leader":                 rec.LeaderPID,
		"Audit":                  rec.Audit,
		"Type":                   rec.Type,
		"Class":                  rec.Class,
		"Active":                 sessionIsActive(rec),
		"State":                  sessionState(rec),
		"IdleHint":               false,
		"IdleSinceHint":          uint64(0),
		"IdleSinceHintMonotonic": uint64(0),
		"LockedHint":             rec.LockedHint,
		"CanIdle":                classCanIdle(rec.Class),
		"CanLock":                classCanLock(rec.Class),
		"TimestampMonotonic":     createdAtMonotonic(rec.CreatedAt, rec.CreatedMono),
		"LeaderPIDFDId":          rec.leaderPIDFDID(),
		"Scope":                  rec.Scope,
		"Desktop":                rec.Desktop,
	}
}

// createdAtUS turns a record's created_at into login1's Timestamp:
// microseconds since the epoch, 0 when unknown. It was 0 always, so
// loginctl showed no "Since" line for any session or user.
func createdAtUS(s string) uint64 {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.Unix() <= 0 {
		return 0
	}
	return uint64(t.UnixMicro())
}

// createdAtMonotonic is Timestamp on CLOCK_MONOTONIC, as systemd's
// TimestampMonotonic: recorded at the creation (CreatedMono), and for a
// record from before 4.22.0, which has none, the age taken from now,
// wrong once the clock was set. 0 when unknown.
func createdAtMonotonic(s string, recorded uint64) uint64 {
	if recorded != 0 {
		return recorded
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.Unix() <= 0 {
		return 0
	}
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts) != nil {
		return 0
	}
	mono := ts.Nano()/1000 - time.Since(t).Microseconds()
	if mono <= 0 {
		return 0
	}
	return uint64(mono)
}

// pidfdID is a process's pidfd inode id on pidfs (systemd's
// LeaderPIDFDId), which unlike a pid names it for the life of the
// system; 0 where there is no pidfs or the process is gone.
func pidfdID(pid uint32) uint64 {
	if pid == 0 {
		return 0
	}
	fd, err := unix.PidfdOpen(int(pid), 0)
	if err != nil {
		return 0
	}
	defer unix.Close(fd)
	var sfs unix.Statfs_t
	if unix.Fstatfs(fd, &sfs) != nil || int64(sfs.Type) != 0x50494446 { // PID_FS_MAGIC
		return 0
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil {
		return 0
	}
	return st.Ino
}

// sessionWritableProps are the ones a client may Set.
var sessionWritableProps = map[string]bool{
	"IdleHint": true, "LockedHint": true,
}

// sessionMutableProps change over a session's life, so they emit
// PropertiesChanged; everything else is fixed at creation.
var sessionMutableProps = map[string]bool{
	"Type": true, "Class": true, "Display": true, "TTY": true, // sessionsetters.go
	"CanIdle": true, "CanLock": true, // follow Class
	"Active": true, "State": true, "IdleHint": true,
	"IdleSinceHint": true, "IdleSinceHintMonotonic": true, "LockedHint": true,
}

func (m *manager) registerSessionObject(rec SessionRecord) {
	m.exportSessionObject(rec)
	m.announceSession(rec)
}

// announceSession emits SessionNew on the Manager. Wire signature per
// systemd: (session_id: s, object_path: o).
func (m *manager) announceSession(rec SessionRecord) {
	_ = m.emit(dbus.ObjectPath(objPath), iface+".SessionNew", rec.ID, sessionPath(rec.ID))
}

func (m *manager) exportSessionObject(rec SessionRecord) {
	so := &sessionObject{m: m, id: rec.ID}
	path := sessionPath(rec.ID)

	propsSpec := map[string]map[string]*prop.Prop{sessionIface: {}}
	for name, val := range sessionPropValues(rec) {
		emit := prop.EmitConst
		if sessionMutableProps[name] {
			emit = prop.EmitTrue
		}
		propsSpec[sessionIface][name] = &prop.Prop{
			Value:    val,
			Writable: sessionWritableProps[name],
			Emit:     emit,
		}
	}
	// The wrapper instead of godbus's handler, so loginctl's empty-
	// interface GetAll succeeds.
	props, err := m.exportProps(path, propsSpec, m.propsHandler(sessionIface, rec.ID, func(now time.Time) (bool, time.Time) {
		return m.sessionIdleNow(rec.ID, now)
	}))
	if err != nil {
		return
	}
	// Keep the handle so later writes (SetLockedHint, SetIdleHint) can
	// update the value and emit PropertiesChanged. Without it the
	// property dict is frozen at whatever the session looked like when
	// it was created.
	m.rememberSessionProps(rec.ID, props)
	// Method handlers on the object itself.
	_ = dbusservice.Export(m.conn, so, path, sessionIface)

	// Introspection so `loginctl show-session` can enumerate.
	node := &introspect.Node{
		Name: string(path),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name:       sessionIface,
				Methods:    introspect.Methods(so),
				Properties: props.Introspection(sessionIface),
				Signals:    sessionSignals,
			},
		},
	}
	_ = dbusservice.Export(m.conn, introspect.NewIntrospectable(node), path,
		"org.freedesktop.DBus.Introspectable")
}

// unregisterSessionObject drops the object from the bus + fires
// SessionRemoved. Called from ReleaseSession.
func (m *manager) unregisterSessionObject(id string) {
	m.forgetSessionProps(id)
	// A Lock still waiting for the bus has no one left to lock.
	m.signals().forget(lockKey(id))
	path := sessionPath(id)
	_ = dbusservice.Export(m.conn, nil, path, sessionIface)
	_ = dbusservice.Export(m.conn, nil, path, "org.freedesktop.DBus.Properties")
	_ = dbusservice.Export(m.conn, nil, path, "org.freedesktop.DBus.Introspectable")
	_ = m.emit(dbus.ObjectPath(objPath),
		iface+".SessionRemoved", id, path)
}

// sliceName is the unit name systemd has for a user's slice, whose cgroup
// is of that name; "" stays.
func sliceName(cgroup string) string {
	return cgroup[strings.LastIndexByte(cgroup, '/')+1:]
}

// userPropsSpec is a user object's property table.
func (m *manager) userPropsSpec(rec UserRecord) map[string]map[string]*prop.Prop {
	return map[string]map[string]*prop.Prop{
		userIface: {
			"UID":                    {Value: rec.UID, Emit: prop.EmitConst},
			"GID":                    {Value: lookupGID(rec.UID), Emit: prop.EmitConst},
			"Name":                   {Value: rec.Name, Emit: prop.EmitConst},
			"Timestamp":              {Value: createdAtUS(rec.CreatedAt), Emit: prop.EmitConst},
			"TimestampMonotonic":     {Value: createdAtMonotonic(rec.CreatedAt, rec.CreatedMono), Emit: prop.EmitConst},
			"RuntimePath":            {Value: rec.RuntimePath, Emit: prop.EmitConst},
			"Service":                {Value: userManagerService(rec.UID), Emit: prop.EmitConst},
			"Slice":                  {Value: sliceName(rec.Slice), Emit: prop.EmitConst},
			"Display":                {Value: userDisplayTuple(loadSessionRecords(), rec.UID), Emit: prop.EmitTrue},
			"State":                  {Value: userState(loadSessionRecords(), rec.UID, userLingers(rec.Name)), Emit: prop.EmitTrue},
			"Sessions":               {Value: m.userSessions(rec.UID), Emit: prop.EmitTrue},
			"IdleHint":               {Value: false, Emit: prop.EmitTrue},
			"IdleSinceHint":          {Value: uint64(0), Emit: prop.EmitTrue},
			"IdleSinceHintMonotonic": {Value: uint64(0), Emit: prop.EmitTrue},
			"Linger":                 {Value: userLingers(rec.Name), Emit: prop.EmitTrue},
		},
	}
}

// userIdle and seatIdle compute a user's and a seat's idleness from
// their sessions', for their property wrappers.
func (m *manager) userIdle(uid uint32) func(time.Time) (bool, time.Time) {
	return func(now time.Time) (bool, time.Time) {
		return m.aggregateIdle(sessionsWhere(func(r SessionRecord) bool { return r.UserID == uid }), now)
	}
}

func (m *manager) seatIdle(id string) func(time.Time) (bool, time.Time) {
	return func(now time.Time) (bool, time.Time) {
		return m.aggregateIdle(sessionsWhere(func(r SessionRecord) bool { return r.SeatID == id }), now)
	}
}

// registerUserObject exports the per-user D-Bus object.
func (m *manager) registerUserObject(rec UserRecord) {
	uo := &userObject{m: m, uid: rec.UID}
	path := userPath(rec.UID)

	propsSpec := m.userPropsSpec(rec)
	props, err := m.exportProps(path, propsSpec, m.propsHandler(userIface, "", m.userIdle(rec.UID)))
	if err != nil {
		return
	}
	// Kept so refreshUserProps can move Sessions / Display / State as
	// the user's sessions come and go.
	m.mu.Lock()
	if m.userProps == nil {
		m.userProps = map[uint32]*busProps{}
	}
	m.userProps[rec.UID] = props
	m.mu.Unlock()
	_ = dbusservice.Export(m.conn, uo, path, userIface)

	node := &introspect.Node{
		Name: string(path),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name:       userIface,
				Methods:    introspect.Methods(uo),
				Properties: props.Introspection(userIface),
			},
		},
	}
	_ = dbusservice.Export(m.conn, introspect.NewIntrospectable(node), path,
		"org.freedesktop.DBus.Introspectable")
	_ = m.emit(dbus.ObjectPath(objPath),
		iface+".UserNew", rec.UID, path)
}

// unregisterUserObject.
func (m *manager) unregisterUserObject(uid uint32) {
	m.mu.Lock()
	delete(m.userProps, uid)
	m.mu.Unlock()
	path := userPath(uid)
	_ = dbusservice.Export(m.conn, nil, path, userIface)
	_ = dbusservice.Export(m.conn, nil, path, "org.freedesktop.DBus.Properties")
	_ = dbusservice.Export(m.conn, nil, path, "org.freedesktop.DBus.Introspectable")
	_ = m.emit(dbus.ObjectPath(objPath),
		iface+".UserRemoved", uid, path)
}

// seatPropsSpec is a seat object's property table.
func (m *manager) seatPropsSpec(id string) map[string]map[string]*prop.Prop {
	active := seatActiveTuple("")
	if rec, ok := activeSessionOnSeat(loadSessionRecords(), id); ok {
		active = seatActiveTuple(rec.ID)
	}
	return map[string]map[string]*prop.Prop{
		seatIface: {
			"Id":                     {Value: id, Emit: prop.EmitConst},
			"ActiveSession":          {Value: active, Emit: prop.EmitTrue},
			"CanTTY":                 {Value: seatCanTTY(id), Emit: prop.EmitConst},
			"CanMultiSession":        {Value: true, Emit: prop.EmitConst}, // hidden in systemd, constant true
			"CanGraphical":           {Value: seatCanGraphical(id), Emit: prop.EmitTrue},
			"Sessions":               {Value: m.seatSessions(id), Emit: prop.EmitTrue},
			"IdleHint":               {Value: false, Emit: prop.EmitTrue},
			"IdleSinceHint":          {Value: uint64(0), Emit: prop.EmitTrue},
			"IdleSinceHintMonotonic": {Value: uint64(0), Emit: prop.EmitTrue},
		},
	}
}

// ensureSeat idempotently exports a seat object. seat0 is registered
// at daemon startup regardless of udev because loginctl expects it
// to always be present (dinit's convention, systemd's too). Also
// writes /run/slinit-logind/seats/<id>.json so Manager.ListSeats
// finds it — without the file on disk `loginctl list-seats` reports
// "No seats." even though the object is queryable directly.
//
// libelogind compat: /run/systemd/seats/<id> must exist at daemon
// startup because gdm probes it before creating any greeter session
// (`openat("/run/systemd/seats/seat0") -> ENOENT` was the culprit
// keeping GDM's greeter from ever starting on Sunlight). Written
// with just the seat id — sessions get added by writeCompatSession
// as they come and go.
func (m *manager) ensureSeat(id string) {
	seatRec := struct {
		ID string `json:"id"`
	}{ID: id}
	_ = writeJSONAtomic(filepath.Join(stateRoot, "seats", id+".json"), seatRec)

	// libelogind sd_get_seats + gdm/gnome-shell probing both hit
	// /run/systemd/seats/ at their startup, so seed the compat file
	// unconditionally alongside our JSON. Fields match elogind's own
	// on-disk format (checked against elogind source) — gdm won't
	// spawn a greeter if CAN_GRAPHICAL / CAN_TTY are missing.
	//
	// Goes through the shared writer so a seat seeded here and a seat
	// rewritten after a session change carry the same field set; an
	// earlier split between the two dropped the CAN_* flags as soon as
	// the first session appeared.
	_ = os.MkdirAll(filepath.Join(compatRoot, "seats"), 0755)
	rewriteCompatAggregates()

	so := &seatObject{m: m, id: id}
	path := seatPath(id)

	propsSpec := m.seatPropsSpec(id)
	props, err := m.exportProps(path, propsSpec, m.propsHandler(seatIface, "", m.seatIdle(id)))
	if err != nil {
		return
	}
	// Kept so refreshSeatProps can move ActiveSession / Sessions as
	// sessions come, go and switch VTs.
	m.mu.Lock()
	if m.seatProps == nil {
		m.seatProps = map[string]*busProps{}
	}
	m.seatProps[id] = props
	m.mu.Unlock()
	_ = dbusservice.Export(m.conn, so, path, seatIface)
	// A GPU udev has not probed yet makes the seat graphical later.
	go m.watchSeatGraphical(id, nil)

	node := &introspect.Node{
		Name: string(path),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name:       seatIface,
				Methods:    introspect.Methods(so),
				Properties: props.Introspection(seatIface),
			},
		},
	}
	_ = dbusservice.Export(m.conn, introspect.NewIntrospectable(node), path,
		"org.freedesktop.DBus.Introspectable")
	_ = m.emit(dbus.ObjectPath(objPath),
		iface+".SeatNew", id, path)
}

// registerManagerIntrospection publishes the Introspectable interface
// on /org/freedesktop/login1 so `gdbus introspect` (and every desktop
// stack that runs a discovery pass before calling methods) sees the
// full Manager surface. Without it XFCE session integration, gvfs,
// xdg-desktop-portal etc. treat the daemon as absent and downgrade
// (broken right-click menus, no power controls, etc.).
func (m *manager) registerManagerIntrospection() {
	// Property dict (managerprops.go). Exported on the same path under
	// org.freedesktop.DBus.Properties — nothing else claims that
	// interface here, so there's no handler to replace the way the
	// per-object registrars do with propsWrapper.
	_ = dbusservice.Export(m.conn, &managerProperties{m: m}, dbus.ObjectPath(objPath),
		"org.freedesktop.DBus.Properties")

	// Use introspect.Methods to auto-generate the method table from
	// the manager receiver's exported methods. The interface XML is
	// then attached to a Node hosting only Manager — matches what
	// elogind serves on this path.
	node := &introspect.Node{
		Name: objPath,
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name:       iface,
				Properties: managerIntrospectProps(),
				Methods:    introspect.Methods(m),
				Signals:    managerSignals,
			},
		},
		// What is below, or a walk of the tree (busctl tree, gdbus
		// introspect --recurse, a D-Bus browser) ends here: the nodes
		// themselves list their objects (godbus).
		Children: []introspect.Node{{Name: "seat"}, {Name: "session"}, {Name: "user"}},
	}
	_ = dbusservice.Export(m.conn, introspect.NewIntrospectable(node),
		dbus.ObjectPath(objPath),
		"org.freedesktop.DBus.Introspectable")
}

// managerSignals are the manager's signals as introspection declares
// them; TestLogin1Signatures holds them to systemd's.
var managerSignals = []introspect.Signal{
	{Name: "SecureAttentionKey", Args: []introspect.Arg{
		{Name: "seat_id", Type: "s", Direction: "out"},
		{Name: "object_path", Type: "o", Direction: "out"},
	}},
	{Name: "SessionNew", Args: []introspect.Arg{
		{Name: "session_id", Type: "s", Direction: "out"},
		{Name: "object_path", Type: "o", Direction: "out"},
	}},
	{Name: "SessionRemoved", Args: []introspect.Arg{
		{Name: "session_id", Type: "s", Direction: "out"},
		{Name: "object_path", Type: "o", Direction: "out"},
	}},
	{Name: "UserNew", Args: []introspect.Arg{
		{Name: "uid", Type: "u", Direction: "out"},
		{Name: "object_path", Type: "o", Direction: "out"},
	}},
	{Name: "UserRemoved", Args: []introspect.Arg{
		{Name: "uid", Type: "u", Direction: "out"},
		{Name: "object_path", Type: "o", Direction: "out"},
	}},
	{Name: "SeatNew", Args: []introspect.Arg{
		{Name: "seat_id", Type: "s", Direction: "out"},
		{Name: "object_path", Type: "o", Direction: "out"},
	}},
	{Name: "SeatRemoved", Args: []introspect.Arg{
		{Name: "seat_id", Type: "s", Direction: "out"},
		{Name: "object_path", Type: "o", Direction: "out"},
	}},
	{Name: "PrepareForShutdown", Args: []introspect.Arg{
		{Name: "start", Type: "b", Direction: "out"},
	}},
	{Name: "PrepareForShutdownWithMetadata", Args: []introspect.Arg{
		{Name: "start", Type: "b", Direction: "out"},
		{Name: "metadata", Type: "a{sv}", Direction: "out"},
	}},
	{Name: "PrepareForSleep", Args: []introspect.Arg{
		{Name: "start", Type: "b", Direction: "out"},
	}},
}

// sessionSignals are a session's signals: Lock / Unlock are how logind
// asks whoever owns the session's screen to lock it or let go
// (gnome-shell's screenShield lifts the lock screen from Unlock and
// nothing else, so a client that introspects before subscribing has to
// find them declared), and PauseDevice / ResumeDevice tell the session
// controller about its devices.
var sessionSignals = []introspect.Signal{
	{Name: "PauseDevice", Args: []introspect.Arg{
		{Name: "major", Type: "u", Direction: "out"},
		{Name: "minor", Type: "u", Direction: "out"},
		{Name: "type", Type: "s", Direction: "out"},
	}},
	{Name: "ResumeDevice", Args: []introspect.Arg{
		{Name: "major", Type: "u", Direction: "out"},
		{Name: "minor", Type: "u", Direction: "out"},
		{Name: "fd", Type: "h", Direction: "out"},
	}},
	{Name: "Lock"},
	{Name: "Unlock"},
}

// rehydrateObjects re-exports per-Session / User objects for the
// state that already exists on disk when the daemon starts. Without
// this a slinit-logind restart during an active login leaves the
// session data queryable via `slinitctl show-session` but 404 on any
// D-Bus lookup — pam_close_session's ReleaseSession would then get a
// NoSuchSession spam despite the file being present.
func (m *manager) rehydrateObjects() {
	if m.conn == nil {
		return
	}
	files, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*.json"))
	for _, f := range files {
		var rec SessionRecord
		if readJSON(f, &rec) {
			m.registerSessionObject(rec)
		}
	}
	ufiles, _ := filepath.Glob(filepath.Join(stateRoot, "users", "*.json"))
	for _, f := range ufiles {
		var rec UserRecord
		if readJSON(f, &rec) {
			m.registerUserObject(rec)
		}
	}
}

// --- helpers: composite property values in systemd's shape ---

// userTuple returns the (uid, object_path) struct systemd uses for
// Session.User. Property signature is (uo).
func userTuple(uid uint32) UserRef {
	return UserRef{UID: uid, Path: userPath(uid)}
}

// seatTuple returns the (seat_id, object_path) struct for Session.Seat.
func seatTuple(id string) SeatRef {
	if id == "" {
		return SeatRef{ID: "", Path: dbus.ObjectPath("/")}
	}
	return SeatRef{ID: id, Path: seatPath(id)}
}

// seatActiveTuple returns the (session_id, object_path) tuple for
// Seat.ActiveSession — empty when no session is active.
func seatActiveTuple(sessionID string) SessionRef {
	if sessionID == "" {
		return SessionRef{ID: "", Path: dbus.ObjectPath("/")}
	}
	return SessionRef{ID: sessionID, Path: sessionPath(sessionID)}
}

// userDisplayTuple returns the tuple systemd exposes as User.Display —
// (session_id, object_path) of the session elected by displaySessionIn,
// or the empty tuple.
func userDisplayTuple(recs []SessionRecord, uid uint32) SessionRef {
	if rec, ok := displaySessionIn(recs, uid); ok {
		return SessionRef{ID: rec.ID, Path: sessionPath(rec.ID)}
	}
	return SessionRef{ID: "", Path: dbus.ObjectPath("/")}
}

// userSessions returns a slice of (session_id, object_path) tuples for
// User.Sessions.
func (m *manager) userSessions(uid uint32) []SessionRef {
	files, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*.json"))
	out := []SessionRef{}
	for _, f := range files {
		var rec SessionRecord
		if readJSON(f, &rec) && rec.UserID == uid {
			out = append(out, SessionRef{ID: rec.ID, Path: sessionPath(rec.ID)})
		}
	}
	return out
}

// seatSessions returns the tuple list for Seat.Sessions.
func (m *manager) seatSessions(seatID string) []SessionRef {
	files, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*.json"))
	out := []SessionRef{}
	for _, f := range files {
		var rec SessionRecord
		if readJSON(f, &rec) && rec.SeatID == seatID {
			out = append(out, SessionRef{ID: rec.ID, Path: sessionPath(rec.ID)})
		}
	}
	return out
}

// --- per-Session methods (routed to Manager equivalents) ---

//
// Each takes the caller so it can be checked (see authz.go): the owner of the
// session or root, except Activate, which is a VT switch (mayChvt), and the
// device calls, which belong to the session's controller.

func (s *sessionObject) Terminate(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	return s.m.TerminateSession(sender, msg, s.id)
}
func (s *sessionObject) Activate(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	return s.m.ActivateSession(sender, msg, s.id)
}
func (s *sessionObject) Lock(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	return s.m.LockSession(sender, msg, s.id)
}
func (s *sessionObject) Unlock(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	return s.m.UnlockSession(sender, msg, s.id)
}
func (s *sessionObject) Kill(sender dbus.Sender, msg dbus.Message, who string, sig int32) *dbus.Error {
	return s.m.KillSession(sender, msg, s.id, who, sig)
}

// SetLockedHint records that the session's own screen lock is engaged.
// gnome-shell calls it on both edges of a lock. Storing it is what
// makes `loginctl show-session -p LockedHint` tell the truth — it used
// to answer "no" while the screen was plainly locked — and the
// PropertiesChanged that prop.Properties emits on the way is what lets
// a watcher notice without polling.
//
// Distinct from the Lock/Unlock signals: those are a request aimed at
// whoever owns the screen, this is that owner reporting back.
func (s *sessionObject) SetLockedHint(sender dbus.Sender, locked bool) *dbus.Error {
	if err := s.m.authorizeSessionOwner(sender, s.id, "SetLockedHint"); err != nil {
		return err
	}
	// Kept in the record: the owner reports it when it changes, so a
	// daemon restarted behind a locked screen answered "no" until the
	// next time.
	sessionMu.Lock()
	defer sessionMu.Unlock()
	var rec SessionRecord
	if !readJSON(sessionFile(s.id), &rec) {
		return errNoSuchSession(s.id)
	}
	// SESSION_CLASS_CAN_LOCK, as systemd's session_set_locked_hint: a
	// greeter, a lock screen or a background session has no lock of
	// its own to report.
	if !classCanLock(rec.Class) {
		return dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
			[]any{"Session does not support lock screen."})
	}
	if rec.LockedHint != locked {
		rec.LockedHint = locked
		if err := writeJSONAtomic(sessionFile(s.id), rec); err != nil {
			// The running daemon still tells it.
			s.m.dbgf("session %s: LockedHint will not survive a restart: %v", s.id, err)
		}
	}
	s.m.setSessionProp(s.id, "LockedHint", locked)
	return nil
}

// TakeControl / ReleaseControl are the compositor entry points —
// a Wayland compositor claims the seat before asking for any device,
// and releasing drops every descriptor it was handed. See device.go.
//
// TakeControl is the owner's, and only root may force it, as in systemd: a
// forced take from another user would hand them the seat's devices.
func (s *sessionObject) TakeControl(sender dbus.Sender, force bool) *dbus.Error {
	var rec SessionRecord
	if !readJSON(sessionFile(s.id), &rec) {
		return errNoSuchSession(s.id)
	}
	uid, err := senderUID(s.m, sender)
	if err != nil || (uid != 0 && (force || uid != rec.UserID)) {
		s.m.dbgf("session %s: TakeControl from %s refused: not the owner", s.id, sender)
		return errAccessDenied("Only owner of session may take control")
	}
	// The session may have ended while the bus daemon was asked, and
	// its control been released with it: control taken now would stay
	// held, with the VT, for a session that is gone. Under sessionMu,
	// which endSession holds, it is there or it is not.
	sessionMu.Lock()
	if !readJSON(sessionFile(s.id), &rec) {
		sessionMu.Unlock()
		return errNoSuchSession(s.id)
	}
	derr := takeControl(s.id, string(sender), rec.VTNr, force)
	if derr == nil && rec.SeatID != "" {
		s.m.attachVT(string(sender), rec, prepareVT)
	}
	sessionMu.Unlock()
	s.m.sendDevNotes()
	// A caller that left the bus before control was its own is not heard
	// leaving (controllerLeft found nothing of its to release), and would
	// keep the session taken from every compositor after it. Asked now,
	// either the signal finds the control or this does.
	if derr == nil {
		owner, err := busNameOwner(s.m, string(sender), busNameTimeout)
		if errors.Is(err, errNameGone) {
			s.m.controllerLeft(string(sender))
			return errNotController()
		}
		s.m.rememberController(s.id, string(sender), owner)
	}
	s.m.dbgf("session %s: TakeControl(force=%v) from %s: %v", s.id, force, sender, errText(derr))
	return derr
}

func (s *sessionObject) ReleaseControl(sender dbus.Sender) *dbus.Error {
	// As controllerLeft: the drop and the restore under sessionMu.
	sessionMu.Lock()
	defer sessionMu.Unlock()
	if !isController(s.id, string(sender)) {
		return errNotController()
	}
	releaseControl(s.id)
	controlDropped(s.id)
	s.m.restoreTypeLocked(s.id)
	return nil
}

// TakeDevice hands the caller an fd for the requested device
// major:minor. Wayland compositors (mutter for GDM's greeter and any
// gnome-shell session) call this for /dev/dri/card0 + input devices.
// DRM master is claimed on the way out — without it a compositor holds
// a descriptor it cannot modeset through. See device.go.
func (s *sessionObject) TakeDevice(sender dbus.Sender, major, minor uint32) (dbus.UnixFD, bool, *dbus.Error) {
	// SESSION_CLASS_CAN_TAKE_DEVICE, checked first as in systemd: a
	// background or manager session has nobody at the seat to hand a
	// display or keyboard to.
	var rec SessionRecord
	if readJSON(sessionFile(s.id), &rec) && !classCanTakeDevice(rec.Class) {
		return -1, false, dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
			[]any{"Session class doesn't support taking device control."})
	}
	if !isControllerFn(s.id, string(sender)) {
		s.m.dbgf("session %s: TakeDevice %d:%d from %s refused: not the controller", s.id, major, minor, sender)
		return -1, false, errNotController()
	}
	// The devices belong to a seat, and a session without one may have
	// none of them: systemd refuses with EPERM, the device's seat not
	// being the session's. A remote session's owner would otherwise
	// take the console's keyboard and display.
	if !readJSON(sessionFile(s.id), &rec) || rec.SeatID == "" {
		s.m.dbgf("session %s: TakeDevice %d:%d from %s refused: session has no seat", s.id, major, minor, sender)
		return -1, false, errAccessDenied("Session has no seat, it cannot take devices")
	}
	// And the device's seat has to be that one, as in systemd
	// (session_device_verify, EPERM): udev's ID_SEAT for the node,
	// seat0 when it names none, which is what decides the node's ACL
	// too (uaccess.go). A session on another seat would otherwise take
	// this seat's keyboard, and one without a VT is never paused.
	if seat := readDeviceDB(fmt.Sprintf("c%d:%d", major, minor)).seat; seat != rec.SeatID {
		s.m.dbgf("session %s: TakeDevice %d:%d from %s refused: the device is %s's, the session on %s", s.id, major, minor, sender, seat, rec.SeatID)
		return -1, false, errAccessDenied("Device belongs to %s, not to the session's seat %s", seat, rec.SeatID)
	}
	fd, inactive, derr := takeDevice(s.id, string(sender), major, minor)
	s.m.flushDevNotes() // a "gone" for an earlier hold of it, before the reply
	if derr == nil && devicePaused(s.id, devKey{major, minor}) {
		inactive = true // a VT switch came in between, its signal went first
	}
	s.m.dbgf("session %s: TakeDevice %d:%d from %s: %v", s.id, major, minor, sender, errText(derr))
	return fd, inactive, derr
}

func (s *sessionObject) ReleaseDevice(sender dbus.Sender, major, minor uint32) *dbus.Error {
	if err := releaseDevice(s.id, string(sender), major, minor); err != nil {
		return err
	}
	s.m.flushDevNotes()
	s.m.dbgf("session %s: ReleaseDevice %d:%d from %s", s.id, major, minor, sender)
	return nil
}

// PauseDeviceComplete is the client's acknowledgement of a PauseDevice
// signal. Only "force" and "gone" are sent (vtcontrol.go, device.go),
// which are done before the signal goes out and wait for no one, so
// there is nothing to complete; but the method has to exist or a compositor that acks
// unconditionally takes an UnknownMethod error mid-handover.
func (s *sessionObject) PauseDeviceComplete(sender dbus.Sender, major, minor uint32) *dbus.Error {
	return holdsDevice(s.id, string(sender), devKey{major, minor})
}

// --- per-User methods ---

func (u *userObject) Terminate(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	if err := u.m.authorizeUserVerb(sender, u.uid, "terminate", "Terminate", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	u.m.terminateUser(u.uid)
	return nil
}
func (u *userObject) Kill(sender dbus.Sender, msg dbus.Message, sig int32) *dbus.Error {
	if err := u.m.authorizeUserVerb(sender, u.uid, "kill", "Kill", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	if err := checkSignal(sig); err != nil {
		return err
	}
	for _, ref := range u.m.userSessions(u.uid) {
		_ = u.m.killSession(ref.ID, "all", sig)
	}
	return nil
}

// --- per-Seat methods ---

func (s *seatObject) ActivateSession(sender dbus.Sender, msg dbus.Message, sessionID string) *dbus.Error {
	return s.m.activateOnSeat(sender, msg, sessionID, s.id, "ActivateSession")
}
func (s *seatObject) Terminate(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	if err := s.m.authorizeManage(sender, noGoodUser, manageAction, map[string]string{"seat": s.id, "verb": "terminate"}, "Terminate", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	for _, ref := range s.m.seatSessions(s.id) {
		_ = s.m.terminateSession(ref.ID)
	}
	return nil
}
func (s *seatObject) SwitchTo(sender dbus.Sender, msg dbus.Message, vtnr uint32) *dbus.Error {
	// systemd's method_switch_to refuses VT 0 before asking about the
	// caller, and seat_switch_to one past the kernel's 63 with EINVAL,
	// which is InvalidArgs on the bus.
	invalid := dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{"Invalid virtual terminal"})
	if vtnr == 0 {
		return invalid
	}
	if err := s.m.mayChvt(sender, s.id, "SwitchTo", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	if vtnr >= 64 {
		return invalid
	}
	if err := activateVT(vtnr); err != nil {
		return dbus.NewError("org.freedesktop.DBus.Error.Failed",
			[]any{fmt.Sprintf("switch to VT %d: %v", vtnr, err)})
	}
	return nil
}

// SwitchToNext and SwitchToPrevious bring the seat's next or previous
// session, by VT number, to the front, wrapping round, as systemd's
// seat_switch_to_next does. They answered success and did nothing, so a
// desktop's "switch user" cycling sat still.
func (s *seatObject) SwitchToNext(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	return s.switchStep(sender, msg, true, "SwitchToNext")
}
func (s *seatObject) SwitchToPrevious(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	return s.switchStep(sender, msg, false, "SwitchToPrevious")
}

func (s *seatObject) switchStep(sender dbus.Sender, msg dbus.Message, forward bool, what string) *dbus.Error {
	if err := s.m.mayChvt(sender, s.id, what, dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	recs := loadSessionRecords()
	rec, ok := stepSession(recs, s.id, currentVT.Load(), forward)
	if !seatHasVTs(s.id) {
		rec, ok = stepFront(recs, s.id, forward)
	}
	if !ok {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
			[]any{"No other session on seat " + s.id + " to switch to"})
	}
	return s.m.activateSession(rec)
}

// stepSession picks the session on seat whose VT follows (or precedes)
// the current one, wrapping round. With the current VT unknown or not a
// session's, counting starts from VT 1, as in systemd. ok is false when
// no other session has a VT to go to.
func stepSession(recs []SessionRecord, seat string, current uint32, forward bool) (SessionRecord, bool) {
	var best, wrap SessionRecord
	var haveBest, haveWrap bool
	for _, r := range recs {
		if r.SeatID != seat || r.VTNr == 0 || r.VTNr == current {
			continue
		}
		after := r.VTNr > current
		if !forward {
			after = r.VTNr < current
		}
		closer := func(a, b uint32) bool { return (a < b) == forward }
		if after {
			if !haveBest || closer(r.VTNr, best.VTNr) {
				best, haveBest = r, true
			}
		} else if !haveWrap || closer(r.VTNr, wrap.VTNr) {
			wrap, haveWrap = r, true
		}
	}
	if haveBest {
		return best, true
	}
	return wrap, haveWrap
}

// _ pins the fmt+strconv imports needed by other files in the package
// (helpers reach them transitively); explicit to keep this file
// compilable in isolation when session.go/main.go get restructured.
var (
	_ = fmt.Sprintf
	_ = strconv.Itoa
)

// errText is a D-Bus error's name for a debug line, or "ok".
func errText(err *dbus.Error) string {
	if err == nil {
		return "ok"
	}
	return err.Name
}
