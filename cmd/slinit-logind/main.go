// slinit-logind — native org.freedesktop.login1 D-Bus service for
// Sunlight OS, replacing elogind incrementally.
//
// Phase A (this file): scaffold + read-only Manager interface + power
// method proxies. Session/User/Seat state is read from
// /run/slinit-logind/{sessions,users,seats}/*.json — populated in
// Phase B by pam_slinit.so at login.
//
// Method inventory shipped in this cut (org.freedesktop.login1.Manager):
//
//	ListSessions, ListUsers, ListSeats, ListInhibitors — read-only
//	GetSession, GetUser, GetSeat                       — lookup by id
//	PowerOff, Reboot, Halt, Suspend, Hibernate,
//	  HybridSleep, SuspendThenHibernate               — power ops
//	CanPowerOff, CanReboot, CanHalt, CanSuspend,
//	  CanHibernate, CanHybridSleep,
//	  CanSuspendThenHibernate                          — capability probes
//	Inhibit                                            — block/delay locks,
//	                                                    enforced on sleep
//	                                                    (see inhibit.go)
//
// Sleep goes through the handshake in sleep.go: block locks refuse,
// delay locks are waited out, PrepareForSleep is announced either side,
// and the kernel write happens in PID 1 so the sleep hook brackets it.
// Hibernate, HybridSleep, SuspendThenHibernate and Sleep all take that
// path; none of them writes /sys/power/state here any more.
//
// PowerOff, Reboot and Halt take the shutdown half of the same
// handshake (shutdown.go): PrepareForShutdown, then delay locks on
// "shutdown", then PID 1.
//
// Not yet: the CreateSession / ReleaseSession / ActivateSession
// methods PAM invokes, which land alongside the pam_slinit.so module.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
	"github.com/sunlightlinux/slinit/pkg/polkit"
)

const (
	busName = "org.freedesktop.login1"
	objPath = "/org/freedesktop/login1"
	iface   = "org.freedesktop.login1.Manager"
)

var (
	// stateRoot holds the session and user records. A variable so tests
	// can keep them in a temporary directory.
	stateRoot = "/run/slinit-logind"

	// compatRoot holds the records libelogind and libslinit-login read
	// (sessions/, users/, seats/, machines/). A variable for the same
	// reason as stateRoot.
	compatRoot = "/run/systemd"

	// slinitctlPath is where power methods look for the shutdown CLI.
	// Overridable so a nested test build can point at a hermetic
	// binary; unset in production for exec.LookPath discovery.
	slinitctlPath = ""
)

// Session, User, Seat mirror the D-Bus struct shape systemd's login1
// ListSessions returns. Only the fields that appear in the wire
// tuple; extra metadata lives in the JSON file on disk.
//
// JSON tags match SessionRecord/UserRecord field names so reading a
// persisted record straight into a wire-shaped struct DTRT — without
// them Go's decoder silently drops every unrecognised snake_case key
// and the wire tuple ships with zeros for uid/name/seat.
type Session struct {
	ID       string          `json:"id"`
	UserID   uint32          `json:"user_id"`
	UserName string          `json:"user_name"`
	SeatID   string          `json:"seat_id"`
	Path     dbus.ObjectPath `json:"-"`
}

type User struct {
	UID  uint32          `json:"uid"`
	Name string          `json:"name"`
	Path dbus.ObjectPath `json:"-"`
}

type Seat struct {
	ID   string          `json:"id"`
	Path dbus.ObjectPath `json:"-"`
}

// Inhibitor is the wire shape ListInhibitors returns. The live locks
// are held by inhibitRegistry (inhibit.go), keyed to the descriptor the
// client holds, and kept in /run/slinit-logind/inhibitors so that they
// outlive a restart of the daemon but not their holder (inhibitstore.go).
type Inhibitor struct {
	What string
	Who  string
	Why  string
	Mode string
	UID  uint32
	PID  uint32
}

// manager holds the mutable state visible over D-Bus. Locked as a
// unit because read methods (ListSessions/Users/Seats) fan out and
// the state files can turn over under a live PAM session.
//
// conn is set from main() after ConnectSystemBus so per-Session /
// User / Seat objects can be registered when CreateSession fires
// (see objects.go). Kept on the manager rather than a package global
// so a test using two separate manager instances against a synthetic
// bus doesn't cross-talk on the exported paths.
type manager struct {
	watches sync.WaitGroup // startWatches' goroutines, for the tests to wait on

	mu   sync.RWMutex
	conn *dbus.Conn

	// emitter queues the signals for m.conn (busemit.go); made on
	// first use.
	ending   ending
	emitOnce sync.Once
	emitter  *busEmitter

	// userMgrs: the per-user service managers' pending stops
	// (usermanager.go).
	userMgrs userManagers

	// leaderWatches holds each session's leader pidfd while
	// watchSessionLeader waits on it; releaseSession closes it.
	leaderMu      sync.Mutex
	leaderWatches map[string]*os.File

	// runtimeTimers holds each session's RuntimeMaxUSec timer
	// (limits.go); endSession disarms it.
	runtimeMu     sync.Mutex
	runtimeTimers map[string]*time.Timer

	// scopes removes the cgroup scopes of ended sessions once they
	// have emptied (scopereaper.go); made on first use.
	scopeOnce sync.Once
	scopes    *scopeReaper

	// Manager.WallMessage / EnableWallMessages are writable properties
	// (see managerprops.go). We store what a client sets so the value
	// round-trips through `loginctl` the way it does under elogind;
	// ScheduleShutdown hands the message to PID 1 for its walls.
	enableWallMessages bool
	wallMessage        string

	// sched is the handshake timer for a shutdown scheduled through
	// ScheduleShutdown (schedprep.go).
	sched schedPrep

	// sessionProps holds each exported session's property table so a
	// later SetLockedHint / SetIdleHint can write through it and emit
	// PropertiesChanged. Guarded by mu like the rest of the struct.
	sessionProps map[string]*busProps

	// seatProps is the same for seats: ActiveSession and Sessions move
	// with every session change and VT switch (see vt.go).
	seatProps map[string]*busProps

	// userProps is the same for users: Sessions, Display and State move
	// as the user's sessions come and go.
	userProps map[uint32]*busProps

	// preparingForSleep backs the PreparingForSleep property while a
	// sleep handshake is in flight. Guarded by mu.
	preparingForSleep bool

	// preparingForShutdown backs PreparingForShutdown from the moment
	// PrepareForShutdown(true) goes out (shutdown.go); shutdownType is
	// the kind of shutdown it announced. Guarded by mu.
	preparingForShutdown bool
	shutdownType         string

	// idle holds the graphical sessions' SetIdleHint values, and
	// lastIdle what the Manager last announced (idle.go). Guarded by mu.
	idle     map[string]idleState
	lastIdle idleProps
	// idleBase is when the daemon started: the machine's idleness is
	// counted from there, as systemd counts it from its init_ts.
	idleBase time.Time

	// sleepCfg is sleep.conf, read once at start (sleepconf.go); nil
	// is the defaults, so a manager built in a test sleeps as before.
	sleepCfg *sleepConfig

	// sleeping is set while a sleep handshake runs, so another one asked
	// for meanwhile is refused (sleep.go). Guarded by mu.
	sleeping bool

	// cfgMu guards buttons and sleepCfg, which Reload and SIGHUP
	// replace while the watchers and handlers read them.
	cfgMu sync.RWMutex

	// watchMu guards the running button watcher and idle loop, which a
	// reload stops and starts again with the new configuration.
	watchMu  sync.Mutex
	watcher  *buttonWatcher
	idleStop chan struct{}
	reloadMu sync.Mutex // one reloadConfig at a time

	// lidWatcher is watcher, readable without watchMu: a sleep re-arms
	// its holdoff from inside the watcher's own action, while a reload
	// may hold watchMu waiting for that action to return.
	lidWatcher atomic.Pointer[buttonWatcher]
	// ueventsLive is whether uevents are being listened to, so that nobody
	// has to look for new devices.
	ueventsLive atomic.Bool
	// late looks once more at what the last uevents told of.
	late lateLook

	// buttons is the lid/power-key configuration, read at start and on
	// a reload.
	// The Handle* properties report it, so it has to be reachable from
	// the property getters as well as the watcher.
	buttons buttonConfig

	autoVTs autoVTs // autovt.go

	// inhibitors holds the Inhibit() locks. Its own mutex rather than
	// m.mu: a delay wait holds the registry for seconds while the
	// manager keeps answering property reads.
	inhibitors *inhibitRegistry
	// inhibitEmitMu orders the inhibitor properties' PropertiesChanged
	// (watchInhibitors).
	inhibitEmitMu sync.Mutex

	// polkit decides the VT switches the rules in mayChvt do not allow;
	// nil refuses them.
	polkit *polkit.Checker

	// debug is the --debug flag, or what LogControl1 made of it since
	// (logcontrol.go). Session setup is the one place
	// where a post-mortem is useless: the gdm/gnome fork chain we are
	// trying to place in a cgroup is gone within a second of the
	// failure, so the trace has to be written as it happens.
	debug atomic.Bool
	// callerSessionFn stands in for resolveAlias in the tests of the
	// user and seat aliases (aliasuserseat.go); nil in the daemon.
	callerSessionFn func(sender dbus.Sender, name string) (SessionRecord, bool)
}

