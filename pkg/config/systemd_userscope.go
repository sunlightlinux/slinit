package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// What systemd's user manager does differently with a unit, applied
// when the unit is translated for a user instance (cfg.scope). The
// specifiers and the *-directory roots are the scope's too
// (expandSpecifiers, resolveServiceDirs); this is the rest, each the
// user manager's own rule, so a user unit loads, or is refused, where
// systemd --user would.

// finishUserScope settles, once the whole unit is read, the settings
// whose meaning a user manager changes. Nothing for the system instance.
func finishUserScope(cfg *SystemdConfig) []SystemdWarning {
	if !cfg.scope.IsUser() {
		return nil
	}
	warns := userRunAs(cfg)
	// unit_verify_contexts (src/core/unit.c): "DynamicUser= enabled for
	// user unit, which is not supported. Refusing."
	if v, ok := cfg.hasMapped("dynamic-user"); ok && v == "yes" {
		cfg.errs = append(cfg.errs, "DynamicUser=yes: a user instance cannot allocate a UID, "+
			"and systemd's user manager refuses such a unit too")
	}
	warns = append(warns, userWorkingDir(cfg)...)
	return warns
}

// userRunAs settles User= and Group=. A user manager runs every service
// as its own user: naming that user or its primary group changes
// nothing, and another one fails the start, setresuid()/setresgid()
// refused without privilege (enforce_user in src/core/exec-invoke.c,
// EXIT_USER / EXIT_GROUP). The first is dropped with a NOTE; the
// second refuses the unit at load, where it is said once instead of at
// every start. The names are compared after their specifiers expand
// (User=%u), as systemd prints them.
func userRunAs(cfg *SystemdConfig) []SystemdWarning {
	if cfg.runAs == "" {
		return nil
	}
	s := cfg.scope
	u, g, _ := strings.Cut(cfg.runAs, ":")
	u, _ = expandSpecifiers(cfg, "User", u)
	g, _ = expandSpecifiers(cfg, "Group", g)
	n := len(cfg.errs)
	if u != "" && u != s.UserName && u != strconv.Itoa(s.UID) {
		cfg.errs = append(cfg.errs, fmt.Sprintf("User=%s: a user instance runs its services as %s and cannot "+
			"switch to another user (systemd's user manager fails the start too)", u, s.UserName))
	}
	if g != "" && g != s.GroupName && g != strconv.Itoa(s.GID) {
		cfg.errs = append(cfg.errs, fmt.Sprintf("Group=%s: a user instance runs its services with group %s and cannot "+
			"switch to another group (systemd's user manager fails the start too)", g, s.GroupName))
	}
	cfg.runAs = ""
	if len(cfg.errs) > n {
		return nil
	}
	return []SystemdWarning{{"NOTE", fmt.Sprintf(
		"User=/Group= name the instance's own user (%s); a user instance runs every service as it, so run-as is left out", s.UserName)}}
}

// userWorkingDir gives a user unit the working directory systemd's user
// manager does: WorkingDirectory=~ is the home directory, and a unit
// that sets none runs there as well (unit_patch_contexts), where slinit
// would otherwise start it wherever the instance itself was started.
// systemd lets that implied home be missing; it is set here only when
// it exists, so a missing one cannot fail the start.
func userWorkingDir(cfg *SystemdConfig) []SystemdWarning {
	home := cfg.scope.Home
	switch cfg.workingDir {
	case "~", "-~":
		if home == "" {
			cfg.workingDir = ""
			return []SystemdWarning{{"WARN", "WorkingDirectory=~: this user instance knows no home directory; left out"}}
		}
		// "-": a missing directory is no error (systemd ignores it).
		// slinit's working-dir has no such prefix, so a missing home is
		// left out rather than written and failing the start.
		if cfg.workingDir == "-~" {
			if fi, err := os.Stat(home); err != nil || !fi.IsDir() {
				cfg.workingDir = ""
				return nil
			}
		}
		cfg.workingDir = home
	case "":
		if home == "" || strings.TrimSpace(cfg.chroot) != "" {
			return nil
		}
		if fi, err := os.Stat(home); err == nil && fi.IsDir() {
			cfg.workingDir = home
		}
	}
	return nil
}
