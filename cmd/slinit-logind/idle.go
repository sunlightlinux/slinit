package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// Idle tracking: the IdleHint properties, and IdleAction.
//
// A graphical session reports its own idleness: gnome-shell, KDE's
// kscreenlocker and xss-lock call Session.SetIdleHint when the user stops
// and starts touching the machine. That call was accepted and dropped, so
// every IdleHint read false and IdleAction could not exist. A text
// session cannot report anything, so its idleness is read the way
// systemd-logind reads it (session_get_idle_hint): from when its terminal
// was last used, its atime, with a five-minute threshold.
//
// The aggregates are systemd's (manager_get_idle_hint and friends): a
// user, a seat or the whole machine is idle when every one of its
// sessions that can be idle is (background sessions are left out), and has been since the latest of them went idle. The
// machine is also idle with no session at all — which is what lets a
// headless box suspend — and never while a block lock on "idle" is held.

// ttyIdleThreshold is systemd's IDLE_THRESHOLD_USEC.
const ttyIdleThreshold = 5 * time.Minute

// idleState is one graphical session's hint and when it last changed.
type idleState struct {
	idle  bool
	since time.Time // carries the monotonic reading too
}

// idleProps is what the Manager last announced, so it re-announces only
// a change.
type idleProps struct {
	idle bool
	real uint64
}

// idleNow is the clock, a variable for the tests.
var idleNow = time.Now

// graphicalSession reports whether a session reports its own idleness.
// systemd's SESSION_TYPE_IS_GRAPHICAL.
func graphicalSession(rec SessionRecord) bool {
	switch rec.Type {
	case "x11", "wayland", "mir":
		return true
	}
	return false
}

// SetIdleHint stores the hint for the session.
//
// Only a graphical session may set it, as in systemd (-ENOTTY there): a
// text session's idleness is its terminal's, and a hint set over it would
// either hide a busy shell or keep an abandoned one awake.
func (s *sessionObject) SetIdleHint(sender dbus.Sender, idle bool) *dbus.Error {
	if err := s.m.authorizeSessionOwner(sender, s.id, "SetIdleHint"); err != nil {
		return err
	}
	var rec SessionRecord
	if !readJSON(sessionFile(s.id), &rec) {
		return dbus.NewError("org.freedesktop.login1.NoSuchSession", []any{s.id})
	}
	if !graphicalSession(rec) {
		return dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
			[]any{"Idle hint control is not supported on non-graphical sessions."})
	}
	s.m.setIdleHint(s.id, idle)
	return nil
}

// setIdleHint records a change and publishes it on the session and on
// the aggregates that may have moved with it. A repeat of the current
// value changes nothing, IdleSinceHint included: it is when the state
// changed, not when it was last reported.
func (m *manager) setIdleHint(id string, idle bool) {
	now := idleNow()
	m.mu.Lock()
	if st, ok := m.idle[id]; ok && st.idle == idle {
		m.mu.Unlock()
		return
	}
	if m.idle == nil {
		m.idle = map[string]idleState{}
	}
	m.idle[id] = idleState{idle: idle, since: now}
	m.mu.Unlock()
	m.publishIdle(loadSessionRecords())
}

// forgetIdle drops a released session's hint.
func (m *manager) forgetIdle(id string) {
	m.mu.Lock()
	delete(m.idle, id)
	m.mu.Unlock()
}

// sessionIdle is one session's idleness: the stored hint for a graphical
// session (not idle until it says so), its terminal's atime for a text
// one. A session with neither is never idle; claiming otherwise would
// let IdleAction suspend under someone it knows nothing about.
func (m *manager) sessionIdle(rec SessionRecord, now time.Time) (bool, time.Time) {
	if graphicalSession(rec) {
		m.mu.RLock()
		st, ok := m.idle[rec.ID]
		m.mu.RUnlock()
		if !ok {
			return false, time.Time{}
		}
		return st.idle, st.since
	}
	return ttyIdle(rec.TTY, now)
}

// classCanIdle is systemd's SESSION_CLASS_CAN_IDLE: a session someone
// sits in front of. A background or manager session has nobody to be
// idle, and counting it would keep the machine from ever idling while a
// cron job's session is open.
func classCanIdle(class string) bool {
	switch class {
	case "", "user", "user-early", "user-light", "user-early-light", "greeter":
		return true
	}
	return false
}

// classCanLock is SESSION_CLASS_CAN_LOCK: the sessions with a lock
// screen of their own.
func classCanLock(class string) bool {
	switch class {
	case "", "user", "user-early", "user-light", "user-early-light":
		return true
	}
	return false
}

