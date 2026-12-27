package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// A trigger unit: a .timer or .path that starts a service.
//
// slinit has no trigger units; what one does is an activation directive
// on the service it starts (start-on-calendar, start-on-path-*), so the
// loader reads foo.timer and foo.path with foo.service. Both are read
// the same way, here: the unit and its drop-ins, the [Unit]
// Condition*=/Assert*= that gate it, and the assignments of its own
// section, which systemd_timer.go and systemd_path.go interpret.

// triggerUnit is a trigger unit as read.
type triggerUnit struct {
	name  string      // foo.timer
	conds [][2]string // [Unit] Condition*= / Assert*=, an empty one applied
	keys  [][2]string // the type section's assignments, in order, unquoted
}

// readTriggerUnit reads the service's trigger unit of the given suffix
// (".timer", ".path"), whose own section is section ("Timer", "Path").
// ok is false when there is none, or it is masked; a read error comes
// back as a warning.
func readTriggerUnit(cfg *SystemdConfig, unitDirs []string, suffix, section string) (tu triggerUnit, ok bool, warns []SystemdWarning) {
	dirs := append(append([]string(nil), unitDirs...), filepath.Dir(cfg.unitPath))
	tu.name = cfg.svcName + suffix
	cfg.sources.ownUnits(tu.name, dirs)
	path := findOwnUnit(tu.name, func(n string) string { return firstUnitEntry(n, dirs) })
	if path == "" || systemdUnitMasked(path) {
		return tu, false, nil
	}
	texts, _, warns, err := readUnitAndDropins(cfg.sources, cfg.scope, path, unitDirs, tu.name)
	if err != nil {
		if unitReadFails(err) {
			cfg.errs = append(cfg.errs, fmt.Sprintf("%s: %v", tu.name, err))
		}
		return tu, false, []SystemdWarning{{"WARN", fmt.Sprintf("%s: %v — not read", tu.name, err)}}
	}
	for _, text := range texts {
		sec := ""
		for _, raw := range joinSystemdLines(text) {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			if m := sectionRe().FindStringSubmatch(line); m != nil {
				sec = m[1]
				continue
			}
			m := kvRe().FindStringSubmatch(line)
			if m == nil {
				continue
			}
			if raw := strings.TrimSpace(m[2]); quotedEmpty(raw) && (sec == "Unit" || sec == section) {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s ignored: quotes with nothing in them", tu.name, m[1], raw)})
				continue
			}
			if sec == "Unit" && (strings.HasPrefix(m[1], "Condition") || strings.HasPrefix(m[1], "Assert")) {
				tu.conds = addUnitCondition(tu.conds, m[1], strings.TrimSpace(m[2]))
				continue
			}
			if sec == section {
				tu.keys = append(tu.keys, [2]string{m[1], strings.TrimSpace(trimQuotes(strings.TrimSpace(m[2])))})
			}
		}
	}
	return tu, true, warns
}

// addUnitCondition adds the [Unit] line key=val, a Condition*= or Assert*=,
// to conds. An empty one empties the unit's list of its kind (conditions or
// assertions), a drop-in's included.
func addUnitCondition(conds [][2]string, key, val string) [][2]string {
	if strings.TrimSpace(trimQuotes(val)) != "" {
		return append(conds, [2]string{key, val})
	}
	prefix := "Condition"
	if strings.HasPrefix(key, "Assert") {
		prefix = "Assert"
	}
	return slices.DeleteFunc(conds, func(c [2]string) bool { return strings.HasPrefix(c[0], prefix) })
}

// setBool sets *dst from a boolean line; one that is no boolean, the empty
// one included, leaves the value as it is (config_parse_bool).
func setBool(dst *bool, name, key, val string) []SystemdWarning {
	on, err := systemdBool(val)
	if err != nil {
		return []SystemdWarning{{"WARN", fmt.Sprintf("%s: %s=%s is no boolean — ignored, as systemd does", name, key, val)}}
	}
	*dst = on
	return nil
}

// triggersOther reads a Unit= (or a socket's Service=) line of the unit
// called name: the unit it names when that is not this service, "" when
// it is or when systemd ignores the line, with a warning: a name with no
// unit suffix (config_parse_trigger_unit, config_parse_socket_service).
func (cfg *SystemdConfig) triggersOther(name, key, val string) (string, []SystemdWarning) {
	prev := cfg.specUnit
	cfg.specUnit = name // %n is the trigger unit's own name
	unit, warns := expandSpecifiers(cfg, key, val)
	cfg.specUnit = prev
	valid := strings.HasSuffix(unit, ".service")
	if key == "Unit" {
		// Any unit can be triggered, a target for one.
		base, suffix, dot := cutLast(unit, ".")
		valid = dot && base != "" && sdUnitTypes[suffix]
	}
	if !valid || unit == ".service" {
		return "", append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s names no unit — ignored, as systemd does", name, key, val)})
	}
	if unit == cfg.svcName+".service" {
		return "", warns
	}
	return unit, warns
}

func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

var sdUnitTypes = map[string]bool{
	"service": true, "socket": true, "target": true, "device": true, "mount": true, "automount": true,
	"swap": true, "timer": true, "path": true, "slice": true, "scope": true,
}

// finishTriggerUnit settles how the service is started once its trigger
// unit has been carried over: what is the phrase the closing note gives
// ("at OnCalendar=daily", "when PathExists=/x").
//
// A service its own [Install] has wanted by a target is started at boot
// as well as by the trigger in systemd, and so it is in slinit; the
// trigger unit's conditions gate only the trigger, so they cannot become
// the service's. Otherwise nothing but the trigger starts it in
// systemd, and manual = yes keeps it so when an enable, or a unit
// naming it, loads it; a hard dependency on it then waits for the
// trigger, where systemd would start it: said, since that is a unit's
// choice. The trigger unit's conditions gate the only thing that starts
// it, so they become the service's, ANDed with its own (fstrim.timer:
// ConditionVirtualization=!container). Not an empty one, which would
// reset the service's own list, nor a triggering one, whose "one of"
// would join the service's.
func finishTriggerUnit(cfg *SystemdConfig, tu triggerUnit, what string) []SystemdWarning {
	var warns []SystemdWarning
	if cfg.installed {
		for _, c := range tu.conds {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
				"%s: %s=%s not carried: it gates the %s, and this service also starts at boot", tu.name, c[0], c[1], triggerKind(tu.name))})
		}
		return append(warns, SystemdWarning{"NOTE", fmt.Sprintf(
			"%s read: started %s, and at boot when enabled, as its [Install] asks", tu.name, what)})
	}
	cfg.setMapped("manual", "yes")
	for _, c := range tu.conds {
		v := strings.TrimSpace(trimQuotes(c[1]))
		if v == "" || strings.HasPrefix(v, "|") {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
				"%s: %s=%s not carried to the service: an empty or triggering (|) check of the %s cannot join the service's own",
				tu.name, c[0], c[1], triggerKind(tu.name))})
			continue
		}
		warns = append(warns, applyUnitKey(cfg, c[0], c[1])...)
	}
	return append(warns, SystemdWarning{"NOTE", fmt.Sprintf(
		"%s read: started %s, with manual = yes so the %s alone starts it "+
			"(a service that depends on it does not start it; drop manual if one should)", tu.name, what, triggerKind(tu.name))})
}

// triggerKind is "timer" or "path unit", for messages.
func triggerKind(name string) string {
	if strings.HasSuffix(name, ".timer") {
		return "timer"
	}
	return "path unit"
}
