package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/internal/statefile"
	"github.com/sunlightlinux/slinit/pkg/config"
)

// slinitctl preset and preset-all: enable or disable services as the
// distribution's preset files say, as the scriptlets of Fedora's and
// openSUSE's packages ask with systemctl preset.
//
// Only the link in the boot service's waits-for.d directory is made or
// removed, as systemctl preset only makes or removes links: the daemon is
// not asked, and nothing is started or stopped before the next boot.

// presetter is one run of preset or preset-all.
type presetter struct {
	scope    *config.ManagerScope
	svcDirs  []string // the daemon's service directories
	unitDirs []string // the systemd unit directories
	from     string   // --from
	mode     string   // --preset-mode
	rules    []config.SystemdPresetRule
	// What the rules say of the names gone through: the links to remove,
	// then those to make, as systemd's execute_preset has it. The units
	// that Also= of one enabled names are enabled in any case.
	disable, enable []presetLink
}

// presetLink is a service to enable or disable, and the directory of its
// description, "" for a unit's.
type presetLink struct{ dir, svc string }

const presetModes = "full, enable-only or disable-only"

// parsePresetArgs takes --preset-mode out of args.
func parsePresetArgs(args []string) (mode string, names []string, err error) {
	mode = "full"
	for i := 0; i < len(args); i++ {
		a := args[i]
		v, ok := strings.CutPrefix(a, "--preset-mode=")
		switch {
		case ok:
			mode = v
		case a == "--preset-mode":
			if i++; i == len(args) {
				return "", nil, fmt.Errorf("--preset-mode needs a value: %s", presetModes)
			}
			mode = args[i]
		case a == "--now":
			return "", nil, errors.New("--now cannot be used with preset, as in systemctl: start the service with slinitctl start")
		case strings.HasPrefix(a, "-"):
			return "", nil, fmt.Errorf("unknown option %s", a)
		default:
			names = append(names, a)
		}
	}
	if !slices.Contains([]string{"full", "enable-only", "disable-only"}, mode) {
		return "", nil, fmt.Errorf("--preset-mode=%s: want %s", mode, presetModes)
	}
	return mode, names, nil
}

// runPreset is preset (all false) or preset-all, and its exit status.
func (p *presetter) run(names []string, all bool, presetDirs []string) int {
	fail := func(err error) int {
		fmt.Fprintf(os.Stderr, "slinitctl: %v\n", err)
		return 1
	}
	var err error
	if p.rules, err = config.ReadSystemdPresets(presetDirs, func(s string) { fmt.Fprintf(os.Stderr, "slinitctl: %s\n", s) }); err != nil {
		return fail(err)
	}
	if all {
		// systemd takes "no rule" for enable, unit by unit: without any
		// preset file that would enable every unit there is.
		if len(p.rules) == 0 {
			return fail(fmt.Errorf("preset-all: there is no preset file in %s", strings.Join(presetDirs, ", ")))
		}
		names = p.allUnits()
	}
	rc := 0
	for _, n := range names {
		if err := p.one(n, all); err != nil {
			rc = fail(fmt.Errorf("preset %s: %w", n, err))
		}
	}
	for _, l := range p.disable {
		if err := p.link(l.dir, l.svc, false); err != nil {
			rc = fail(fmt.Errorf("preset %s: %w", l.svc, err))
		}
	}
	for _, l := range p.enable {
		if err := p.link(l.dir, l.svc, true); err != nil {
			rc = fail(fmt.Errorf("preset %s: %w", l.svc, err))
			continue
		}
		if l.dir != "" {
			continue
		}
		for _, s := range p.also(l.svc, true) {
			dir, masked := p.described(s)
			if masked || all && dir != "" {
				continue // the administrator's word
			}
			if err := p.link(dir, s, true); err != nil {
				fmt.Fprintf(os.Stderr, "slinitctl: Warning: %s, which goes with %s (Also=): %v\n", s, l.svc, err)
			}
		}
	}
	p.disable, p.enable = nil, nil
	return rc
}

// described is the service directory with a description of svc, "" where
// there is none, and whether svc is masked instead.
func (p *presetter) described(svc string) (dir string, masked bool) {
	for _, d := range p.svcDirs {
		if maskedName(p.svcDirs, d, svc) != "" {
			return "", true
		}
		if _, err := os.Stat(filepath.Join(d, stripServiceArg(svc))); err == nil {
			return d, false
		}
	}
	return "", false
}