// dbgf logs one line to stderr at log level debug. With --debug, main()
// points os.Stderr at /var/log/slinit-logind.log, since slinit's runner
// attaches fd 2 to /dev/null.
func (m *manager) dbgf(format string, args ...any) {
	if !m.debug.Load() {
		return
	}
	fmt.Fprintf(os.Stderr, "slinit-logind: "+format+"\n", args...)
}

// procComm reads /proc/<pid>/comm, for log lines that need to name a
// process rather than just number it. Returns "?" when the process is
// already gone — which is itself the interesting case here.
func procComm(pid uint32) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return "?"
	}
	return string(bytesTrimSpace(b))
}

// readProcCgroup reads /proc/<pid>/cgroup. A variable so a test with
// session records of its own can say which cgroup a process is in: the
// test runner's real one may carry the id of one of those records (a
// Jenkins agent on a Sunlight machine sits in a session's cgroup, /c2).
var readProcCgroup = func(pid uint32) ([]byte, error) {
	return os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
}

// procCgroup reads the unified (0::) cgroup path of a pid. "?" when the
// process is gone, "" when it has no unified line.
func procCgroup(pid uint32) string {
	b, err := readProcCgroup(pid)
	if err != nil {
		return "?"
	}
	for _, line := range splitLines(string(b)) {
		if hasPrefix(line, "0::") {
			return line[3:]
		}
	}
	return ""
}

func bytesTrimSpace(b []byte) []byte {
	start, end := 0, len(b)
	for start < end && (b[start] == ' ' || b[start] == '\t' || b[start] == '\n') {
		start++
	}
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\n') {
		end--
	}
	return b[start:end]
}

// ListSessions returns [(id, uid, user, seat, path)]. On a fresh
// system with no PAM integration yet this is empty; once
// pam_slinit.so lands and writes /run/slinit-logind/sessions/*.json
// each login shows up here.
func (m *manager) ListSessions() ([]Session, *dbus.Error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Session{}
	files, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*.json"))
	sort.Strings(files)
	for _, f := range files {
		var s Session
		if readJSON(f, &s) {
			s.Path = sessionPath(s.ID)
			out = append(out, s)
		}
	}
	return out, nil
}

// ListUsers returns [(uid, name, path)].
func (m *manager) ListUsers() ([]User, *dbus.Error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []User{}
	for _, u := range loadUserRecords() {
		out = append(out, User{UID: u.UID, Name: u.Name, Path: userPath(u.UID)})
	}
	return out, nil
}

// loadUserRecords reads every user record, in file name order, as
// loadSessionRecords reads the sessions.
func loadUserRecords() []UserRecord {
	files, _ := filepath.Glob(filepath.Join(stateRoot, "users", "*.json"))
	sort.Strings(files)
	out := make([]UserRecord, 0, len(files))
	for _, f := range files {
		var u UserRecord
		if readJSON(f, &u) {
			out = append(out, u)
		}
	}
	return out
}

// loadSeatIDs is every seat with a record, in file name order.
func loadSeatIDs() []string {
	files, _ := filepath.Glob(filepath.Join(stateRoot, "seats", "*.json"))
	sort.Strings(files)
	out := make([]string, 0, len(files))
	for _, f := range files {
		var s Seat
		if readJSON(f, &s) {
			out = append(out, s.ID)
		}
	}
	return out
}

// ListSeats returns [(id, path)]. seat0 is always present as the
// primary seat once seat detection lands in Phase C; today we render
// whatever /run/slinit-logind/seats/ contains, which is empty by
// default.
func (m *manager) ListSeats() ([]Seat, *dbus.Error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Seat{}
	for _, id := range loadSeatIDs() {
		out = append(out, Seat{ID: id, Path: seatPath(id)})
	}
	return out, nil
}

// ListInhibitors returns [(what, who, why, mode, uid, pid)] for the
// locks currently held. `loginctl list-inhibitors` reads this, and it is
// how an operator finds out what is keeping a machine awake.
func (m *manager) ListInhibitors() ([]Inhibitor, *dbus.Error) {
	held := m.inhibitors.list()
	out := make([]Inhibitor, 0, len(held))
	for _, in := range held {
		out = append(out, Inhibitor{
			What: in.What, Who: in.Who, Why: in.Why,
			Mode: in.Mode, UID: in.UID, PID: in.PID,
		})
	}
	return out, nil
}

