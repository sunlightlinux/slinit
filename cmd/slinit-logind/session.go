// Session lifecycle — Phase B.
//
// CreateSession is called from pam_elogind.so (or pam_systemd.so —
// same D-Bus API) during pam_open_session hooks. slinit-logind
// answers with the session id + object path + runtime dir + a fifo
// fd whose closure marks the session as gone. On close-side,
// pam_close_session invokes ReleaseSession by id.
//
// Cgroup allocation follows systemd's naming:
//
//	/sys/fs/cgroup/user.slice/user-<uid>.slice/session-<id>.scope
//
// The leader PID is written into that scope's cgroup.procs so every
// child process the shell forks inherits the scope for accounting
// and kill-tree semantics.
//
// Runtime directory /run/user/<uid> is a tmpfs mounted at the user's
// first session (mode 0700, owned by the user, a plain directory where
// the mount is refused); subsequent sessions for the same UID reuse it
// so per-user apps can co-locate socket/state files there.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// Property mirrors the (sv) member of Manager.CreateSession's
// properties array. Named type (not an anonymous struct inline in
// the signature) because godbus's reflection-based method exporter
// silently rejects methods whose args or returns include anonymous
// composite types.
type Property struct {
	Name  string
	Value dbus.Variant
}

// SessionRecord is the on-disk shape written to
// /run/slinit-logind/sessions/<id>.json. Superset of the wire
// Session tuple — carries the extra metadata operator queries and
// per-object interfaces would need.
//
// A field keeps its type for good: a record outlives the daemon, into the
// next version or, on a downgrade, an earlier one, and one with a field of
// another type is dropped with its live session (mendRecords). Something
// that needs another type gets a new name.
type SessionRecord struct {
	ID          string `json:"id"`
	UserID      uint32 `json:"user_id"`
	UserName    string `json:"user_name"`
	LeaderPID   uint32 `json:"leader_pid"`
	SeatID      string `json:"seat_id"`
	VTNr        uint32 `json:"vtnr"`
	TTY         string `json:"tty"`
	Display     string `json:"display"`
	Remote      bool   `json:"remote"`
	RemoteHost  string `json:"remote_host"`
	RemoteUser  string `json:"remote_user"`
	Service     string `json:"service"`
	Type        string `json:"type"`
	Class       string `json:"class"`
	Desktop     string `json:"desktop"`
	Scope       string `json:"scope"`
	RuntimePath string `json:"runtime_path"`
	CreatedAt   string `json:"created_at"`
	// CreatedMono is CreatedAt on CLOCK_MONOTONIC, in microseconds.
	CreatedMono uint64 `json:"created_monotonic,omitempty"`
	// Limits are what CreateSession's properties asked for (limits.go).
	Limits *sessionLimits `json:"limits,omitempty"`
	// ExtraDeviceAccess are the udev "xaccess-<ID>" tag IDs the session
	// asked for over Varlink (varlinklogin.go); D-Bus has no way to.
	ExtraDeviceAccess []string `json:"extra_device_access,omitempty"`
	// LeaderPIDFDID is the leader's pidfd inode when the session was
	// made: the process, where LeaderPID is only its number, which a
	// reaped leader frees. 0 where pidfds are not on pidfs.
	LeaderPIDFDID uint64 `json:"leader_pidfd_id,omitempty"`
	// Audit is the leader's kernel audit session when the session was
	// made (audit.go), 0 for none.
	Audit uint32 `json:"audit,omitempty"`
	// OriginalType is the type the session had before a controller's
	// SetType first changed it, and TypeChanged says it is set: the type
	// to go back to when control is released (sessionsetters.go).
	OriginalType string `json:"original_type,omitempty"`
	TypeChanged  bool   `json:"type_changed,omitempty"`
	// Controller is the bus name in control of the session, and
	// ControllerPIDFDID the process behind it (controller.go), for a
	// restarted daemon to find again.
	Controller        string `json:"controller,omitempty"`
	ControllerPIDFDID uint64 `json:"controller_pidfd_id,omitempty"`
	// VTBack is the user the session's VT goes to when the controller
	// lets go of it (heldVT.back). Asked of the VT after a restart, the
	// answer would be whom this daemon gave it to for the controller.
	VTBack uint32 `json:"vt_back,omitempty"`
	// LockedHint is what the session last reported (SetLockedHint).
	LockedHint bool `json:"locked_hint,omitempty"`
}

// leaderPIDFDID is the pidfd inode of rec's leader: the one recorded at
// creation, and nothing once that process is gone (another process may
// hold the number by now, and its inode would name the wrong process to
// a client that pins by it). A record from before it was recorded is
// asked the kernel now, as it was.
func (rec *SessionRecord) leaderPIDFDID() uint64 {
	now := pidfdID(rec.LeaderPID)
	if rec.LeaderPIDFDID == 0 || now == rec.LeaderPIDFDID {
		return now
	}
	return 0
}

// UserRecord is /run/slinit-logind/users/<uid>.json. Its fields keep their
// types too (SessionRecord).
type UserRecord struct {
	UID         uint32 `json:"uid"`
	Name        string `json:"name"`
	Slice       string `json:"slice"`
	RuntimePath string `json:"runtime_path"`
	CreatedAt   string `json:"created_at"`
	CreatedMono uint64 `json:"created_monotonic,omitempty"`
}

// sessionMu serialises the id-allocation + file-write race between
// concurrent CreateSession calls. Small enough (one login/logout is
// milliseconds) that we don't bother sharding.
var sessionMu sync.Mutex

// nextSessionID returns the next monotonically-increasing session id
// in elogind's "c<N>" shape. Persisted across restarts via
// /run/slinit-logind/next-session-id — a bare integer counter file.
//
// The counter is replaced through a temporary file and a rename, so a
// write that fails on a full /run leaves the last one. An id in use is
// skipped whatever the counter says (sessionIDInUse).
func nextSessionID() (string, error) {
	path := filepath.Join(stateRoot, "next-session-id")
	n, err := lastSessionNumber()
	if err != nil {
		return "", err
	}
	var id string
	for {
		if n++; n == 0 { // past the last number there is
			n = 1
		}
		id = "c" + strconv.FormatUint(n, 10)
		used, err := sessionIDInUse(id)
		if err != nil {
			return "", err
		}
		if !used {
			break
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.FormatUint(n, 10)), 0644); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", err
	}
	return id, nil
}

// readSessionCounter is a variable for the tests.
var readSessionCounter = os.ReadFile

// lastSessionNumber is the number of the last id given out. A counter that
// is not there (the first login of a boot), cannot be read or makes no
// sense does not keep anyone from logging in: the highest id that anything
// still goes by stands in for it, and the next id replaces the file.
func lastSessionNumber() (uint64, error) {
	path := filepath.Join(stateRoot, "next-session-id")
	b, err := readSessionCounter(path)
	if err == nil {
		n, perr := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		if perr == nil && n < math.MaxUint64 {
			return n, nil
		}
		err = fmt.Errorf("%s holds %s, not a session number", path, logQuote(string(b)))
	}
	if !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "slinit-logind: %v; counting on from the sessions there are\n", err)
	}
	return highestSessionID()
}

