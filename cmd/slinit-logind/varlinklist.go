// io.systemd.Login over Varlink: ListSessions, ListUsers, ListSeats and
// ListInhibitors, as systemd-logind serves them (logind-varlink.c), from
// the records and registry the D-Bus List calls read (main.go).
//
// As in systemd, anyone may call them and nothing is filtered for a
// peer that is not root: the same facts are on the bus for everyone and
// in /run/systemd/sessions, which is world-readable. With an Id, UID or
// PID filter a call answers with the one match or NoSuchSession,
// NoSuchUser or NoSuchSeat, "more" or not; without one it streams the
// whole list and needs "more" (ExpectedMore otherwise). ListInhibitors
// has no filter and always needs "more".
//
// The replies are built from one read of the records, without
// sessionMu (records are replaced by rename, so a reader sees a whole
// one) and with the manager's lock taken only for a moment per session,
// for its idle and lock hints; they are written once built
// (varlinkStreamMethod).
//
// Where this differs from systemd-logind:
//
//   - A session's State is "active" or "online", never "closing": a
//     session is gone once released.
//   - ListUsers by PID finds the user through the process's session;
//     systemd reads the owner of its cgroup, so a process of the user's
//     outside every session (its service manager) is found there and
//     not here.
//   - "auto" falls back to the display session of the peer's uid from
//     SO_PEERCRED; systemd takes the uid from the peer's cgroup.
package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// vlTimestamp is a Timestamp: a dual timestamp in microseconds.
type vlTimestamp struct {
	Realtime  uint64 `json:"realtime"`
	Monotonic uint64 `json:"monotonic"`
}

// vlProcess is a ProcessId in a reply.
type vlProcess struct {
	PID     uint32 `json:"pid"`
	PidfdID uint64 `json:"pidfdId,omitempty"`
	BootID  string `json:"bootId,omitempty"`
}

type vlSessionContext struct {
	UID               uint32     `json:"UID"`
	PID               *vlProcess `json:"PID,omitempty"`
	Type              string     `json:"Type"`
	Class             string     `json:"Class"`
	Service           string     `json:"Service,omitempty"`
	Desktop           string     `json:"Desktop,omitempty"`
	Seat              string     `json:"Seat,omitempty"`
	VTNr              uint32     `json:"VTNr,omitempty"`
	TTY               string     `json:"TTY,omitempty"`
	Display           string     `json:"Display,omitempty"`
	Remote            bool       `json:"Remote"`
	RemoteHost        string     `json:"RemoteHost,omitempty"`
	RemoteUser        string     `json:"RemoteUser,omitempty"`
	ExtraDeviceAccess []string   `json:"ExtraDeviceAccess,omitempty"`
}

type vlSessionRuntime struct {
	ID            string       `json:"Id"`
	Scope         string       `json:"Scope,omitempty"`
	Audit         *uint32      `json:"Audit,omitempty"`
	Timestamp     *vlTimestamp `json:"Timestamp,omitempty"`
	State         string       `json:"State"`
	Active        bool         `json:"Active"`
	IdleHint      bool         `json:"IdleHint"`
	IdleSinceHint *vlTimestamp `json:"IdleSinceHint,omitempty"`
	LockedHint    bool         `json:"LockedHint"`
	CanIdle       bool         `json:"CanIdle"`
	CanLock       bool         `json:"CanLock"`
}

type vlSession struct {
	Context vlSessionContext `json:"context"`
	Runtime vlSessionRuntime `json:"runtime"`
}

type vlUserContext struct {
	UID         uint32 `json:"UID"`
	GID         uint32 `json:"GID"`
	Name        string `json:"Name"`
	Linger      bool   `json:"Linger"`
	Service     string `json:"Service,omitempty"`
	Slice       string `json:"Slice,omitempty"`
	RuntimePath string `json:"RuntimePath,omitempty"`
}

type vlUserRuntime struct {
	Display       string       `json:"Display,omitempty"`
	State         string       `json:"State"`
	Sessions      []string     `json:"Sessions,omitempty"`
	Timestamp     *vlTimestamp `json:"Timestamp,omitempty"`
	IdleHint      bool         `json:"IdleHint"`
	IdleSinceHint *vlTimestamp `json:"IdleSinceHint,omitempty"`
}

type vlUser struct {
	Context vlUserContext `json:"context"`
	Runtime vlUserRuntime `json:"runtime"`
}