// GetSession / GetUser / GetSeat resolve by id → object path so
// callers can talk to per-object interfaces.
//
// "self" and "auto" are the caller-relative names systemd defines:
// loginctl passes "auto" whenever it is asked about the current
// session, so without them `loginctl session-status` with no argument
// fails outright.
func (m *manager) GetSession(sender dbus.Sender, id string) (dbus.ObjectPath, *dbus.Error) {
	id, err := m.namedSession(sender, id)
	if err != nil {
		return "/", err
	}
	if !sessionExistsLocked(id) {
		return "/", errNoSuchSession(id)
	}
	return sessionPath(id), nil
}
func (m *manager) GetUser(sender dbus.Sender, uid uint32) (dbus.ObjectPath, *dbus.Error) {
	// UID_INVALID is the caller's own user, as in systemd
	// (manager_get_user_from_creds).
	if uid == ^uint32(0) {
		own, err := m.callerUser(sender)
		if err != nil {
			return "/", err
		}
		uid = own
	}
	if _, err := os.Stat(userFile(uid)); err != nil {
		return "/", dbus.NewError("org.freedesktop.login1.NoSuchUser",
			[]interface{}{fmt.Sprintf("User ID %d is not logged in or lingering", uid)})
	}
	return userPath(uid), nil
}

// GetSeat refuses a seat that does not exist and a name that is not a
// seat name, as GetSession and GetUser do; it used to answer a path for
// anything. "", "self" and "auto" are the caller's own seat, as in
// systemd (manager_get_seat_from_creds).
func (m *manager) GetSeat(sender dbus.Sender, id string) (dbus.ObjectPath, *dbus.Error) {
	if id == "" || id == "self" || id == "auto" {
		seat, err := m.namedSeat(sender, id)
		if err != nil {
			return "/", err
		}
		id = seat
	}
	if !validSeatName(id) || !fileExists(filepath.Join(stateRoot, "seats", id+".json")) {
		return "/", dbus.NewError("org.freedesktop.login1.NoSuchSeat",
			[]interface{}{fmt.Sprintf("No seat '%s' known", id)})
	}
	return seatPath(id), nil
}

// GetSessionByPID looks up which session a given process belongs to.
// XFCE session integration and many desktop apps call this at startup
// to discover their own session's object path. We walk sessions/*.json
// and match on leader_pid; when the querying process is a descendant
// of a session's leader we should still find it by /proc/PID/cgroup
// reading — that fallback lands in Phase C+.
//
// pid 0 means "the caller", as everywhere else in this API — elogind
// resolves it from the bus message's credentials. Without that a client
// asking about itself the short way gets NoSessionForPID for /proc/0.
func (m *manager) GetSessionByPID(sender dbus.Sender, pid uint32) (dbus.ObjectPath, *dbus.Error) {
	p := callerProc{pid: pid}
	if pid == 0 {
		var err error
		if p, err = m.callerProc(string(sender)); err != nil {
			return "/", dbus.NewError("org.freedesktop.login1.NoSessionForPID",
				[]interface{}{"cannot resolve caller pid: " + err.Error()})
		}
		defer p.Close()
		pid = p.pid
	}
	id, _ := findSessionByLeaderProc(p)
	if id == "" {
		// Fallback: derive session via /proc/PID/cgroup — the process may
		// have been forked from the session leader without being the leader
		// itself, but it inherits the session-<id>.scope cgroup.
		id = findSessionByCgroup(pid)
	}
	if id != "" && p.stillThere() {
		return sessionPath(id), nil
	}
	return "/", dbus.NewError("org.freedesktop.login1.NoSessionForPID",
		[]interface{}{fmt.Sprintf("PID %d does not belong to any known session", pid)})
}

// GetUserByPID resolves a PID → owning user's object path. XFCE
// applications call this when talking to xdg-desktop-portal etc.
func (m *manager) GetUserByPID(sender dbus.Sender, pid uint32) (dbus.ObjectPath, *dbus.Error) {
	p := callerProc{pid: pid}
	if pid == 0 {
		var err error
		if p, err = m.callerProc(string(sender)); err != nil {
			return "/", dbus.NewError("org.freedesktop.login1.NoUserForPID",
				[]interface{}{"cannot resolve caller pid: " + err.Error()})
		}
		defer p.Close()
		pid = p.pid
	}
	if uid, ok := userOfProc(p); ok && p.stillThere() {
		return userPath(uid), nil
	}
	return "/", dbus.NewError("org.freedesktop.login1.NoUserForPID",
		[]interface{}{fmt.Sprintf("PID %d does not belong to any logged in user or lingering user", pid)})
}

// userOfProc is the user GetUserByPID answers for p.
func userOfProc(p callerProc) (uint32, bool) {
	if id, rec := findSessionByLeaderProc(p); id != "" {
		return rec.UserID, true
	}
	if id := findSessionByCgroup(p.pid); id != "" {
		var rec SessionRecord
		if readJSON(sessionFile(id), &rec) {
			return rec.UserID, true
		}
	}
	// Fallback: read /proc/PID/status Uid: line.
	if uid, ok := procUID(p.pid); ok {
		if _, err := os.Stat(userFile(uid)); err == nil {
			return uid, true
		}
	}
	return 0, false
}

// findSessionByCgroup extracts the session id from /proc/PID/cgroup.
// Empty string when the pid isn't in a session scope.
//
// We place sessions flat, at /sys/fs/cgroup/<id>, which is elogind's
// layout — so the session id is simply the FIRST path component of the
// unified (0::) line. That is exactly what libelogind's
// cg_path_get_session() reads, and matching it is the whole reason for
// the flat layout (see CreateSession).
//
// This used to scan for systemd's nested `session-<id>.scope` naming
// instead, which we never write. The result was that the lookup only
// ever succeeded for a session's own leader — the one pid
// findSessionByLeaderLocked already covers — and failed for every
// process forked from it. GetSessionByPID on a desktop's gnome-shell
// answered NoSessionForPID while /proc/<pid>/cgroup plainly read
// `0::/c2`.
//
// The nested form is still accepted afterwards: it costs a few lines,
// and a session record written by an older slinit-logind (or a host
// that really does use systemd's layout) stays resolvable.
func findSessionByCgroup(pid uint32) string {
	b, err := readProcCgroup(pid)
	if err != nil {
		return ""
	}
	return sessionFromCgroup(string(b), func(id string) bool {
		return fileExists(sessionFile(id))
	})
}