// ttyIdle reads a terminal's idleness from its atime, which the kernel
// moves on every read, i.e. every keystroke. The "since" of an idle
// terminal is when the threshold passed, as in systemd.
func ttyIdle(tty string, now time.Time) (bool, time.Time) {
	if tty == "" {
		return false, time.Time{}
	}
	path := tty
	if !filepath.IsAbs(path) {
		path = filepath.Join("/dev", tty)
	}
	var st unix.Stat_t
	if unix.Stat(path, &st) != nil {
		return false, time.Time{}
	}
	idleAt := time.Unix(st.Atim.Unix()).Add(ttyIdleThreshold)
	if now.Before(idleAt) {
		return false, idleAt.Add(-ttyIdleThreshold)
	}
	return true, idleAt
}

// aggregateIdle is idle when every session in recs is, since the latest
// of them went idle. No session at all is idle since the zero time.
func (m *manager) aggregateIdle(recs []SessionRecord, now time.Time) (bool, time.Time) {
	idle, since := true, time.Time{}
	for _, r := range recs {
		if !classCanIdle(r.Class) {
			continue
		}
		ih, ts := m.sessionIdle(r, now)
		if !ih {
			return false, ts
		}
		if ts.After(since) {
			since = ts
		}
	}
	return idle, since
}

// managerIdle is the machine's idleness: every session's, unless a block
// lock on "idle" is held.
func (m *manager) managerIdle(now time.Time) (bool, time.Time) {
	if m.inhibitors != nil && m.inhibitors.blockedBy("idle") != nil {
		return false, time.Time{}
	}
	return m.aggregateIdle(loadSessionRecords(), now)
}

// idleUSec turns a "since" into the IdleSinceHint and
// IdleSinceHintMonotonic values: realtime and CLOCK_MONOTONIC
// microseconds, 0 for "never".
func idleUSec(since, now time.Time) (uint64, uint64) {
	if since.IsZero() {
		return 0, 0
	}
	real := since.UnixMicro()
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts) != nil {
		return uint64(max(real, 0)), 0
	}
	mono := ts.Nano()/1000 - now.Sub(since).Microseconds()
	return uint64(max(real, 0)), uint64(max(mono, 0))
}

// publishIdle brings the idle properties of every session, user and seat
// up to date and tells the Manager's watchers. Only what moved emits
// PropertiesChanged.
func (m *manager) publishIdle(recs []SessionRecord) {
	now := idleNow()
	byUser := map[uint32][]SessionRecord{}
	bySeat := map[string][]SessionRecord{}
	for _, r := range recs {
		idle, since := m.sessionIdle(r, now)
		real, mono := idleUSec(since, now)
		m.setSessionPropIfChanged(r.ID, "IdleHint", idle)
		m.setSessionPropIfChanged(r.ID, "IdleSinceHint", real)
		m.setSessionPropIfChanged(r.ID, "IdleSinceHintMonotonic", mono)
		byUser[r.UserID] = append(byUser[r.UserID], r)
		if r.SeatID != "" {
			bySeat[r.SeatID] = append(bySeat[r.SeatID], r)
		}
	}

	m.mu.RLock()
	type target struct {
		set  func(name string, v any)
		recs []SessionRecord
	}
	var targets []target
	for uid, p := range m.userProps {
		p := p
		targets = append(targets, target{func(n string, v any) { setPropIfChanged(p, userIface, n, v) }, byUser[uid]})
	}
	for id, p := range m.seatProps {
		p := p
		targets = append(targets, target{func(n string, v any) { setPropIfChanged(p, seatIface, n, v) }, bySeat[id]})
	}
	m.mu.RUnlock()
	for _, t := range targets {
		idle, since := m.aggregateIdle(t.recs, now)
		real, mono := idleUSec(since, now)
		t.set("IdleHint", idle)
		t.set("IdleSinceHint", real)
		t.set("IdleSinceHintMonotonic", mono)
	}

	idle, since := m.managerIdle(now)
	real, mono := idleUSec(since, now)
	m.mu.Lock()
	moved := m.lastIdle != (idleProps{idle, real})
	m.lastIdle = idleProps{idle, real}
	m.mu.Unlock()
	if moved && m.conn != nil {
		_ = m.conn.Emit(dbus.ObjectPath(objPath),
			"org.freedesktop.DBus.Properties.PropertiesChanged",
			iface,
			map[string]dbus.Variant{
				"IdleHint":               dbus.MakeVariant(idle),
				"IdleSinceHint":          dbus.MakeVariant(real),
				"IdleSinceHintMonotonic": dbus.MakeVariant(mono),
			},
			[]string{})
	}
}

// idleActionPoll is how often the IdleAction loop looks, at most. It
// also bounds how stale a text session's IdleHint property gets.
var idleActionPoll = 30 * time.Second