// sessionIDInUse reports whether something still goes by a session id: a
// session's record, a scope, which outlives its session while a process is
// left in it, or the note that a scope is being stopped, which would have
// the next daemon stop a new session of that name (sweepOrphanScopes).
func sessionIDInUse(id string) (bool, error) {
	scope := sessionScopePath(id)
	for _, p := range []string{sessionFile(id), scope, stoppingNote(scope)} {
		if _, err := os.Lstat(p); err == nil {
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

// highestSessionID is the highest number among the ids in use, 0 for none.
func highestSessionID() (uint64, error) {
	var highest uint64
	for _, dir := range []string{filepath.Dir(sessionFile("c1")), sessionCgroupRoot, filepath.Dir(stoppingNote("c1"))} {
		ents, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, err
		}
		for _, e := range ents {
			// Not the last number there is: none would follow it.
			if n, ok := sessionNumber(strings.TrimSuffix(e.Name(), ".json")); ok && n < math.MaxUint64 {
				highest = max(highest, n)
			}
		}
	}
	return highest, nil
}

// busyReason's answers; the Varlink server tells them apart
// (AlreadySessionMember, VirtualTerminalAlreadyTaken).
const (
	busyInSession = "Already running in a session or user slice"
	busyVT        = "Virtual terminal already occupied by a session"
)

// busyReason says why a new session may not be created, or "" when it may.
//
// A leader that already leads or sits inside a session is refused: that is
// su and sudo run from a session, and a nested session would make whatever
// they run look like a separate login, with a seat and possibly the active
// VT. systemd answers SessionBusy, and stopped returning the old session
// with existing=true; so does this, which pam_slinit.so treats as success
// with nothing to open.
//
// A VT on seat0 that a non-greeter session already holds is refused too.
// Being "active" follows the foreground VT, so a second session claiming
// the same VT would be counted active, and local, on someone else's
// console — what a polkit allow_active rule hands privileges to. A greeter
// may share a VT, either way round, because display managers start the
// user session on the greeter's VT and end the greeter after it.
func busyReason(pid uint32, seat string, vtnr uint32, class string, sessions []SessionRecord) string {
	if pid != 0 {
		if id, _ := findSessionByLeaderLocked(pid); id != "" {
			return busyInSession
		}
		if findSessionByCgroup(pid) != "" {
			return busyInSession
		}
	}
	if class == "greeter" || seat != "seat0" || vtnr == 0 {
		return ""
	}
	for _, rec := range sessions {
		if rec.SeatID == "seat0" && rec.VTNr == vtnr && rec.Class != "greeter" {
			return busyVT
		}
	}
	return ""
}

// releaseEndedOnVT releases the sessions that would keep a new one off its
// VT (busyReason) and whose leader has exited already. Their leader watch
// is about to, but a getty that logs a user in by itself asks for the next
// session within milliseconds of the last one's end, and could be first.
// Called without sessionMu.
func (m *manager) releaseEndedOnVT(seat string, vtnr uint32, class string) {
	if class == "greeter" || seat != "seat0" || vtnr == 0 {
		return
	}
	for _, rec := range loadSessionRecords() {
		if rec.SeatID == "seat0" && rec.VTNr == vtnr && rec.Class != "greeter" && leaderExited(rec) {
			m.dbgf("session %s: leader %d exited, releasing VT %d for a new session", rec.ID, rec.LeaderPID, vtnr)
			_ = m.releaseSession(rec.ID)
		}
	}
}

// leaderExited reports whether the session's leader is known to have
// exited: the process the record names, not just its number, as
// armLeaderWatch judges it.
func leaderExited(rec SessionRecord) bool {
	if rec.LeaderPID == 0 {
		return false
	}
	fd, err := unix.PidfdOpen(int(rec.LeaderPID), 0)
	if err != nil {
		return err == unix.ESRCH
	}
	defer unix.Close(fd)
	if ino := pidfdInode(fd); rec.LeaderPIDFDID != 0 && ino != 0 && ino != rec.LeaderPIDFDID {
		return true
	}
	// Readable once the process has exited, reaped or not.
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, 0)
	return err == nil && n > 0 && fds[0].Revents&unix.POLLIN != 0
}

// seatFromTTY places a session on seat0 when its tty is a virtual console
// or the console, and reads the VT number from a "ttyN", as systemd-logind
// does on CreateSession. PAM modules pass the tty and leave seat and VT
// empty, so without this a login on tty1 had no seat: never active, no VT
// to follow, and nothing for a "local active session" rule to match.
// A "/dev/" prefix, which some callers send, is dropped.
func seatFromTTY(seat, tty string, vtnr uint32) (string, string, uint32, error) {
	tty = strings.TrimPrefix(tty, "/dev/")
	if tty == "console" {
		if seat != "" && seat != "seat0" {
			return "", "", 0, fmt.Errorf("console TTY specified but seat is not seat0")
		}
		return "seat0", tty, vtnr, nil
	}
	n, ok := strings.CutPrefix(tty, "tty")
	v, err := strconv.ParseUint(n, 10, 32)
	if !ok || err != nil || v == 0 {
		return seat, tty, vtnr, nil // not a virtual console
	}
	if seat != "" && seat != "seat0" {
		return "", "", 0, fmt.Errorf("TTY %s is virtual console but seat %s is not seat0", tty, seat)
	}
	if vtnr != 0 && vtnr != uint32(v) {
		return "", "", 0, fmt.Errorf("specified TTY and VT number do not match")
	}
	return "seat0", tty, uint32(v), nil
}

// CreateSessionWithPIDFD is CreateSession with the leader given as a
// pidfd, which pam_systemd has preferred since v254: a pid can be reused
// between the caller reading it and logind acting on it, a pidfd cannot.
// Same signature as systemd's (uhsssssussbsst + properties); flags must be
// 0, as there. The pid is read from the pidfd and the session then goes the
// way of CreateSession, whose leader watch opens its own pidfd; the pidfd is
// asked once more at the end. While it names the same pid the process has
// not been reaped, so the number was its own all along.
func (m *manager) CreateSessionWithPIDFD(
	sender dbus.Sender,
	uid uint32,
	pidfd dbus.UnixFD,
	service, sessionType, sessionClass, desktop string,
	seatID string,
	vtnr uint32,
	tty, display string,
	remote bool,
	remoteUser, remoteHost string,
	flags uint64,
	properties []Property,
) (string, dbus.ObjectPath, string, dbus.UnixFD, uint32, string, uint32, bool, *dbus.Error) {
	// The connection closes pidfd once the reply is sent
	// (dbusservice.CloseReceivedFDs); closing it here as well could close
	// a descriptor that has since taken its number.
	if err := m.authorize(sender, noGoodUser, "CreateSessionWithPIDFD"); err != nil {
		return "", "", "", -1, 0, "", 0, false, err
	}
	invalid := func(msg string) (string, dbus.ObjectPath, string, dbus.UnixFD, uint32, string, uint32, bool, *dbus.Error) {
		return "", "", "", -1, 0, "", 0, false,
			dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{msg})
	}
	if flags != 0 {
		return invalid("Flags must be zero.")
	}
	pid, err := pidFromPidfd(int(pidfd))
	if err != nil {
		return "", "", "", -1, 0, "", 0, false, errnoError(err, "leader PIDFD")
	}
	if pid == 1 || pid == uint32(os.Getpid()) {
		return invalid("Invalid leader PID")
	}
	id, path, runtime, fifo, ruid, rseat, rvt, existing, derr := m.CreateSession(sender, uid, pid,
		service, sessionType, sessionClass, desktop,
		seatID, vtnr, tty, display, remote, remoteUser, remoteHost, properties)
	if derr == nil && !leaderStillPinned(int(pidfd), pid) {
		// The number may be another process's by now, and what was moved
		// into the scope with it: ended without KillUserProcesses.
		m.dbgf("CreateSessionWithPIDFD %s: leader %d exited while the session was made; ending it", id, pid)
		_ = m.endSession(id, true)
		return "", "", "", -1, 0, "", 0, false, errLeaderExited(pid)
	}
	return id, path, runtime, fifo, ruid, rseat, rvt, existing, derr
}

// CreateSession — org.freedesktop.login1.Manager.CreateSession.
// Signature matches elogind's introspection verbatim so pam_elogind
// (or pam_systemd) can invoke it unchanged. Returns the wire tuple
// with a placeholder fd where the session FIFO used to be (see sessionFD).
//
// The leading `dbus.Sender` argument is godbus's magic-value injection
// mechanism: at dispatch time it receives the caller's bus name so we
// can resolve pid=0 (the systemd convention meaning "use my PID") to
// the process the bus daemon names (callerProc).
// Without this fallback pam_elogind's usual invocation lands with
// leader_pid=0, no cgroup migration happens, and every downstream
// PID→session lookup fails.
//
// properties carries the session's resource limits (MemoryMax, TasksMax,
// CPUWeight, IOWeight, RuntimeMaxUSec), as pam_systemd sends them;
// limits.go checks them and applies them to the session's scope.
func (m *manager) CreateSession(
	sender dbus.Sender,
	uid, pid uint32,
	service, sessionType, sessionClass, desktop string,
	seatID string,
	vtnr uint32,
	tty, display string,
	remote bool,
	remoteUser, remoteHost string,
	properties []Property,
) (
	sessionIDOut string,
	objectPathOut dbus.ObjectPath,
	runtimePathOut string,
	fifoFdOut dbus.UnixFD,
	uidOut uint32,
	seatIDOut string,
	vtnrOut uint32,
	existing bool,
	dbErr *dbus.Error,
) {
	// Root only: pam_slinit calls it from the login process, as root. The
	// bus policy says the same, but the daemon no longer relies on it.
	if err := m.authorize(sender, noGoodUser, "CreateSession"); err != nil {
		return "", "", "", -1, 0, "", 0, false, err
	}
	// The leader is held for as long as the session is being made, as in
	// CreateSessionWithPIDFD: the caller waits for the answer, so a pid it
	// gives is still the leader's here.
	leader := holdPID(pid)
	defer func() { leader.Close() }()
	rec, derr := m.createSession(sessionRequest{
		UID: uid, PID: pid,
		Service: service, Type: sessionType, Class: sessionClass, Desktop: desktop,
		Seat: seatID, VTNr: vtnr, TTY: tty, Display: display,
		Remote: remote, RemoteUser: remoteUser, RemoteHost: remoteHost,
		Properties: properties,
		// pid=0 → resolve via D-Bus caller. systemd/elogind's convention.
		callerPID: func() (uint32, bool) {
			if sender == "" {
				return 0, false
			}
			var err error
			if leader, err = m.callerProc(string(sender)); err == nil && !leader.held {
				leader = holdPID(leader.pid)
			}
			return leader.pid, err == nil
		},
	})
	if derr != nil {
		return "", "", "", -1, 0, "", 0, false, derr
	}
	if !leader.stillThere() {
		// As in CreateSessionWithPIDFD: the number may be another
		// process's by now, and what was moved into the scope with it.
		m.dbgf("CreateSession %s: leader %d exited while the session was made; ending it", rec.ID, leader.pid)
		_ = m.endSession(rec.ID, true)
		return "", "", "", -1, 0, "", 0, false, errLeaderExited(leader.pid)
	}
	// The session ends with its leader (watchSessionLeader) or an
	// explicit ReleaseSession; the fd slot is a placeholder, as in
	// systemd since v258 (see sessionFD).
	return rec.ID, sessionPath(rec.ID), rec.RuntimePath, sessionFD(),
		rec.UserID, rec.SeatID, rec.VTNr, false, nil
}

// sessionRequest is what a CreateSession asks for, over D-Bus or Varlink
// (varlinklogin.go); both go through createSession.
type sessionRequest struct {
	UID, PID                      uint32
	Service, Type, Class, Desktop string
	Seat                          string
	VTNr                          uint32
	TTY, Display                  string
	Remote                        bool
	RemoteUser, RemoteHost        string
	Properties                    []Property
	ExtraDeviceAccess             []string
	// callerPID stands in for a PID of 0, D-Bus's "the caller". Asked
	// before sessionMu is taken; nil leaves a 0 as it is.
	callerPID func() (uint32, bool)
}

