package config

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// ManagerScope is the service manager a loader serves: the system
// instance (PID 1, or slinit -s) or one user's (slinit -u). A nil
// *ManagerScope is the system instance, so a loader nobody configured,
// and every caller that predates user scopes, keeps the system values.
//
// The scope decides what systemd's own RuntimeScope decides:
//
//   - where a systemd unit is looked for (UnitDirs): a user instance
//     reads the user units packages ship in /usr/lib/systemd/user and
//     never the system's /usr/lib/systemd/system, which would run a
//     system service unprivileged under the user's name;
//   - what the specifiers %t %S %C %L %E %D %h %s %u %U %g %G stand for
//     (systemd.unit(5) "Specifiers", src/core/unit-printf.c);
//   - under which roots runtime-, state-, cache-, logs- and
//     configuration-directory are made (systemd.exec(5), the table under
//     RuntimeDirectory=): $XDG_RUNTIME_DIR, $XDG_STATE_HOME,
//     $XDG_CACHE_HOME, $XDG_STATE_HOME/log and $XDG_CONFIG_HOME for a
//     user, /run, /var/lib, /var/cache, /var/log and /etc otherwise.
//
// Build a user scope with UserManagerScope (tests, with an injected
// environment) or CurrentManagerScope (the daemon and the tools).
type ManagerScope struct {
	// User is set for a per-user instance.
	User bool

	UID, GID  int
	UserName  string // %u
	GroupName string // %g
	Home      string // %h
	Shell     string // %s

	// The roots of the managed directories, and of %t %S %C %L %E. An
	// empty one is unknown: $XDG_RUNTIME_DIR unset, or no home directory.
	RuntimeDir, StateDir, CacheDir, LogsDir, ConfigDir string
	// DataDir is %D, $XDG_DATA_HOME.
	DataDir string

	// UnitDirs is the systemd unit search path, highest priority first,
	// whether each exists or not (ExistingUnitDirs filters).
	UnitDirs []string
}

// IsUser reports whether s is a per-user scope; nil is the system's.
func (s *ManagerScope) IsUser() bool { return s != nil && s.User }

// serviceDirRoot is the root a runtime-, state-, cache-, logs- or
// configuration-directory name is made under, by kind as
// process.ServiceDir names it; "" when a user scope does not know it.
func (s *ManagerScope) serviceDirRoot(kind string) string {
	system := map[string]string{
		"runtime":       "/run",
		"state":         "/var/lib",
		"cache":         "/var/cache",
		"logs":          "/var/log",
		"configuration": "/etc",
	}[kind]
	if !s.IsUser() {
		return system
	}
	root := map[string]string{
		"runtime":       s.RuntimeDir,
		"state":         s.StateDir,
		"cache":         s.CacheDir,
		"logs":          s.LogsDir,
		"configuration": s.ConfigDir,
	}[kind]
	if root == "" {
		// A user instance without $XDG_RUNTIME_DIR (or a home) keeps the
		// system root it used before 4.14.0: refusing the description
		// at load instead failed the whole boot graph of a setup that
		// worked - against a directory an admin created for the user,
		// or as root - where now only that service's start may fail.
		return system
	}
	return root
}

// UnitSearchPath is the systemd unit search path of s, highest priority
// first, whether each directory exists or not: DefaultSystemdDirs for
// the system instance, UnitDirs for a user's.
func (s *ManagerScope) UnitSearchPath() []string {
	if !s.IsUser() {
		return DefaultSystemdDirs
	}
	return s.UnitDirs
}

// ExistingUnitDirs is the unit search path of s, those directories that
// exist, each once.
func (s *ManagerScope) ExistingUnitDirs() []string {
	return existingDirs(s.UnitSearchPath())
}

// UserIdentity is who a user scope is for: what the passwd and group
// databases say about the user the instance runs as.
type UserIdentity struct {
	UID, GID  int
	UserName  string
	GroupName string
	Home      string // the passwd home, used when $HOME is not absolute
	Shell     string // the passwd shell, used when $SHELL is not absolute
}

// UserManagerScope builds the scope of a user instance run by id, with
// the XDG variables read through getenv (os.Getenv in the daemon; a map
// in tests, so no test reads the real $HOME). The values follow
// systemd's sd-path: an XDG variable counts only when it is an absolute
// path, otherwise the home-relative default applies; $XDG_RUNTIME_DIR
// has no default (pam_slinit or pam_systemd sets it), so RuntimeDir is
// empty without it.
func UserManagerScope(getenv func(string) string, id UserIdentity) *ManagerScope {
	abs := func(v string) string {
		if filepath.IsAbs(v) {
			return filepath.Clean(v)
		}
		return ""
	}
	home := abs(getenv("HOME"))
	if home == "" {
		home = abs(id.Home)
	}
	shell := abs(getenv("SHELL"))
	if shell == "" {
		shell = abs(id.Shell)
	}
	if shell == "" {
		shell = "/bin/sh"
	}
	// fromHome is sd-path's from_home_dir: the variable when absolute,
	// else the home directory's default, else unknown.
	fromHome := func(env, def string) string {
		if v := abs(getenv(env)); v != "" {
			return v
		}
		if home == "" {
			return ""
		}
		return filepath.Join(home, def)
	}
	s := &ManagerScope{
		User:       true,
		UID:        id.UID,
		GID:        id.GID,
		UserName:   id.UserName,
		GroupName:  id.GroupName,
		Home:       home,
		Shell:      shell,
		RuntimeDir: abs(getenv("XDG_RUNTIME_DIR")),
		StateDir:   fromHome("XDG_STATE_HOME", ".local/state"),
		CacheDir:   fromHome("XDG_CACHE_HOME", ".cache"),
		ConfigDir:  fromHome("XDG_CONFIG_HOME", ".config"),
		DataDir:    fromHome("XDG_DATA_HOME", ".local/share"),
	}
	if s.StateDir != "" {
		s.LogsDir = filepath.Join(s.StateDir, "log")
	}
	s.UnitDirs = userUnitDirs(getenv, s)
	return s
}