type vlSeatRuntime struct {
	ActiveSession string       `json:"ActiveSession,omitempty"`
	Sessions      []string     `json:"Sessions,omitempty"`
	CanTTY        bool         `json:"CanTTY"`
	CanGraphical  bool         `json:"CanGraphical"`
	IdleHint      bool         `json:"IdleHint"`
	IdleSinceHint *vlTimestamp `json:"IdleSinceHint,omitempty"`
}

type vlSeat struct {
	Context struct {
		ID string `json:"Id"`
	} `json:"context"`
	Runtime vlSeatRuntime `json:"runtime"`
}

type vlInhibitorContext struct {
	ID   string   `json:"Id"`
	What []string `json:"What"`
	Who  string   `json:"Who,omitempty"`
	Why  string   `json:"Why,omitempty"`
	Mode string   `json:"Mode"`
	UID  uint32   `json:"UID"`
}

type vlInhibitorRuntime struct {
	PID   *vlProcess   `json:"PID,omitempty"`
	Since *vlTimestamp `json:"Since,omitempty"`
}

type vlInhibitor struct {
	Context vlInhibitorContext `json:"context"`
	Runtime vlInhibitorRuntime `json:"runtime"`
}

// vlListCtx is what one List call reads once and every reply shares.
type vlListCtx struct {
	m      *manager
	now    time.Time
	bootID string // this boot's, once a pidfd id needs it
	booted bool
}

// vlStamp is a Timestamp for t, nil for the zero time.
func vlStamp(t time.Time) *vlTimestamp {
	if t.IsZero() {
		return nil
	}
	real, mono := idleUSec(t)
	if real == 0 && mono == 0 {
		return nil
	}
	return &vlTimestamp{Realtime: real, Monotonic: mono}
}

// createdStamp is a record's created_at as a Timestamp, as the D-Bus
// Timestamp and TimestampMonotonic properties give it.
func createdStamp(createdAt string, mono uint64) *vlTimestamp {
	real := createdAtUS(createdAt)
	if real == 0 {
		return nil
	}
	return &vlTimestamp{Realtime: real, Monotonic: createdAtMonotonic(createdAt, mono)}
}

// process is a ProcessId for pid, with the pidfd inode and the boot ID
// where pidfs gives one, as json_variant_new_pidref writes it. nil for
// no pid.
//
// recorded is the pidfd inode noted when the session or lock was made
// (0 for none): the inode is given only while the process holding pid is
// still that one, so a reused pid is never named by another process's
// inode, which a client pinning by it would trust.
func (x *vlListCtx) process(pid uint32, recorded uint64) *vlProcess {
	if pid == 0 {
		return nil
	}
	p := &vlProcess{PID: pid}
	p.PidfdID = pidfdID(pid)
	if recorded != 0 && p.PidfdID != recorded {
		p.PidfdID = 0
	}
	if p.PidfdID != 0 {
		if !x.booted {
			x.bootID, _ = localBootID()
			x.booted = true
		}
		if x.bootID == "" {
			p.PidfdID = 0
		} else {
			p.BootID = x.bootID
		}
	}
	return p
}

// idleStamp is IdleSinceHint: present only when idle.
func (x *vlListCtx) idleStamp(idle bool, since time.Time) *vlTimestamp {
	if !idle {
		return nil
	}
	return vlStamp(since)
}

// sessionLocked is the session's LockedHint, which lives only in its
// exported property table (SetLockedHint).
func (m *manager) sessionLocked(id string) bool {
	m.mu.RLock()
	props := m.sessionProps[id]
	m.mu.RUnlock()
	if props == nil {
		return false
	}
	v, err := props.Get(sessionIface, "LockedHint")
	if err != nil {
		return false
	}
	b, _ := v.Value().(bool)
	return b
}

