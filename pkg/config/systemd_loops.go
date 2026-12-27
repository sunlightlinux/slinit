package config

import (
	"fmt"
	"path/filepath"
	"slices"
)

// openLoops changes the edges of a unit's converted file that would close
// a loop among the converted files. The loader refuses a loop of slinit
// files, as dinit does; one of the units it opens (breakOrderingCycles).
// The unit is read with every unit it leads to, as they would be converted:
//
//   - A Wants= with no After= on the same unit is a waits-for:, which
//     systemd does not wait for: wants: where it is on a loop with an
//     ordering edge (rpc-statd: Wants=rpc-statd-notify, After=nfs-server,
//     Wants= and After=rpc-statd).
//   - A before: naming a unit this one waits for is left out, then an
//     after: on a loop. dracut-pre-mount is Before=systemd-fsck-root and
//     After=dracut-initqueue, which wants systemd-udev-trigger, which wants
//     systemd-udevd, which is After= two units behind systemd-fsck-root.
//     It is udev-trigger's unordered Wants= that systemd does not wait for;
//     but its file is the same on a system that never loads
//     dracut-pre-mount, where the wait is right. So the unit whose loading
//     closes the loop gives in, and a file that loads beside the others'
//     files does not change. A service of the loop that has a slinit
//     description of its own is not known here: its unit is read all the
//     same. Of two units After= each other, the last by name keeps its order.
func openLoops(cfg *SystemdConfig) []SystemdWarning {
	if cfg.noLoops || cfg.properties || len(cfg.unitDirs) == 0 {
		return nil
	}
	g := newUnitGraph(cfg)
	var warns []SystemdWarning
	me := cfg.svcName
	soft := g.softOnLoop()
	for _, n := range soft[me] {
		is := func(s string) bool { return s == n }
		cfg.waitsFor = slices.DeleteFunc(cfg.waitsFor, is)
		cfg.wants = append(cfg.wants, n)
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("Wants=%s without After=%s → wants:%s — %s waits for this "+
			"service through the units it names, so this one cannot wait for it%s", n, n, n, n, nativeWaits("Wants", n))})
	}
	for from, names := range soft {
		for _, n := range names {
			g.drop(from, n, edgeHold)
		}
	}
	for _, o := range []struct {
		key   string
		list  *[]string
		edges map[string][]string
		kind  int
	}{{"Before", &cfg.before, g.before, edgeBefore}, {"After", &cfg.after, g.after, edgeAfter}} {
		for _, n := range g.dropOrders(o.edges, o.kind)[me] {
			*o.list = slices.DeleteFunc(*o.list, func(s string) bool { return s == n })
			how := "this service already waits for " + n
			if o.kind == edgeAfter {
				how = n + " already waits for this service"
			}
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s left out: %s, through the units they name, and slinit "+
				"refuses files that wait for each other; if the order matters, take out another edge of the loop", o.key, n, how)})
		}
	}
	return warns
}

// What makes a service wait for another one, of which there may be more
// than one: a dependency, its own after:, the other one's before:.
const (
	edgeHold = 1 << iota
	edgeAfter
	edgeBefore
)

// unitGraph is the converted form of a unit and of the units it leads to.
type unitGraph struct {
	waits map[string]map[string]int
	names map[string][]string // the services a unit names: what loading it loads
	soft  map[string][]string // waits-for: with no after:
	after map[string][]string // after: alone
	// before: as declared, by the one that goes first.
	before map[string][]string
}

