package config

import (
	"errors"
	"slices"
	"strings"
)

// quotedEmpty reports a value that is nothing but quotes. To
// systemd it is not an empty one: every parser tests the text as it stands
// (isempty(rvalue)), so it resets no list and takes back no setting. The
// quotes are taken off here before a directive is mapped, which made it one,
// and SystemCallFilter="" lifted the filter of the lines before it.
func quotedEmpty(val string) bool {
	return val != "" && strings.Trim(val, " \t\"'") == ""
}

// applyQuotedEmpty is an assignment with such a value: with done false it
// goes on to the directive's own reader, which knows the quotes, or for
// which it is the same as an empty one, as in systemd.
func (cfg *SystemdConfig) applyQuotedEmpty(section, key, val string) (warns []SystemdWarning, done bool) {
	ensureSdRegistry()
	if section == "Unit" {
		kind, assert := strings.CutPrefix(key, "Assert")
		if !assert {
			kind = strings.TrimPrefix(key, "Condition")
		}
		if k, ok := sdConditionKinds[kind]; ok && kind != key && !(assert && k.noAssert) {
			if k.path {
				return []SystemdWarning{systemdIgnored(key, val)}, true
			}
			// A check of the quotes themselves, which nothing passes.
			return cfg.conditionUnchecked(key, val, assert, "the value is a pair of quotes with nothing in it"), true
		}
		if _, ok := sdUnitRules[key]; !ok {
			return nil, false
		}
		return []SystemdWarning{systemdIgnored(key, val)}, true
	}
	if _, ok := sdServiceNoEquivalent[key]; ok {
		return nil, false
	}
	if _, ok := sdServiceIgnored[key]; ok {
		return nil, false
	}
	switch key {
	case "CapabilityBoundingSet", "AmbientCapabilities":
		// A list with no capability in it: the empty set, as an empty value.
		return nil, false
	case "Environment", "LogExtraFields", "StandardInputText", "Delegate",
		"RuntimeDirectory", "StateDirectory", "CacheDirectory", "LogsDirectory", "ConfigurationDirectory":
		return nil, false
	case "SystemCallFilter":
		// It names nothing, but the first line makes the list: one that
		// allows only what every allow-list does.
		if len(cfg.syscallLines) == 0 {
			cfg.syscallLines = append(cfg.syscallLines, syscallLine{false, []string{"@default"}})
			return []SystemdWarning{{"WARN", key + "=" + val + " names no system call: only @default is allowed, as in systemd"}}, true
		}
	case "RestrictAddressFamilies":
		// The same: an allow-list of no family.
		if f := &cfg.addrFamilies; !f.alloc {
			*f = afFold{set: true, alloc: true, allow: true}
			return []SystemdWarning{{"WARN", key + "=" + val + " names no address family: none is allowed, as in systemd"}}, true
		}
	case "IOUringFilter":
		// An allow-list of nothing too, which slinit has no way to write:
		// refused unless a later line names an operation or resets it
		// (finishSystemdUnit).
		if _, ok := cfg.hasMapped("io-uring-filter"); !ok {
			cfg.ioUringNone = val
			return nil, true
		}
	case "User", "Group", "SupplementaryGroups", "DynamicUser", "RootDirectory", "WorkingDirectory":
		// systemd fails the unit. Taken for an empty one, or left out, the
		// service ran as root, or outside the directory.
		secRefuse(cfg, key, val, errors.New("a pair of quotes with nothing in it"))
		return nil, true
	default:
		if strings.HasPrefix(key, "Exec") && !slices.Contains([]string{"ExecPaths", "ExecSearchPath"}, key) {
			return nil, false // a command line
		}
	}
	return []SystemdWarning{systemdIgnored(key, val)}, true
}