func (x *vlListCtx) session(rec SessionRecord) vlSession {
	typ := rec.Type
	if typ == "" {
		typ = "unspecified"
	}
	class := rec.Class
	if class == "" {
		class = "user"
	}
	idle, since := x.m.sessionIdle(rec, x.now)
	return vlSession{
		Context: vlSessionContext{
			UID:               rec.UserID,
			PID:               x.process(rec.LeaderPID, rec.LeaderPIDFDID),
			Type:              enumForVarlink(typ),
			Class:             enumForVarlink(class),
			Service:           rec.Service,
			Desktop:           rec.Desktop,
			Seat:              rec.SeatID,
			VTNr:              rec.VTNr,
			TTY:               rec.TTY,
			Display:           rec.Display,
			Remote:            rec.Remote,
			RemoteHost:        rec.RemoteHost,
			RemoteUser:        rec.RemoteUser,
			ExtraDeviceAccess: rec.ExtraDeviceAccess,
		},
		Runtime: vlSessionRuntime{
			ID:            rec.ID,
			Scope:         rec.Scope,
			Audit:         auditOrNil(rec.Audit),
			Timestamp:     createdStamp(rec.CreatedAt, rec.CreatedMono),
			State:         sessionState(rec),
			Active:        sessionIsActive(rec),
			IdleHint:      idle,
			IdleSinceHint: x.idleStamp(idle, since),
			LockedHint:    x.m.sessionLocked(rec.ID),
			CanIdle:       classCanIdle(rec.Class),
			CanLock:       classCanLock(rec.Class),
		},
	}
}

func (x *vlListCtx) user(u UserRecord, recs []SessionRecord) vlUser {
	// Without asking libc: a directory server that is gone would hold the
	// caller, who may be anyone, and a varlinkListSlots slot for two seconds
	// a user. Who is logged in was looked up when they came.
	known, ok := knownUser(u.UID)
	if !ok {
		known = dbUser{fmt.Sprintf("uid=%d", u.UID), u.UID}
	}
	name := cmp.Or(u.Name, known.name)
	var mine []SessionRecord
	var ids []string
	for _, r := range recs {
		if r.UserID == u.UID {
			mine = append(mine, r)
			ids = append(ids, r.ID)
		}
	}
	display := ""
	if d, ok := displaySessionIn(mine, u.UID); ok {
		display = d.ID
	}
	idle, since := x.m.aggregateIdle(mine, x.now)
	return vlUser{
		Context: vlUserContext{
			UID:         u.UID,
			GID:         known.gid,
			Name:        name,
			Linger:      userLingers(name),
			Service:     userManagerService(u.UID),
			Slice:       sliceName(u.Slice),
			RuntimePath: u.RuntimePath,
		},
		Runtime: vlUserRuntime{
			Display:       display,
			State:         userState(mine, u.UID, userLingers(name)),
			Sessions:      ids,
			Timestamp:     createdStamp(u.CreatedAt, u.CreatedMono),
			IdleHint:      idle,
			IdleSinceHint: x.idleStamp(idle, since),
		},
	}
}

func (x *vlListCtx) seat(id string, recs []SessionRecord) vlSeat {
	var mine []SessionRecord
	var ids []string
	for _, r := range recs {
		if r.SeatID == id {
			mine = append(mine, r)
			ids = append(ids, r.ID)
		}
	}
	var out vlSeat
	out.Context.ID = id
	if a, ok := activeSessionOnSeat(mine, id); ok {
		out.Runtime.ActiveSession = a.ID
	}
	idle, since := x.m.aggregateIdle(mine, x.now)
	out.Runtime.Sessions = ids
	out.Runtime.CanTTY = seatCanTTY(id)
	out.Runtime.CanGraphical = seatCanGraphical(id)
	out.Runtime.IdleHint = idle
	out.Runtime.IdleSinceHint = x.idleStamp(idle, since)
	return out
}

// inhibitWhatOrder is systemd's InhibitWhat, in its bit order, which is
// the order it lists a lock's What in.
var inhibitWhatOrder = []string{
	"shutdown", "sleep", "idle",
	"handle-power-key", "handle-suspend-key", "handle-hibernate-key",
	"handle-lid-switch", "handle-reboot-key",
}

func (x *vlListCtx) inhibitor(in *inhibitor) vlInhibitor {
	what := []string{}
	for _, w := range inhibitWhatOrder {
		if in.blocks(w) {
			what = append(what, enumForVarlink(w))
		}
	}
	return vlInhibitor{
		Context: vlInhibitorContext{
			ID:   strconv.FormatUint(uint64(in.ID), 10),
			What: what,
			Who:  in.Who,
			Why:  in.Why,
			Mode: enumForVarlink(in.Mode),
			UID:  in.UID,
		},
		Runtime: vlInhibitorRuntime{
			PID:   x.process(in.PID, in.PIDFDID),
			Since: vlStamp(in.Since),
		},
	}
}

func (s *varlinkServer) listCtx() *vlListCtx {
	return &vlListCtx{m: s.m, now: idleNow()}
}