// allUnits are the units preset-all goes through: every name in the unit
// directories that slinit loads as a service of its own, and the timer and
// path units it reads with one.
func (p *presetter) allUnits() []string {
	var units []string
	for _, d := range p.unitDirs {
		entries, _ := os.ReadDir(d)
		for _, e := range entries {
			if n := e.Name(); !slices.Contains(units, n) && (config.SystemdUnitTypeLoads(n) || filepath.Ext(n) == ".timer" || filepath.Ext(n) == ".path") {
				units = append(units, n)
			}
		}
	}
	slices.Sort(units)
	return units
}

// one applies the rules to the unit or service named.
func (p *presetter) one(name string, all bool) error {
	unit := name
	if ext := filepath.Ext(name); !config.SystemdUnitTypeLoads(name) {
		switch ext {
		case ".timer", ".path":
			// The service has them: it is enabled for its timer or path
			// where that is all that ever starts it.
			svc := strings.TrimSuffix(name, ext) + ".service"
			if path := p.unitFile(svc); path != "" {
				if in, err := config.ReadSystemdInstall(p.scope, svc, path, p.unitDirs); err == nil && !in.Installs {
					return p.apply(name, strings.TrimSuffix(svc, ".service"), all)
				}
			}
			fallthrough
		case ".socket":
			if all {
				return nil
			}
			info("%s: read with its service, which its own preset decides on.\n", name)
			return nil
		case ".target", ".slice", ".scope", ".device":
			info("%s: slinit has no such unit; nothing to enable.\n", name)
			return nil
		}
		unit = name + ".service"
	}
	return p.apply(unit, strings.TrimSuffix(unit, ".service"), all)
}

// unitFile is the file of the unit in the unit directories, or of its
// template; "" where there is none or it is masked.
func (p *presetter) unitFile(unit string) string {
	names := []string{unit}
	if prefix, rest, ok := strings.Cut(unit, "@"); ok {
		names = append(names, prefix+"@"+filepath.Ext(rest))
	}
	for _, n := range names {
		for _, d := range p.unitDirs {
			f := filepath.Join(d, n)
			if _, err := os.Lstat(f); err == nil {
				if config.SystemdUnitMasked(f) {
					return ""
				}
				return f
			}
		}
	}
	return ""
}

// apply notes the service svc to enable or disable, as the rules say of unit.
func (p *presetter) apply(unit, svc string, all bool) error {
	return p.applyAs(unit, svc, all, false)
}

// applyAs is apply; aliased says that unit was found by another name of it.
// It is not looked up again: two links in /etc may name each other's units.
func (p *presetter) applyAs(unit, svc string, all, aliased bool) error {
	native, masked := p.described(svc)
	if masked {
		info("%s is masked; left as it is.\n", unit)
		return nil
	}
	var in config.SystemdInstall
	if native != "" {
		if all {
			return nil // not the unit is what slinit runs, but the administrator's
		}
	} else {
		path := p.unitFile(unit)
		if path == "" {
			if all {
				return nil
			}
			return errors.New("no such service or unit, or it is masked")
		}
		if t, err := filepath.EvalSymlinks(path); err == nil && !aliased && filepath.Base(t) != filepath.Base(path) {
			if all {
				return nil // another name of a unit: that one's own turn comes, or came
			}
			// The unit itself is what is enabled, as with enable.
			if t = filepath.Base(t); !strings.Contains(unit, "@") && config.SystemdUnitTypeLoads(t) && p.unitFile(t) != "" {
				n := len(p.disable)
				if err := p.applyAs(t, strings.TrimSuffix(t, ".service"), all, true); err != nil {
					return err
				}
				if len(p.disable) > n {
					p.disable = append(p.disable, presetLink{"", svc}) // a link of that name
				}
				return nil
			}
		}
		var err error
		if in, err = config.ReadSystemdInstall(p.scope, unit, path, p.unitDirs); err != nil {
			return err
		}
	}
	action, instances, _ := config.SystemdPresetOf(p.rules, unit)
	if action == "ignore" || action == "enable" && p.mode == "disable-only" || action == "disable" && p.mode == "enable-only" {
		return nil
	}
	// A unit with no [Install] is static: systemd has nothing to enable or
	// disable. One that a timer or path starts has it in that unit, whose
	// preset a "disable *" for this one must not undo.
	if native == "" && !in.Installs {
		if !all {
			info("%s has no [Install] section; nothing to %s.\n", unit, action)
		}
		return nil
	}
	svcs := []string{svc}
	if strings.HasSuffix(svc, "@") {
		if len(instances) == 0 && in.DefaultInstance != "" {
			instances = []string{in.DefaultInstance}
		}
		svcs = nil
		for _, i := range instances {
			svcs = append(svcs, svc+i)
		}
		// The disable of a template is that of every instance, as systemctl
		// removes all the links to it.
		if action == "disable" {
			var err error
			if svcs, err = p.enabledInstances(native, svc, all); err != nil {
				return err
			}
		}
	}
	for _, s := range svcs {
		if l := (presetLink{native, s}); action == "enable" {
			p.enable = append(p.enable, l)
		} else {
			p.disable = append(p.disable, l)
		}
	}
	return nil
}

