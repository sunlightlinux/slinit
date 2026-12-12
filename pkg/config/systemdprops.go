package config

import (
	"bytes"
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
		unit := "[Service]\nExecStart=/bin/true\n" + strings.Join(extra, "\n") + "\n"
		if err := os.WriteFile(path, []byte(unit), 0o600); err != nil {
			return nil, nil, nil, err
		}
		cfg, warns, err := ConvertSystemdUnit(path)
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

// baselineKeys are the slinit keys a bare unit converts to, by the
// systemd directive that sets them.
var baselineKeys = map[string][]string{
	"Type": {"type"}, "Restart": {"restart"},
	"StandardOutput": {"log-type"}, "StandardError": {"log-type"},
}
