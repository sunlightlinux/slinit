package main

// How the strings CreateSession stores are written into the libelogind
// records, after systemd's env_file_fputs_assignment() in env-file.c,
// and the check of the seat name.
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

import "strings"

// validSeatName accepts what systemd's seat_name_is_valid does: "seat"
// followed by letters, digits, '-' and '_'. CreateSession refuses any
// other: the name is written, in a list, into /run/systemd/users/<uid>.
func validSeatName(s string) bool {
	rest, ok := strings.CutPrefix(s, "seat")
	if !ok || len(s) > 255 {
		return false
	}
	for _, c := range rest {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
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
