package config

import (
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/pkg/posixglob"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// A service's .path unit.
//
// systemd starts foo.service when a path foo.path watches meets its
// condition. slinit has that as an activation directive on the service,
// the start-on-path-* family (pkg/pathwatch), so the loader reads
// foo.path with foo.service, as it reads foo.timer (systemd_timer.go):
// PathExists=, PathChanged=, PathModified= and DirectoryNotEmpty=
// become start-on-path-exists, -changed, -modified and
// start-on-directory-not-empty, and the service gets manual = yes
// unless its own [Install] has it started at boot (finishTriggerUnit).
//
// Both re-arm the same way: the condition is checked again when the
// service stops, so a PathExists= whose file is still there starts it
// again, under the same trigger limit (2 s / 200, systemd's default).
// What differs is reported where it applies, and documented in
// slinit.8: slinit counts hidden files in DirectoryNotEmpty=.
// PathExistsGlob= is start-on-path-exists-glob. MakeDirectory= and DirectoryMode= are
// start-on-path-make-directory. A oneshot without RemainAfterExit=yes whose
// paths are all PathChanged= or PathModified= gets start-on-path-rerun, or
// it would run for the first change alone. Every path the unit names is carried, any one starting the service, and a
// path that does not exist yet is waited for, as systemd does
// (pkg/pathwatch).

// sdPathSpecs are the [Path] keys that name a path to watch, with the
// slinit directive each becomes (PathExistsGlob= becomes
// start-on-path-exists when its pattern holds no wildcard).
var sdPathSpecs = map[string]string{
	"PathExists":        "start-on-path-exists",
	"PathExistsGlob":    "start-on-path-exists-glob",
	"PathChanged":       "start-on-path-changed",
	"PathModified":      "start-on-path-modified",
	"DirectoryNotEmpty": "start-on-directory-not-empty",
}

// sdPathOther are the other [Path] keys systemd has, each handled by a
// case of applySystemdPath (TestEveryTriggerDirectiveIsClassified).
var sdPathOther = map[string]bool{
	"Unit": true, "MakeDirectory": true, "DirectoryMode": true,
	"TriggerLimitIntervalSec": true, "TriggerLimitBurst": true,
}

// The trigger limit pkg/pathwatch applies, systemd's default for a path
// unit.
const (
	sdPathTriggerInterval = 2 * time.Second
	sdPathTriggerBurst    = 200
)

type sdPathSpec struct{ key, path string }

// applySystemdPath maps the service's foo.path onto start-on-path-*.
func applySystemdPath(cfg *SystemdConfig, unitDirs []string) []SystemdWarning {
	tu, ok, warns := readTriggerUnit(cfg, unitDirs, ".path", "Path")
	if !ok {
		return warns
	}
	name := tu.name
	var specs []sdPathSpec
	makeDir, dirMode := false, uint32(0o755) // systemd's default DirectoryMode=
	limit := service.PathLimit{Burst: sdPathTriggerBurst, Interval: sdPathTriggerInterval}
	for _, kv := range tu.keys {
		key, val := kv[0], kv[1]
		if _, isSpec := sdPathSpecs[key]; isSpec {
			if val == "" {
				// An empty one resets the list of paths, every kind.
				specs = nil
				continue
			}
			p, w := sdPathValue(cfg, name, key, val)
			warns = append(warns, w...)
			if p == "" {
				continue
			}
			if key == "PathExistsGlob" && !strings.ContainsAny(p, `*?[{\`) {
				key = "PathExists"
			}
			if key == "PathExistsGlob" && len(posixglob.ExpandBraces(p)) > maxPathGlobPatterns {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: PathExistsGlob=%s not carried: its braces make more than %d patterns", name, p, maxPathGlobPatterns)})
				continue
			}
			specs = append(specs, sdPathSpec{key, p})
			continue
		}
		switch key {
		case "Unit":
			other, w := cfg.triggersOther(name, key, val)
			if other != "" {
				return []SystemdWarning{{"WARN", notItsNamesake(name, other)}}
			}
			warns = append(warns, w...)
		case "MakeDirectory":
			warns = append(warns, setBool(&makeDir, name, key, val)...)
		case "DirectoryMode":
			// Only meaningful with MakeDirectory=.
			if m, err := strconv.ParseUint(val, 8, 32); err == nil && m <= 0o7777 {
				dirMode = uint32(m)
			} else if val != "" {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: DirectoryMode=%s is no octal mode; ignored", name, val)})
			}
		case "TriggerLimitIntervalSec":
			us, ok := sdTimespanUsec(val)
			if val != "" && val != "infinity" && !ok {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s is no time span; ignored", name, key, val)})
				break
			}
			limit.Interval = usecDuration(us)
			if val == "" || val == "infinity" { // systemd's "not set"
				limit.Interval = sdPathTriggerInterval
			}
		case "TriggerLimitBurst":
			n, err := strconv.ParseUint(val, 10, 32)
			if val == "" {
				n, err = sdPathTriggerBurst, nil
			}
			if err != nil {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s is no number; ignored", name, key, val)})
				break
			}
			limit.Burst = int(min(n, math.MaxInt32))
		default:
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: [Path] %s= is unknown; ignored", name, key)})
		}
	}
	if len(specs) == 0 {
		return warns
	}
	switch {
	case limit.Burst == 0 || limit.Interval == 0:
		cfg.setMapped("start-on-path-limit", "no") // as systemd's ratelimit_below
	case limit.Burst != sdPathTriggerBurst || limit.Interval != sdPathTriggerInterval:
		cfg.setMapped("start-on-path-limit", fmt.Sprintf("%d/%v", limit.Burst, limit.Interval))
	}
	// Every path is carried: the first of each directive with "=",
	// which replaces whatever the service file set, the rest with "+=".
	// systemd starts the service when any one meets its condition, and
	// so does slinit.
	var what []string
	creates, levels := false, false
	used := make(map[string]bool)
	for _, s := range specs {
		key := sdPathSpecs[s.key]
		if used[key] {
			cfg.mapped = append(cfg.mapped, kvPair{key + "+", s.path})
		} else {
			used[key] = true
			cfg.dropMapped(key)
			cfg.mapped = append(cfg.mapped, kvPair{key, s.path})
		}
		what = append(what, s.key+"="+s.path)
		// systemd's MakeDirectory= creates every path but a PathExists='s
		// or PathExistsGlob='s.
		exists := s.key == "PathExists" || s.key == "PathExistsGlob"
		creates = creates || !exists
		levels = levels || exists || s.key == "DirectoryNotEmpty"
	}
	switch {
	case makeDir && creates && dirMode == 0:
		// slinit reads start-on-path-make-directory = 0000 as "make
		// none" (a mode of 0 is no): written, it would say otherwise.
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: MakeDirectory=yes with DirectoryMode=0000 not carried: "+
			"systemd makes the directories with mode 0000, and slinit's start-on-path-make-directory takes 0000 for "+
			"no, so they are not created; make them by hand", name)})
	case makeDir && creates:
		cfg.setMapped("start-on-path-make-directory", fmt.Sprintf("%04o", dirMode))
	}
	if cfg.svcType == "scripted" && !cfg.remainAfterExit {
		// A oneshot is inactive once its command has run, so systemd
		// starts it at every change; slinit's scripted service stays
		// started, and was run for the first one alone.
		if !levels {
			cfg.setMapped("start-on-path-rerun", "yes")
		} else {
			// Not by itself: a job that leaves its file there, which ran
			// once so far, would run over and over.
			warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s: the oneshot runs once, until it is stopped, "+
				"where systemd starts it again whenever the condition holds; with start-on-path-rerun = yes slinit does too, "+
				"at most 5 times in 10 s, so the job must remove what starts it", name)})
		}
	}
	return append(warns, finishTriggerUnit(cfg, tu, "when "+strings.Join(what, " or "))...)
}

// sdPathValue checks one path of a [Path] key: absolute, specifiers
// expanded, cleaned. "" (with a warning) for one slinit cannot watch.
func sdPathValue(cfg *SystemdConfig, name, key, val string) (string, []SystemdWarning) {
	// %n is the path unit's name here, foo.path, not the service's.
	if strings.Contains(strings.ReplaceAll(val, "%%", ""), "%n") {
		return "", []SystemdWarning{{"WARN", fmt.Sprintf(
			"%s: %s=%s not carried: %%n names the path unit, which slinit does not have", name, key, val)}}
	}
	p, warns := expandSpecifiers(cfg, key, val)
	if len(warns) > 0 || !filepath.IsAbs(p) {
		return "", append(warns, SystemdWarning{"WARN", fmt.Sprintf(
			"%s: %s=%s not carried: not an absolute path slinit can spell", name, key, val)})
	}
	return filepath.Clean(p), nil
}