// sessionFromCgroup is the parsing half of findSessionByCgroup, split
// out so it can be tested against content we choose rather than
// against whatever cgroup the test runner happens to live in.
//
// exists reports whether a session record is on disk for an id. Both
// layouts below consult it, because a path that merely looks like a
// session is not one: on a systemd host every process sits under
// .../session-<id>.scope, so a parser that trusts the name alone
// resolves any pid at all to an id this daemon has never heard of.
func sessionFromCgroup(content string, exists func(string) bool) string {
	for _, line := range splitLines(content) {
		if !hasPrefix(line, "0::") {
			continue
		}
		p := line[3:]
		if !hasPrefix(p, "/") {
			continue
		}
		// First path component, flat elogind layout.
		first := p[1:]
		if i := indexByte(first, '/'); i >= 0 {
			first = first[:i]
		}
		if first != "" && exists(first) {
			return first
		}
		// systemd's nested naming, at the one place systemd puts it:
		// /user.slice/user-<uid>.slice/session-<id>.scope. Not anywhere
		// in the path: a user with a delegated subtree (a run-as service
		// with delegate=yes, a rootless container) can make a
		// session-<id>.scope of their own under it, and would be taken
		// for a member of someone else's session (ReleaseSession, the
		// "self" alias). systemd's cg_path_get_session reads the unit at
		// that position too.
		if id := nestedSessionID(p); id != "" && exists(id) {
			return id
		}
	}
	return ""
}

// nestedSessionID is <id> when p is /user.slice/user-<uid>.slice/
// session-<id>.scope, alone or followed by a child cgroup; "" otherwise.
func nestedSessionID(p string) string {
	parts := strings.SplitN(strings.TrimPrefix(p, "/"), "/", 4)
	if len(parts) < 3 || parts[0] != "user.slice" {
		return ""
	}
	uid, ok := strings.CutPrefix(parts[1], "user-")
	if !ok || !strings.HasSuffix(uid, ".slice") {
		return ""
	}
	if _, err := strconv.ParseUint(strings.TrimSuffix(uid, ".slice"), 10, 32); err != nil {
		return ""
	}
	id, ok := strings.CutPrefix(parts[2], "session-")
	if !ok || !strings.HasSuffix(id, ".scope") {
		return ""
	}
	id = strings.TrimSuffix(id, ".scope")
	if !validSessionID(id) {
		return ""
	}
	return id
}

func indexByte(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

// procUID returns the real UID of a running process from
// /proc/PID/status. Bool is false when the process is gone or
// /proc isn't accessible.
func procUID(pid uint32) (uint32, bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, false
	}
	for _, line := range splitLines(string(b)) {
		if !hasPrefix(line, "Uid:") {
			continue
		}
		var ruid uint32
		if _, err := fmt.Sscanf(line, "Uid:\t%d", &ruid); err == nil {
			return ruid, true
		}
	}
	return 0, false
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

// Power methods proxy to slinit-shutdown, once authorizePower allows the
// caller; interactive lets polkit's agent prompt. Errors are surfaced as
// org.freedesktop.login1.OperationInProgress, systemd's name, so clients get a
// standard failure code. The power and lid keys reach the same actions
// through m.shutdown and m.sleep directly, so they are not affected.
func (m *manager) shutdownAs(sender dbus.Sender, verb string, interactive bool) *dbus.Error {
	return m.shutdownFlags(sender, verb, boolFlag(interactive))
}

func (m *manager) sleepAs(sender dbus.Sender, v sleepVerb, interactive bool) *dbus.Error {
	return m.sleepFlags(sender, v, boolFlag(interactive))
}

// withHeader adds SD_LOGIND_INTERACTIVE to flags when the call's header
// allows interactive authorization, which is how systemd's *WithFlags
// methods learn it (GNOME, KDE and gdm set the header, not the flag).
//
// Bit 63, which carries the header's answer inside this daemon, is not
// a public flag: a caller that sets it is refused as systemd refuses any
// flag outside SD_LOGIND_SHUTDOWN_AND_SLEEP_FLAGS_PUBLIC (marking it with
// another non-public bit makes powerFlags say so).
func withHeader(msg dbus.Message, flags uint64) uint64 {
	if flags&sdLogindInteractive != 0 {
		return flags | sdLogindWireInvalid
	}
	if msg.Flags&dbus.FlagAllowInteractiveAuthorization != 0 {
		flags |= sdLogindInteractive
	}
	return flags
}

// sdLogindWireInvalid marks flags a caller sent that withHeader refuses.
const sdLogindWireInvalid uint64 = 1 << 62

func boolFlag(interactive bool) uint64 {
	if interactive {
		return sdLogindInteractive
	}
	return 0
}

// powerFlags checks the flags of a *WithFlags call as systemd's
// method_do_shutdown_or_sleep does, and returns the shutdown verb they
// select: kexec or soft-reboot for a reboot that asks for one. They were
// all ignored but the interactive bit, so systemctl kexec rebooted
// normally and --check-inhibitors=no did nothing. The interactive bit
// travels in the message header for these calls (withHeader), and is
// taken from bit 63 of the flags as well, which slinit-loginctl sets.
func powerFlags(verb string, flags uint64) (string, *dbus.Error) {
	invalid := func(msg string) *dbus.Error {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{msg})
	}
	if flags&^(sdLogindFlagsPublic|sdLogindInteractive) != 0 {
		return "", invalid("Invalid flags parameter")
	}
	if flags&sdLogindRebootViaKexec != 0 && flags&sdLogindSoftReboot != 0 {
		return "", invalid("Both reboot via kexec and soft reboot selected, which is not supported")
	}
	if verb != "reboot" {
		if flags&sdLogindRebootViaKexec != 0 {
			return "", invalid("Reboot via kexec option is only applicable with reboot operations")
		}
		if flags&(sdLogindSoftReboot|sdLogindSoftRebootIfNextrootSet) != 0 {
			return "", invalid("Soft reboot option is only applicable with reboot operations")
		}
		return verb, nil
	}
	switch {
	case flags&sdLogindRebootViaKexec != 0:
		return "kexec", nil
	case flags&sdLogindSoftReboot != 0:
		return "soft-reboot", nil
	}
	// SOFT_REBOOT_IF_NEXTROOT_SET_UP (systemctl sets it on every reboot):
	// slinit's soft reboot does not switch to /run/nextroot, so this is
	// the plain reboot systemd does when no next root is set up.
	return verb, nil
}

func (m *manager) shutdownFlags(sender dbus.Sender, verb string, flags uint64) *dbus.Error {
	kind, derr := powerFlags(verb, flags)
	if derr != nil {
		return derr
	}
	// kexec and soft-reboot are reboots to polkit and to the inhibitors.
	if err := m.authorizePowerWith(sender, verb, flags&sdLogindInteractive != 0, flags&sdLogindSkipInhibitors != 0, flags&sdLogindRootCheckInhibitors != 0); err != nil {
		return err
	}
	m.noteUserPower(sender, kind)
	return m.shutdown(kind)
}