// createSession checks a request and makes the session: the caller has
// been authorized by its transport. Its errors are D-Bus errors, which
// the Varlink server translates (varlinkCreateError).
func (m *manager) createSession(req sessionRequest) (SessionRecord, *dbus.Error) {
	uid, pid := req.UID, req.PID
	service, sessionType, sessionClass, desktop := req.Service, req.Type, req.Class, req.Desktop
	seatID, vtnr, tty, display := req.Seat, req.VTNr, req.TTY, req.Display
	remote, remoteUser, remoteHost := req.Remote, req.RemoteUser, req.RemoteHost
	properties := req.Properties
	var terr error
	if seatID, tty, vtnr, terr = seatFromTTY(seatID, tty, vtnr); terr != nil {
		return SessionRecord{}, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{terr.Error()})
	}
	if derr := checkCreateSessionArgs(uid, sessionType, sessionClass, desktop, seatID, vtnr); derr != nil {
		return SessionRecord{}, derr
	}
	sessionType, sessionClass = defaultTypeClass(sessionType, sessionClass, tty, display)
	// Neither PID 1 nor this daemon leads a session: either would be
	// moved into the session's scope, and ending the session would then
	// kill it. systemd-logind refuses both (pidref_is_self).
	if pid == 1 || (pid != 0 && pid == uint32(os.Getpid())) {
		return SessionRecord{}, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{"Invalid leader PID"})
	}
	// Checked before anything is made, so a refusal leaves nothing
	// behind, not even a used session id.
	limits, lerr := parseSessionLimits(properties)
	if lerr != nil {
		return SessionRecord{}, lerr
	}
	// A round trip to the bus daemon, so not under sessionMu: a daemon
	// that stopped answering would hold every session operation with it
	// (busemit.go).
	// A caller whose pid cannot be learnt gets no session, as
	// systemd-logind refuses it (bus_query_sender_pidref failing): a
	// session without a leader is watched by nothing, so nothing would
	// ever end it, and it could still become the seat's active one.
	if pid == 0 && req.callerPID != nil {
		callerPID, ok := req.callerPID()
		if !ok || callerPID == 0 {
			return SessionRecord{}, dbus.NewError("org.freedesktop.DBus.Error.Failed",
				[]any{"Failed to determine the caller's PID"})
		}
		pid = callerPID
	}
	m.dbgf("CreateSession uid=%d leader=%d(%s) service=%q type=%q class=%q seat=%q vtnr=%d",
		uid, pid, procComm(pid), service, sessionType, sessionClass, seatID, vtnr)
	m.releaseEndedOnVT(seatID, vtnr, sessionClass)
	sessionMu.Lock()
	defer sessionMu.Unlock()

	// Refused as systemd-logind refuses them (logind-dbus.c, 87da7901bb),
	// for the same reasons; see busyReason.
	records := loadSessionRecords()
	if why := busyReason(pid, seatID, vtnr, sessionClass, records); why != "" {
		m.dbgf("CreateSession uid=%d leader=%d refused: %s", uid, pid, why)
		return SessionRecord{}, dbus.NewError("org.freedesktop.login1.SessionBusy", []any{why})
	}
	// SessionsMax=, checked after the busy reasons as systemd does
	// (manager_create_session). Counted under sessionMu, which every
	// session creation holds until its record is written, so two
	// callers cannot both take the last slot.
	if limit := m.buttonCfg().SessionsMax; uint64(len(records)) >= limit {
		m.dbgf("CreateSession uid=%d leader=%d refused: %d sessions, SessionsMax=%d", uid, pid, len(records), limit)
		return SessionRecord{}, dbus.NewError("org.freedesktop.DBus.Error.LimitsExceeded", []any{
			fmt.Sprintf("Maximum number of sessions (%d) reached, refusing further sessions.", limit)})
	}

	// Nobody to lead the session, and nothing to move into its scope.
	if leaderExited(SessionRecord{LeaderPID: pid}) {
		return SessionRecord{}, errLeaderExited(pid)
	}

	id, err := nextSessionID()
	if err != nil {
		return SessionRecord{}, errnoError(err, "session id")
	}

	// Session scope layout — Void's libelogind (bundled with the
	// distro's polkit, xfce-polkit, gnome-shell, etc.) does *not*
	// parse systemd's canonical /user.slice/user-<uid>.slice/session-
	// <id>.scope hierarchy: sd_pid_get_session takes the FIRST cgroup
	// path component after root and returns it verbatim. Elogind
	// itself places sessions at /c<N>, so we do the same. A future
	// distro shipping upstream systemd's libsystemd would parse the
	// nested layout — for now we optimise for Void, which is where
	// slinit-logind cutover happens.
	//
	// User slice tracked separately for future extension (per-user
	// accounting via memory.max on user-<uid>.slice), but the session
	// leader lives directly under /<id>.
	sessionScope := sessionScopePath(id)
	userSlice := fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice", uid)
	runtimePath := fmt.Sprintf("/run/user/%d", uid)

	if err := ensureCgroup(userSlice); err != nil {
		return SessionRecord{}, cgroupSetupError("user slice", err)
	}
	if err := ensureCgroup(sessionScope); err != nil {
		return SessionRecord{}, cgroupSetupError("session scope", err)
	}
	// The limits go in while the scope is still empty. One the kernel
	// will not take is logged and the rest hold (applySessionLimits).
	for _, err := range applySessionLimits(sessionScope, limits) {
		fmt.Fprintf(os.Stderr, "slinit-logind: session %s: a resource limit does not hold: %v\n", id, err)
	}
	// Runtime dir: mode 0700, owned by the target uid. First session
	// for the user creates it; subsequent sessions reuse it — safe
	// because chown is a no-op when the owner already matches. Also
	// enforce the parent /run/user is 0755 root:root so downstream
	// user processes can traverse into their own runtime dir —
	// without this XDG_RUNTIME_DIR-based clients (dbus, iceauth,
	// portals) fail with EACCES on the parent lookup, and every
	// desktop session comes up broken (no menus, no notifications,
	// no polkit agent).
	//
	// The user's first session mounts a tmpfs of its own there, as
	// systemd-logind does (makeRuntimeDir).
	_ = os.MkdirAll("/run/user", 0755)
	_ = os.Chmod("/run/user", 0755)
	rtSize, rtInodes := m.runtimeDirLimits()
	makeRuntimeDir(runtimePath, uid, !fileExists(userFile(uid)), rtSize, rtInodes)

	rec := SessionRecord{
		ID:          id,
		UserID:      uid,
		UserName:    lookupUsername(uid),
		LeaderPID:   pid,
		SeatID:      seatID,
		VTNr:        vtnr,
		TTY:         tty,
		Display:     display,
		Remote:      remote,
		RemoteHost:  remoteHost,
		RemoteUser:  remoteUser,
		Service:     service,
		Type:        sessionType,
		Class:       sessionClass,
		Desktop:     desktop,
		Scope:       sessionScope,
		RuntimePath: runtimePath,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339Nano),
		CreatedMono: monotonicUSec(),

		ExtraDeviceAccess: req.ExtraDeviceAccess,
		LeaderPIDFDID:     pidfdID(pid),
		Audit:             auditSessionOf(pid),
	}
	if !limits.empty() {
		if limits.RuntimeMaxUSec != nil {
			limits.RuntimeDeadline = runtimeDeadline(monotonicUSec(), *limits.RuntimeMaxUSec)
		}
		rec.Limits = &limits
	}
	// Before the leader is moved: without a record nothing would watch
	// it, nor remove its scope.
	if err := writeJSONAtomic(sessionFile(id), rec); err != nil {
		m.removeScope(sessionScope)
		return SessionRecord{}, errnoError(err, "session record")
	}

	// The leader is the PAM process, and everything the session will run
	// is forked from it afterwards: cgroup membership is inherited at
	// fork. It alone is moved. The processes above it are not the
	// session's: they are what started the login, a display manager or
	// sshd, and would end with the session.
	if !m.moveLeader(sessionScope, pid) && leaderExited(rec) {
		_ = os.Remove(sessionFile(id))
		sessionRecords.forget(sessionFile(id))
		m.removeScope(sessionScope)
		return SessionRecord{}, errLeaderExited(pid)
	}

	m.openedInFront(rec)
	// Compat: libelogind/libsystemd clients (polkitd, PAM helpers,
	// sd_pid_get_session, etc.) read state directly from
	// /run/systemd/sessions/<id> in shell-variable format. Without
	// this file polkitd's sd_login_monitor_new() fails with -ENOENT,
	// polkitd exits, and every desktop authorisation prompt loses
	// its agent. Written alongside the JSON canonical form.
	_ = writeCompatSession(rec)

	// Ensure user record exists so ListUsers reflects the login. First
	// session for the user also mints the per-user D-Bus object.
	userRec := UserRecord{
		UID:         uid,
		Name:        rec.UserName,
		Slice:       userSlice,
		RuntimePath: runtimePath,
		CreatedAt:   rec.CreatedAt,
		CreatedMono: rec.CreatedMono,
	}
	// A user who is here already, with another session, lingering or
	// closing, is the same user still: the time they came stays.
	firstSessionForUser := !fileExists(userFile(uid))
	var known UserRecord
	if !firstSessionForUser && readJSON(userFile(uid), &known) && known.CreatedAt != "" {
		userRec.CreatedAt, userRec.CreatedMono = known.CreatedAt, known.CreatedMono
	}
	_ = writeJSONAtomic(userFile(uid), userRec)

	// Register per-object D-Bus surfaces so `loginctl show-session`
	// and per-object method calls (Terminate, Activate, Lock/Unlock,
	// TakeControl, ...) resolve. Also fires SessionNew (and UserNew
	// when applicable) so subscribers get the same wake-up systemd
	// delivers.
	if m.conn != nil {
		// UserNew first, as in systemd and elogind: a client that is told of
		// a session can count on its user. The user's Display names the
		// session, so that is on the bus by then.
		m.exportSessionObject(rec)
		if firstSessionForUser {
			m.registerUserObject(userRec)
		}
		m.announceSession(rec)
	}
	// seat0's Sessions list grows, and ActiveSession moves if the new
	// session is already on the foreground VT.
	m.refreshActiveLocked()

	// The user's service manager, if the system has one (usermanager.go);
	// a stop still waiting from their last logout is called off.
	if wantsUserManager(sessionClass, sessionType, uid) {
		m.startUserManager(uid, rec.UserName)
	}

	// Reap the session when its leader dies. pam_close_session calls
	// ReleaseSession on a clean logout, but a crashed greeter or a
	// SIGKILLed session never gets there, and the stale record then
	// blocks the display manager from starting a replacement.
	m.watchSessionLeader(id, pid, rec.LeaderPIDFDID)
	if limits.RuntimeDeadline != 0 {
		m.armRuntimeMax(id, limits.RuntimeDeadline)
	}

	return rec, nil
}

// errLeaderExited refuses a session whose leader is gone, as systemd-logind
// does when it cannot get a pidfd of it.
func errLeaderExited(pid uint32) *dbus.Error {
	return errnoError(unix.ESRCH, fmt.Sprintf("leader %d", pid))
}

