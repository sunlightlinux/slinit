package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/unitname"
)

// Instances of a template unit: foo@bar.service, with no file of that
// name, is foo@.service read with bar as its %i (unit_file_find_fragment
// in src/shared/unit-file.c). The service is foo@bar, beside the
// instances of slinit's own templates, whose description is the file foo.

// systemdTemplate is the template unit file name of the service name, an
// instance (foo@bar or foo@bar.service: foo@.service), or "" when name is
// no instance systemd would take for one. Its characters are only those a
// unit name may have: the instance goes into the description's text.
func systemdTemplate(name string) string {
	unit := strings.TrimSuffix(name, ".service") + ".service"
	if !unitname.IsValid(unit, unitname.Instance) {
		return ""
	}
	tmpl, err := unitname.TemplateOf(unit)
	if err != nil {
		return ""
	}
	return tmpl
}

// SystemdUnitFileNames are the unit files the service name may be read
// from, in the order the loader looks for each in every unit directory:
// its own, and for an instance its template. A name like srv-data.mount is
// the unit's whole one (systemd_mount.go), and srv-data.mount.service after it.
func SystemdUnitFileNames(name string) []string {
	var names []string
	if mountUnitSuffix(name) != "" {
		names = append(names, name)
	}
	names = append(names, strings.TrimSuffix(name, ".service")+".service")
	if tmpl := systemdTemplate(name); tmpl != "" {
		names = append(names, tmpl)
	}
	return names
}

// cutInstance splits a service name into its prefix and its instance.
func cutInstance(name string) (prefix, instance string, ok bool) {
	return strings.Cut(name, "@")
}

// systemdInstanceAlias is systemdAliasTarget for an instance: path is the
// file name was found at, foo@bar.service or foo@.service. A link to
// another template is that one's instance of the same name (autovt@tty2 is
// getty@tty2 through autovt@.service), and one to an instance is that
// instance. A link to the unit's own template is no other name.
func systemdInstanceAlias(path, name string, dirs []string) string {
	prefix, instance, _ := cutInstance(strings.TrimSuffix(name, ".service"))
	target, ok := strings.CutSuffix(aliasedUnit(path, dirs), ".service")
	p, i, isInst := cutInstance(target)
	if !ok || !isInst || p == prefix || i != "" && i != instance ||
		findUnitFile(target+".service", dirs) == "" {
		return ""
	}
	return p + "@" + instance
}

// danglingInstanceAlias is the instance that path, a link foo@bar.service in
// a unit directory, names, when that instance has no file of its own and is
// read from its template: the link then leads nowhere, and systemd, which
// goes by the names, has foo@bar as another name of it. "" otherwise.
func danglingInstanceAlias(path, name string, dirs []string) string {
	prefix, instance, isInst := cutInstance(strings.TrimSuffix(name, ".service"))
	if !isInst || instance == "" || filepath.Base(path) != prefix+"@"+instance+".service" {
		return ""
	}
	to, err := os.Readlink(path)
	if err != nil {
		return ""
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if !filepath.IsAbs(to) {
		to = filepath.Join(filepath.Dir(path), to)
	}
	p, i, _ := cutInstance(strings.TrimSuffix(filepath.Base(to), ".service"))
	target := p + "@" + instance
	if filepath.Ext(to) != ".service" || i != instance || p == prefix ||
		!slices.Contains(dirs, filepath.Dir(to)) && filepath.Dir(to) != filepath.Dir(path) {
		return ""
	}
	if tmpl := systemdTemplate(target); tmpl == "" || findUnitFile(tmpl, dirs) == "" {
		return ""
	}
	return target
}

// findOwnUnit is the socket, timer or path unit of the service
// name: NAME.socket, or for an instance that has none foo@.socket. first
// finds one name in the unit directories.
func findOwnUnit(name string, first func(string) string) string {
	if p := first(name); p != "" {
		return p
	}
	if !unitname.IsValid(name, unitname.Instance) {
		return ""
	}
	prefix, _, _ := cutInstance(name)
	return first(prefix + "@" + filepath.Ext(name))
}

// systemdUnitState reports whether one of the unit files of name is in
// dirs, and whether the first one found is a mask.
func systemdUnitState(name string, dirs []string) (found, masked bool) {
	for _, unit := range SystemdUnitFileNames(name) {
		for _, dir := range dirs {
			p := filepath.Join(dir, unit)
			if _, err := os.Lstat(p); err != nil {
				continue
			}
			if systemdUnitMasked(p) {
				return true, true
			}
			if IsSystemdUnit(p) || danglingInstanceAlias(p, name, dirs) != "" {
				return true, false
			}
		}
	}
	return false, false
}

// systemdUnitRefs are the directives whose value is a list of unit names,
// each of which may hold specifiers (BindsTo=user-runtime-dir@%i.service).
var systemdUnitRefs = map[string]bool{
	"After": true, "Before": true, "Requires": true, "RequiresOverridable": true, "BindsTo": true, "BindTo": true,
	"Requisite": true, "RequisiteOverridable": true, "Wants": true, "Conflicts": true, "OnFailure": true,
	"OnSuccess": true, "Upholds": true, "PropagatesReloadTo": true, "PropagateReloadTo": true,
	"ReloadPropagatedFrom": true, "PropagateReloadFrom": true, "PropagatesStopTo": true, "StopPropagatedFrom": true,
	"PartOf": true, "Sockets": true,
}

// expandUnitRefs expands the specifiers in the names of val, each on its
// own: the value of one (a %I of "a\x20b") splits no name in two.
func expandUnitRefs(cfg *SystemdConfig, key, val string) (string, []SystemdWarning) {
	if strings.IndexByte(val, '%') < 0 {
		return val, nil
	}
	var warns []SystemdWarning
	var out []string
	for _, w := range strings.Fields(val) {
		n, ws := expandSpecifiers(cfg, key, w)
		warns = append(warns, ws...)
		if strings.ContainsFunc(n, func(r rune) bool { return r <= ' ' }) {
			n = w // no unit's name: dropped with a note
		}
		out = append(out, n)
	}
	return strings.Join(out, " "), warns
}