func (m *manager) sleepFlags(sender dbus.Sender, v sleepVerb, flags uint64) *dbus.Error {
	if _, derr := powerFlags(v.method, flags); derr != nil {
		return derr
	}
	// Before the caller is asked for a password and lockers for a lock.
	if derr := m.sleepUnsupported(v.method); derr != nil {
		return derr
	}
	skip := flags&sdLogindSkipInhibitors != 0
	if err := m.authorizePowerWith(sender, v.method, flags&sdLogindInteractive != 0, skip, flags&sdLogindRootCheckInhibitors != 0); err != nil {
		return err
	}
	// m.sleep checks the locks again, with this caller (see sleepCaller);
	// skipping them was authorized above.
	v.ignoreBlock = v.ignoreBlock || skip
	if uid, err := senderUID(m, sender); err == nil {
		v.caller = &sleepCaller{uid: uid, rootCheck: flags&sdLogindRootCheckInhibitors != 0}
	}
	m.noteUserPower(sender, v.method)
	return m.sleep(v)
}

func (m *manager) PowerOff(sender dbus.Sender, msg dbus.Message, interactive bool) *dbus.Error {
	return m.shutdownAs(sender, "poweroff", dbusservice.MayPrompt(msg, interactive))
}
func (m *manager) Reboot(sender dbus.Sender, msg dbus.Message, interactive bool) *dbus.Error {
	return m.shutdownAs(sender, "reboot", dbusservice.MayPrompt(msg, interactive))
}
func (m *manager) Halt(sender dbus.Sender, msg dbus.Message, interactive bool) *dbus.Error {
	return m.shutdownAs(sender, "halt", dbusservice.MayPrompt(msg, interactive))
}
func (m *manager) Suspend(sender dbus.Sender, msg dbus.Message, interactive bool) *dbus.Error {
	return m.sleepAs(sender, m.suspendVerb("Suspend"), dbusservice.MayPrompt(msg, interactive))
}
func (m *manager) Hibernate(sender dbus.Sender, msg dbus.Message, interactive bool) *dbus.Error {
	return m.sleepAs(sender, sleepVerb{method: "Hibernate", state: "disk"}, dbusservice.MayPrompt(msg, interactive))
}

// HybridSleep and SuspendThenHibernate do what their names say
// (sleepconf.go): PID 1's "hybrid" state, and a suspend that hibernates
// when the RTC alarm wakes it.
func (m *manager) HybridSleep(sender dbus.Sender, msg dbus.Message, interactive bool) *dbus.Error {
	return m.sleepAs(sender, sleepVerb{method: "HybridSleep", state: "hybrid"}, dbusservice.MayPrompt(msg, interactive))
}
func (m *manager) SuspendThenHibernate(sender dbus.Sender, msg dbus.Message, interactive bool) *dbus.Error {
	return m.sleepAs(sender, sleepVerb{method: "SuspendThenHibernate", state: sthState}, dbusservice.MayPrompt(msg, interactive))
}

// *WithFlags variants — systemd 246+ / elogind 246+ shape. GDM and
// modern lightdm both call the WithFlags forms exclusively; without
// them the reboot/shutdown buttons in the greeter fail silently with
// UnknownMethod and the operator has to drop to a TTY. flags is a
// bitfield (SD_LOGIND_ROOT_CHECK_INHIBITORS etc.), checked and acted on
// by powerFlags.
func (m *manager) PowerOffWithFlags(sender dbus.Sender, msg dbus.Message, flags uint64) *dbus.Error {
	return m.shutdownFlags(sender, "poweroff", withHeader(msg, flags))
}
func (m *manager) RebootWithFlags(sender dbus.Sender, msg dbus.Message, flags uint64) *dbus.Error {
	return m.shutdownFlags(sender, "reboot", withHeader(msg, flags))
}
func (m *manager) HaltWithFlags(sender dbus.Sender, msg dbus.Message, flags uint64) *dbus.Error {
	return m.shutdownFlags(sender, "halt", withHeader(msg, flags))
}
func (m *manager) SuspendWithFlags(sender dbus.Sender, msg dbus.Message, flags uint64) *dbus.Error {
	return m.sleepFlags(sender, m.suspendVerb("Suspend"), withHeader(msg, flags))
}
func (m *manager) HibernateWithFlags(sender dbus.Sender, msg dbus.Message, flags uint64) *dbus.Error {
	return m.sleepFlags(sender, sleepVerb{method: "Hibernate", state: "disk"}, withHeader(msg, flags))
}
func (m *manager) HybridSleepWithFlags(sender dbus.Sender, msg dbus.Message, flags uint64) *dbus.Error {
	return m.sleepFlags(sender, sleepVerb{method: "HybridSleep", state: "hybrid"}, withHeader(msg, flags))
}
func (m *manager) SuspendThenHibernateWithFlags(sender dbus.Sender, msg dbus.Message, flags uint64) *dbus.Error {
	return m.sleepFlags(sender, sleepVerb{method: "SuspendThenHibernate", state: sthState}, withHeader(msg, flags))
}

// Sleep is the systemd 256 dispatcher: the daemon picks the sleep, the
// first operation SleepOperation= allows that the machine supports
// (selectSleep), and performs it as that method, authorization
// included, as systemd's method_do_shutdown_or_sleep does. It always
// suspended before, whatever the configuration.
func (m *manager) Sleep(sender dbus.Sender, msg dbus.Message, flags uint64) *dbus.Error {
	v, derr := m.selectSleep()
	if derr != nil {
		return derr
	}
	return m.sleepFlags(sender, v, withHeader(msg, flags))
}

// CanSleep is "na" when no configured operation is supported, else the
// answer for the one Sleep would perform.
func (m *manager) CanSleep(sender dbus.Sender) (string, *dbus.Error) {
	v, derr := m.selectSleep()
	if derr != nil {
		return "na", nil
	}
	return m.canAnswer(sender, "yes", v.method), nil
}

// Reload re-reads logind.conf and sleep.conf (reload.go). It answered
// success and re-read nothing, so an edited logind.conf took a daemon
// restart. Root's, as is every other configuration change.
func (m *manager) Reload(sender dbus.Sender) *dbus.Error {
	if err := m.authorize(sender, noGoodUser, "Reload"); err != nil {
		return err
	}
	m.reloadConfig()
	return nil
}

// ReloadConfig is elogind's name for Reload, which its loginctl calls.
func (m *manager) ReloadConfig(sender dbus.Sender) *dbus.Error { return m.Reload(sender) }

