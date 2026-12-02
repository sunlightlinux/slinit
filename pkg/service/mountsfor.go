package service

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/fstab"
)

// checkMountsFor is the mounts-for check: every mount point
// /etc/fstab names on the way to path (path itself, or a directory
// above it; "/" and swap left out) must be mounted now. systemd's
// RequiresMountsFor= pulls those mounts in and orders the unit after
// them; slinit mounts nothing for a service, so its boot graph must
// have mounted them first, and the check says so when it has not
// rather than let the service write into the directory underneath. A
// noauto entry counts too, as systemd mounts it on demand: here it
// must have been mounted by hand or by a service. With no fstab the
// check holds.
func checkMountsFor(path, fstabPath string, isMount func(string) (bool, string)) (bool, string) {
	if !filepath.IsAbs(path) {
		return false, fmt.Sprintf("mounts-for %q: not an absolute path", path)
	}
	path = filepath.Clean(path)
	entries, err := fstab.ReadFile(fstabPath)
	if err != nil {
		if os.IsNotExist(err) {
			return true, ""
		}
		return false, fmt.Sprintf("mounts-for %s: %v", path, err)
	}
	for _, e := range entries {
		mp := filepath.Clean(e.File)
		if e.VFSType == "swap" || mp == "/" || !filepath.IsAbs(mp) || slices.Contains(e.Options(), "x-systemd.automount") {
			// An automount entry is mounted on first access: the
			// service's own access mounts it, as in systemd.
			continue
		}
		if path != mp && !strings.HasPrefix(path, mp+"/") {
			continue
		}
		if ok, why := isMount(mp); !ok {
			if why == "" {
				why = "not mounted"
			}
			return false, fmt.Sprintf("%s, which %s is on, is in /etc/fstab and %s", mp, path, why)
		}
	}
	return true, ""
}

// wants-mounts-for, systemd's WantsMountsFor=: the weak form of
// assert-mounts-for. systemd adds Wants= and After= on the mount units
// for the path and the directories above it, so it mounts them first
// when it can, and starts the unit all the same when a mount is missing
// or fails. slinit mounts nothing for a service; its boot graph does
// the mounting, and the ordering is that graph's. What is left is the
// check: at each start, a mount point /etc/fstab names on the way that
// is not mounted is logged, saying which, and the start goes on, where
// assert-mounts-for would fail it and condition-mounts-for skip it.

// wantsMountsCheck is checkMountsFor on the system's fstab; a var for
// tests.
var wantsMountsCheck = func(path string) (bool, string) {
	return checkMountsFor(path, fstab.DefaultPath, pathIsMountPoint)
}

// SetWantsMountsFor sets wants-mounts-for.
func (sr *ServiceRecord) SetWantsMountsFor(paths []string) { sr.wantsMountsFor = paths }

// WantsMountsFor reports wants-mounts-for.
func (sr *ServiceRecord) WantsMountsFor() []string { return sr.wantsMountsFor }

// warnWantsMountsFor logs each wants-mounts-for path a mount on the way
// is missing for; it never stops the start. Called by CheckPredicates
// when the start goes ahead.
func (sr *ServiceRecord) warnWantsMountsFor() {
	for _, p := range sr.wantsMountsFor {
		if ok, why := wantsMountsCheck(p); !ok {
			logWarn(sr.services.logger, "Service '%s': wants-mounts-for: %s; starting without it", sr.serviceName, why)
		}
	}
}
