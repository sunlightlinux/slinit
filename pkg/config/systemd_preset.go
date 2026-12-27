package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/posixglob"
)

// systemd's preset files (systemd.preset(5)): which units a distribution
// wants enabled once they are installed. slinitctl preset and preset-all
// read them.

// SystemdPresetRule is one line of a preset file.
type SystemdPresetRule struct {
	Action    string // "enable", "disable", "ignore"
	Pattern   string
	Instances []string // of the template Pattern names, for enable
}

// PresetDirs are the directories of preset files, highest priority first.
func (s *ManagerScope) PresetDirs() []string {
	sub := "systemd/system-preset"
	if s.IsUser() {
		sub = "systemd/user-preset"
	}
	return []string{"/etc/" + sub, "/run/" + sub, "/usr/local/lib/" + sub, "/usr/lib/" + sub}
}

// ReadSystemdPresets reads the *.preset files of dirs in the order of their
// names, one in an earlier directory in place of the same name in a later
// one (a link to /dev/null, or an empty file, so hides it). warn is told of
// each line that is no rule.
func ReadSystemdPresets(dirs []string, warn func(string)) ([]SystemdPresetRule, error) {
	files := map[string]string{}
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, e := range entries {
			if n := e.Name(); strings.HasSuffix(n, ".preset") && n[0] != '.' && files[n] == "" {
				files[n] = filepath.Join(d, n)
			}
		}
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	var rules []SystemdPresetRule
	for _, n := range names {
		r, err := readPresetFile(files[n], warn)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		rules = append(rules, r...)
	}
	return rules, nil
}

func readPresetFile(path string, warn func(string)) ([]SystemdPresetRule, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var rules []SystemdPresetRule
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		w := strings.Fields(line)
		r := SystemdPresetRule{Action: w[0]}
		switch {
		case len(w) < 2 || w[0] != "enable" && w[0] != "disable" && w[0] != "ignore":
		case w[0] == "enable":
			// Instances only of a template named whole.
			if len(w) == 2 || strings.Contains(w[1], "@.") {
				r.Pattern, r.Instances = w[1], w[2:]
			}
		default:
			r.Pattern = strings.Join(w[1:], " ")
		}
		if r.Pattern == "" {
			warn(fmt.Sprintf("%s:%d: %q is no preset rule; ignored", path, n, line))
			continue
		}
		rules = append(rules, r)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rules, nil
}

// SystemdPresetOf is what rules say of the unit: the action of the first
// that matches, "enable" where none does, as systemd has it, and matched
// whether one did. instances are those to enable of a template.
func SystemdPresetOf(rules []SystemdPresetRule, unit string) (action string, instances []string, matched bool) {
	prefix, rest, isInstance := strings.Cut(unit, "@")
	instance := strings.TrimSuffix(rest, filepath.Ext(rest))
	for _, r := range rules {
		if len(r.Instances) > 0 && isInstance && r.Pattern == prefix+"@"+filepath.Ext(rest) {
			if instance == "" {
				return r.Action, r.Instances, true
			}
			if slices.Contains(r.Instances, instance) {
				return r.Action, nil, true
			}
		}
		if posixglob.Match(r.Pattern, unit) {
			return r.Action, nil, true
		}
	}
	return "enable", nil, false
}

// SystemdInstall is what a unit's [Install] section says of enabling it.
type SystemdInstall struct {
	Installs        bool     // WantedBy=, RequiredBy=, UpheldBy=, Alias= or Also=: there is something to enable
	WantedBy        []string // the units of the first three
	Also            []string // Also=: the units enabled and disabled with this one
	DefaultInstance string   // DefaultInstance=, "" for none
}

// ReadSystemdInstall reads the [Install] section of unit, whose file (its
// template's, for an instance) is path, with its drop-ins from dirs.
func ReadSystemdInstall(scope *ManagerScope, unit, path string, dirs []string) (SystemdInstall, error) {
	texts, _, _, err := readUnitAndDropins(nil, scope, path, dirs, unit)
	if err != nil {
		return SystemdInstall{}, err
	}
	set := map[string]string{}
	wanted := map[string][]string{}
	var in SystemdInstall
	spec := &SystemdConfig{svcName: strings.TrimSuffix(unit, ".service"), specUnit: unit, scope: scope, live: true}
	units := func(key, val string) []string {
		val, _ = expandUnitRefs(spec, key, val)
		return strings.Fields(val)
	}
	for _, text := range texts {
		section := ""
		for _, raw := range joinSystemdLines(text) {
			line := strings.TrimSpace(raw)
			if strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			if m := sectionRe().FindStringSubmatch(line); m != nil {
				section = m[1]
			} else if m := kvRe().FindStringSubmatch(line); m != nil && section == "Install" {
				key, val := m[1], strings.TrimSpace(m[2])
				switch key {
				case "WantedBy", "RequiredBy", "UpheldBy":
					// An empty line resets the list, as in applyInstallKey.
					if val == "" {
						wanted[key] = nil
					}
					wanted[key] = append(wanted[key], units(key, val)...)
				case "Also":
					// Nothing takes one back (config_parse_also).
					in.Also = append(in.Also, units(key, val)...)
				default:
					set[key] = val
				}
			}
		}
	}
	in.WantedBy = slices.Concat(wanted["WantedBy"], wanted["RequiredBy"], wanted["UpheldBy"])
	in.Installs = len(in.WantedBy)+len(in.Also) > 0 || set["Alias"] != ""
	if d := set["DefaultInstance"]; d != "" && !strings.ContainsAny(d, "%/@ ") && ValidateServiceName("x@"+d) == nil {
		in.DefaultInstance = d
	}
	return in, nil
}

// sdBootTargets are the targets every boot of systemd reaches, in the system
// instance or a user's: a unit one of them wants is started by slinit's boot
// service. The others start when something asks (network-online.target, a
// device's bluetooth.target), at another time (reboot.target), or with the
// desktop session, not the user's manager (graphical-session.target). The
// remote-* ones and machines.target are wanted by multi-user.target, by
// systemd's own preset.
var sdBootTargets = []string{
	"default.target", "multi-user.target", "graphical.target", "basic.target", "sysinit.target", "local-fs.target",
	"remote-fs.target", "swap.target", "cryptsetup.target", "veritysetup.target", "integritysetup.target", "clonesetup.target",
	"remote-cryptsetup.target", "remote-veritysetup.target", "remote-integritysetup.target",
	"sockets.target", "timers.target", "paths.target", "imports.target", "machines.target",
	"slices.target", "getty.target", "runlevel2.target", "runlevel3.target", "runlevel4.target", "runlevel5.target",
}

// StartsAtBoot reports whether enabling the unit has systemd start it at
// boot: a target of the boot wants it, or a unit for which enabled holds.
func (in SystemdInstall) StartsAtBoot(enabled func(unit string) bool) bool {
	return slices.ContainsFunc(in.WantedBy, func(u string) bool { return slices.Contains(sdBootTargets, u) || enabled(u) })
}