// Can<Op> methods answer whether the corresponding action would work for
// the caller asking: "yes", "no", "challenge" (an agent would ask for a
// password), "na", and with a block lock held "inhibited",
// "inhibitor-blocked" or "challenge-inhibitor-blocked", as systemd 262
// answers. Without polkitd the built-in rule answers yes or no.
//
// They used to say "yes" to anyone whenever the capability existed, while
// the action itself refused everyone but root: a desktop showed a user a
// Power Off button that answered AccessDenied. systemd-logind does not
// (method_can_shutdown_or_sleep asks the same authorization question the
// action will), and now neither does this. The capability probe still
// comes first, so an unsupported action is "na" for every caller.
//
// probeShutdown and probeSleep are variables so tests can fix the
// capability instead of depending on the host's /sys/power/state.
var (
	probeShutdown = canShutdown
	probeSleep    = canSleep
)

// canAnswer turns a capability probe into the reply for this caller.
func (m *manager) canAnswer(sender dbus.Sender, capability, what string) string {
	if capability != "yes" {
		return capability
	}
	if uid, err := senderUID(m, sender); err == nil && uid != 0 && m.polkit != nil {
		if answer, ok := m.powerAnswer(sender, uid, what); ok {
			return answer
		}
	}
	if m.mayPower(sender, what) != nil {
		return "no"
	}
	return "yes"
}

func (m *manager) CanPowerOff(sender dbus.Sender) (string, *dbus.Error) {
	return m.canAnswer(sender, probeShutdown(), "poweroff"), nil
}
func (m *manager) CanReboot(sender dbus.Sender) (string, *dbus.Error) {
	return m.canAnswer(sender, probeShutdown(), "reboot"), nil
}
func (m *manager) CanHalt(sender dbus.Sender) (string, *dbus.Error) {
	return m.canAnswer(sender, probeShutdown(), "halt"), nil
}
func (m *manager) CanSuspend(sender dbus.Sender) (string, *dbus.Error) {
	return m.canAnswer(sender, m.sleepCapability("Suspend"), "Suspend"), nil
}
func (m *manager) CanHibernate(sender dbus.Sender) (string, *dbus.Error) {
	return m.canAnswer(sender, m.sleepCapability("Hibernate"), "Hibernate"), nil
}
func (m *manager) CanHybridSleep(sender dbus.Sender) (string, *dbus.Error) {
	return m.canAnswer(sender, m.sleepCapability("HybridSleep"), "HybridSleep"), nil
}
func (m *manager) CanSuspendThenHibernate(sender dbus.Sender) (string, *dbus.Error) {
	return m.canAnswer(sender, m.sleepCapability("SuspendThenHibernate"), "SuspendThenHibernate"), nil
}

// Inhibit takes (what, who, why, mode) and returns a descriptor the
// caller holds for as long as it wants the lock. Closing it releases;
// there is no Release method, which is the point of the design — a
// client that crashes cannot leave a machine permanently unsuspendable.
//
// The sender argument is godbus's injection of the caller's bus name,
// used to attribute the lock to a uid and pid so `loginctl
// list-inhibitors` names something an operator can act on.
//
// Each string is refused past inhibitStringMax: a lock lives as long as
// its holder wants, and anyone may take a delay lock, so who and why
// were a way to park up to a bus message's worth of memory per lock in
// the daemon.
func (m *manager) Inhibit(sender dbus.Sender, msg dbus.Message, what, who, why, mode string) (dbus.UnixFD, *dbus.Error) {
	for _, s := range []string{what, who, why, mode} {
		if len(s) > inhibitStringMax {
			return -1, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
				[]any{fmt.Sprintf("Inhibit: argument longer than %d bytes", inhibitStringMax)})
		}
	}
	// The arguments are checked before polkitd is asked, as systemd
	// checks them: a class it has no action for must not pass for one
	// that needs none.
	if err := checkInhibitArgs(what, mode); err != nil {
		return -1, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{err.Error()})
	}
	if mode == "delay" {
		// As systemd: delay locks exist for shutdown and sleep only.
		for _, w := range strings.Split(what, ":") {
			if w != "" && w != "shutdown" && w != "sleep" {
				return -1, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
					[]any{"Delay inhibitors only supported for shutdown and sleep"})
			}
		}
	}
	if err := m.inhibitBusy(what); err != nil {
		return -1, err
	}
	interactive := msg.Flags&dbus.FlagAllowInteractiveAuthorization != 0
	if err := m.mayInhibit(sender, what, mode, interactive); err != nil {
		return -1, err
	}
	// polkitd may have taken its time (up to its 25 s bound): the
	// operation may have begun meanwhile. systemd re-runs method_inhibit
	// from the top on polkit's reply, so checks again too.
	if err := m.inhibitBusy(what); err != nil {
		return -1, err
	}
	// The lock is recorded under the caller's uid and pid, which decide
	// what it covers (block-weak, handle-*). A caller the bus no longer
	// knows gets none, as in systemd; it was recorded as root's.
	uid, uerr := senderUID(m, sender)
	p, perr := senderProc(m, sender)
	defer p.Close()
	if err := errors.Join(uerr, perr); err != nil {
		m.dbgf("Inhibit: refused %s: %v", sender, err)
		return -1, errAccessDenied("Inhibit: cannot identify the caller")
	}

	clientEnd, in, err := m.inhibitors.addFor(what, who, why, mode, uid, p)
	if errors.Is(err, errTooManyInhibitors) {
		return -1, dbus.NewError("org.freedesktop.DBus.Error.LimitsExceeded",
			[]interface{}{err.Error()})
	}
	if err != nil {
		// The arguments were good: what failed is making the lock.
		return -1, errnoError(err, "Inhibit")
	}
	// Our end goes now; the reply's copy, after the reply is out. Should
	// the copy fail, no write end is left and the lock releases at once.
	fd, ferr := replyFD(clientEnd)
	_ = clientEnd.Close()
	if ferr != nil {
		return -1, replyFDError(ferr, "Inhibit")
	}
	if msg.Flags&dbus.FlagNoReplyExpected != 0 {
		// No reply will carry it: the lock ends here, as with sd-bus,
		// where the descriptor goes with the reply that is not sent.
		dbusservice.CloseUnsent(int(fd))
	}
	if m.debug.Load() {
		fmt.Fprintf(os.Stderr, "slinit-logind: inhibit %d %s mode=%s who=%q why=%q uid=%d pid=%d\n",
			in.ID, in.What, in.Mode, in.Who, in.Why, in.UID, in.PID)
	}
	return fd, nil
}

// inhibitBusy refuses a lock on what, whatever its mode, while the
// operation it would hold back is already under way, as systemd does
// (method_inhibit: delayed_action->inhibit_what & w): a lock on shutdown
// during a shutdown, one on sleep during a sleep. A lock on the other is
// taken; it was refused too, so a program taking its shutdown lock while
// the machine went to sleep or woke was told OperationInProgress.
func (m *manager) inhibitBusy(what string) *dbus.Error {
	var shutdown, sleep bool
	for _, w := range strings.Split(what, ":") {
		shutdown = shutdown || w == "shutdown"
		sleep = sleep || w == "sleep"
	}
	m.mu.RLock()
	busy := (m.preparingForShutdown && shutdown) || (m.sleeping && sleep)
	m.mu.RUnlock()
	if busy {
		return dbus.NewError("org.freedesktop.login1.OperationInProgress",
			[]any{"The operation inhibition has been requested for is already running"})
	}
	return nil
}

