package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SystemdProperties maps systemd [Service] assignments, as systemd-run
// -p takes them (MemoryMax=500M, NoExecPaths=/), to slinit setting
// lines, through the same loader that reads .service units, with its
// notes and warnings. Only what the properties add is returned: the
// lines a bare unit converts to (type, command, restart, logging) are
// left to the caller.
//
// A specifier for the unit's name or a path made of it (%n, %d) is literal,
// as every specifier is for systemd-run -p: the name here is that of a
// temporary file, not the service's.
func SystemdProperties(props []string) ([]string, []SystemdWarning, error) {
	for _, p := range props {
		if k, _, ok := strings.Cut(p, "="); !ok || k == "" || strings.ContainsAny(p, "\n\r") {
			return nil, nil, fmt.Errorf("property %q is not NAME=VALUE", p)
		}
		if k, _, _ := strings.Cut(p, "="); strings.HasPrefix(k, "Exec") {
			return nil, nil, fmt.Errorf("property %s: the command is given after --", k)
		}
	}
	dir, err := os.MkdirTemp("", "slinit-props.")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	render := func(extra []string) (map[string]bool, []string, []SystemdWarning, error) {
		path := filepath.Join(dir, "run.service")
		unit := "[Service]\nExecStart=/bin/true\n"
		for _, p := range extra {
			unit += endLine(p) + "\n"
		}
		if err := os.WriteFile(path, []byte(unit), 0o600); err != nil {
			return nil, nil, nil, err
		}
		cfg, warns, err := convertServiceUnit(&SystemdConfig{properties: true}, path, nil)
		if err != nil {
			return nil, nil, nil, err
		}
		warns = dropImpliedSlice(cfg, warns)
		warns = dropFilterSlice(cfg, warns)
		var b bytes.Buffer
		EmitSlinitFile(&b, cfg)
		set := map[string]bool{}
		var lines []string
		for _, l := range strings.Split(b.String(), "\n") {
			if l = strings.TrimSpace(l); l == "" || strings.HasPrefix(l, "#") {
				continue
			}
			set[l] = true
			lines = append(lines, l)
		}
		return set, lines, warns, nil
	}
	base, _, _, err := render(nil)
	if err != nil {
		return nil, nil, err
	}
	_, lines, warns, err := render(props)
	if err != nil {
		return nil, nil, err
	}
	// A line the bare unit has too is kept when a property names its
	// key (Type=simple's type = process, StandardOutput=journal's
	// log-type = journal): the caller's own defaults may differ.
	named := map[string]bool{}
	for _, p := range props {
		k, _, _ := strings.Cut(p, "=")
		for _, key := range baselineKeys[k] {
			named[key] = true
		}
	}
	var out []string
	for _, l := range lines {
		key, _, _ := strings.Cut(l, "=")
		if !base[l] || named[strings.TrimSpace(key)] {
			out = append(out, l)
		}
	}
	return out, warns, nil
}

// SystemdTriggerProperties maps [Timer] and [Path] assignments, as
// systemd-run's --timer-property and --path-property take them, to the
// slinit settings of the service they start, as the loader reads a service's
// .timer and .path units. scripted says how the service runs its command,
// which decides how a path runs it again. A line the loader would leave out
// is an error, as is a timer or a path unit that would start nothing.
func SystemdTriggerProperties(scripted bool, timer, path []string) ([]string, []SystemdWarning, error) {
	dir, err := os.MkdirTemp("", "slinit-props.")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	service := "[Service]\nExecStart=/bin/true\n"
	if scripted {
		service += "Type=oneshot\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "run.service"), []byte(service), 0o600); err != nil {
		return nil, nil, err
	}
	for _, u := range []struct {
		file, section string
		lines         []string
	}{{"run.timer", "Timer", timer}, {"run.path", "Path", path}} {
		if len(u.lines) == 0 {
			continue
		}
		text := "[" + u.section + "]\n"
		for _, l := range u.lines {
			if k, _, ok := strings.Cut(l, "="); !ok || k == "" || strings.ContainsAny(l, "\n\r") {
				return nil, nil, fmt.Errorf("property %q is not NAME=VALUE", l)
			}
			text += endLine(l) + "\n"
		}
		if err := os.WriteFile(filepath.Join(dir, u.file), []byte(text), 0o600); err != nil {
			return nil, nil, err
		}
	}
	cfg, all, err := convertServiceUnit(&SystemdConfig{properties: true}, filepath.Join(dir, "run.service"), nil)
	if err != nil {
		return nil, nil, err
	}
	var warns []SystemdWarning
	started := 0
	for _, w := range all {
		msg, own := strings.CutPrefix(w.Msg, "run.timer: ")
		if !own {
			msg, own = strings.CutPrefix(w.Msg, "run.path: ")
		}
		switch {
		case w.Level == "NOTE" && (strings.HasPrefix(w.Msg, "run.timer read: ") || strings.HasPrefix(w.Msg, "run.path read: ")):
			started++ // finishTriggerUnit: it has something to start the service at
		case w.Level == "WARN" && own:
			return nil, nil, errors.New(msg)
		case own:
			warns = append(warns, SystemdWarning{w.Level, msg})
		}
	}
	if len(timer) > 0 {
		started--
	}
	if len(path) > 0 {
		started--
	}
	if started < 0 {
		return nil, nil, errors.New("the timer or path options name no time, and no path, to start the command at")
	}
	var lines []string
	for _, kv := range cfg.mapped {
		k, add := strings.CutSuffix(kv.key, "+")
		if !strings.HasPrefix(k, "start-on-") && k != "manual" {
			continue
		}
		op := " = "
		if add {
			op = " += "
		}
		lines = append(lines, k+op+kv.value)
	}
	return lines, warns, nil
}

// baselineKeys are the slinit keys a bare unit converts to, by the
// systemd directive that sets them.
var baselineKeys = map[string][]string{
	"Type": {"type"}, "Restart": {"restart"},
	"StandardOutput": {"log-type"}, "StandardError": {"log-type"},
}

// endLine is a unit file line that the next one does not continue: a
// line ending in an unescaped backslash takes the next one for its own
// rest (joinSystemdLines), so a property such as Environment=DIR=C:\
// swallowed the one after it, and its value went on with that one's
// name. A blank after the backslash ends the line, and is stripped from
// the value, which keeps its backslash (systemd's
// unit_escape_line_continuations).
func endLine(l string) string {
	n := len(l) - len(strings.TrimRight(l, `\`))
	if n%2 == 1 {
		return l + " "
	}
	return l
}
