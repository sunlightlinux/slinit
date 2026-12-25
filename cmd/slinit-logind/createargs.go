package main

// What CreateSession checks before it makes anything, and how the
// strings it stores are written into the libelogind records. Both
// follow systemd: manager_create_session_by_bus() in logind-dbus.c for
// the checks, env_file_fputs_assignment() in env-file.c for the writing.
//
// The caller is root (a PAM module), but what it passes is not all
// its own: pam_slinit and pam_systemd take type, class, desktop, seat and
// VT from XDG_* variables in the PAM environment, which a misconfigured
// stack (pam_env user_readenv=1, sshd AcceptEnv XDG_*) lets the user
// being logged in set. /run/systemd/sessions/<id> is what polkit,
// through sd-login, reads to decide whether a process is in an active
// local session; a value with a newline in it, written as it came, would
// add lines of its own to that file, and the parser keeps the last
// UID=, ACTIVE= or CLASS= it reads.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

// sessionClasses is systemd's session_class_table (logind-session.c);
// sessionTypes, its session_type_table, is in sessionsetters.go.
var sessionClasses = map[string]bool{
	"user": true, "user-early": true, "user-incomplete": true, "user-light": true,
	"user-early-light": true, "greeter": true, "lock-screen": true, "background": true,
	"background-light": true, "manager": true, "manager-early": true, "none": true,
}

// vtnrMax is systemd's VTNR_MAX: tty1 to tty63.
const vtnrMax = 63

// stringIsSafe is systemd's string_is_safe() with STRING_ALLOW_GLOBS,
// what it requires of a desktop name: not empty, valid UTF-8, no control
// character, no backslash and no quote.
func stringIsSafe(s string) bool {
	if s == "" || !utf8.ValidString(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < ' ' || c == 0x7f || c == '\\' || c == '"' || c == '\'' {
			return false
		}
	}
	return true
}

// seatKnown reports whether the seat is one this daemon has registered
// (ensureSeat), as systemd looks it up in m->seats.
var seatKnown = func(id string) bool {
	_, err := os.Stat(filepath.Join(stateRoot, "seats", id+".json"))
	return err == nil
}

// seatHasVTs is systemd's seat_has_vts(): seat0, on a machine with
// virtual terminals.
var seatHasVTs = func(id string) bool {
	if id != "seat0" {
		return false
	}
	_, err := os.Stat("/dev/tty0")
	return err == nil
}

// checkCreateSessionArgs refuses what systemd refuses, with its errors,
// after seatFromTTY has placed a virtual-console tty on seat0. An empty type
// and class are fine: defaultTypeClass fills them in.
func checkCreateSessionArgs(uid uint32, sessionType, sessionClass, desktop, seat string, vtnr uint32) *dbus.Error {
	invalid := func(format string, a ...any) *dbus.Error {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{fmt.Sprintf(format, a...)})
	}
	// systemd's uid_is_valid(): not -1, and not 65535, the 16-bit -1.
	if uid == ^uint32(0) || uid == 0xFFFF {
		return invalid("Invalid UID")
	}
	if sessionType != "" && !sessionTypes[sessionType] {
		return invalid("Invalid session type %s", sessionType)
	}
	if sessionClass != "" {
		if !sessionClasses[sessionClass] {
			return invalid("Invalid session class %s", sessionClass)
		}
		if sessionClass == "none" {
			return invalid("Refusing session class %s", sessionClass)
		}
	}
	if desktop != "" && !stringIsSafe(desktop) {
		return invalid("Invalid desktop string %s", desktop)
	}
	if seat == "" {
		return nil
	}
	// A seat name becomes a path component under /run/systemd/seats.
	if !validSeatName(seat) || !seatKnown(seat) {
		return dbus.NewError("org.freedesktop.login1.NoSuchSeat",
			[]any{fmt.Sprintf("No seat '%s' known", seat)})
	}
	if seatHasVTs(seat) {
		if vtnr < 1 || vtnr > vtnrMax {
			return invalid("VT number out of range")
		}
	} else if vtnr != 0 {
		return invalid("Seat has no VTs but VT number not 0")
	}
	return nil
}

// defaultTypeClass is what systemd and elogind make of a type and class the
// caller leaves empty (manager_create_session).
func defaultTypeClass(sessionType, class, tty, display string) (string, string) {
	if sessionType == "" {
		switch {
		case display != "":
			sessionType = "x11"
		case tty != "":
			sessionType = "tty"
		default:
			sessionType = "unspecified"
		}
	}
	if class == "" {
		class = "user"
		if sessionType == "unspecified" {
			class = "background"
		}
	}
	return sessionType, class
}

// envFileValue is systemd's env_file_fputs_escaped(): a value with a
// control character, a blank or anything the shell would read specially
// goes in double quotes, with ", \, ` and $ escaped. Inside the quotes a
// newline is part of the value, not the end of the line, for systemd's
// parser, libelogind's and libslinit-login's alike.
func envFileValue(v string) string {
	const needQuotes = " \t\n\r" + "\"\\`$" + "*?[" + "'()<>|&;!"
	quote := strings.ContainsAny(v, needQuotes)
	for i := 0; !quote && i < len(v); i++ {
		quote = v[i] < ' ' || v[i] == 0x7f
	}
	if !quote {
		return v
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(v); i++ {
		if strings.IndexByte("\"\\`$", v[i]) >= 0 {
			b.WriteByte('\\')
		}
		b.WriteByte(v[i])
	}
	b.WriteByte('"')
	return b.String()
}

// writeEnvAssignment writes KEY=value, escaped, and nothing for an empty
// value, as env_file_fputs_assignment() writes nothing for NULL.
func writeEnvAssignment(b *strings.Builder, key, value string) {
	if value == "" {
		return
	}
	b.WriteString(key)
	b.WriteByte('=')
	b.WriteString(envFileValue(value))
	b.WriteByte('\n')
}