// vlStringParam reads a nullable string parameter: "" for null.
func vlStringParam(name string, v json.RawMessage) (string, *varlinkError) {
	if isJSONNull(v) {
		return "", nil
	}
	var str string
	if err := json.Unmarshal(v, &str); err != nil || strings.IndexByte(str, 0) >= 0 {
		return "", vlInvalidParameter(name)
	}
	return str, nil
}

// vlPIDParam reads a nullable ProcessId parameter. A pidfdId or bootId
// given with it must match the process (processID.pin); a process that
// does not is no process, and the lookup finds nothing.
//
// A PID given with its pidfdId or bootId is pinned, and pin is the
// pidfd (-1 for none), which the caller closes once its lookup by the
// number is done and checks again with vlStillPinned: the process may
// have died and its number gone to another in between.
func vlPIDParam(v json.RawMessage) (pid uint32, has, gone bool, pin int, verr *varlinkError) {
	p, ok, err := parseProcessID(v)
	if err != nil {
		return 0, false, false, -1, vlInvalidParameter("PID")
	}
	if !ok {
		return 0, false, false, -1, nil
	}
	if p.PidfdID != 0 || p.BootID != "" {
		fd, err := p.pin()
		if err != nil {
			return p.PID, true, true, -1, nil
		}
		return p.PID, true, false, fd, nil
	}
	return p.PID, true, false, -1, nil
}

// vlStillPinned reports whether the pinned process still holds its pid
// (no pin: nothing to check), and closes the pin.
func vlStillPinned(pin int) bool {
	if pin < 0 {
		return true
	}
	defer unix.Close(pin)
	_, err := pidFromPidfd(pin)
	return err == nil
}

// vlSessionOfPID is the session pid belongs to, by its cgroup and then as
// a leader, among recs; "" for none.
func vlSessionOfPID(pid uint32, recs []SessionRecord) string {
	if id := findSessionByCgroup(pid); id != "" {
		return id
	}
	for _, r := range recs {
		if r.LeaderPID == pid && ledBy(r, callerProc{pid: pid}) {
			return r.ID
		}
	}
	return ""
}

// peerSessionAuto resolves "self" and "auto" for the peer: its own
// session, and for "auto" without one, its uid's display session.
func peerSessionAuto(c *varlinkCall, name string, recs []SessionRecord) string {
	if id := c.peer.session(); id != "" {
		return id
	}
	if name == "auto" {
		if d, ok := displaySessionIn(recs, c.peer.uid); ok {
			return d.ID
		}
	}
	return ""
}

func findSession(recs []SessionRecord, id string) (SessionRecord, bool) {
	for _, r := range recs {
		if r.ID == id {
			return r, true
		}
	}
	return SessionRecord{}, false
}

// listSessions is io.systemd.Login.ListSessions.
func (s *varlinkServer) listSessions(c *varlinkCall) ([]any, *varlinkError) {
	var id string
	var pid uint32
	var hasID, hasPID, pidGone bool
	pin := -1
	defer func() { vlStillPinned(pin) }()
	for k, v := range c.Params {
		var verr *varlinkError
		switch k {
		case "Id":
			id, verr = vlStringParam(k, v)
			hasID = !isJSONNull(v)
		case "PID":
			pid, hasPID, pidGone, pin, verr = vlPIDParam(v)
		default:
			verr = vlInvalidParameter(k)
		}
		if verr != nil {
			return nil, verr
		}
	}
	recs := loadSessionRecords()
	x := s.listCtx()
	if hasID || hasPID {
		noSuch := vlError("io.systemd.Login.NoSuchSession")
		byID, byPID := "", ""
		if hasID {
			switch {
			case id == "self" || id == "auto":
				byID = peerSessionAuto(c, id, recs)
			case !validSessionID(id):
				return nil, vlInvalidParameter("Id")
			default:
				byID = id
			}
			if byID == "" {
				return nil, noSuch
			}
		}
		if hasPID {
			if !pidGone {
				byPID = vlSessionOfPID(pid, recs)
				if !vlStillPinned(pin) {
					byPID = ""
				}
				pin = -1
			}
			if byPID == "" {
				return nil, noSuch
			}
		}
		if hasID && hasPID && byID != byPID {
			return nil, noSuch
		}
		want := byID
		if want == "" {
			want = byPID
		}
		rec, ok := findSession(recs, want)
		if !ok {
			return nil, noSuch
		}
		return []any{x.session(rec)}, nil
	}
	if !c.More {
		return nil, vlError(vlErrExpectedMore)
	}
	out := make([]any, 0, len(recs))
	for _, r := range recs {
		out = append(out, x.session(r))
	}
	return out, nil
}