// buttonCfg returns the button configuration for the property getters.
// A manager built without one — which is every unit test that does not
// care — reports the all-"ignore" defaults rather than a zero value
// whose empty strings would fail the signature check.
func (m *manager) buttonCfg() buttonConfig {
	m.cfgMu.RLock()
	defer m.cfgMu.RUnlock()
	if m.buttons.PowerKey == "" {
		return defaultButtonConfig()
	}
	return m.buttons
}

// callerUID asks the bus daemon which user owns a connection. Same
// shape as callerProc.
func (m *manager) callerUID(sender string) (uint32, error) {
	if m.conn == nil {
		return 0, errors.New("no bus connection")
	}
	var uid uint32
	if err := askBusDaemon(m.conn, "GetConnectionUnixUser", sender, &uid); err != nil {
		return 0, err
	}
	return uid, nil
}

// --- helpers ---

func sessionPath(id string) dbus.ObjectPath {
	return dbus.ObjectPath(objPath + "/session/" + dbusMangle(id))
}
func userPath(uid uint32) dbus.ObjectPath {
	return dbus.ObjectPath(fmt.Sprintf("%s/user/_%d", objPath, uid))
}
func seatPath(id string) dbus.ObjectPath {
	return dbus.ObjectPath(objPath + "/seat/" + dbusMangle(id))
}

// dbusMangle escapes ids so they're safe as object-path components.
// systemd uses _<hex> for anything outside [A-Za-z0-9]; we do the
// same so downstream tooling parses our paths identically.
func dbusMangle(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') {
			out = append(out, c)
		} else {
			out = append(out, []byte(fmt.Sprintf("_%02x", c))...)
		}
	}
	return string(out)
}