func newUnitGraph(cfg *SystemdConfig) *unitGraph {
	g := &unitGraph{map[string]map[string]int{}, map[string][]string{}, map[string][]string{}, map[string][]string{}, map[string][]string{}}
	dirs := append(slices.Clone(cfg.unitDirs), filepath.Dir(cfg.unitPath))
	add := func(from, to string, kind int) {
		if g.waits[from] == nil {
			g.waits[from] = map[string]int{}
		}
		g.waits[from][to] |= kind
	}
	todo := []*SystemdConfig{cfg}
	for len(todo) > 0 {
		c := todo[0]
		todo = todo[1:]
		n := c.svcName
		names := slices.Concat(c.depends, c.waitsFor, c.wants, c.after, c.before)
		g.names[n], g.before[n] = names, c.before
		for _, to := range slices.Concat(c.depends, c.waitsFor) {
			add(n, to, edgeHold)
		}
		for _, to := range c.waitsFor {
			if !slices.Contains(c.after, to) && !slices.Contains(c.depends, to) {
				g.soft[n] = append(g.soft[n], to)
			}
		}
		for _, to := range c.after {
			if !slices.Contains(c.depends, to) && !slices.Contains(c.waitsFor, to) {
				g.after[n] = append(g.after[n], to)
			}
			add(n, to, edgeAfter)
		}
		for _, to := range c.before {
			add(to, n, edgeBefore)
		}
		for _, to := range names {
			if _, seen := g.names[to]; seen {
				continue
			}
			g.names[to] = nil
			path := findOwnUnit(unitOfService(to), func(n string) string { return findUnitFile(n, dirs) })
			if path == "" {
				continue
			}
			// The errors and warnings are those of that unit's own conversion.
			if other, _, err := convertServiceUnit(&SystemdConfig{scope: cfg.scope, noLoops: true, instanceOf: to}, path, cfg.unitDirs); err == nil && other.svcName == to {
				todo = append(todo, other)
			}
		}
	}
	return g
}

// loaded is what loading the file of n brings in, n included.
func (g *unitGraph) loaded(n string) map[string]bool {
	in := map[string]bool{n: true}
	for todo := []string{n}; len(todo) > 0; todo = todo[1:] {
		for _, to := range g.names[todo[0]] {
			if !in[to] {
				in[to] = true
				todo = append(todo, to)
			}
		}
	}
	return in
}

// waitsFor reports whether from waits for to among the services in, by way
// of an ordering edge if order is set.
func (g *unitGraph) waitsFor(from, to string, in map[string]bool, order bool) bool {
	type at struct {
		n       string
		ordered bool
	}
	seen := map[at]bool{}
	for todo := []at{{from, false}}; len(todo) > 0; todo = todo[1:] {
		for n, kinds := range g.waits[todo[0].n] {
			next := at{n, todo[0].ordered || kinds&edgeHold == 0}
			if n == to && (next.ordered || !order) {
				return true
			}
			if in[n] && !seen[next] {
				seen[next] = true
				todo = append(todo, next)
			}
		}
	}
	return false
}

// softOnLoop is, of each unit, the services it wants with no order that
// wait for it. Every unit's are found in what its own file loads, as the
// conversion of that unit finds them.
func (g *unitGraph) softOnLoop() map[string][]string {
	out := map[string][]string{}
	for n, soft := range g.soft {
		in := g.loaded(n)
		for _, to := range soft {
			if g.waitsFor(to, n, in, true) {
				out[n] = append(out[n], to)
			}
		}
	}
	return out
}

// dropOrders takes out the before: or after: edges that name a service
// which waits the other way round, and returns them by unit, found as
// softOnLoop's. Of two units that name each other the first by name gives
// in, and the other one's edge goes only if it is on another loop.
func (g *unitGraph) dropOrders(edges map[string][]string, kind int) map[string][]string {
	out := map[string][]string{}
	take := func(n, to string) {
		if kind == edgeBefore {
			g.drop(to, n, kind)
		} else {
			g.drop(n, to, kind)
		}
	}
	for n, names := range edges {
		for _, to := range names {
			if n < to && slices.Contains(edges[to], n) {
				out[n] = append(out[n], to)
				take(n, to)
			}
		}
	}
	onLoop := map[string][]string{}
	for n, names := range edges {
		if len(names) == 0 {
			continue
		}
		in := g.loaded(n)
		for _, to := range names {
			from, back := to, n // after: to must not wait for n
			if kind == edgeBefore {
				from, back = n, to
			}
			if to != n && !slices.Contains(out[n], to) && g.waitsFor(from, back, in, false) {
				onLoop[n] = append(onLoop[n], to)
			}
		}
	}
	for n, names := range onLoop {
		for _, to := range names {
			out[n] = append(out[n], to)
			take(n, to)
		}
	}
	return out
}

// drop takes one reason for from to wait for to out.
func (g *unitGraph) drop(from, to string, kind int) {
	if g.waits[from][to] &^= kind; g.waits[from][to] == 0 {
		delete(g.waits[from], to)
	}
}