// listUsers is io.systemd.Login.ListUsers.
func (s *varlinkServer) listUsers(c *varlinkCall) ([]any, *varlinkError) {
	var uid, pid uint32
	var hasUID, hasPID, pidGone bool
	pin := -1
	defer func() { vlStillPinned(pin) }()
	for k, v := range c.Params {
		var verr *varlinkError
		switch k {
		case "UID":
			if isJSONNull(v) {
				continue
			}
			n, err := jsonUint(v, math.MaxUint32)
			// sd_json_dispatch_uid_gid refuses the two invalid uids.
			if err != nil || n == math.MaxUint32 || n == 0xFFFF {
				return nil, vlInvalidParameter(k)
			}
			uid, hasUID = uint32(n), true
		case "PID":
			pid, hasPID, pidGone, pin, verr = vlPIDParam(v)
		default:
			verr = vlInvalidParameter(k)
		}
		if verr != nil {
			return nil, verr
		}
	}
	users := loadUserRecords()
	recs := loadSessionRecords()
	x := s.listCtx()
	if hasUID || hasPID {
		noSuch := vlError("io.systemd.Login.NoSuchUser")
		if hasPID {
			// The user of the pid's session; for a process in none (a
			// user's service manager, a nohup'd job), the process's own
			// uid when that user is logged in, as D-Bus GetUserByPID
			// answers. systemd asks the cgroup's owner.
			owner, found := uint32(0), false
			if !pidGone {
				if rec, ok := findSession(recs, vlSessionOfPID(pid, recs)); ok {
					owner, found = rec.UserID, true
				} else if u, ok := procUID(pid); ok && fileExists(userFile(u)) {
					owner, found = u, true
				}
				if !vlStillPinned(pin) {
					found = false
				}
				pin = -1
			}
			if !found || hasUID && owner != uid {
				return nil, noSuch
			}
			uid = owner
		}
		for _, u := range users {
			if u.UID == uid {
				return []any{x.user(u, recs)}, nil
			}
		}
		return nil, noSuch
	}
	if !c.More {
		return nil, vlError(vlErrExpectedMore)
	}
	out := make([]any, 0, len(users))
	for _, u := range users {
		out = append(out, x.user(u, recs))
	}
	return out, nil
}

// listSeats is io.systemd.Login.ListSeats.
func (s *varlinkServer) listSeats(c *varlinkCall) ([]any, *varlinkError) {
	var id string
	var hasID bool
	for k, v := range c.Params {
		if k != "Id" {
			return nil, vlInvalidParameter(k)
		}
		var verr *varlinkError
		if id, verr = vlStringParam(k, v); verr != nil {
			return nil, verr
		}
		hasID = !isJSONNull(v)
	}
	seats := loadSeatIDs()
	recs := loadSessionRecords()
	x := s.listCtx()
	if hasID {
		noSuch := vlError("io.systemd.Login.NoSuchSeat")
		if id == "self" || id == "auto" {
			rec, ok := findSession(recs, peerSessionAuto(c, id, recs))
			if !ok || rec.SeatID == "" {
				return nil, noSuch
			}
			id = rec.SeatID
		} else if !validSeatName(id) {
			return nil, vlInvalidParameter("Id")
		}
		for _, seat := range seats {
			if seat == id {
				return []any{x.seat(seat, recs)}, nil
			}
		}
		return nil, noSuch
	}
	if !c.More {
		return nil, vlError(vlErrExpectedMore)
	}
	out := make([]any, 0, len(seats))
	for _, seat := range seats {
		out = append(out, x.seat(seat, recs))
	}
	return out, nil
}

// listInhibitors is io.systemd.Login.ListInhibitors. "more" is checked
// before the parameters, as sd-varlink checks a method that requires it.
func (s *varlinkServer) listInhibitors(c *varlinkCall) ([]any, *varlinkError) {
	if !c.More {
		return nil, vlError(vlErrExpectedMore)
	}
	if verr := noParams(c); verr != nil {
		return nil, verr
	}
	x := s.listCtx()
	var held []*inhibitor
	if s.m.inhibitors != nil {
		held = s.m.inhibitors.list()
	}
	out := make([]any, 0, len(held))
	for _, in := range held {
		out = append(out, x.inhibitor(in))
	}
	return out, nil
}
