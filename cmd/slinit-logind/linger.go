package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// Linger: "keep this user's things running when they log out".
//
// `loginctl enable-linger` reached SetUserLinger, which answered success
// and stored nothing, so the user's Linger property stayed "no" and the
// setting was gone the moment the call returned. It is now kept where
// systemd keeps it, one empty file per user under /var/lib/systemd/linger,
// and elogind's directory is read as well, so a machine migrating off
// elogind keeps what was enabled there.
//
// A lingering user's service manager, where the system has one, comes up
// at boot and stays past the last logout (usermanager.go). At that
// logout, as in systemd, a lingering user's IPC objects are not removed
// by RemoveIPC= (cleanup.go), which is the point of lingering for a user
// whose daemons outlive their sessions. KillUserProcesses= acts on the
// session's scope and ignores linger, as systemd's does; elogind, which
// has no user manager to keep a user's daemons out of the scope, exempts
// a lingering user instead.

// lingerDirs are where linger is recorded: the first is written, all are
// read. Variables for the tests.
var lingerDirs = []string{"/var/lib/systemd/linger", "/var/lib/elogind/linger"}

// validUserName reports whether name can be a file name in lingerDirs.
func validUserName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}

// lingerFiles are the names name's linger file can have. The first is the one
// written, escaped as systemd writes it: a winbind user DOM\bob is DOM\\bob.
// The second is the name as it is, which slinit-logind wrote before 4.23.0.
func lingerFiles(name string) []string {
	if !validUserName(name) {
		return nil
	}
	if esc := util.CEscape(name); esc != name {
		return []string{esc, name}
	}
	return []string{name}
}

// lingerNames are the users a linger file can be of, the likelier first.
func lingerNames(file string) []string {
	names := []string{file}
	if name, ok := util.CUnescape(file); ok && name != file && validUserName(name) {
		names = []string{name, file}
	}
	return names
}

// lingerFileExists reports whether one of files is in lingerDirs.
func lingerFileExists(files ...string) bool {
	for _, d := range lingerDirs {
		for _, f := range files {
			if _, err := os.Stat(filepath.Join(d, f)); err == nil {
				return true
			}
		}
	}
	return false
}

// userLingers reports whether the user has linger enabled.
func userLingers(name string) bool {
	return lingerFileExists(lingerFiles(name)...)
}

// setLinger records or removes the user's linger file. Disabling removes
// it from every directory read, or an elogind-era file would keep the
// user lingering after `disable-linger`.
func setLinger(name string, on bool) error {
	files := lingerFiles(name)
	if len(files) == 0 {
		return fmt.Errorf("%q is no user name", name)
	}
	if on {
		if err := os.MkdirAll(lingerDirs[0], 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(lingerDirs[0], files[0]), os.O_WRONLY|os.O_CREATE, 0o644)
		if err != nil {
			return err
		}
		return f.Close()
	}
	for _, d := range lingerDirs {
		for _, f := range files {
			err := os.Remove(filepath.Join(d, f))
			// Escaped, a name can be too long for a file: then there is
			// none, but there may be one with the plain name.
			if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENAMETOOLONG) {
				return err
			}
		}
	}
	return nil
}

// lingerName is the name linger is kept under for uid, "" for a uid that no
// user has.
func (m *manager) lingerName(uid uint32) string {
	if u, ok := lookupUser(uid); ok && validUserName(u.name) {
		return u.name
	}
	return ""
}

// SetUserLinger enables or disables linger for uid.
//
// Root's, or polkit's: set-self-linger for the caller's own uid (allowed
// by default, as in systemd), set-user-linger for anyone else's
// (administrators). Without polkitd it stays root's alone, as systemd
// without polkit has it (no good user).
func (m *manager) SetUserLinger(sender dbus.Sender, msg dbus.Message, uid uint32, b bool, interactive bool) *dbus.Error {
	// UID_INVALID is the caller's user, which systemd's loginctl sends
	// for enable-linger with no argument: the user of the caller's
	// session (systemd: its owner uid). The action is still chosen by
	// the caller's own uid below.
	if uid == ^uint32(0) {
		own, err := m.callerUser(sender)
		if err != nil {
			return err
		}
		uid = own
	}
	// polkit is told the name. For another user's uid that is the one known
	// without asking libc, which is for after the answer; a caller's own is
	// looked up, one for each caller, and so is any for root.
	user, _ := knownUser(uid)
	action := setUserLingerAction
	if caller, err := senderUID(m, sender); err == nil && (caller == uid || caller == 0) {
		user, _ = lookupUser(uid)
		if caller == uid {
			action = setSelfLingerAction
		}
	}
	verb := "disable"
	if b {
		verb = "enable"
	}
	if err := m.authorizeManage(sender, noGoodUser, action, map[string]string{
		"uid": strconv.FormatUint(uint64(uid), 10), "username": user.name, "verb": verb,
	}, "SetUserLinger", dbusservice.MayPrompt(msg, interactive)); err != nil {
		return err
	}
	// Only now: answering NoSuchUser first told anyone which uids exist.
	name := m.lingerName(uid)
	if name == "" {
		return dbus.NewError("org.freedesktop.login1.NoSuchUser",
			[]any{fmt.Sprintf("No user with uid %d", uid)})
	}
	if err := setLinger(name, b); err != nil {
		return dbus.NewError("org.freedesktop.DBus.Error.Failed",
			[]any{fmt.Sprintf("Cannot change linger of %s: %v", name, err)})
	}
	m.mu.RLock()
	props := m.userProps[uid]
	m.mu.RUnlock()
	if props != nil {
		setPropIfChanged(props, userIface, "Linger", b)
	}
	// A lingering user's service manager runs whether they are logged
	// in or not, as systemd starts it on enable-linger; on
	// disable-linger it goes the way of a last logout once they have no
	// session (usermanager.go).
	if b {
		m.startLingerUserManager(uid, name)
	} else {
		sessionMu.Lock()
		if !userHasOtherSessionsLocked(uid, "") {
			m.userLastSessionGoneLocked(uid, name)
		}
		m.refreshActiveLocked()
		sessionMu.Unlock()
	}
	return nil
}