// moveLeader moves a session's leader into its scope, and reports whether
// it is there. A successful write proves nothing — the kernel accepts a
// cgroup.procs write for a pid that has exited — so the leader's own
// cgroup is read back.
func (m *manager) moveLeader(scope string, pid uint32) bool {
	werr := os.WriteFile(scope+"/cgroup.procs", []byte(strconv.FormatUint(uint64(pid), 10)), 0644)
	now := procCgroup(pid)
	landed := now == "/"+filepath.Base(scope)
	m.dbgf("cgroup %s <- leader pid=%d (comm=%q) write=%v landed=%v now=%s",
		filepath.Base(scope), pid, procComm(pid), werr, landed, now)
	if !landed {
		fmt.Fprintf(os.Stderr, "slinit-logind: cgroup.procs %s: the leader, pid %d, is not in it (write: %v)\n", scope, pid, werr)
	}
	return landed
}

// ReleaseSession is the pam_close_session hook. Tear down the JSON
// record + fifo + cgroup scope. The scope usually still holds the
// caller, the session's leader, and is removed once it has emptied
// (scopereaper.go).
// ReleaseSession is for the session itself (pam_slinit at logout, from
// inside it) or root. systemd-logind refuses any other caller with the
// same error.
//
// The caller is held by a pidfd where the bus daemon gives one
// (callerProc). Elsewhere its session is found by its pid, which can be
// reused between the bus naming it and the lookup. So the session must also
// be the caller's user's own: a reused pid can then only release a session
// of the same user.
//
// "", "self" and "auto" name the caller's own session, never its user's
// display session: that one is not the caller's to release.
func (m *manager) ReleaseSession(sender dbus.Sender, id string) *dbus.Error {
	switch id {
	case "", "self", "auto":
		own, ok := callerOwnSession(m, sender)
		if !ok {
			return dbus.NewError("org.freedesktop.login1.NoSessionForPID",
				[]any{"Caller does not belong to any known session"})
		}
		id = own.ID
	}
	if err := m.authorize(sender, noGoodUser, "ReleaseSession"); err != nil {
		own, ok := callerOwnSession(m, sender)
		uid, uerr := senderUID(m, sender)
		if !ok || own.ID != id || uerr != nil || own.UserID != uid {
			return errAccessDenied("Refused to release session, since it doesn't match the one of the client")
		}
	}
	return m.releaseSession(id)
}

// callerOwnSession is the session of the calling process; a variable so
// tests can stand in for the bus daemon and /proc.
var callerOwnSession = func(m *manager, sender dbus.Sender) (SessionRecord, bool) {
	return m.resolveAlias(sender, "self")
}

// releaseSession is ReleaseSession without the check, for slinit-logind's
// own paths: a leader exiting, records left from before a restart, and the
// Terminate calls once they have been authorized.
func (m *manager) releaseSession(id string) *dbus.Error {
	return m.endSession(id, false)
}

// endSession is releaseSession; stopped says the scope has already been
// stopped (TerminateSession), so KillUserProcesses= has nothing to add.
func (m *manager) endSession(id string, stopped bool) *dbus.Error {
	if !validSessionID(id) {
		return errBadSessionID(id)
	}
	sessionMu.Lock()
	defer sessionMu.Unlock()
	m.stopLeaderWatch(id)
	m.stopRuntimeMax(id)

	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) {
		return errNoSuchSession(id)
	}
	// KillUserProcesses=: what is still in the scope goes with the
	// session, as on TerminateSession (cleanup.go).
	// The user's record decides first (killProcesses), as in systemd.
	cfg := m.buttonCfg()
	kill := loadUserRecord(rec.UserName, rec.UserID).kill(cfg.shallKill(rec.UserName))
	if !stopped && kill && len(scopeProcs(rec.Scope)) > 0 {
		fmt.Fprintf(os.Stderr, "slinit-logind: session %s of %s ended, stopping what is left in it (KillUserProcesses)\n",
			rec.ID, rec.UserName)
		m.stopScope(rec)
	}
	// Our own record last: a daemon killed in between finds it at the next
	// start and ends the session again as soon as its leader has gone,
	// where nothing would ever look for a compat record left alone.
	_ = os.Remove(fifoPath(id)) // left by a slinit-logind before 3.16
	_ = os.Remove(compatSessionFile(id))
	_ = os.Remove(sessionFile(id))
	sessionRecords.forget(sessionFile(id))
	endedInFront(id)
	m.removeScope(rec.Scope) // now, or once its last process has gone
	// Drop the per-Session D-Bus object + fire SessionRemoved.
	if m.conn != nil {
		m.unregisterSessionObject(id)
	}
	m.forgetIdle(id)
	// If no more sessions for the user, drop the user record + try
	// to remove the user slice (again EBUSY tolerated) + unregister
	// the per-User D-Bus object.
	if !userHasOtherSessionsLocked(rec.UserID, id) {
		userSlice := fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice", rec.UserID)
		_ = os.Remove(userSlice)
		// The user's last session: their IPC goes too, if asked, unless
		// they linger or are a system user (systemd's user_finalize).
		if cfg.RemoveIPC && rec.UserID > systemUIDMax && !userLingers(rec.UserName) {
			go m.removeIPCAfterLogout(rec.UserID)
		}
		// The user stays while they linger, and for UserStopDelaySec
		// otherwise, "closing", as their service manager does
		// (usermanager.go).
		m.userLastSessionGoneLocked(rec.UserID, rec.UserName)
	}
	// Devices the session's compositor was handed: close our copies so
	// DRM master goes back to the pool for the next session.
	// The VT of a controller that went away with its session while no
	// daemon ran is not held, and nobody else puts it back.
	restoreLeftVT(rec, 0)
	endControl(id)
	// The user and seat records list sessions, so removing one has to
	// rewrite them — otherwise sd_uid_get_sessions() keeps handing out
	// a session id whose files are already gone. Same for the seat's
	// D-Bus Sessions / ActiveSession.
	m.refreshActiveLocked()
	return nil
}

// runtimeDirFallback logs, once, that runtime directories could not be
// given a tmpfs of their own.
var runtimeDirFallback sync.Once

// makeRuntimeDir prepares the user's runtime directory. On the user's
// first session it mounts a tmpfs there, as systemd-logind does
// (user-runtime-dir.c): mode 0700, owned by the user, nodev, nosuid,
// capped at the RuntimeDirectorySize and RuntimeDirectoryInodesMax the
// Manager advertises. A plain directory on /run let any user who could
// log in fill /run, which holds the sockets, pid files and credentials
// of PID 1 and every system service.
//
// A directory that is already a mount point is left as it is, and so is
// one of a user with sessions already open, or one that is not empty: a
// session that predates this slinit-logind, or a user instance that
// outlives its sessions (turnstile, slinit -u), keeps its sockets in the
// plain directory, and a mount over it would hide them. Where the mount
// is refused (no CAP_SYS_ADMIN in a container) it stays a plain
// directory, as before.
//
// Unlike systemd-logind, the directory is not removed at the user's last
// logout: a user instance running past the last session still uses it
// (one started another way, or the user-manager service, which outlives the
// session by UserStopDelaySec and a lingering user's for good). The
// tmpfs stays mounted, capped, until reboot.
func makeRuntimeDir(path string, uid uint32, first bool, size, inodes uint64) {
	if err := os.MkdirAll(path, 0700); err != nil {
		return
	}
	if first && !isMountPoint(path) && dirEmpty(path) {
		opts := fmt.Sprintf("mode=0700,uid=%d,gid=%d,size=%d,nr_inodes=%d",
			uid, lookupGID(uid), size, inodes)
		err := unix.Mount("tmpfs", path, "tmpfs", unix.MS_NODEV|unix.MS_NOSUID, opts)
		if err == nil {
			return
		}
		runtimeDirFallback.Do(func() {
			fmt.Fprintf(os.Stderr, "slinit-logind: cannot mount a tmpfs on %s: %v; user runtime directories stay plain directories on /run\n", path, err)
		})
	}
	_ = chownRuntimeDir(path, int(uid), int(lookupGID(uid)))
}

// chownRuntimeDir is os.Chown, replaceable in tests.
var chownRuntimeDir = os.Chown

// dirEmpty reports whether the directory at path has no entries.
func dirEmpty(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	names, _ := f.Readdirnames(1)
	return len(names) == 0
}

// isMountPoint reports whether path is on a different filesystem from
// its parent.
func isMountPoint(path string) bool {
	var st, parent unix.Stat_t
	if unix.Lstat(path, &st) != nil || unix.Lstat(filepath.Dir(path), &parent) != nil {
		return false
	}
	return st.Dev != parent.Dev
}

// watchSessionLeader drops the session once its leader process exits.
//
// Nothing else does this. A session whose leader is gone used to stay
// registered forever, and the consequences were not subtle: gdm, seeing
// a greeter session still listed on seat0, refuses to start a new one,
// so a single crashed greeter wedges the display manager until the
// records are deleted by hand. elogind watches the leader's pidfd for
// exactly this reason.
//
// One goroutine per session, parked in the netpoller on the leader's
// pidfd (openPidWatch), so the watches cost no OS thread each. The pidfd
// is kept in m.leaderWatches until releaseSession closes it, which ends
// the wait: a session released while its leader lives on (a daemonised
// or nohup'd process) leaves nothing behind.
//
// want is the leader's pidfd inode from the record (LeaderPIDFDID), 0
// when there is none to check.
func (m *manager) watchSessionLeader(id string, leader uint32, want uint64) {
	if m.armLeaderWatch(id, leader, want) {
		go func() {
			m.dbgf("session %s: leader %d exited, releasing", id, leader)
			_ = m.releaseSession(id)
		}()
	}
}

