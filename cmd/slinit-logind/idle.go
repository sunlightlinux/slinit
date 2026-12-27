package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/util"
)

// Idle tracking: the IdleHint properties, and IdleAction.
//
// A graphical session reports its own idleness: gnome-shell, KDE's
// kscreenlocker and xss-lock call Session.SetIdleHint when the user stops
// and starts touching the machine. That call was accepted and dropped, so
// every IdleHint read false and IdleAction could not exist. A text
// session cannot report anything, so its idleness is read the way
// systemd-logind reads it (session_get_idle_hint): from when its terminal
// was last used, its atime, on every read of the property.
//
// The aggregates are systemd's (manager_get_idle_hint and friends): a
// user, a seat or the whole machine is idle when every one of its
// sessions that can be idle is (background sessions are left out), and has been since the latest of them went idle. The
// machine is also idle with no session at all — which is what lets a
// headless box suspend — and never while a block lock on "idle" is held.

// ttyDevDir is where a session's terminal must be, and ttyLstat and
// ttyStat read it: variables for the tests.
var (
	ttyDevDir = "/dev"
	ttyLstat  = unix.Lstat
	ttyStat   = unix.Stat
	procDir   = "/proc"
)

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
// Only a graphical session of a class that can idle may set it, as in
// systemd (-ENOTTY there): a text session's idleness is its terminal's,
// and a hint set over it would either hide a busy shell or keep an
// abandoned one awake; a background session has nobody to be idle.
func (s *sessionObject) SetIdleHint(sender dbus.Sender, idle bool) *dbus.Error {
	if err := s.m.authorizeSessionOwner(sender, s.id, "SetIdleHint"); err != nil {
		return err
	}
	var rec SessionRecord
	if !readJSON(sessionFile(s.id), &rec) {
		return errNoSuchSession(s.id)
	}
	if !graphicalSession(rec) || !classCanIdle(rec.Class) {
		return dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
			[]any{"Idle hint control is not supported on non-graphical and non-user sessions."})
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

// sessionIdle is one session's idleness, systemd's
// session_get_idle_hint: nothing for a class nobody sits in front of; the
// stored hint for a graphical session (not idle until it says so); for a
// tty session, its terminal's atime — the one it was opened on, else its
// leader's controlling terminal — and idle once the shorter of
// IdleActionSec and StopIdleSessionSec has passed since (never, with
// neither). "Since" is then the atime itself, idle or not. Any other
// session is never idle; claiming otherwise would let IdleAction suspend
// under someone it knows nothing about.
func (m *manager) sessionIdle(rec SessionRecord, now time.Time) (bool, time.Time) {
	if !classCanIdle(rec.Class) {
		return false, time.Time{}
	}
	if graphicalSession(rec) {
		m.mu.RLock()
		st, ok := m.idle[rec.ID]
		m.mu.RUnlock()
		if !ok {
			return false, time.Time{}
		}
		return st.idle, st.since
	}
	if !ttySession(rec) {
		return false, time.Time{}
	}
	// The session's terminal, else (none named, or it cannot be read)
	// the leader's controlling one, as systemd's session_get_idle_hint.
	atime, ok := ttyAtime(rec.TTY)
	if !ok {
		atime, ok = leaderTTYAtime(rec)
	}
	if !ok {
		return false, time.Time{}
	}
	cfg := m.buttonCfg()
	after := cfg.IdleActionSec
	if cfg.StopIdleSession > 0 && (after == 0 || cfg.StopIdleSession < after) {
		after = cfg.StopIdleSession
	}
	if after == 0 {
		return false, atime
	}
	return !now.Before(atime.Add(after)), atime
}

// ttySession reports whether a session's type is tty, as systemd sets it
// at creation for a session with no type, a terminal and no display.
func ttySession(rec SessionRecord) bool {
	return rec.Type == "tty" || (rec.Type == "" && rec.TTY != "" && rec.Display == "")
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

// ttyAtime is when a session's terminal was last used: its atime, which
// the kernel moves on every read, i.e. every keystroke (get_tty_atime).
// A name is under /dev, and a path must stay there; the node itself is
// read, not what a link there points to. One lstat.
func ttyAtime(tty string) (time.Time, bool) {
	if tty == "" {
		return time.Time{}, false
	}
	path := filepath.Clean(tty)
	if !filepath.IsAbs(path) {
		path = filepath.Join(ttyDevDir, path)
	}
	if !strings.HasPrefix(path, ttyDevDir+"/") {
		return time.Time{}, false
	}
	var st unix.Stat_t
	if ttyLstat(path, &st) != nil {
		return time.Time{}, false
	}
	return time.Unix(st.Atim.Unix()), true
}

// leaderTTYAtime is the atime of the session leader's controlling
// terminal, for a tty session opened without naming one (an ssh login)
// or whose terminal cannot be read,
// as systemd's get_process_ctty_atime. The terminal is found from
// /proc/PID/stat's tty_nr and looked up as /dev/char/MAJOR:MINOR, or as
// /dev/pts/MINOR for a pseudo-terminal, which has no /dev/char link; the
// node must be that very device. A leader that is gone has no terminal:
// its number may be another process's by now.
func leaderTTYAtime(rec SessionRecord) (time.Time, bool) {
	if rec.LeaderPID == 0 || (rec.LeaderPIDFDID != 0 && rec.leaderPIDFDID() == 0) {
		return time.Time{}, false
	}
	b, err := os.ReadFile(filepath.Join(procDir, strconv.FormatUint(uint64(rec.LeaderPID), 10), "stat"))
	if err != nil {
		return time.Time{}, false
	}
	// "pid (comm) state ppid pgrp session tty_nr ...": comm may hold
	// anything, so the fields are counted after its last ')'.
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return time.Time{}, false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 5 {
		return time.Time{}, false
	}
	nr, err := strconv.ParseUint(f[4], 10, 32)
	if err != nil || nr == 0 {
		return time.Time{}, false
	}
	major, minor := uint32((nr>>8)&0xfff), uint32((nr&0xff)|((nr>>12)&0xfff00))
	dev := unix.Mkdev(major, minor)
	var st unix.Stat_t
	if ttyStat(fmt.Sprintf("%s/char/%d:%d", ttyDevDir, major, minor), &st) != nil ||
		st.Mode&unix.S_IFMT != unix.S_IFCHR || st.Rdev != dev {
		if ttyLstat(fmt.Sprintf("%s/pts/%d", ttyDevDir, minor), &st) != nil ||
			st.Mode&unix.S_IFMT != unix.S_IFCHR || st.Rdev != dev {
			return time.Time{}, false
		}
	}
	// Asked again: what was read by the number was the leader's only then.
	if rec.LeaderPIDFDID != 0 && rec.leaderPIDFDID() == 0 {
		return time.Time{}, false
	}
	return time.Unix(st.Atim.Unix()), true
}

// aggregateIdle is systemd's user_get_idle_hint and seat_get_idle_hint:
// idle when every session in recs that can be idle is, since the latest
// of them went idle; otherwise not, since the earliest "since" of those
// that are not. No session at all is idle since the zero time.
func (m *manager) aggregateIdle(recs []SessionRecord, now time.Time) (bool, time.Time) {
	return aggregateIdleFrom(true, time.Time{}, recs, m.idleAt(now))
}

// idleAt is sessionIdle at one time.
func (m *manager) idleAt(now time.Time) func(SessionRecord) (bool, time.Time) {
	return func(r SessionRecord) (bool, time.Time) { return m.sessionIdle(r, now) }
}

func aggregateIdleFrom(idle bool, since time.Time, recs []SessionRecord, of func(SessionRecord) (bool, time.Time)) (bool, time.Time) {
	for _, r := range recs {
		if !classCanIdle(r.Class) {
			continue
		}
		ih, ts := of(r)
		switch {
		case !ih && !idle:
			if ts.Before(since) {
				since = ts
			}
		case !ih:
			idle, since = false, ts
		case idle && ts.After(since):
			since = ts
		}
	}
	return idle, since
}

// managerIdle is the machine's idleness, manager_get_idle_hint: every
// session's, counted from when the daemon started, and never while a
// block lock on "idle" is held.
func (m *manager) managerIdle(now time.Time) (bool, time.Time) {
	return m.managerIdleOf(loadSessionRecords(), m.idleAt(now))
}

func (m *manager) managerIdleOf(recs []SessionRecord, of func(SessionRecord) (bool, time.Time)) (bool, time.Time) {
	blocked := m.inhibitors != nil && m.inhibitors.blockedBy("idle") != nil
	return aggregateIdleFrom(!blocked, m.idleBase, recs, of)
}

// sessionIdleNow is sessionIdle for a session by id, from its record: its
// type, class and terminal may have changed since it was registered. A
// session with no record is not idle.
func (m *manager) sessionIdleNow(id string, now time.Time) (bool, time.Time) {
	var rec SessionRecord
	if !validSessionID(id) || !readJSON(sessionFile(id), &rec) {
		return false, time.Time{}
	}
	return m.sessionIdle(rec, now)
}

// sessionsWhere is the session records keep picks.
func sessionsWhere(keep func(SessionRecord) bool) []SessionRecord {
	var out []SessionRecord
	for _, r := range loadSessionRecords() {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

// idlePropValues are IdleHint, IdleSinceHint and IdleSinceHintMonotonic
// for a session, user or seat, computed now: a text session's idleness moves
// with nothing to signal it, so a stored value would go stale.
func idlePropValues(idle bool, since time.Time) map[string]any {
	real, mono := idleUSec(since)
	return map[string]any{"IdleHint": idle, "IdleSinceHint": real, "IdleSinceHintMonotonic": mono}
}

// idleUSec turns a "since" into the IdleSinceHint and
// IdleSinceHintMonotonic values: realtime and CLOCK_MONOTONIC
// microseconds, 0 for "never".
func idleUSec(since time.Time) (uint64, uint64) {
	if since.IsZero() {
		return 0, 0
	}
	real := since.UnixMicro()
	return uint64(max(real, 0)), uint64(max(real+monoOffset(), 0))
}

// bothClocks reads the realtime clock and CLOCK_MONOTONIC, in
// microseconds, a variable for the tests. They are read one after the
// other: the pair is taken again when something came between, a few times.
var bothClocks = func() (real, mono int64) {
	for range 5 {
		before := int64(monotonicUSec())
		real = time.Now().UnixMicro()
		mono = int64(monotonicUSec())
		if mono-before < 200 {
			break
		}
	}
	return real, mono
}

// monoOffsetKept is the distance between the two clocks monoOffset last
// answered, in microseconds; monoOffsetSet that there is one.
var (
	monoOffsetMu   sync.Mutex
	monoOffsetKept int64
	monoOffsetSet  bool
)

// monoOffset is CLOCK_MONOTONIC minus the realtime clock. Read anew it
// comes out some microseconds different each time; the last answer is
// given again until it is off by more than a millisecond (the clock was
// set, or slewed that far). Without that the same "since" had another
// monotonic value at every look, and each look announced it with
// PropertiesChanged. It is read here, not worked out from the time a look
// began: that one is old by the time the last object is looked at.
func monoOffset() int64 {
	real, mono := bothClocks()
	off := mono - real
	monoOffsetMu.Lock()
	defer monoOffsetMu.Unlock()
	if d := off - monoOffsetKept; !monoOffsetSet || d > 1000 || d < -1000 {
		monoOffsetKept, monoOffsetSet = off, true
	}
	return monoOffsetKept
}

// publishIdle brings the idle properties of every session, user and seat
// up to date and tells the Manager's watchers. Only what moved emits
// PropertiesChanged.
func (m *manager) publishIdle(recs []SessionRecord) {
	now := idleNow()
	byUser := map[uint32][]SessionRecord{}
	bySeat := map[string][]SessionRecord{}
	// Asked once: a text session's idleness is read off its terminal, and
	// each counts three more times, for its user, seat and the machine.
	type idleness struct {
		idle  bool
		since time.Time
	}
	known := make(map[string]idleness, len(recs))
	of := func(r SessionRecord) (bool, time.Time) { i := known[r.ID]; return i.idle, i.since }
	for _, r := range recs {
		idle, since := m.sessionIdle(r, now)
		known[r.ID] = idleness{idle, since}
		real, mono := idleUSec(since)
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
		idle, since := aggregateIdleFrom(true, time.Time{}, t.recs, of)
		real, mono := idleUSec(since)
		t.set("IdleHint", idle)
		t.set("IdleSinceHint", real)
		t.set("IdleSinceHintMonotonic", mono)
	}

	idle, since := m.managerIdleOf(recs, of)
	real, mono := idleUSec(since)
	m.mu.Lock()
	moved := m.lastIdle != (idleProps{idle, real})
	m.lastIdle = idleProps{idle, real}
	m.mu.Unlock()
	if moved && m.conn != nil {
		_ = m.emit(dbus.ObjectPath(objPath),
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
	if cfg.idleActionOn() {
		poll = min(poll, max(cfg.IdleActionSec/2, time.Second))
	}
	if cfg.StopIdleSession > 0 {
		poll = min(poll, max(cfg.StopIdleSession/2, time.Second))
	}
	trigger := idleTrigger{notBefore: idleNow()}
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
		if cfg.idleActionOn() && trigger.due(m, idleNow(), cfg.IdleAction, cfg.IdleActionSec) {
			m.performIdleAction(cfg.IdleAction)
			trigger.notBefore = idleNow() // a sleep took its time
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

// idleActionOn reports whether IdleAction= has anything to do:
// IdleActionSec=0 turns it off, as in systemd.
func (c buttonConfig) idleActionOn() bool {
	return c.IdleAction != actionIgnore && c.IdleActionSec > 0
}

// idleTrigger decides when IdleAction= runs, with systemd's state
// (manager_dispatch_idle_action): notBefore is when it last did, or when
// the daemon started, and wasIdle that it has run for the idle period the
// machine is in.
type idleTrigger struct {
	notBefore time.Time
	wasIdle   bool
}

// due is the decision runIdleAction makes on each tick. lock is run on
// going idle alone, not again while the machine stays idle.
func (t *idleTrigger) due(m *manager, now time.Time, action buttonAction, after time.Duration) bool {
	if after <= 0 {
		return false
	}
	idle, since := m.managerIdle(now)
	if !idle {
		t.wasIdle = false
		return false
	}
	if !m.idleActionDue(now, t.notBefore, after) {
		return false
	}
	// Activity since the last time, though no look saw it, starts a new
	// idle period too.
	edge := !t.wasIdle || !since.Before(t.notBefore)
	t.wasIdle, t.notBefore = true, now
	return edge || action != actionLock
}

// idleActionDue reports whether the machine has been idle for after,
// counted from notBefore at the earliest.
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
	class := actionInhibitClass(action)
	if class != "" && m.inhibitors != nil {
		if in := m.inhibitors.blockedBy(class); in != nil {
			fmt.Fprintf(os.Stderr, "slinit-logind: idle action %s skipped — %s inhibited by %q: %s\n",
				action, class, in.Who, util.EscapeLine(in.Why))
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
		_, mono := idleUSec(since)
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
