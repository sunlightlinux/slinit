package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// noteTargetsStart names what the targets this unit pulls in start:
// sshd.service has Wants= and After= on sshd-keygen.target, whose file
// wants the services that make the host keys. slinit has no targets and
// drops the reference, so those services are not started for the unit. A
// service of a target's file and one linked in its .wants or .requires
// directory are named alike, also those of a target it pulls in.
func noteTargetsStart(cfg *SystemdConfig) []SystemdWarning {
	var warns []SystemdWarning
	seen := map[string]bool{cfg.svcName + ".service": true}
	for _, n := range slices.Concat(cfg.depends, cfg.waitsFor, cfg.wants) {
		seen[n+".service"] = true
	}
	for _, target := range cfg.pullsTargets {
		var names []string
		for queue := []string{target}; len(queue) > 0; queue = queue[1:] {
			for _, u := range targetStarts(cfg, queue[0]) {
				s, isService := strings.CutSuffix(u, ".service")
				if seen[u] || !isService && !strings.HasSuffix(u, ".target") {
					continue
				}
				seen[u] = true
				if !isService {
					queue = append(queue, u)
				} else if p := unitInDirs(u, cfg.unitDirs); p != "" && !systemdUnitMasked(p) && !strings.HasSuffix(s, "@") {
					names = append(names, s)
				}
			}
		}
		if len(names) == 0 {
			continue
		}
		list := strings.Join(names, " ")
		if n := len(names) - 5; n > 0 {
			list = fmt.Sprintf("%s and %d more", strings.Join(names[:5], " "), n)
		}
		warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s also starts %s, and slinit, which has no targets, "+
			"does not: add `waits-for: NAME` for each that this service needs", target, list)})
	}
	return warns
}

// targetStarts are the units that target pulls in: those its file names
// and those linked in TARGET.wants and TARGET.requires.
func targetStarts(cfg *SystemdConfig, target string) []string {
	path := unitInDirs(target, cfg.unitDirs)
	if path == "" || systemdUnitMasked(path) {
		return nil
	}
	var units []string
	// A file that cannot be read has nothing to name.
	texts, _, _, _ := readUnitAndDropins(nil, cfg.scope, path, cfg.unitDirs, target)
	prev := cfg.specUnit
	cfg.specUnit = target // %i is the target's
	for _, text := range texts {
		section := ""
		for _, raw := range joinSystemdLines(text) {
			line := strings.TrimSpace(raw)
			if m := sectionRe().FindStringSubmatch(line); m != nil {
				section = m[1]
			} else if m := kvRe().FindStringSubmatch(line); m != nil && section == "Unit" &&
				slices.Contains([]string{"Wants", "Requires", "BindsTo"}, m[1]) {
				val, _ := expandUnitRefs(cfg, m[1], m[2])
				units = append(units, strings.Fields(val)...)
			}
		}
	}
	cfg.specUnit = prev
	for _, dir := range cfg.unitDirs {
		for _, suffix := range []string{".wants", ".requires"} {
			entries, _ := os.ReadDir(filepath.Join(dir, target+suffix)) // most often there is none
			for _, e := range entries {
				units = append(units, e.Name())
			}
		}
	}
	return units
}

// unitInDirs is the first file of a unit's name in dirs, a mask's too.
func unitInDirs(name string, dirs []string) string {
	return findOwnUnit(name, func(n string) string {
		for _, d := range dirs {
			p := filepath.Join(d, n)
			if st, err := os.Stat(p); err == nil && (st.Mode().IsRegular() || systemdUnitMasked(p)) {
				return p
			}
		}
		return ""
	})
}

// appendTargets adds the targets among refs that list has not.
func appendTargets(list, refs []string) []string {
	for _, r := range refs {
		if strings.HasSuffix(r, ".target") && !slices.Contains(list, r) {
			list = append(list, r)
		}
	}
	return list
}
