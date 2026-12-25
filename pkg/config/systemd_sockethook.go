package config

import (
	"fmt"
	"path/filepath"
	"strings"
)

// sdSocketHookKeys are the Exec lines of a socket unit slinit runs, and the
// settings they become. ExecStopPre= is not among them: slinit closes the
// sockets where nothing can wait for a command.
var sdSocketHookKeys = []struct{ key, setting string }{
	{"ExecStartPre", "socket-pre-start-command"},
	{"ExecStartPost", "socket-post-start-command"},
	{"ExecStopPost", "socket-post-stop-command"},
}

// sdSocketHooks puts the Exec lines of the socket unit name, lines by key,
// into s.opts.hooks.
//
// systemd runs them in the socket unit's own context: as root, whatever User=
// and sandbox the service has, unless the socket unit has such settings
// itself. slinit runs them as itself and has no such settings for them, so
// with one of those in the unit (confined) they are left out: nothing is run
// with more rights than the unit gives it.
//
// Where an ExecStartPre= without "-" fails, systemd does not open the
// sockets. slinit has always started the service without running it, so it is
// not taken over but noted: a start that works must not begin to fail.
func sdSocketHooks(cfg *SystemdConfig, s *sdSocket, name, path string, lines map[string][]string, confined []string, timeout string) []SystemdWarning {
	var warns []SystemdWarning
	warn := func(level, format string, a ...any) {
		warns = append(warns, SystemdWarning{level, name + ": " + fmt.Sprintf(format, a...)})
	}
	// The shared messages name the setting, which the service has as well.
	named := func(ws []SystemdWarning) {
		for _, w := range ws {
			warn(w.Level, "%s", w.Msg)
		}
	}
	// Specifiers are the socket unit's, and none of the service's settings
	// apply to its commands.
	self := &SystemdConfig{svcName: strings.TrimSuffix(name, ".socket"), specUnit: name, unitPath: path, scope: cfg.scope, live: cfg.live}
	for _, h := range sdSocketHookKeys {
		var all []foldCmd
		strict := false
		for _, line := range lines[h.key] {
			if s.opts.accept {
				warn("NOTE", "%s=%s not run: with Accept=yes slinit-inetd opens the sockets, not slinit", h.key, line)
				continue
			}
			if len(confined) > 0 {
				warn("WARN", "%s=%s not run: the unit sets %s for its commands, and slinit would run them as itself without that",
					h.key, line, strings.Join(confined, ", "))
				continue
			}
			cmds, w, err := parseExecLine(self, h.key, line)
			named(w)
			if err != nil {
				warn("WARN", "%v — not run (systemd refuses the socket unit)", err)
				continue
			}
			for _, c := range cmds {
				if len(c.cmd.argv) > 0 && filepath.Base(c.cmd.argv[0]) == "systemctl" {
					warn("NOTE", "%s=%s has no slinit equivalent", h.key, line)
					continue
				}
				// Every one runs as slinit, with or without the prefixes for that.
				c.fullPriv, c.noSetuid = false, false
				rt := runtimeVars(c.refs) && !c.cmd.hasArgv0
				argv := c.cmd.argv
				if rt {
					argv = runtimeShellArgv(argv)
				}
				if c.ignoreFailure && h.key == "ExecStartPre" {
					argv = ignoreFailureArgv(argv)
				}
				value, ok := slinitCommandValue(argv)
				if !ok || strings.HasPrefix(value, "+") {
					warn("WARN", "%s=%s cannot be written as a slinit command — not run", h.key, line)
					continue
				}
				if rt {
					warn("NOTE", "%s= uses %s — expanded when the command runs, from slinit's own environment and what setenv-global "+
						"adds to it, not from the service's environment or env-file, as in systemd", h.key, strings.Join(c.refs, " "))
					named(warnExecVars(h.key, nil, c.bad))
				} else {
					named(warnExecVars(h.key, c.refs, c.bad))
				}
				named(execPrefixNotes(h.key, line, c.execPrefixes))
				strict = strict || !c.ignoreFailure
				all = append(all, foldCmd{argv: c.cmd.argv, ignore: c.ignoreFailure, value: value, argv0: c.cmd.hasArgv0, shellSet: refsShellSet(c.refs)})
			}
		}
		if len(all) == 0 {
			continue
		}
		value, priv := all[0].value, false
		if len(all) == 1 && all[0].argv0 {
			warn("WARN", "%s=%s: the program gets its path as argv[0], not the name \"@\" gives", h.key, value)
		}
		fold := foldStartHooks(h.key, h.setting, all, &value, &priv)
		if h.key == "ExecStartPre" && strict {
			warn("WARN", "ExecStartPre=%s not run: where it fails, systemd does not open the socket and the service is not started, "+
				"but slinit starts it; to have that too, set socket-pre-start-command = %s", strings.Join(lines[h.key], "; "), value)
			continue
		}
		named(fold)
		if s.opts.hooks == nil {
			s.opts.hooks = map[string]string{}
		}
		s.opts.hooks[h.setting] = value
	}
	if us, ok := sdTimespanUsec(timeout); len(s.opts.hooks) > 0 && timeout != "" && !(ok && us == 90_000_000) {
		warn("NOTE", "TimeoutSec=%s not carried: slinit gives the socket's commands 90 seconds", timeout)
	}
	return warns
}
