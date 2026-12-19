// io.systemd.Login over Varlink: CreateSession and ReleaseSession, as
// systemd-logind serves them (logind-varlink.c), on the session paths the
// D-Bus methods use (session.go).
//
// Where this differs from systemd-logind, and why:
//
//   - The privilege check comes before the parameters are looked at;
//     systemd checks the seat and VT first, so an unprivileged peer can
//     learn which seats exist. Root is the only legitimate caller.
//   - ExtraDeviceAccess IDs are checked (letters, digits, '-', '_', '.')
//     before they are stored and written to /run/systemd/sessions/<id>:
//     they come from XDG_SESSION_EXTRA_DEVICE_ACCESS, which a lax PAM
//     stack lets the user being logged in set. What they grant is
//     only what an administrator's udev rules tag "xaccess-<ID>"
//     (uaccess.go); see the slinit-logind(8) page.
//   - A string holding a NUL byte is an invalid parameter: it would end
//     up in a record file that is read as C strings.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// pidfsMagic is PID_FS_MAGIC: a pidfd on pidfs (Linux 6.9) has an inode
// number of its own, which is what a ProcessId's pidfdId names.
const pidfsMagic = 0x50494446

// bootIDPath is the running kernel's boot ID; a variable for the tests.
var bootIDPath = "/proc/sys/kernel/random/boot_id"

// processID is a ProcessId: a pid, and optionally the inode number of a
// pidfd for it and the boot it belongs to, so the receiver can tell the
// process from a later one that took the same pid.
type processID struct {
	PID     uint32
	PidfdID uint64
	BootID  string // 32 lowercase hex digits, or ""
}

// parseProcessID reads a ProcessId as json_dispatch_pidref does: a
// number, a number in a string, or an object {pid, pidfdId?, bootId?}.
// ok is false for null, which means "the caller".
func parseProcessID(v json.RawMessage) (p processID, ok bool, err error) {
	v = bytes.TrimSpace(v)
	if isJSONNull(v) {
		return p, false, nil
	}
	switch v[0] {
	case '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(v, &obj); err != nil {
			return p, false, err
		}
		raw, has := obj["pid"]
		if !has {
			return p, false, errors.New("pid missing")
		}
		pid, err := jsonUint(raw, math.MaxInt32)
		if err != nil {
			return p, false, err
		}
		p.PID = uint32(pid)
		for k, f := range obj {
			switch k {
			case "pid":
			case "pidfdId":
				if !isJSONNull(f) {
					if p.PidfdID, err = jsonUint(f, math.MaxUint64); err != nil {
						return p, false, err
					}
				}
			case "bootId":
				if !isJSONNull(f) {
					var s string
					if err := json.Unmarshal(f, &s); err != nil {
						return p, false, err
					}
					if p.BootID, err = normalizeID128(s); err != nil {
						return p, false, err
					}
				}
			default:
				return p, false, fmt.Errorf("unknown field %q", k)
			}
		}
	case '"':
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return p, false, err
		}
		n, err := strconv.ParseUint(s, 10, 31)
		if err != nil {
			return p, false, err
		}
		p.PID = uint32(n)
	default:
		pid, err := jsonUint(v, math.MaxInt32)
		if err != nil {
			return p, false, err
		}
		p.PID = uint32(pid)
	}
	if p.PID == 0 {
		return p, false, errors.New("pid 0")
	}
	return p, true, nil
}