func readJSON(path string, out interface{}) bool {
	switch rec := out.(type) {
	case *SessionRecord:
		return sessionRecords.read(path, rec)
	case *UserRecord:
		return userRecords.read(path, rec)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return json.Unmarshal(b, out) == nil
}

func canShutdown() string {
	if slinitctlPath != "" {
		return "yes"
	}
	if _, err := exec.LookPath("slinit-shutdown"); err == nil {
		return "yes"
	}
	return "na"
}

// canSleep probes /sys/power/state for the given token. Kernels
// without CONFIG_SUSPEND / CONFIG_HIBERNATION expose a shorter list;
// we advertise "na" instead of lying about a state the kernel
// refuses to enter.
func canSleep(state string) string {
	switch state {
	case "hybrid":
		return canHybrid()
	case sthState:
		return canSuspendThenHibernate()
	}
	b, err := os.ReadFile(powerStatePath)
	if err != nil {
		return "na"
	}
	for _, tok := range splitFields(string(b)) {
		if tok == state {
			if state == "disk" && !hibernationPossible() {
				return "na"
			}
			return "yes"
		}
	}
	return "na"
}

func splitFields(s string) []string {
	var out []string
	start := -1
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' || s[i] == '\t' || s[i] == '\n' {
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
		} else if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

// version is set at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

func main() {
	// --version, alone: checked before anything else runs, so no other
	// argument changes meaning. The value is stamped by the package
	// build (-X main.version=...).
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-logind version %s\n", version)
		return
	}
	// uaccess-device NODE [SEAT]: the udev hotplug helper, run from
	// 73-slinit-seat-late.rules. It does its one job and exits; no bus.
	if len(os.Args) >= 3 && len(os.Args) <= 4 && os.Args[1] == "uaccess-device" {
		seat := ""
		if len(os.Args) == 4 {
			seat = os.Args[3]
		}
		if err := uaccessDevice(os.Args[2], seat); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-logind uaccess-device: %v\n", err)
			os.Exit(1)
		}
		return
	}
	debug := flag.Bool("debug", false, "log D-Bus method dispatch to stderr")
	userMode := flag.Bool("user", false, "session-bus mode: only host org.freedesktop.systemd1 stub for per-user auto-activation (skips login1 + /run/systemd tree)")
	flag.Parse()
	capInhibitorsToFDs()

	// --debug: redirect os.Stderr to /var/log/slinit-logind.log so the
	// method-dispatch prints and the session-machinery diagnostics
	// (cgroup migration path, CreateSession chain, ...) survive
	// slinit's runner attaching fd 2 to /dev/null. Ignored when the
	// file can't be opened; then debug output just goes to /dev/null
	// like it did before, which is fine for the normal --debug=false
	// path anyway.
	if *debug && !*userMode {
		if f, err := os.OpenFile("/var/log/slinit-logind.log",
			os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0644); err == nil {
			os.Stderr = f
		}
	}

	// --user session-bus mode: connect to the caller's DBUS_SESSION_BUS
	// (dbus-daemon --session, activated by gnome-session or an
	// XDG_SESSION_TYPE=x11/wayland startup), register the systemd1
	// compat stub only, and block until the session bus goes away.
	// login1 doesn't make sense here — session bus is per-user, no
	// hardware/power authority — so we skip its registration and the
	// /run/systemd tree entirely.
	if *userMode {
		userMain(*debug)
		return
	}

	// The system instance owns the seat's devices (uaccess.go).
	uaccessEnabled = true
	vtHandling = true

	// The devices of before a restart (fdstore.go), before anything can
	// fail: they are in this process alone until they are stored again.
	devStore = newDeviceStore(os.Getenv("NOTIFY_SOCKET"))
	_ = os.Unsetenv("NOTIFY_SOCKET") // not for the commands we run
	receiveDevices(passedFDs())

	// Ensure state dirs exist so PAM's later create-session writes
	// don't have to race on mkdir.
	for _, d := range []string{"sessions", "users", "seats"} {
		if err := os.MkdirAll(filepath.Join(stateRoot, d), 0755); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-logind: mkdir %s: %v\n", d, err)
			os.Exit(1)
		}
	}
	// libelogind/libsystemd compat directory tree — desktop stacks
	// (gdm, gnome-shell, xdg-desktop-portal) probe /run/systemd/*
	// at startup and refuse to spawn a greeter if the tree doesn't
	// exist. Mirror what elogind's daemon does on first launch.
	//
	// NOTE: we deliberately do NOT create /run/systemd/system —
	// that's the sd_booted() beacon, and if it exists,
	// gnome-session-binary takes the "under systemd" path where it
	// expects a real user manager to actually spawn the units in
	// gnome-login.session. Our systemd1 stub reports StartUnit as
	// succeeded but does nothing, so nothing runs — no gnome-shell,
	// no mutter, no greeter. With the beacon absent, sd_booted()
	// returns false and gnome-session-binary falls into standalone
	// autostart mode: it reads the .session file itself and
	// spawns each RequiredComponent as a direct child process, which
	// is what actually works on Sunlight.
	for _, d := range []string{"sessions", "users", "seats", "machines", "inaccessible"} {
		_ = os.MkdirAll(filepath.Join(compatRoot, d), 0755)
	}
	// Inaccessible files bind-mounted by services that request
	// PrivateDevices / InaccessibleDirectories. Elogind creates these
	// as immutable placeholders — we do the same so a systemd unit
	// migrated to slinit doesn't fail on the bind-mount step.
	_ = os.WriteFile(filepath.Join(compatRoot, "inaccessible", "reg"),
		[]byte{}, 0000)
	for _, kind := range []string{"blk", "chr", "sock", "fifo"} {
		_ = os.Remove(filepath.Join(compatRoot, "inaccessible", kind))
	}
	_ = os.Mkdir(filepath.Join(compatRoot, "inaccessible", "dir"), 0000)

	calls := answeredCalls()
	conn, err := dbus.ConnectSystemBus(calls.CloseReceivedFDs()...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-logind: connect system bus: %v\n", err)
		os.Exit(1)
	}

	m := &manager{conn: conn, inhibitors: newInhibitRegistry(), polkit: polkit.New(conn), idleBase: idleNow()}
	m.debug.Store(*debug)
	m.watchInhibitors()

	// Button/lid configuration is read before anything is exported, so
	// the Handle* properties answer with the real settings from the very
	// first introspection a desktop stack performs — GNOME's
	// settings-daemon and XFCE's power manager read them once at start
	// to decide whether logind already owns the keys.
	m.buttons = loadButtonConfig()
	m.enableWallMessages = m.buttons.WallMessages
	m.inhibitors.setMax(m.buttons.InhibitorsMax)
	// The locks a previous instance handed out (inhibitstore.go), loaded
	// before anyone can ask whether something is inhibited. An untrusted
	// store is left alone and locks live in memory only.
	if err := m.inhibitors.openStore(filepath.Join(stateRoot, "inhibitors")); err != nil {
		fmt.Fprintf(os.Stderr, "slinit-logind: inhibitor locks will not survive a restart: %v\n", err)
	} else if n := m.inhibitors.load(); n > 0 {
		fmt.Fprintf(os.Stderr, "slinit-logind: reloaded %d inhibitor lock(s)\n", n)
	}
	sc := loadSleepConfig()
	m.sleepCfg = &sc
	m.logConfigLoad(m.buttons, sc)

	if err := dbusservice.Export(conn, m, dbus.ObjectPath(objPath), iface); err != nil {
		fmt.Fprintf(os.Stderr, "slinit-logind: export: %v\n", err)
		os.Exit(1)
	}
	// Manager-path introspection — desktop stacks (XFCE session, gvfs,
	// portals) probe /org/freedesktop/login1 for its interface listing
	// before calling methods; without a valid Introspect response they
	// treat the daemon as absent and fall back into degraded modes
	// (broken menus, missing power controls, etc.).
	m.registerManagerIntrospection()
	m.registerLogControl()
	// Read the foreground VT before exporting anything, so sessions and
	// seat0 are born with the right Active / ActiveSession values.
	if vt, ok := readActiveVT(); ok {
		currentVT.Store(vt)
	}
	loadSeatFront()
	// Re-register per-object exports for any sessions that persisted
	// across a slinit-logind restart. Without this loginctl show-session
	// would 404 on the object path for sessions that PAM created before
	// we came up.
	// Listen for VT release requests before any session object is
	// exported: TakeControl is what sets a VT to signal us.
	if vtHandling {
		m.startVTSignals()
	}
	m.adoptSessions()

	// The lid/power-key watcher and the idle loop (reload.go): each a
	// no-op unless configured, so a machine with no logind.conf holds no
	// input descriptors and polls nothing.
	m.startWatchers()
	m.prepareAutoVTs()
	// Ensure the always-on seat0 object exists so `loginctl seat-status`
	// works out of the box.
	m.ensureSeat("seat0")
	// Session activity follows the foreground VT from here on. Started
	// after ensureSeat so the first refresh has a seat to update.
	adopted := m.startWatches()
	// The service managers of lingering users come up at boot, as
	// systemd-logind starts them (usermanager.go).
	m.startLingeringUserManagers()
	// The self/auto session paths. gnome-shell's greeter has no
	// XDG_SESSION_ID and reaches for .../session/auto to find itself.
	m.registerSessionAliases()
	m.registerUserSeatAliases()

	if code := m.serve(calls, func() error { return m.takeNames(adopted) }); code != 0 {
		os.Exit(code)
	}
}

// adoptSessions takes over the sessions and users the last slinit-logind
// left. Session state lives in /run, so it outlives the daemon.
func (m *manager) adoptSessions() {
	mendRecords() // first, so that nothing is exported for a bad record
	m.rehydrateObjects()
	// The scopes of the sessions that had already gone. Before the
	// sessions are looked at: one ended there stops its own scope, and
	// would have it stopped a second time here.
	m.sweepOrphanScopes()
	// Drop whatever belongs to a leader that is already gone, and watch
	// the leaders that are still alive.
	m.reapDeadSessions()
	refuseOrphanDevices()
}

// takeNames is the end of the start: the bus names, and what needs them.
func (m *manager) takeNames(adopted <-chan struct{}) error {
	// Request the well-known bus name.
	reply, err := m.requestName(adopted)
	if errors.Is(err, errStopping) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("request name: %w", err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		return fmt.Errorf("not primary owner of %s (reply=%d) — is elogind holding the name with AllowReplacement=false?", busName, reply)
	}

	if m.debug.Load() {
		fmt.Fprintf(os.Stderr, "slinit-logind: registered as %s at %s\n", busName, objPath)
	}

	// What the controllers of before a restart are owed about their
	// devices.
	holdDevNotes(false)
	m.sendDevNotes()

	// Before the schedule is announced again below.
	m.withdrawInterrupted()

	// A shutdown PID 1 already has scheduled (by a slinit-logind that
	// restarted since, or slinitctl shutdown) is announced at its time
	// too: the handshake timer is this daemon's, so it is set again.
	m.rearmScheduledFromPID1()

	if m.ending.begun() {
		return nil
	}
	// systemd1-compat stub — hosts org.freedesktop.systemd1 on the
	// same connection so gnome-session-binary and gdm-x-session can
	// complete their startup handshake. Fails soft: if the name is
	// already owned (live systemd, another shim), we log and keep
	// login1 running.
	_ = registerSystemd1(m.conn, m.debug.Load, true)
	return nil
}