// armLeaderWatch watches the session's leader, or reports it gone: no
// process by its number, or one that is not the process the record
// names. The number alone does not say which: a leader that exited
// while no slinit-logind ran freed it, and a process started since may
// hold it, which the session would then wait on until it exited. The
// check is made on the pidfd the watch then waits on, so the number
// cannot change hands in between.
func (m *manager) armLeaderWatch(id string, leader uint32, want uint64) (gone bool) {
	if leader == 0 {
		return false
	}
	f, err := openLeaderWatch(leader)
	if err != nil {
		// ESRCH means the leader was already gone when we looked,
		// which is a session to reap right now, not one to skip.
		// Anything else (no descriptor is free, say) means we
		// can't watch it now; it is tried again.
		// A kernel without pidfd_open (before 5.3) still says
		// whether the number is taken.
		if err != unix.ESRCH {
			if _, serr := os.Stat(fmt.Sprintf("/proc/%d", leader)); errors.Is(serr, os.ErrNotExist) {
				return true
			}
			m.dbgf("session %s: cannot watch leader %d: %v", id, leader, err)
			time.AfterFunc(leaderWatchRetry, func() { m.rewatchLeader(id, leader, want) })
			return false
		}
		return true
	}
	if want != 0 {
		if ino := pidWatchInode(f); ino != 0 && ino != want {
			f.Close()
			m.dbgf("session %s: pid %d is not its leader any more", id, leader)
			return true
		}
	}
	m.leaderMu.Lock()
	if m.leaderWatches == nil {
		m.leaderWatches = make(map[string]*os.File)
	}
	if old := m.leaderWatches[id]; old != nil {
		old.Close()
	}
	m.leaderWatches[id] = f
	m.leaderMu.Unlock()
	go func() {
		if err := waitPidWatch(f); err != nil {
			return // released: releaseSession closed the watch
		}
		m.dbgf("session %s: leader %d exited, releasing", id, leader)
		_ = m.releaseSession(id)
	}()
	return false
}

// openLeaderWatch is openPidWatch; tests replace it to fail.
var openLeaderWatch = openPidWatch

// leaderWatchRetry is how long after a leader could not be watched that is
// tried again; a variable for the tests.
var leaderWatchRetry = 5 * time.Second

// rewatchLeader watches a leader that could not be watched before, if the
// session is still there. Without it a session whose leader was killed stayed
// until the daemon was restarted. Under sessionMu, so that the session does
// not end in between and leave a watch behind.
func (m *manager) rewatchLeader(id string, leader uint32, want uint64) {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	if fileExists(sessionFile(id)) {
		m.watchSessionLeader(id, leader, want)
	}
}

// pidWatchInode is the watch's pidfd inode (pidfdInode), read without
// f.Fd(), which would take the descriptor out of the netpoller.
func pidWatchInode(f *os.File) uint64 {
	rc, err := f.SyscallConn()
	if err != nil {
		return 0
	}
	var ino uint64
	if rc.Control(func(fd uintptr) { ino = pidfdInode(int(fd)) }) != nil {
		return 0
	}
	return ino
}

// stopLeaderWatch closes the session's leader watch, ending its wait.
func (m *manager) stopLeaderWatch(id string) {
	m.leaderMu.Lock()
	f := m.leaderWatches[id]
	delete(m.leaderWatches, id)
	m.leaderMu.Unlock()
	if f != nil {
		f.Close()
	}
}

// reapDeadSessions drops any session whose leader is already gone, then
// arms a watcher on the rest. Called at startup so records that
// outlived a daemon restart (or a crash that skipped ReleaseSession)
// don't linger — the state lives in /run, so it survives us.
//
// A session with a stoppingNote was being ended when the last daemon did,
// which had not removed the record yet. It is ended now: left to its
// leader, it would stay for as long as that ignores SIGTERM, and what
// outlives the leader would be left running.
func (m *manager) reapDeadSessions() {
	for _, rec := range loadSessionRecords() {
		if scopeUnderCgroupFS(rec.Scope) && fileExists(stoppingNote(rec.Scope)) {
			m.dbgf("session %s: was being terminated, terminating it again", rec.ID)
			_ = m.terminateSession(rec.ID)
			continue
		}
		// A runtime limit counts on from where it was; releasing the
		// session below disarms it again.
		if rec.Limits != nil && rec.Limits.RuntimeDeadline != 0 {
			m.armRuntimeMax(rec.ID, rec.Limits.RuntimeDeadline)
		}
		if m.armLeaderWatch(rec.ID, rec.LeaderPID, rec.LeaderPIDFDID) {
			m.dbgf("session %s: leader %d gone at startup, releasing", rec.ID, rec.LeaderPID)
			_ = m.releaseSession(rec.ID)
		}
	}
}

// compatSessionFile returns the libelogind/libsystemd path where
// clients (polkitd, sd_pid_get_session, etc.) read session state via
// sd-login. Kept mirror-parallel to sessionFile so cleanup on
// ReleaseSession stays symmetric.
func compatSessionFile(id string) string { return filepath.Join(compatRoot, "sessions", id) }
func compatUserFile(uid uint32) string {
	return filepath.Join(compatRoot, "users", strconv.FormatUint(uint64(uid), 10))
}
func compatSeatFile(id string) string { return filepath.Join(compatRoot, "seats", id) }

// writeFileAtomic puts data at path the way a logind must for its
// readers: written beside it under a hidden name, then renamed over it.
//
// sd_login_monitor (libelogind's, libslinit-login's, systemd's) wakes
// only on IN_MOVED_TO and IN_DELETE in these directories, so a record
// written in place was never announced: polkit, accountsservice, mutter
// and pulseaudio learned of a session when it ended, not when it began
// or became active. A reader also never sees half a record. The ".#"
// prefix keeps the temporary file out of sd_get_sessions() and the
// other listings, which skip hidden names; the name is unique, so two
// writers of one record do not share a temporary file.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir, base := filepath.Split(path)
	f, err := os.CreateTemp(dir, ".#"+base+".")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		// CreateTemp makes the file 0600; the readers include the
		// session's own unprivileged processes.
		err = f.Chmod(perm)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// writeCompatSession writes /run/systemd/sessions/<id> in the
// shell-variable format libelogind (and any consumer of libsystemd's
// sd-login family) parses. Newlines separate KEY=VALUE pairs; no
// quoting is required for the simple types we track. Missing dir is
// created idempotently so a fresh boot doesn't need a separate
// tmpfiles run for /run/systemd/.
func writeCompatSession(rec SessionRecord) error {
	if err := writeCompatSessionFile(rec); err != nil {
		return err
	}
	// The per-user and per-seat records are aggregates over every live
	// session, so they can't be derived from the one being created.
	rewriteCompatAggregates()
	return nil
}

// writeCompatSessionFile renders the one session's record. Split out so
// a VT switch can rewrite ACTIVE/STATE for every session and then build
// the aggregates once.
func writeCompatSessionFile(rec SessionRecord) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# This is private data. Do not parse.\n")
	// Every string that came from the caller goes through
	// writeEnvAssignment (createargs.go), as systemd's session_save()
	// writes them: a newline in one must not become a line of its own.
	fmt.Fprintf(&b, "UID=%d\n", rec.UserID)
	writeEnvAssignment(&b, "USER", rec.UserName)
	fmt.Fprintf(&b, "ACTIVE=%d\n", boolInt(sessionIsActive(rec)))
	fmt.Fprintf(&b, "STATE=%s\n", sessionState(rec))
	fmt.Fprintf(&b, "REMOTE=%d\n", boolInt(rec.Remote))
	writeEnvAssignment(&b, "SEAT", rec.SeatID)
	writeEnvAssignment(&b, "TTY", rec.TTY)
	writeEnvAssignment(&b, "DISPLAY", rec.Display)
	writeEnvAssignment(&b, "REMOTE_HOST", rec.RemoteHost)
	writeEnvAssignment(&b, "REMOTE_USER", rec.RemoteUser)
	if rec.VTNr > 0 {
		fmt.Fprintf(&b, "VTNR=%d\n", rec.VTNr)
	}
	writeEnvAssignment(&b, "SERVICE", rec.Service)
	writeEnvAssignment(&b, "TYPE", rec.Type)
	writeEnvAssignment(&b, "CLASS", rec.Class)
	writeEnvAssignment(&b, "DESKTOP", rec.Desktop)
	// systemd writes LEADER= only for a session that has one; sd-login
	// reads a missing one as -ENODATA and 0 as -ERANGE.
	if rec.LeaderPID != 0 {
		fmt.Fprintf(&b, "LEADER=%d\n", rec.LeaderPID)
	}
	// AUDIT= only for a valid one, as systemd's session_save().
	if rec.Audit != 0 {
		fmt.Fprintf(&b, "AUDIT=%d\n", rec.Audit)
	}
	// Space-separated, as systemd's session_save() writes it and
	// sd_session_get_extra_device_access() splits it.
	writeEnvAssignment(&b, "EXTRA_DEVICE_ACCESS", strings.Join(rec.ExtraDeviceAccess, " "))
	// The creation time, not the write time: this file is rewritten on
	// every VT switch now, and the session did not start at each one.
	// In microseconds, as systemd's session_save() writes it and
	// sd_session_get_start_time() returns it: seconds read as a date in
	// January 1970. MONOTONIC= is left out rather than written as 0: there
	// is no monotonic start to give, and no sd-login call reads it.
	fmt.Fprintf(&b, "REALTIME=%d\n", sessionRealtime(rec))

	return writeCompatFile(compatSessionFile(rec.ID), []byte(b.String()))
}

// sessionRealtime is when the session was created, in microseconds since
// the epoch; now for a record whose time cannot be read.
func sessionRealtime(rec SessionRecord) int64 {
	if t, err := time.Parse(time.RFC3339, rec.CreatedAt); err == nil {
		return t.UnixMicro()
	}
	return time.Now().UnixMicro()
}

// loadSessionRecords reads every live session record off disk. The
// aggregates below need the whole set; there's no in-memory session
// table to consult (state lives in /run so it survives a daemon
// restart).
func loadSessionRecords() []SessionRecord {
	files, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*.json"))
	out := make([]SessionRecord, 0, len(files))
	for _, f := range files {
		var rec SessionRecord
		if readJSON(f, &rec) {
			out = append(out, rec)
		}
	}
	// Oldest first, which activeSessionOnSeat relies on to prefer the
	// newest: ids are "c<N>" from a counter, so a shorter id is an older
	// one, and the file names' plain order put c10 before c9.
	sort.Slice(out, func(i, j int) bool { return sessionIDLess(out[i].ID, out[j].ID) })
	return out
}

