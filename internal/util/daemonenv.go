package util

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// DaemonEnv is the environment OpenRC's start-stop-daemon and
// supervise-daemon give a daemon, made from env, the caller's. An init
// script's own variables (RC_*, SSD_*, EINFO_*, SVCNAME) and the helper
// directories OpenRC adds to PATH stay out of it. HOME and USER are those
// of userSpec, a name or a uid; without one, only where env has none.
//
// A uid with no passwd entry has neither: env's are left.
func DaemonEnv(env []string, userSpec string) []string {
	has := map[string]bool{}
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if k == "SVCNAME" || strings.HasPrefix(k, "RC_") ||
			strings.HasPrefix(k, "SSD_") || strings.HasPrefix(k, "EINFO_") {
			continue
		}
		if k == "PATH" {
			kv = "PATH=" + withoutOpenRCDirs(v)
		}
		has[k] = true
		out = append(out, kv)
	}

	given := userSpec != ""
	if !given {
		if has["HOME"] && has["USER"] {
			return out
		}
		userSpec = strconv.Itoa(os.Getuid())
	}
	var u *user.User
	var err error
	if _, numeric, perr := ParseID(userSpec); perr == nil && numeric {
		u, err = user.LookupId(userSpec)
	} else {
		u, err = user.Lookup(userSpec)
	}
	if err != nil {
		return out
	}
	for _, v := range [][2]string{{"HOME", u.HomeDir}, {"USER", u.Username}} {
		if v[1] != "" && (given || !has[v[0]]) {
			out = setEnv(out, v[0], v[1])
		}
	}
	return out
}

// setEnv replaces k in env, or adds it.
func setEnv(env []string, k, v string) []string {
	out := env[:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, k+"=") {
			out = append(out, kv)
		}
	}
	return append(out, k+"="+v)
}

// withoutOpenRCDirs is path without rc/bin and rc/sbin of a libexec
// directory.
func withoutOpenRCDirs(path string) string {
	var keep []string
	for _, d := range filepath.SplitList(path) {
		switch d {
		case "/libexec/rc/bin", "/libexec/rc/sbin", "/usr/libexec/rc/bin", "/usr/libexec/rc/sbin",
			"/lib/rc/bin", "/lib/rc/sbin", "/usr/lib/rc/bin", "/usr/lib/rc/sbin":
		default:
			keep = append(keep, d)
		}
	}
	return strings.Join(keep, ":")
}