// userUnitDirs is the user manager's unit search path, in the order of
// systemd.unit(5) "User Unit Search Path" (lookup_paths_init,
// user_unit_search_dirs in src/libsystemd/sd-path/path-lookup.c), less
// the generator and transient directories slinit has no use
// for:
//
//	$XDG_CONFIG_HOME/systemd/user.control  (systemctl --user set-property)
//	$XDG_RUNTIME_DIR/systemd/user.control  (the same with --runtime)
//	$XDG_CONFIG_HOME/systemd/user  (~/.config/systemd/user)
//	$XDG_CONFIG_DIRS/systemd/user  (/etc/xdg/systemd/user)
//	/etc/systemd/user
//	$XDG_RUNTIME_DIR/systemd/user
//	/run/systemd/user
//	$XDG_DATA_HOME/systemd/user    (~/.local/share/systemd/user)
//	$XDG_DATA_DIRS/systemd/user    (/usr/local/share, /usr/share)
//	/usr/local/lib/systemd/user
//	/usr/local/share/systemd/user
//	/usr/lib/systemd/user
//	/usr/share/systemd/user
func userUnitDirs(getenv func(string) string, s *ManagerScope) []string {
	const sub = "systemd/user"
	var dirs []string
	add := func(d string) {
		if d != "" {
			dirs = append(dirs, filepath.Join(d, sub))
		}
	}
	// $XDG_CONFIG_DIRS and $XDG_DATA_DIRS: colon-separated, relative
	// entries ignored, as the XDG Base Directory spec asks.
	list := func(env, def string) {
		v := getenv(env)
		if v == "" {
			v = def
		}
		for _, d := range strings.Split(v, ":") {
			if filepath.IsAbs(d) {
				add(filepath.Clean(d))
			}
		}
	}
	for _, d := range []string{s.ConfigDir, s.RuntimeDir} {
		if d != "" {
			dirs = append(dirs, filepath.Join(d, sub+".control"))
		}
	}
	add(s.ConfigDir)
	list("XDG_CONFIG_DIRS", "/etc/xdg")
	dirs = append(dirs, "/etc/systemd/user")
	add(s.RuntimeDir)
	dirs = append(dirs, "/run/systemd/user")
	add(s.DataDir)
	list("XDG_DATA_DIRS", "/usr/local/share:/usr/share")
	dirs = append(dirs,
		"/usr/local/lib/systemd/user",
		"/usr/local/share/systemd/user",
		"/usr/lib/systemd/user",
		"/usr/share/systemd/user",
	)
	// Once each, the first place wins: /usr/share comes from both
	// $XDG_DATA_DIRS and the fixed list.
	seen := map[string]bool{}
	out := dirs[:0]
	for _, d := range dirs {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// CurrentManagerScope is the scope of the instance this process runs:
// nil (the system's) unless user is set, then the user scope of the
// calling user, from the process environment and the user databases.
// A user unknown to the databases (a container's bare UID) still gets
// a scope, with its numbers for names.
func CurrentManagerScope(user bool) *ManagerScope {
	if !user {
		return nil
	}
	return UserManagerScope(os.Getenv, currentIdentity())
}

func currentIdentity() UserIdentity {
	id := UserIdentity{UID: os.Getuid(), GID: os.Getgid()}
	id.UserName = strconv.Itoa(id.UID)
	id.GroupName = strconv.Itoa(id.GID)
	if u, err := user.LookupId(id.UserName); err == nil {
		id.UserName, id.Home = u.Username, u.HomeDir
	}
	if g, err := user.LookupGroupId(id.GroupName); err == nil {
		id.GroupName = g.Name
	}
	id.Shell = passwdShell(id.UID)
	return id
}

// passwdShell is the login shell /etc/passwd gives uid, "" if none.
// os/user has no shell field.
func passwdShell(uid int) string {
	b, err := os.ReadFile(passwdShellPath)
	if err != nil {
		return ""
	}
	want := strconv.Itoa(uid)
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(line, ":")
		if len(f) == 7 && f[2] == want && strings.IndexAny(line, "#+-") != 0 {
			return f[6]
		}
	}
	return ""
}