// sessionIDLess orders session ids by creation: by length, then
// lexically, which for "c<N>" (and bare decimals) is numeric order.
func sessionIDLess(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

// rewriteCompatAggregates rebuilds /run/systemd/users/<uid> and
// /run/systemd/seats/<id> from the full set of live sessions.
//
// These files are not decoration. sd_uid_get_sessions() — which is how
// mutter finds its session when sd_pid_get_session() comes up empty —
// reads nothing but the SESSIONS / ACTIVE_SESSIONS / ONLINE_SESSIONS
// arrays out of the user file. An earlier revision wrote only
// NAME/STATE/RUNTIME there, so the lookup returned zero sessions and
// gnome-shell died with "Failed to find any matching session" even
// though the session existed and the leader was correctly placed in
// its cgroup.
//
// The seat file has the mirror-image hazard: writing it per-session
// clobbered the CAN_TTY / CAN_GRAPHICAL / IS_SEAT0 flags that
// ensureSeat had put there at startup, so sd_seat_can_graphical()
// started answering "no" the moment the first session was created.
// Everything is rewritten together here, from one source of truth.
//
// Activity comes from the foreground VT (vt.go): ACTIVE_SESSIONS and the
// seat's ACTIVE= list only the session on it, while SESSIONS and
// ONLINE_SESSIONS keep listing everything.
func rewriteCompatAggregates() {
	_ = os.MkdirAll(filepath.Join(compatRoot, "users"), 0755)
	_ = os.MkdirAll(filepath.Join(compatRoot, "seats"), 0755)

	sessions := loadSessionRecords()

	byUID := map[uint32][]SessionRecord{}
	bySeat := map[string][]SessionRecord{}
	for _, rec := range sessions {
		byUID[rec.UserID] = append(byUID[rec.UserID], rec)
		if rec.SeatID != "" {
			bySeat[rec.SeatID] = append(bySeat[rec.SeatID], rec)
		}
	}

	users := loadUserRecords()
	came := make(map[uint32]string, len(users))
	for _, ur := range users {
		came[ur.UID] = ur.CreatedAt
	}
	for uid, recs := range byUID {
		var ids, activeIDs, seats, activeSeats []string
		for _, r := range recs {
			ids = append(ids, r.ID)
			if sessionIsActive(r) {
				activeIDs = append(activeIDs, r.ID)
				if r.SeatID != "" {
					activeSeats = append(activeSeats, r.SeatID)
				}
			}
			if r.SeatID != "" {
				seats = append(seats, r.SeatID)
			}
		}
		seats, activeSeats = uniqueStrings(seats), uniqueStrings(activeSeats)

		var u strings.Builder
		fmt.Fprintf(&u, "# This is private data. Do not parse.\n")
		writeEnvAssignment(&u, "NAME", recs[0].UserName)
		fmt.Fprintf(&u, "STATE=%s\n", userState(recs, uid, userLingers(recs[0].UserName)))
		fmt.Fprintf(&u, "STOPPING=no\n")
		writeEnvAssignment(&u, "RUNTIME", recs[0].RuntimePath)
		// When the user came online, as systemd's user_save() writes it:
		// sd_uid_get_login_time() reads it. That is the user's own time,
		// the Timestamp of their object, and stays when the session they
		// came with ends; their earliest session's for want of a record.
		first := sessionRealtime(recs[0])
		for _, r := range recs[1:] {
			if t := sessionRealtime(r); t < first {
				first = t
			}
		}
		if t, err := time.Parse(time.RFC3339, came[uid]); err == nil {
			first = t.UnixMicro()
		}
		fmt.Fprintf(&u, "REALTIME=%d\n", first)
		if d, ok := displaySessionIn(recs, uid); ok {
			fmt.Fprintf(&u, "DISPLAY=%s\n", d.ID)
		}
		fmt.Fprintf(&u, "SESSIONS=%s\n", strings.Join(ids, " "))
		fmt.Fprintf(&u, "ACTIVE_SESSIONS=%s\n", strings.Join(activeIDs, " "))
		fmt.Fprintf(&u, "ONLINE_SESSIONS=%s\n", strings.Join(ids, " "))
		fmt.Fprintf(&u, "SEATS=%s\n", strings.Join(seats, " "))
		fmt.Fprintf(&u, "ACTIVE_SEATS=%s\n", strings.Join(activeSeats, " "))
		fmt.Fprintf(&u, "ONLINE_SEATS=%s\n", strings.Join(seats, " "))
		_ = writeCompatFile(compatUserFile(uid), []byte(u.String()))
	}
	// A user with no session who is still there — lingering, or closing
	// within UserStopDelaySec — has a record too, as systemd's user_save
	// writes it: no session lists, and REALTIME when the user appeared.
	for _, ur := range users {
		if _, ok := byUID[ur.UID]; ok {
			continue
		}
		var u strings.Builder
		fmt.Fprintf(&u, "# This is private data. Do not parse.\n")
		writeEnvAssignment(&u, "NAME", ur.Name)
		fmt.Fprintf(&u, "STATE=%s\n", userState(nil, ur.UID, userLingers(ur.Name)))
		fmt.Fprintf(&u, "STOPPING=no\n")
		writeEnvAssignment(&u, "RUNTIME", ur.RuntimePath)
		if t, err := time.Parse(time.RFC3339, ur.CreatedAt); err == nil {
			fmt.Fprintf(&u, "REALTIME=%d\n", t.UnixMicro())
		}
		_ = writeCompatFile(compatUserFile(ur.UID), []byte(u.String()))
	}

	// Every registered seat, not just the ones with sessions — a seat
	// with no session still has to advertise its capabilities or gdm
	// won't spawn a greeter on it.
	seatFiles, _ := filepath.Glob(filepath.Join(stateRoot, "seats", "*.json"))
	seatUsers := make(map[string]int64, len(seatFiles))
	for _, f := range seatFiles {
		id := strings.TrimSuffix(filepath.Base(f), ".json")
		uid, has := writeCompatSeat(id, bySeat[id])
		seatUsers[id] = seatWant(uid, has)
	}
	// Give the seats' devices to whoever is at them, and the xaccess
	// devices to the sessions that asked for them (uaccess.go). After
	// the records, so a device udev adds meanwhile is not missed: the
	// hotplug helper reads the records.
	applyDeviceAccess(seatUsers, sessionGrants(sessions), true)
}

// writeCompatSeat renders /run/systemd/seats/<id>. Field set and order
// follow elogind's seat_save(). It returns the seat's active user, has
// false when there is none.
func writeCompatSeat(id string, sessions []SessionRecord) (uid uint32, has bool) {
	var s strings.Builder
	fmt.Fprintf(&s, "# This is private data. Do not parse.\n")
	fmt.Fprintf(&s, "IS_SEAT0=%d\n", boolInt(id == "seat0"))
	fmt.Fprintf(&s, "CAN_MULTI_SESSION=1\n")
	fmt.Fprintf(&s, "CAN_TTY=%d\n", boolInt(seatCanTTY(id)))
	fmt.Fprintf(&s, "CAN_GRAPHICAL=%d\n", boolInt(seatCanGraphical(id)))
	active, hasActive := SessionRecord{}, false
	if len(sessions) > 0 {
		active, hasActive = activeSessionOnSeat(sessions, id)
	}
	if len(sessions) > 0 {
		// The session on the foreground VT; none when that VT has no
		// session (a bare text console), as in elogind.
		if hasActive {
			fmt.Fprintf(&s, "ACTIVE=%s\n", active.ID)
			fmt.Fprintf(&s, "ACTIVE_UID=%d\n", active.UserID)
		}

		ids := make([]string, 0, len(sessions))
		uids := make([]string, 0, len(sessions))
		for _, r := range sessions {
			ids = append(ids, r.ID)
			uids = append(uids, strconv.FormatUint(uint64(r.UserID), 10))
		}
		fmt.Fprintf(&s, "SESSIONS=%s\n", strings.Join(ids, " "))
		fmt.Fprintf(&s, "UIDS=%s\n", strings.Join(uids, " "))
	}
	_ = writeCompatFile(compatSeatFile(id), []byte(s.String()))
	return active.UserID, hasActive
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// fileExists is a tiny predicate used to gate first-session-for-user
// per-object registration. Kept lightweight — a single stat call.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// ActivateSession brings a session to the foreground by switching to
// its VT. Its Active property then follows from the switch, through
// watchActiveVT — the method does not set it directly, so a switch that
// the kernel refuses cannot leave a session claiming to be in front.
//
// This is what GDM calls when a user session ends and it re-uses the
// running greeter, via ActivateSessionOnSeat. It used to be a no-op.
// The caller must pass mayChvt.
func (m *manager) ActivateSession(sender dbus.Sender, msg dbus.Message, id string) *dbus.Error {
	id, derr := m.namedSession(sender, id)
	if derr != nil {
		return derr
	}
	if !validSessionID(id) {
		return errBadSessionID(id)
	}
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) {
		return errNoSuchSession(id)
	}
	return m.activateIfAllowed(sender, msg, rec, "ActivateSession")
}

// ActivateSessionOnSeat is ActivateSession with the seat checked, as in
// systemd: activating a session through a seat it is not on is refused.
func (m *manager) ActivateSessionOnSeat(sender dbus.Sender, msg dbus.Message, id, seat string) *dbus.Error {
	id, derr := m.namedSession(sender, id)
	if derr != nil {
		return derr
	}
	if !validSessionID(id) || !fileExists(sessionFile(id)) {
		return errBadSessionID(id)
	}
	if seat, derr = m.namedSeat(sender, seat); derr != nil {
		return derr
	}
	return m.activateOnSeat(sender, msg, id, seat, "ActivateSessionOnSeat")
}

// activateOnSeat activates a session through seat, the one it must be on.
func (m *manager) activateOnSeat(sender dbus.Sender, msg dbus.Message, id, seat, what string) *dbus.Error {
	if !validSessionID(id) {
		return errBadSessionID(id)
	}
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) {
		return errNoSuchSession(id)
	}
	if rec.SeatID != seat {
		return errNotOnSeat(id, seat)
	}
	return m.activateIfAllowed(sender, msg, rec, what)
}

