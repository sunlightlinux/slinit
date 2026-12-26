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
	Installs        bool   // WantedBy=, RequiredBy=, UpheldBy=, Alias= or Also=: there is something to enable
	Wanted          bool   // one of the first three
	DefaultInstance string // DefaultInstance=, "" for none
}

// ReadSystemdInstall reads the [Install] section of the unit at path, with
// its drop-ins from dirs.
func ReadSystemdInstall(scope *ManagerScope, path string, dirs []string) (SystemdInstall, error) {
	texts, _, _, err := readUnitAndDropins(nil, scope, path, dirs, filepath.Base(path))
	if err != nil {
		return SystemdInstall{}, err
	}
	set := map[string]string{}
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
				// The lists are reset by an empty line, as in applyInstallKey.
				set[m[1]] = strings.TrimSpace(m[2])
			}
		}
	}
	in := SystemdInstall{Wanted: set["WantedBy"]+set["RequiredBy"]+set["UpheldBy"] != ""}
	in.Installs = in.Wanted || set["Alias"]+set["Also"] != ""
	if d := set["DefaultInstance"]; d != "" && !strings.ContainsAny(d, "%/@ ") && ValidateServiceName("x@"+d) == nil {
		in.DefaultInstance = d
	}
	return in, nil
}
