package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// warnDependencyDirs warns about the links in NAME.service.wants/,
// .requires/ and .upholds/, which are dependencies of the unit to systemd:
// systemctl enable makes them for a WantedBy=NAME.service, and a package
// or an administrator may. slinit reads the unit file and its drop-ins
// alone, and the service used to start without them with nothing said.
//
// A name the unit file asks for as well is not named, nor is what is no
// service to slinit (a target, a device), nor a link to /dev/null, which
// masks the same name in a directory of lower priority.
func warnDependencyDirs(cfg *SystemdConfig, unitDirs []string, unit string) []SystemdWarning {
	have := slices.Concat(cfg.waitsFor, cfg.wants, cfg.depends, cfg.upholds)
	var names []string
	// A directory that cannot be listed fails the read of the drop-ins.
	sets, _ := systemdDropinNameSets(unitDirs, unit)
	for _, set := range sets {
		names = append(names, set...)
	}
	var warns []SystemdWarning
	for _, kind := range []struct{ suffix, setting string }{
		{".wants", "waits-for:"}, {".requires", "depends-on:"}, {".upholds", "upholds:"},
	} {
		seen := map[string]bool{}
		for _, dir := range unitDirs {
			for _, n := range names {
				d := filepath.Join(dir, n+kind.suffix)
				entries, err := os.ReadDir(d)
				if err != nil {
					continue // most often there is none
				}
				for _, e := range entries {
					if seen[e.Name()] {
						continue
					}
					seen[e.Name()] = true
					p := filepath.Join(d, e.Name())
					if e.Type()&os.ModeSymlink == 0 || systemdUnitMasked(p) {
						continue
					}
					deps, _, _ := splitUnitRefs(e.Name(), cfg.svcName)
					if !strings.Contains(e.Name(), ".") || len(deps) == 0 || slices.Contains(have, deps[0]) {
						continue
					}
					warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s is a dependency of the unit to systemd, "+
						"and slinit does not read it: the service starts without %s; add `%s %s` to a slinit "+
						"description or an overlay of it", p, deps[0], kind.setting, deps[0])})
				}
			}
		}
	}
	return warns
}