func errNotOnSeat(id, seat string) *dbus.Error {
	return dbus.NewError("org.freedesktop.login1.SessionNotOnSeat",
		[]any{fmt.Sprintf("Session %s not on seat %s", id, seat)})
}

// activateIfAllowed activates rec's session if the caller may switch its
// seat's VT. The session is read again after that, as polkit may have
// prompted: only the one asked about, still on that seat, comes to the front.
// One with no seat, or in front already of a seat without VTs, has nothing
// to bring there (activateSession), and nobody is asked for a password for
// that.
func (m *manager) activateIfAllowed(sender dbus.Sender, msg dbus.Message, rec SessionRecord, what string) *dbus.Error {
	prompt := dbusservice.MayPrompt(msg, false) && rec.SeatID != "" && (rec.VTNr != 0 || !inFront(rec.ID))
	if err := m.mayChvt(sender, rec.SeatID, what, prompt); err != nil {
		return err
	}
	now, err := sessionStill(rec)
	if err != nil {
		return err
	}
	if now.SeatID != rec.SeatID {
		return errNotOnSeat(rec.ID, rec.SeatID)
	}
	return m.activateSession(now)
}

// LockSession / UnlockSession emit the Lock / Unlock signal on the
// session's object. The signal is the whole point of these methods —
// they don't lock anything themselves, they tell whoever owns the
// screen to.
//
// Returning success without emitting left the desktop wedged on a
// locked screen. GDM calls Manager.UnlockSession once it has
// reauthenticated the user; gnome-shell's screenShield lifts the
// shield only from the resulting Unlock signal
// (`this._loginSession.connectSignal('Unlock', () => this.deactivate(false))`).
// So the password was accepted, GDM logged "reauthenticated user
// 1001", and the screen stayed locked forever.
func (m *manager) LockSession(sender dbus.Sender, msg dbus.Message, id string) *dbus.Error {
	id, derr := m.namedSession(sender, id)
	if derr != nil {
		return derr
	}
	if err := m.authorizeSessionVerb(sender, id, lockSessionsAction, "lock", "LockSession", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	return m.lockOneSession(id, true)
}

func (m *manager) UnlockSession(sender dbus.Sender, msg dbus.Message, id string) *dbus.Error {
	id, derr := m.namedSession(sender, id)
	if derr != nil {
		return derr
	}
	if err := m.authorizeSessionVerb(sender, id, lockSessionsAction, "unlock", "UnlockSession", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	return m.lockOneSession(id, false)
}

// lockOneSession tells one session to lock or unlock. One with no lock
// screen of its own (a greeter, a background session) is refused, as
// systemd's session_send_lock does.
func (m *manager) lockOneSession(id string, lock bool) *dbus.Error {
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) {
		return errNoSuchSession(id)
	}
	if !classCanLock(rec.Class) {
		return dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
			[]any{"Session does not support lock screen."})
	}
	m.sendSessionLock(id, lock)
	return nil
}

func (m *manager) LockSessions(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	if err := m.authorizeManage(sender, noGoodUser, lockSessionsAction, map[string]string{"verb": "lock"}, "LockSessions", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	return m.lockAllSessions(true)
}
func (m *manager) UnlockSessions(sender dbus.Sender, msg dbus.Message) *dbus.Error {
	if err := m.authorizeManage(sender, noGoodUser, lockSessionsAction, map[string]string{"verb": "unlock"}, "UnlockSessions", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	return m.lockAllSessions(false)
}

func (m *manager) lockAllSessions(lock bool) *dbus.Error {
	for _, rec := range loadSessionRecords() {
		if classCanLock(rec.Class) {
			m.sendSessionLock(rec.ID, lock)
		}
	}
	return nil
}

// sendSessionLock emits Lock or Unlock on the session's object path.
// Both are argument-less signals on org.freedesktop.login1.Session.
func (m *manager) sendSessionLock(id string, lock bool) {
	if m.conn == nil {
		return
	}
	name := "Unlock"
	if lock {
		name = "Lock"
	}
	m.dbgf("session %s: emitting %s", id, name)
	// Never dropped: a locker that misses Lock leaves the screen open.
	m.emitCritical(lockKey(id), lock, busSignal{sessionPath(id), sessionIface + "." + name, nil})
}

// lockKey is a session's key in the critical lane: only its latest
// Lock or Unlock matters.
func lockKey(id string) string { return "lock:" + id }

// TerminateSession is Manager.TerminateSession: the session's processes
// are killed and its records torn down (terminateSession). GDM's greeter
// and lightdm's session-switch button call TerminateSession; without it
// the greeter switch-user hangs.
func (m *manager) TerminateSession(sender dbus.Sender, msg dbus.Message, id string) *dbus.Error {
	id, derr := m.namedSession(sender, id)
	if derr != nil {
		return derr
	}
	if err := m.authorizeSessionVerb(sender, id, manageAction, "terminate", "TerminateSession", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	return m.terminateSession(id)
}

// terminateGrace is how long a terminated session's processes have to
// exit after SIGTERM and SIGHUP before what is left is SIGKILLed. A
// variable for the tests.
var terminateGrace = 5 * time.Second

// terminateSession ends a session the way systemd's session_stop(force)
// does, by stopping its scope: every process in it gets SIGTERM, SIGCONT
// and SIGHUP (bash and friends ignore SIGTERM, which is why systemd sets
// SendSIGHUP on session scopes), and whatever is still there after
// terminateGrace is SIGKILLed. Then the records go, as in releaseSession.
//
// It used to be releaseSession alone: the records went and every process
// of the session kept running, no longer tracked by anything — loginctl
// terminate-user left the user's desktop up and running.
//
// Only pids read from the scope's own cgroups are signalled, and
// the SIGKILL goes through the scope's cgroup.kill, so nothing outside
// the scope is reached. The follow-up is asynchronous, so the bus handler
// does not wait out the grace period.
func (m *manager) terminateSession(id string) *dbus.Error {
	if !validSessionID(id) {
		return errBadSessionID(id)
	}
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) {
		return errNoSuchSession(id)
	}
	m.stopScope(rec)
	return m.endSession(id, true)
}

// stopScope ends the processes in a session's scope, as systemd-logind
// stops the scope unit: SIGTERM, SIGCONT and SIGHUP now, and after
// terminateGrace whatever is left is killed and the scope removed.
func (m *manager) stopScope(rec SessionRecord) {
	if !scopeUnderCgroupFS(rec.Scope) {
		return
	}
	note := stoppingNote(rec.Scope)
	_ = os.MkdirAll(filepath.Dir(note), 0o755)
	_ = os.WriteFile(note, nil, 0o644)
	scope, procs := rec.Scope, scopeProcs
	signalProcs(scope, procs, unix.SIGTERM, unix.SIGCONT, unix.SIGHUP)
	time.AfterFunc(terminateGrace, func() {
		killScope(scope, procs, m.removeScope)
		_ = os.Remove(note)
	})
}

// stoppingNote is there while the processes of a scope are being stopped.
// The session's record has gone by then, so to a daemon started within
// terminateGrace the scope looked like that of any session that ended with
// something left in it, which may stay: a program that takes SIGTERM and
// goes on outlived loginctl terminate-session (sweepOrphanScopes). A daemon
// that ended before the record went is finished by reapDeadSessions.
func stoppingNote(scope string) string {
	return filepath.Join(stateRoot, "stopping", filepath.Base(scope))
}

// killScope SIGKILLs what is left in a terminated session's scope and
// removes it. cgroup.kill (Linux 5.14) kills the whole tree at once,
// including anything forked meanwhile; without it, each pid still listed
// is killed, read again from procs rather than remembered: a pid seen
// at SIGTERM time may since have been handed to another process. The
// scope is opened without O_CREAT so a scope that has gone away is not
// recreated as a plain file.
//
// The kill is delivered asynchronously, so the scope is removed by
// remove once it has emptied rather than rmdir'd at once, which used to
// fail with EBUSY and leave it for good.
func killScope(scope string, procs func(string) []int, remove func(string)) {
	f, err := os.OpenFile(scope+"/cgroup.kill", os.O_WRONLY, 0)
	if err == nil {
		_, err = f.WriteString("1")
		f.Close()
	}
	if err != nil {
		signalProcs(scope, procs, unix.SIGKILL)
	}
	remove(scope)
}

// TerminateUser ends every session of the user and their service manager
// (terminateUser). Called by loginctl terminate-user.
func (m *manager) TerminateUser(sender dbus.Sender, msg dbus.Message, uid uint32) *dbus.Error {
	uid, derr := m.namedUser(sender, uid)
	if derr != nil {
		return derr
	}
	if err := m.authorizeUserVerb(sender, uid, "terminate", "TerminateUser", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	m.terminateUser(uid)
	return nil
}

// TerminateSeat tears down every session on the seat.
func (m *manager) TerminateSeat(sender dbus.Sender, msg dbus.Message, id string) *dbus.Error {
	id, derr := m.namedSeat(sender, id)
	if derr != nil {
		return derr
	}
	if err := m.authorizeManage(sender, noGoodUser, manageAction, map[string]string{"seat": id, "verb": "terminate"}, "TerminateSeat", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	files, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*.json"))
	for _, f := range files {
		var rec SessionRecord
		if readJSON(f, &rec) && rec.SeatID == id {
			_ = m.terminateSession(rec.ID)
		}
	}
	return nil
}

// KillUser sends a signal to every process in every session owned by
// uid. Iterates KillSession over the user's sessions.
func (m *manager) KillUser(sender dbus.Sender, msg dbus.Message, uid uint32, sig int32) *dbus.Error {
	uid, derr := m.namedUser(sender, uid)
	if derr != nil {
		return derr
	}
	if err := m.authorizeUserVerb(sender, uid, "kill", "KillUser", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	if err := checkSignal(sig); err != nil {
		return err
	}
	files, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*.json"))
	for _, f := range files {
		var rec SessionRecord
		if readJSON(f, &rec) && rec.UserID == uid {
			_ = m.killSession(rec.ID, "all", sig)
		}
	}
	return nil
}

// KillSession sends the given signal to every process in the session
// cgroup, or just the leader if `who = "leader"`.
func (m *manager) KillSession(sender dbus.Sender, msg dbus.Message, id, who string, sig int32) *dbus.Error {
	if err := checkSignal(sig); err != nil {
		return err
	}
	id, derr := m.namedSession(sender, id)
	if derr != nil {
		return derr
	}
	if err := m.authorizeSessionVerb(sender, id, manageAction, "kill", "KillSession", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	return m.killSession(id, who, sig)
}

// checkSignal refuses a signal number the kernel does not have, as
// systemd's SIGNAL_VALID: kill(2) would take 0 as a probe and fail any
// other, and the call answer success having signalled nobody. The
// session's kill checks it before the caller, the user's after, as there.
func checkSignal(sig int32) *dbus.Error {
	if sig <= 0 || sig >= 65 { // _NSIG
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
			[]any{fmt.Sprintf("Invalid signal %d", sig)})
	}
	return nil
}

func (m *manager) killSession(id, who string, sig int32) *dbus.Error {
	if !validSessionID(id) {
		return errBadSessionID(id)
	}
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) {
		return errNoSuchSession(id)
	}
	// As systemd: "leader" signals the leader alone, with the signal
	// asked for; "all", or nothing, the whole session; anything else is
	// refused rather than taken as "all".
	switch who {
	case "leader":
		if rec.LeaderPID == 0 {
			return dbus.NewError("org.freedesktop.DBus.Error.Failed",
				[]any{"session " + id + " has no leader"})
		}
		if err := killLeader(rec, sig); err != nil {
			return dbus.NewError("org.freedesktop.DBus.Error.Failed",
				[]any{fmt.Sprintf("kill leader %d: %v", rec.LeaderPID, err)})
		}
		return nil
	case "", "all":
	default:
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
			[]any{fmt.Sprintf("Invalid kill parameter '%s'", who)})
	}
	if !scopeUnderCgroupFS(rec.Scope) {
		return errBadSessionID(id)
	}
	// Full-tree kill: signal every process in the scope.
	signalProcs(rec.Scope, scopeProcs, unix.Signal(sig))
	return nil
}

// signalBatch is how many processes signalProcs holds at a time, and
// signalRounds how often it looks for new ones.
const (
	signalBatch  = 64
	signalRounds = 16
)

// signalProcs sends sigs, in turn, to each process procs lists in scope,
// and to those started meanwhile: like systemd's cg_kill_items it looks
// again until there is no new one, but signalRounds times at most, so that
// a scope that never stops forking does not hold it.
//
// A process listed can exit, and its pid be another's, before it is
// signalled. So the processes are held by pidfds, a batch at a time, and
// the list is read again: a pid still in it is that of a process of the
// scope, and if the one held is another by then, the signal finds it gone.
func signalProcs(scope string, procs func(string) []int, sigs ...unix.Signal) {
	seen := map[int]bool{}
	for range signalRounds {
		var fresh []int
		for _, pid := range procs(scope) {
			// 0 is a process of a pid namespace that is not seen from
			// here; to kill(2) it is this daemon's own process group.
			if pid > 0 && !seen[pid] {
				fresh = append(fresh, pid)
			}
		}
		again := false
		for pids := range slices.Chunk(fresh, signalBatch) {
			again = signalHeld(scope, procs, pids, sigs, seen) || again
		}
		if !again {
			return
		}
	}
}

// signalHeld is signalProcs for one batch. It notes in seen those that were
// signalled, and says whether there may be more to signal.
//
// One that cannot be held (no descriptor free, a kernel before 5.3) is
// signalled by its number. Not one that has exited, nor a number that is a
// thread's of another process by now, which kill(2) takes for the process:
// pidfd_open says EINVAL to that, and ENOENT since Linux 6.16.
func signalHeld(scope string, procs func(string) []int, pids []int, sigs []unix.Signal, seen map[int]bool) (again bool) {
	held := map[int]int{}
	defer func() {
		for _, fd := range held {
			_ = unix.Close(fd)
		}
	}()
	for _, pid := range pids {
		if _, twice := held[pid]; twice || seen[pid] {
			continue
		}
		switch fd, err := openPidfd(pid); err {
		case nil:
			held[pid] = fd
		case unix.ESRCH, unix.EINVAL, unix.ENOENT:
		default:
			for _, sig := range sigs {
				_ = killPID(pid, int32(sig))
			}
			seen[pid], again = true, true
		}
	}
	if len(held) == 0 {
		return again
	}
	for _, pid := range procs(scope) {
		fd, ok := held[pid]
		if !ok || seen[pid] {
			continue
		}
		// Gone: the pid listed may be a new process's of the scope.
		gone := false
		for _, sig := range sigs {
			gone = unix.PidfdSendSignal(fd, sig, nil, 0) == unix.ESRCH
		}
		seen[pid], again = !gone, true
	}
	return again
}

// openPidfd is pidfd_open, a variable for the tests.
var openPidfd = func(pid int) (int, error) { return unix.PidfdOpen(pid, 0) }

// scopeProcs lists the pids in a session's scope and the child cgroups
// made in it, from each one's cgroup.procs, as systemd's
// cg_kill_recursive walks them. A cgroup that goes away meanwhile has
// none. A variable because the tests cannot create a cgroup to put a
// process in.
var scopeProcs = func(scope string) []int {
	var pids []int
	_ = filepath.WalkDir(scope, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil // gone, or a file: the rest still counts
		}
		b, err := os.ReadFile(filepath.Join(path, "cgroup.procs"))
		if err != nil {
			return nil
		}
		for _, line := range strings.Fields(string(b)) {
			if pid, err := strconv.Atoi(line); err == nil {
				pids = append(pids, pid)
			}
		}
		return nil
	})
	return pids
}

// --- helpers ---

func sessionFile(id string) string { return filepath.Join(stateRoot, "sessions", id+".json") }
func userFile(uid uint32) string {
	return filepath.Join(stateRoot, "users", strconv.FormatUint(uint64(uid), 10)+".json")
}
func fifoPath(id string) string { return filepath.Join(stateRoot, "sessions", id+".fifo") }

func sessionExistsLocked(id string) bool {
	if !validSessionID(id) {
		return false
	}
	_, err := os.Stat(sessionFile(id))
	return err == nil
}

func findSessionByLeaderLocked(pid uint32) (string, *SessionRecord) {
	return findSessionByLeaderProc(callerProc{pid: pid})
}

func userHasOtherSessionsLocked(uid uint32, excludeID string) bool {
	files, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*.json"))
	for _, f := range files {
		var rec SessionRecord
		if !readJSON(f, &rec) {
			continue
		}
		if rec.ID != excludeID && rec.UserID == uid {
			return true
		}
	}
	return false
}

// writeJSONAtomic writes via temp-file + rename so a concurrent
// ListSessions never sees a half-written record.
func writeJSONAtomic(path string, v interface{}) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	err = os.WriteFile(tmp, b, 0644)
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp) // it may hold the space the next write needs
	}
	return err
}

