package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// also are the services enabled (or disabled) with svc: those of the units
// Also= in the [Install] section of its unit names, and Also= of those in
// turn, each once (install_info_discover, install_context_apply in systemd's
// install.c). None for a service slinit has a description of its own for.
//
// systemd makes the links the [Install] of each such unit asks for. The one
// link slinit has starts the service at boot, so that is only for a unit
// that something of the boot wants, or one enabled with it: not for
// NetworkManager-dispatcher, which has an Alias= alone, nor for a sound that
// reboot.target wants. What is left out is told, but fails nothing.
func (p *presetter) also(svc string, enable bool) []string {
	if dir, masked := p.described(svc); dir != "" || masked {
		return nil
	}
	first := svc
	if !config.SystemdUnitTypeLoads(svc) {
		first += ".service"
	}
	warn := func(unit, format string, args ...any) {
		if enable {
			fmt.Fprintf(os.Stderr, "slinitctl: Warning: %s goes with %s (Also=), and is not enabled: %s\n", unit, first, fmt.Sprintf(format, args...))
		}
	}
	type member struct {
		unit, svc string
		in        config.SystemdInstall
	}
	var found []member
	seen, on := map[string]bool{first: true}, map[string]bool{first: true}
	for queue := []string{first}; len(queue) > 0; queue = queue[1:] {
		path := p.unitFile(queue[0])
		if path == "" {
			continue
		}
		in, err := config.ReadSystemdInstall(p.scope, queue[0], path, p.unitDirs)
		if err != nil {
			warn(queue[0], "%v", err)
			continue
		}
		if queue[0] != first {
			if s := p.alsoService(queue[0], first, in, warn); s != "" {
				found = append(found, member{queue[0], s, in})
			}
		}
		for _, u := range in.Also {
			f := p.unitFile(u)
			if f == "" {
				if !seen[u] {
					warn(u, "there is no such unit, or it is masked")
				}
				seen[u] = true
				continue
			}
			// Another name of a unit is that unit.
			if t, err := filepath.EvalSymlinks(f); err == nil && filepath.Base(t) != filepath.Base(f) && !strings.Contains(u, "@") && p.unitFile(filepath.Base(t)) != "" {
				seen[u] = true
				u = filepath.Base(t)
			}
			if !seen[u] {
				seen[u] = true
				queue = append(queue, u)
			}
		}
	}
	var svcs []string
	add := func(m member) {
		on[m.unit] = true
		if m.svc != svc && !slices.Contains(svcs, m.svc) {
			svcs = append(svcs, m.svc)
		}
	}
	// One may be wanted by another that comes later.
	for again := true; again; {
		again = false
		found = slices.DeleteFunc(found, func(m member) bool {
			if enable && !m.in.StartsAtBoot(func(u string) bool { return on[u] }) {
				return false
			}
			add(m)
			again = true
			return true
		})
	}
	for _, m := range found {
		if len(m.in.WantedBy) > 0 {
			warn(m.unit, "%s wants it, which is no part of the boot; slinitctl enable %s has it started at boot", strings.Join(m.in.WantedBy, " "), m.svc)
		}
	}
	return svcs
}

// alsoService is the service to enable for a unit of Also=, "" for none.
func (p *presetter) alsoService(unit, first string, in config.SystemdInstall, warn func(string, string, ...any)) string {
	ext := filepath.Ext(unit)
	base := strings.TrimSuffix(unit, ext)
	switch {
	case config.SystemdUnitTypeLoads(unit):
		svc := strings.TrimSuffix(unit, ".service")
		if strings.HasSuffix(svc, "@") {
			if in.DefaultInstance == "" {
				warn(unit, "it is a template without a DefaultInstance=")
				return ""
			}
			svc += in.DefaultInstance
		}
		return svc
	case ext == ".socket" || ext == ".timer" || ext == ".path":
		// Read with its service, and so there when that is enabled.
		svc := base + ".service"
		if svc == first {
			return ""
		}
		if path := p.unitFile(svc); path != "" && ext != ".socket" {
			// Enabled for its timer or path where that is all that starts
			// it, as preset does.
			if of, err := config.ReadSystemdInstall(p.scope, svc, path, p.unitDirs); err == nil && !of.Installs {
				return base
			}
		}
		if len(in.WantedBy) > 0 && !slices.Contains(in.Also, first) {
			warn(unit, "slinit reads it with the service %s; enable that to have it", base)
		}
	default:
		warn(unit, "slinit has no such unit")
	}
	return ""
}

// enableDisableAlso enables or disables the services that go with those of
// done (Also=), but for the ones named. A failure is told and changes nothing
// else: the services asked for are enabled.
func enableDisableAlso(conn net.Conn, enable bool, names, done []string, o enableOpts) {
	if isEnabledUnitDirs == nil {
		return
	}
	p := &presetter{scope: config.CurrentManagerScope(catUserScope), svcDirs: maskSearchDirs, unitDirs: isEnabledUnitDirs()}
	did := map[string]bool{}
	for _, n := range names {
		did[serviceName(maskSearchDirs, n)] = true
	}
	for _, n := range done {
		n = serviceName(maskSearchDirs, n)
		for _, s := range p.also(n, enable) {
			if did[s] {
				continue
			}
			did[s] = true
			// Nothing to do, or to say, for one that is as it should be.
			switch word, _, _ := isEnabledVerdict(maskSearchDirs, o.from, s); {
			case enable && word == "enabled", !enable && (word == "disabled" || word == "masked"):
				continue
			}
			var err error
			if enable {
				err = cmdEnable(conn, s, o.from, o.noWait)
			} else {
				err = cmdDisable(conn, s, o.from, o.dinitCompat, o.noWait)
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "slinitctl: Warning: %s goes with %s (Also=): %v\n", s, n, err)
			}
		}
	}
}
