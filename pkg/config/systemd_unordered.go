package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// finishUnorderedPull maps a unit that pulls another in without ordering
// itself after it, where the other one waits for this one. Requires= and
// Wants= order nothing in systemd (systemd.unit(5)), so this one starts
// first there. depends-on: and waits-for: would wait for the other one:
//
//   - iscsid: Requires=iscsi-shutdown; iscsi-shutdown: After=iscsid. The
//     after: was dropped as part of a loop, and iscsi-shutdown started
//     first, the wrong way round. The edge is wants: now, and part-of: for
//     a Requires=: what is left of that once the two are up is that a stop
//     or a restart of the other one reaches this one, as with PartOf=.
//     BindsTo= also stops this one when the other ends by itself or fails
//     to start. No setting does that and brings this one back when the
//     other is restarted: the loader leaves it at depends-on:, with the
//     after: dropped as before; a file, which was refused, has
//     stop-propagated-from:, as finishPulledInBefore writes.
//   - nfs-mountd: BindsTo=nfs-server; nfs-server: Requires= and
//     After=nfs-mountd. A wants: holds the other service up as well as
//     starting it, and two that hold each other are refused, as these
//     were. The one that starts first keeps the stop alone, with a
//     warning: started by itself it does not start the other one.
//
// Units that are not ordered at all, or each after the other, stay as they
// are: nothing says which of the two edges is to go. So does an edge on a
// unit that does not wait for this one: it keeps its wait, stricter than
// systemd's.
func finishUnorderedPull(cfg *SystemdConfig) []SystemdWarning {
	if cfg.properties {
		return nil
	}
	var warns []SystemdWarning
	for _, n := range slices.Concat(cfg.depends, cfg.waitsFor) {
		is := func(s string) bool { return s == n }
		hard := slices.Contains(cfg.depends, n)
		if n == cfg.svcName || slices.Contains(cfg.after, n) || !hard && !slices.Contains(cfg.waitsFor, n) {
			continue // the last: named twice, and done
		}
		pulls, after, before := unitNames(cfg, n)
		first := slices.Contains(cfg.before, n) // finishPulledInBefore's, but for a loop
		if before || !after && !first || first && (!pulls || cfg.live) {
			// The last: finishPulledInBefore has a wants: for it, and the
			// loader takes the two or refuses them, by what else is loaded.
			continue
		}
		bound := slices.Contains(cfg.bindsTo, n)
		if cfg.live && !pulls && (!hard || bound) {
			continue // the loader opens it, where there is a loop (breakOrderingCycles)
		}
		cfg.depends, cfg.waitsFor = slices.DeleteFunc(cfg.depends, is), slices.DeleteFunc(cfg.waitsFor, is)
		key, as := "Wants", ""
		if hard {
			list := &cfg.partOf
			key, as = "Requires", "part-of:"
			if bound {
				key, as, list = "BindsTo", "stop-propagated-from:", &cfg.stopFrom
			}
			if !slices.Contains(*list, n) {
				*list = append(*list, n)
			}
		}
		if pulls {
			if as == "" {
				as = "left out"
			} else {
				as = "→ " + as + " alone"
			}
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s %s: %s starts after this service and needs it too, "+
				"and slinit has no two services hold each other; started by itself, this one does not start %s, "+
				"as systemd would: enable %s too", key, n, as, n, n, n)})
			continue
		}
		cfg.wants = append(cfg.wants, n)
		if as != "" {
			as = " and " + as
		}
		level, native := "NOTE", ""
		if !cfg.live { // the loader knows, see unitNames
			level, native = "WARN", nativeWaits(key, n)
		}
		warns = append(warns, SystemdWarning{level, fmt.Sprintf("%s=%s without After=%s → wants:%s — %s is After= this "+
			"service, which cannot wait for it%s", key, n, n, as, n, native)})
	}
	return warns
}

// nativeWaits says what to write in a converted file where n's unit does not
// count, for slinit has a description of its own for n.
func nativeWaits(key, n string) string {
	dep := "depends-on:"
	if key == "Wants" {
		dep = "waits-for:"
	}
	return fmt.Sprintf("; if slinit has a description of its own for %s, which does not wait for this service, write `%s %s` instead", n, dep, n)
}

// unitNames reports whether the unit of service n, which this unit pulls
// in, pulls this one in too, and whether it is After= or Before= it. None
// of them where the loader has a slinit description or an init.d script of
// that name: what is in the unit file does not count then. Nor does a
// reference to a name its own Alias= gives it, which its reading leaves out
// (dropAliasRefs).
func unitNames(cfg *SystemdConfig, n string) (pulls, after, before bool) {
	if cfg.isUnit != nil && !cfg.isUnit(n) {
		return
	}
	unit := unitOfService(n)
	dirs := append(slices.Clone(cfg.unitDirs), filepath.Dir(cfg.unitPath))
	path := findOwnUnit(unit, func(n string) string { return findUnitFile(n, dirs) })
	if path == "" {
		return
	}
	// Not one of this service's sources: a change of it is its own reload's.
	texts, _, _, err := readUnitAndDropins(nil, cfg.scope, path, cfg.unitDirs, unit)
	if err != nil {
		return
	}
	self := unitOfService(cfg.svcName)
	other := &SystemdConfig{svcName: n, specUnit: unit, scope: cfg.scope, live: cfg.live}
	for _, text := range texts {
		for _, v := range unitValues(text, "Install", "Alias") {
			v, _ = expandSpecifiers(other, "Alias", v)
			if slices.Contains(strings.Fields(v), self) {
				return
			}
		}
	}
	names := func(keys ...string) bool {
		for _, text := range texts {
			for _, key := range keys {
				for _, v := range unitValues(text, "Unit", key) {
					v, _ = expandUnitRefs(other, key, v)
					// A mount unit goes by its whole name (mountRefs).
					if refs, whole, _ := splitUnitRefs(v, ""); slices.Contains(refs, cfg.svcName) || slices.Contains(whole, self) {
						return true
					}
				}
			}
		}
		return false
	}
	return names("Requires", "BindsTo", "Wants"), names("After"), names("Before")
}

// unitOfService is the name of the unit a service is read from: a mount,
// automount or swap unit's service has the unit's whole name.
func unitOfService(name string) string {
	if mountUnitSuffix(name) != "" {
		return name
	}
	return name + ".service"
}