func ensureCgroup(path string) error {
	return os.MkdirAll(path, 0755)
}

// validSessionID reports whether id is safe to put in a filesystem
// path.
//
// It has to exist because a session id arrives as a raw D-Bus string
// from a caller this daemon does not authenticate, and several paths
// are built from it by concatenation. The shipped
// org.freedesktop.login1 bus policy allows ReleaseSession,
// TerminateSession and KillSession from the `default` context — every
// local user — because elogind and systemd authorise inside the method
// instead, via polkit or by checking the caller owns the session. This
// daemon does neither, so the id itself is the only gate there is.
//
// Without this, `id` containing `..` walked out of
// /run/slinit-logind/sessions: filepath.Join cleans but does not
// confine, so the readJSON gate could be satisfied by a file the
// caller planted anywhere readable, and compatSessionFile — plain
// string concatenation, no suffix — then handed os.Remove an arbitrary
// path. Root unlink, chosen by any local user.
//
// A charset test rather than the generated "c<N>" shape, deliberately:
// legitimate ids also come back from ListSessions and from elogind's
// own state, where bare decimals like "3" are what exist on disk. The
// charset is what blocks the attack — no '/', no '.' — and it does not
// take a view on anyone's id format. The length bound keeps a
// multi-kilobyte string out of a path.
func validSessionID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '_' || c == '-':
		default:
			return false
		}
	}
	return true
}

// errBadSessionID is what every entry point returns for an id that
// cannot name a session. NoSuchSession rather than InvalidArgs so a
// caller probing for traversal learns nothing it could not learn by
// asking for a session that does not exist.
func errBadSessionID(id string) *dbus.Error { return errNoSuchSession(id) }

// errNoSuchSession is systemd's error, text included: loginctl prints the
// text alone.
func errNoSuchSession(id string) *dbus.Error {
	return dbus.NewError("org.freedesktop.login1.NoSuchSession",
		[]any{fmt.Sprintf("No session '%s' known", id)})
}

// sessionCgroupPrefix is where under the cgroupfs root sessions are
// made: nowhere, they sit at the root as elogind's do by default, because
// that is the layout Void's libelogind parses (see CreateSession). The
// Manager's SessionCgroupPrefix property reports it, and libelogind
// strips it from a process's cgroup before reading the session id.
const sessionCgroupPrefix = ""

// sessionScopePath is the cgroup CreateSession makes for session id.
func sessionScopePath(id string) string {
	return filepath.Join(sessionCgroupRoot, sessionCgroupPrefix, id)
}

// scopeUnderCgroupFS reports whether a scope path read back from a
// session record is one this daemon could have written.
//
// CreateSession builds it as "/sys/fs/cgroup/<id>" and nothing else
// ever sets it, but it is read back from JSON, and the readJSON gate
// can be satisfied by a file a caller planted — so the value is
// untrusted input even though we are the only writer. Unconfined it
// was an arbitrary root rmdir at ReleaseSession, and a root
// create-or-truncate of <path>/cgroup.kill at KillSession.
//
// Clean first so "/sys/fs/cgroup/../../etc" does not pass on the
// prefix alone, and require a component after the slash so the root
// itself is not a valid scope.
func scopeUnderCgroupFS(scope string) bool {
	const root = "/sys/fs/cgroup/"
	if scope == "" {
		return false
	}
	c := filepath.Clean(scope)
	return strings.HasPrefix(c, root) && len(c) > len(root)
}