// runIdleAction is the IdleAction and StopIdleSessionSec= loop, started
// only when one of them is configured: with neither, nothing polls.
//
// The timing is systemd's (manager_dispatch_idle_action): the action runs
// once the machine has been idle for IdleActionSec, counted from the
// later of when it went idle and when the action last ran, so a laptop
// that wakes up still idle gets another full IdleActionSec before it is
// put back to sleep. Counting starts when the daemon does, which is what
// "idle since" means for a machine with no session at all.
func (m *manager) runIdleAction(stop <-chan struct{}) {
	cfg := m.buttonCfg()
	poll := idleActionPoll
	if cfg.IdleAction != actionIgnore {
		poll = min(poll, max(cfg.IdleActionSec/2, time.Second))
	}
	if cfg.StopIdleSession > 0 {
		poll = min(poll, max(cfg.StopIdleSession/2, time.Second))
	}
	notBefore := idleNow()
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		recs := loadSessionRecords()
		m.publishIdle(recs)
		if cfg.StopIdleSession > 0 {
			for _, id := range m.idleSessionsToStop(recs, idleNow(), cfg.StopIdleSession) {
				fmt.Fprintf(os.Stderr, "slinit-logind: session %s idle for %s, stopping it (StopIdleSessionSec)\n",
					id, cfg.StopIdleSession)
				_ = m.terminateSession(id)
			}
		}
		if cfg.IdleAction != actionIgnore && m.idleActionDue(idleNow(), notBefore, cfg.IdleActionSec) {
			m.performIdleAction(cfg.IdleAction)
			notBefore = idleNow()
		}
	}
}

// idleSessionsToStop picks the sessions StopIdleSessionSec= ends: user
// sessions (systemd's SESSION_CLASS_CAN_STOP_ON_IDLE — not a greeter or
// a lock screen, which are idle by nature) idle for at least after.
func (m *manager) idleSessionsToStop(recs []SessionRecord, now time.Time, after time.Duration) []string {
	var out []string
	for _, r := range recs {
		switch r.Class { // SESSION_CLASS_CAN_STOP_ON_IDLE
		case "", "user", "user-early", "user-light", "user-early-light":
		default:
			continue
		}
		if idle, since := m.sessionIdle(r, now); idle && !since.IsZero() && now.Sub(since) >= after {
			out = append(out, r.ID)
		}
	}
	return out
}

// idleActionDue is the decision runIdleAction makes on each tick.
func (m *manager) idleActionDue(now, notBefore time.Time, after time.Duration) bool {
	idle, since := m.managerIdle(now)
	if !idle {
		return false
	}
	if since.Before(notBefore) {
		since = notBefore
	}
	return now.Sub(since) >= after
}

// performIdleAction runs the configured action through the same doors
// the keys use, after checking nothing blocks it.
func (m *manager) performIdleAction(action buttonAction) {
	class := "sleep"
	switch action {
	case actionPoweroff, actionReboot, actionHalt:
		class = "shutdown"
	case actionLock, actionSecureAttentionKey:
		class = "" // neither sleeps nor shuts down
	}
	if class != "" && m.inhibitors != nil {
		if in := m.inhibitors.blockedBy(class); in != nil {
			fmt.Fprintf(os.Stderr, "slinit-logind: idle action %s skipped — %s inhibited by %q: %s\n",
				action, class, in.Who, in.Why)
			return
		}
	}
	fmt.Fprintf(os.Stderr, "slinit-logind: system idle for %s, running idle action %s\n",
		m.buttonCfg().IdleActionSec, action)
	if err := m.doAction(action); err != nil {
		fmt.Fprintf(os.Stderr, "slinit-logind: idle action %s failed: %v\n", action, err)
	}
}

// SessionEx is one entry of ListSessionsEx, systemd 256's richer
// ListSessions: (sussussbto).
type SessionEx struct {
	ID        string
	UID       uint32
	UserName  string
	SeatID    string
	LeaderPID uint32
	Class     string
	TTY       string
	Idle      bool
	IdleSince uint64 // CLOCK_MONOTONIC microseconds, as systemd sends it
	Path      dbus.ObjectPath
}

// ListSessionsEx is what systemd 256's loginctl asks first, falling back
// to ListSessions; it carries the idleness tracked here.
func (m *manager) ListSessionsEx() ([]SessionEx, *dbus.Error) {
	now := idleNow()
	out := []SessionEx{}
	for _, r := range loadSessionRecords() {
		idle, since := m.sessionIdle(r, now)
		_, mono := idleUSec(since, now)
		class := r.Class
		if class == "" {
			class = "user"
		}
		out = append(out, SessionEx{
			ID: r.ID, UID: r.UserID, UserName: r.UserName, SeatID: r.SeatID,
			LeaderPID: r.LeaderPID, Class: class, TTY: r.TTY,
			Idle: idle, IdleSince: mono, Path: sessionPath(r.ID),
		})
	}
	return out, nil
}