// jsonUint reads a non-negative JSON integer no larger than max.
func jsonUint(v json.RawMessage, max uint64) (uint64, error) {
	n, err := strconv.ParseUint(string(bytes.TrimSpace(v)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("not an unsigned integer: %s", v)
	}
	if n > max {
		return 0, fmt.Errorf("%d out of range", n)
	}
	return n, nil
}

// normalizeID128 accepts a 128-bit id as sd-id128 writes it, 32 hex
// digits or the UUID form with dashes, and returns the 32 lowercase
// digits.
func normalizeID128(s string) (string, error) {
	t := strings.ToLower(s)
	if len(t) == 36 {
		if t[8] != '-' || t[13] != '-' || t[18] != '-' || t[23] != '-' {
			return "", fmt.Errorf("not an id128: %q", s)
		}
		t = strings.ReplaceAll(t, "-", "")
	}
	if len(t) != 32 {
		return "", fmt.Errorf("not an id128: %q", s)
	}
	for i := 0; i < len(t); i++ {
		if !(t[i] >= '0' && t[i] <= '9' || t[i] >= 'a' && t[i] <= 'f') {
			return "", fmt.Errorf("not an id128: %q", s)
		}
	}
	return t, nil
}

// localBootID is this boot's id, normalised.
func localBootID() (string, error) {
	b, err := os.ReadFile(bootIDPath)
	if err != nil {
		return "", err
	}
	return normalizeID128(strings.TrimSpace(string(b)))
}

// pidfdInode is the pidfd's inode number on pidfs, 0 on a kernel whose
// pidfds share one anonymous inode (there is nothing to compare then).
func pidfdInode(fd int) uint64 {
	var sfs unix.Statfs_t
	if unix.Fstatfs(fd, &sfs) != nil || uint32(sfs.Type) != pidfsMagic {
		return 0
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil {
		return 0
	}
	return st.Ino
}

// pin opens a pidfd for the process and checks it is the one the caller
// meant, as json_dispatch_pidref does with SD_JSON_STRICT: a bootId must
// be this boot's, and a pidfdId the pidfd's inode. A pidfdId that cannot
// be checked is a mismatch, as in systemd. The caller closes the fd.
func (p processID) pin() (int, error) {
	if p.BootID != "" {
		local, err := localBootID()
		if err != nil {
			return -1, err
		}
		if p.BootID != local {
			return -1, errors.New("PID of another boot")
		}
	}
	fd, err := unix.PidfdOpen(int(p.PID), 0)
	if err != nil {
		return -1, err
	}
	if p.PidfdID != 0 && pidfdInode(fd) != p.PidfdID {
		unix.Close(fd)
		return -1, errors.New("pidfd inode does not match pidfdId")
	}
	return fd, nil
}

// varlinkEnum turns a Varlink enum value (user_early) into the spelling
// the daemon keeps (user-early). The dash form is not a Varlink enum
// value and is refused.
func varlinkEnum(v string) (string, bool) {
	if v == "" || strings.Contains(v, "-") {
		return "", false
	}
	return strings.ReplaceAll(v, "_", "-"), true
}

// enumForVarlink is the reverse, for replies.
func enumForVarlink(v string) string { return strings.ReplaceAll(v, "-", "_") }

// maxExtraDevices bounds ExtraDeviceAccess: a handful of IDs is what a
// session asks for (render, accel), and the list goes into a record line.
const maxExtraDevices = 64

// validExtraDeviceID accepts an xaccess ID: what follows "xaccess-" in a
// udev tag, such as "render" or "debug-appliance".
func validExtraDeviceID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// createParams is CreateSession's parameters once read.
type createParams struct {
	req    sessionRequest
	pid    processID
	hasPID bool
}

// parseCreateParams reads CreateSession's parameters as systemd's
// dispatch table does: UID, Type and Class mandatory, the rest optional
// and nullable; a parameter it does not know, or of the wrong type, is
// an InvalidParameter naming it.
func parseCreateParams(params map[string]json.RawMessage) (createParams, *varlinkError) {
	var p createParams
	var haveUID, haveType, haveClass, haveRemote bool
	str := func(name string, v json.RawMessage, dst *string) *varlinkError {
		if isJSONNull(v) {
			return nil
		}
		if err := json.Unmarshal(v, dst); err != nil || strings.IndexByte(*dst, 0) >= 0 {
			return vlInvalidParameter(name)
		}
		return nil
	}
	for k, v := range params {
		var verr *varlinkError
		switch k {
		case "UID":
			n, err := jsonUint(v, math.MaxUint32)
			if err != nil {
				return p, vlInvalidParameter(k)
			}
			p.req.UID, haveUID = uint32(n), true
		case "PID":
			pid, ok, err := parseProcessID(v)
			if err != nil {
				return p, vlInvalidParameter(k)
			}
			p.pid, p.hasPID = pid, ok
		case "Type", "Class":
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				return p, vlInvalidParameter(k)
			}
			dash, ok := varlinkEnum(s)
			if k == "Type" {
				if !ok || !sessionTypes[dash] {
					return p, vlInvalidParameter(k)
				}
				p.req.Type, haveType = dash, true
			} else {
				// "none" is no Varlink SessionClass value; systemd
				// refuses it by name too.
				if !ok || !sessionClasses[dash] || dash == "none" {
					return p, vlInvalidParameter(k)
				}
				p.req.Class, haveClass = dash, true
			}
		case "Service":
			verr = str(k, v, &p.req.Service)
		case "Desktop":
			verr = str(k, v, &p.req.Desktop)
		case "Seat":
			verr = str(k, v, &p.req.Seat)
		case "TTY":
			verr = str(k, v, &p.req.TTY)
		case "Display":
			verr = str(k, v, &p.req.Display)
		case "RemoteUser":
			verr = str(k, v, &p.req.RemoteUser)
		case "RemoteHost":
			verr = str(k, v, &p.req.RemoteHost)
		case "VTNr":
			if !isJSONNull(v) {
				n, err := jsonUint(v, math.MaxUint32)
				if err != nil {
					return p, vlInvalidParameter(k)
				}
				p.req.VTNr = uint32(n)
			}
		case "Remote":
			if !isJSONNull(v) {
				if err := json.Unmarshal(v, &p.req.Remote); err != nil {
					return p, vlInvalidParameter(k)
				}
				haveRemote = true
			}
		case "ExtraDeviceAccess":
			if isJSONNull(v) {
				continue
			}
			var ids []string
			if err := json.Unmarshal(v, &ids); err != nil || len(ids) > maxExtraDevices {
				return p, vlInvalidParameter(k)
			}
			for _, id := range ids {
				if !validExtraDeviceID(id) {
					return p, vlInvalidParameter(k)
				}
			}
			if len(ids) > 0 {
				p.req.ExtraDeviceAccess = ids
			}
		default:
			return p, vlInvalidParameter(k)
		}
		if verr != nil {
			return p, verr
		}
	}
	switch {
	case !haveUID:
		return p, vlInvalidParameter("UID")
	case !haveType:
		return p, vlInvalidParameter("Type")
	case !haveClass:
		return p, vlInvalidParameter("Class")
	}
	if !haveRemote {
		p.req.Remote = p.req.RemoteUser != "" || p.req.RemoteHost != ""
	}
	return p, nil
}

// createSession is io.systemd.Login.CreateSession.
func (s *varlinkServer) createSession(c *varlinkCall) (map[string]any, *varlinkError) {
	if !varlinkPeerPrivileged(c.peer) {
		return nil, vlError(vlErrPermissionDenied)
	}
	p, verr := parseCreateParams(c.Params)
	if verr != nil {
		return nil, verr
	}
	// The leader is pinned with a pidfd for as long as the session is
	// being made. A pidfd keeps the process's identity, not its number:
	// should the leader die and be reaped, the number can go to another
	// process, and createSession works with the number (the cgroup.procs
	// write, the record's leader, the leader watch). So
	// the pidfd is asked again once the session is made: a leader that
	// still holds its number then held it throughout, and every use of
	// the number meant it.
	var fd int
	var err error
	if p.hasPID {
		if fd, err = p.pid.pin(); err != nil {
			s.m.dbgf("varlink CreateSession: PID %d: %v", p.pid.PID, err)
			return nil, vlInvalidParameter("PID")
		}
	} else if fd, err = c.peer.pidfd(); err != nil {
		return nil, vlError("io.systemd.Login.NoSessionPIDFD")
	}
	defer unix.Close(fd)
	pid, err := pidFromPidfd(fd)
	if err != nil {
		if p.hasPID {
			return nil, vlInvalidParameter("PID")
		}
		return nil, vlError("io.systemd.Login.NoSessionPIDFD")
	}
	p.req.PID = pid
	rec, derr := s.m.createSession(p.req)
	if derr != nil {
		return nil, varlinkCreateError(derr)
	}
	if !varlinkLeaderAlive(fd, pid) {
		// Undone without KillUserProcesses: what landed in the scope
		// may be a process that took the number, not the session's.
		s.m.dbgf("varlink CreateSession %s: leader %d exited while the session was made; ending it", rec.ID, pid)
		_ = s.m.endSession(rec.ID, true)
		return nil, vlSystemError(unix.ESRCH)
	}
	if len(rec.ExtraDeviceAccess) > 0 {
		s.m.dbgf("varlink CreateSession %s: ExtraDeviceAccess %v", rec.ID, rec.ExtraDeviceAccess)
	}
	typ := rec.Type
	if typ == "" {
		typ = "unspecified"
	}
	reply := map[string]any{
		"Id":          rec.ID,
		"RuntimePath": rec.RuntimePath,
		"UID":         rec.UserID,
		"Type":        enumForVarlink(typ),
		"Class":       enumForVarlink(rec.Class),
	}
	if rec.SeatID != "" {
		reply["Seat"] = rec.SeatID
	}
	if rec.VTNr != 0 {
		reply["VTNr"] = rec.VTNr
	}
	return reply, nil
}

// varlinkCreateError translates createSession's D-Bus errors into the
// Varlink ones systemd-logind answers with.
func varlinkCreateError(e *dbus.Error) *varlinkError {
	msg := ""
	if len(e.Body) > 0 {
		msg, _ = e.Body[0].(string)
	}
	if strings.HasPrefix(msg, cgroupSetupFailed) {
		return vlError("io.systemd.Login.UnitAllocationFailed")
	}
	switch e.Name {
	case "org.freedesktop.DBus.Error.InvalidArgs":
		if name := invalidArgsParameter(msg); name != "" {
			return vlInvalidParameter(name)
		}
		return vlSystemError(unix.EINVAL)
	case "org.freedesktop.login1.SessionBusy":
		if msg == busyVT {
			return vlError("io.systemd.Login.VirtualTerminalAlreadyTaken")
		}
		return vlError("io.systemd.Login.AlreadySessionMember")
	case "org.freedesktop.login1.NoSuchSeat":
		return vlError("io.systemd.Login.NoSuchSeat")
	case "org.freedesktop.DBus.Error.UnixProcessIdUnknown":
		return vlSystemError(unix.ESRCH)
	case "org.freedesktop.DBus.Error.LimitsExceeded":
		return vlError("io.systemd.Login.TooManySessions")
	}
	return vlSystemError(unix.EIO)
}

// invalidArgsParameter names the parameter an InvalidArgs from
// seatFromTTY or checkCreateSessionArgs is about.
func invalidArgsParameter(msg string) string {
	for _, m := range []struct{ prefix, param string }{
		{"Invalid UID", "UID"},
		{"Invalid session type", "Type"},
		{"Invalid session class", "Class"},
		{"Refusing session class", "Class"},
		{"Invalid desktop string", "Desktop"},
		{"VT number out of range", "VTNr"},
		{"Seat has no VTs", "VTNr"},
		{"specified TTY and VT number do not match", "VTNr"},
		{"console TTY specified but seat", "Seat"},
		{"Invalid leader PID", "PID"},
	} {
		if strings.HasPrefix(msg, m.prefix) {
			return m.param
		}
	}
	if strings.HasPrefix(msg, "TTY ") && strings.Contains(msg, "is virtual console but seat") {
		return "Seat"
	}
	return ""
}

// varlinkLeaderAlive reports whether the process pidfd pins still holds
// pid. The kernel stops reporting a pid for it once it has been reaped,
// which is also when the number becomes free for another process (a
// zombie keeps it). A variable for the tests.
var varlinkLeaderAlive = func(fd int, pid uint32) bool {
	now, err := pidFromPidfd(fd)
	return err == nil && now == pid
}

// varlinkPeerSession is the session the process pid of uid belongs to,
// by its cgroup and then as a leader, as the D-Bus "self" alias
// resolves it; "" for none. A variable so the tests need no cgroups.
//
// The cgroup lookup reads one file and takes no lock. The leader
// lookup reads every session record; it is skipped for an unprivileged
// uid with no session at all (no user record), which could not release
// one anyway (varlinkPeerOwnsSession), and is done without sessionMu:
// records are replaced by rename, so a reader sees a whole one, and
// what it finds is only a candidate: its owner is checked on the
// record (varlinkPeerOwnsSession), and endSession reads it again under
// the lock.
// Holding sessionMu here let 16 connections of a user in no session
// make every CreateSession wait 14 ms for the lock.
var varlinkPeerSession = func(pid, uid uint32) string {
	if id := findSessionByCgroup(pid); id != "" {
		return id
	}
	if uid != 0 && !fileExists(userFile(uid)) {
		return ""
	}
	id, _ := findSessionByLeaderLocked(pid)
	return id
}

// session is the session the peer's process belongs to
// (varlinkPeerSession), "" for none or when the process cannot be
// pinned. The process is pinned with a pidfd and asked for its pid
// again once the lookup by pid is done, so a pid reused in between
// cannot answer for the peer.
func (p *varlinkPeer) session() string {
	fd, err := p.pidfd()
	if err != nil {
		return ""
	}
	defer unix.Close(fd)
	pid, err := pidFromPidfd(fd)
	if err != nil {
		return ""
	}
	id := varlinkPeerSession(pid, p.uid)
	if _, err := pidFromPidfd(fd); err != nil {
		return ""
	}
	return id
}

// varlinkPeerOwnsSession reports whether uid may release session id:
// root, or the session's own user.
func varlinkPeerOwnsSession(uid uint32, id string) bool {
	if uid == 0 {
		return true
	}
	var rec SessionRecord
	return readJSON(sessionFile(id), &rec) && rec.UserID == uid
}

// releaseSession is io.systemd.Login.ReleaseSession. As in systemd it is
// honoured only from inside the session it names, root or not: it is
// pam_close_session's call, made by the session's own PAM process.
func (s *varlinkServer) releaseSession(c *varlinkCall) (map[string]any, *varlinkError) {
	var id string
	for k, v := range c.Params {
		if k != "Id" {
			return nil, vlInvalidParameter(k)
		}
		if isJSONNull(v) {
			continue
		}
		if err := json.Unmarshal(v, &id); err != nil {
			return nil, vlInvalidParameter(k)
		}
	}
	noSuch := vlError("io.systemd.Login.NoSuchSession")
	if id != "" && id != "self" && id != "auto" {
		if !validSessionID(id) || !fileExists(sessionFile(id)) {
			return nil, noSuch
		}
	}
	peerSession := c.peer.session()
	if peerSession == "" {
		return nil, noSuch
	}
	if id == "" || id == "self" || id == "auto" {
		id = peerSession
	}
	if peerSession != id {
		return nil, vlError(vlErrPermissionDenied)
	}
	// And it is the peer's own, as D-Bus ReleaseSession requires: being
	// found in a session's cgroup is not enough on its own, should any
	// lookup ever place a process in a session that is not its user's.
	if !varlinkPeerOwnsSession(c.peer.uid, id) {
		return nil, vlError(vlErrPermissionDenied)
	}
	if derr := s.m.releaseSession(id); derr != nil {
		if derr.Name == "org.freedesktop.login1.NoSuchSession" {
			return nil, noSuch
		}
		return nil, vlSystemError(unix.EIO)
	}
	return nil, nil
}