// enabledInstances are the instances of the template svc ("getty@") that are
// enabled. One that is a slinit description of its own is not the template's,
// and with preset-all neither is one with a unit file of its own, which has
// its own turn.
func (p *presetter) enabledInstances(dir, svc string, all bool) ([]string, error) {
	link, _, err := p.linkPath(dir, svc+"x")
	if err != nil {
		return nil, err
	}
	own := func(dirs []string, name string) bool {
		return slices.ContainsFunc(dirs, func(d string) bool {
			_, err := os.Lstat(filepath.Join(d, name))
			return err == nil
		})
	}
	entries, err := os.ReadDir(filepath.Dir(link))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var svcs []string
	for _, e := range entries {
		n := strings.TrimSuffix(e.Name(), ".service")
		if !strings.HasPrefix(n, svc) || n == svc || slices.Contains(svcs, n) || own(p.svcDirs, n) || all && own(p.unitDirs, n+".service") {
			continue
		}
		svcs = append(svcs, n)
	}
	return svcs, nil
}

// linkPath is the link that enables svc, whose description is in dir ("" for
// a unit's), and the service it is enabled from.
func (p *presetter) linkPath(dir, svc string) (link, from string, err error) {
	from = p.from
	if from == "" && dir == "" {
		from = "boot"
	}
	return offlineLinkPathIn(p.svcDirs, dir, from, svc)
}

// link makes or removes the link that enables svc, whose description is in
// dir ("" for a unit's).
func (p *presetter) link(dir, svc string, enable bool) error {
	link, from, err := p.linkPath(dir, svc)
	if err != nil {
		return err
	}
	there := enableLinkExists(p.svcDirs, link, svc)
	if there == enable {
		return nil
	}
	dir = filepath.Dir(link)
	if !enable {
		for _, l := range []string{link, otherEnableLink(p.svcDirs, link, svc)} {
			if l == "" {
				continue
			}
			if err := os.Remove(l); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		statefile.SyncDir(dir)
		info("Service '%s' disabled (from '%s').\n", svc, from)
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Symlink("../"+stripServiceArg(svc), link); err != nil {
		return err
	}
	statefile.SyncDir(dir)
	statefile.SyncDir(filepath.Dir(dir))
	info("Service '%s' enabled (from '%s'); it starts at the next boot.\n", svc, from)
	return nil
}

// withDefaultInstance is name, or for a template of a systemd unit
// (getty@, getty@.service) the instance its DefaultInstance= names, as
// systemctl enable and disable have it.
func withDefaultInstance(name string) string {
	base := strings.TrimSuffix(name, ".service")
	if !strings.HasSuffix(base, "@") || isEnabledUnitDirs == nil {
		return name
	}
	p := &presetter{scope: config.CurrentManagerScope(catUserScope), unitDirs: isEnabledUnitDirs()}
	path := p.unitFile(base + ".service")
	if path == "" {
		return name
	}
	in, err := config.ReadSystemdInstall(p.scope, base+".service", path, p.unitDirs)
	if err != nil || in.DefaultInstance == "" {
		return name
	}
	return base + in.DefaultInstance
}
