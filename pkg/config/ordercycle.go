package config

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Start-order cycles through ordering edges.
//
// A service holding a dependency edge of any type but wants: waits while
// the other end is STARTING, ordering edges (after:, before:) included. A loop of
// such edges is therefore a start deadlock: every service on it sits in
// STARTING for good. The load-time cycle checks refuse a loop of
// dependency edges, but pass ordering edges over (a loop of them alone
// is usually two services saying the same order from both ends, which is
// harmless), and an edge closing a loop is often installed while the
// service at its other end is still loading and has none of its edges
// yet. So a loop mixing the two kinds, as real systemd units contain one
// (wickedd: Wants=wickedd-nanny; wickedd-nanny: After=wickedd), loaded
// without a word and hung.
//
// systemd breaks such a loop at runtime by dropping a job ordered on it,
// with a warning. slinit breaks it at load, once the whole tree a load or
// reload brought in is installed: from every service the call touched
// (any new loop passes through one of them), a search for a way back to
// it; on each loop found, one ordering edge is removed, one a systemd
// unit declared when there is one, and the loop is named in a warning.
// The description still declares the edge: a reload installs it again
// and it is removed again. A load refuses a loop with no such edge first
// (settleLoad); a Wants= on the loop that its unit does not order is made
// a wants: instead, and no edge is dropped (unorderedWants); a reload has the cycle check of checkCycle, so what is
// left for it here is a slinit edge on a loop another reload closed,
// which is dropped the same way rather than leave a deadlock.

// What a load leaves behind is settled in settleLoad: services it loaded
// that hold an edge on a record a failure took out of the set are
// unloaded too (dropDangling); a loop with no edge a systemd unit
// declared refuses the load (a loop of dependencies, or a slinit
// description's after:/before:, as dinit refuses them); and the loops
// left are broken. Loading a before: target unmarks the service that
// declared it (resolveDependencies), as does loading a wants:, or a
// Wants= a systemd unit is not ordered after, which is what lets the
// first two happen at all: they are caught here, once the tree is in,
// rather than at the edge.

// settleLoad finishes LoadService: see above. svc and err are what
// loading returned; the error returned is the load's.
func (dl *DirLoader) settleLoad(svc service.Service, err error) error {
	dl.dropDangling()
	// After a failure too, where one may have been let by: the services
	// that did load stay, and must not wait for each other for good.
	if err == nil || dl.wantsLoop {
		if loop := dl.refuseLoops(); err == nil {
			err = loop
		}
	}
	if err == nil && dl.set.FindService(svc.Name(), false) != svc {
		// Unloaded above as part of, or behind, a refused loop.
		err = &ServiceLoadError{ServiceName: svc.Name(), Message: "a dependency of it was refused"}
	}
	dl.breakOrderingCycles(dl.touchedInSet())
	return err
}

// refuseLoops unloads the services this call loaded that are on a loop
// breakOrderingCycles cannot open, and returns the error that names it.
//
// A loop of dependencies that shares a service with one that can be opened
// goes unseen, as it always did, unless wantsLoop is set: the check at the
// edge would have refused it then.
func (dl *DirLoader) refuseLoops() (err error) {
	for again := true; again; {
		again = false
		roots := dl.touchedInSet()
		if !onCycle(roots, service.DependencyType.Waits) && !onCycle(roots, service.DependencyType.Holds) {
			break
		}
		for _, r := range roots {
			path := findStartCycle(r)
			opens := path != nil && (dl.systemdOrderingEdge(path) != nil || dl.unorderedWants(path) != nil)
			if opens && !dl.wantsLoop {
				continue
			}
			if path == nil || opens {
				path = findCycle(r, service.DependencyType.Holds)
			}
			if path == nil {
				continue
			}
			if err == nil {
				err = &ServiceLoadError{ServiceName: r.Name(),
					Message: "cyclic dependency: " + cycleString(path)}
			}
			for _, e := range path {
				if slices.Contains(dl.touched, e.From) {
					dl.unloadLoaded(e.From)
				}
			}
			dl.dropDangling()
			again = dl.wantsLoop
			break
		}
	}
	return err
}

// touchedInSet returns the services this call loaded that are still in
// the set.
func (dl *DirLoader) touchedInSet() []service.Service {
	var out []service.Service
	for _, s := range dl.touched {
		if dl.set.FindService(s.Name(), false) == s {
			out = append(out, s)
		}
	}
	return out
}

// dropDangling unloads each service this call loaded that holds an edge
// on a record no longer in the set (one a later failure took out while
// this service, loading as its before: target's dependency, could take
// an edge on it), and so on to what depends on those.
func (dl *DirLoader) dropDangling() {
	for changed := true; changed; {
		changed = false
		for _, s := range dl.touchedInSet() {
			gone := func(to service.Service) bool { return dl.set.FindService(to.Name(), false) != to }
			// Its own before: edges too: they are held by the target, and
			// with that gone the order would be missing once it loads.
			if slices.ContainsFunc(s.Record().Dependencies(), func(d *service.ServiceDep) bool { return gone(d.To) }) ||
				slices.ContainsFunc(ownedDeps(s), func(d resolvedDep) bool { return gone(d.to) }) {
				dl.unloadLoaded(s)
				changed = true
			}
		}
	}
}

// unloadLoaded takes a service this call loaded back out: its edges, on
// both ends, and its entry in the set. Under queueMu or not (chain-to
// loads under it), so not ServiceSet.UnloadService, which takes it; the
// service is new and STOPPED, with nothing to stop.
func (dl *DirLoader) unloadLoaded(s service.Service) {
	if dl.set.FindService(s.Name(), false) != s {
		return
	}
	dl.undoLoad(s)
	// What this call loaded behind it goes too; anything else holding
	// an edge on it (an ordering edge) only loses the edge.
	for _, d := range slices.Clone(s.Record().Dependents()) {
		if slices.Contains(dl.touched, d.From) && d.DepType != service.DepBefore {
			dl.unloadLoaded(d.From)
		} else {
			d.From.Record().RmDep(s, d.DepType)
		}
	}
	if dl.set.OnServiceUnloaded != nil {
		dl.set.OnServiceUnloaded(s)
	}
}

// systemdOrderingEdge returns an ordering edge of the loop that a
// systemd unit declared, or nil.
func (dl *DirLoader) systemdOrderingEdge(path []*service.ServiceDep) *service.ServiceDep {
	for _, e := range path {
		if e.IsOnlyOrdering() && dl.systemdLoaded[edgeDeclarer(e).Name()] {
			return e
		}
	}
	return nil
}

// orderingCycleWarn reports a removed edge. Separate so tests can watch.
var orderingCycleWarn = func(msg string) {
	fmt.Fprintf(os.Stderr, "slinit: %s\n", msg)
}

// breakOrderingCycles removes ordering edges until none of roots is on a
// start-order loop, then brings the depth of a systemd unit's before:
// targets up to date, which loading put off while a loop could stand.
func (dl *DirLoader) breakOrderingCycles(roots []service.Service) {
	defer func() {
		for _, r := range roots {
			if !dl.systemdLoaded[r.Name()] || dl.set.FindService(r.Name(), false) != r {
				continue
			}
			var updater service.DepDepthUpdater
			var before []resolvedDep
			for _, d := range ownedDeps(r) {
				if d.depType == service.DepBefore {
					updater.AddPotentialUpdate(d.to)
					before = append(before, d)
				}
			}
			if err := updater.ProcessUpdates(); err != nil {
				// A slinit description's before: is refused here; an
				// ordering edge of a unit is dropped, as the loop's is.
				updater.Rollback()
				for _, d := range before {
					rmResolvedDep(r, d)
				}
				orderingCycleWarn(fmt.Sprintf("%s: dropped its before: edges: %v", r.Name(), err))
			} else {
				updater.Commit()
			}
		}
	}()
	if len(roots) > 1 && !onCycle(roots, service.DependencyType.Waits) {
		return // the targets' depth is still to do, above
	}
	for _, r := range roots {
		if dl.set.FindService(r.Name(), false) != r {
			continue // replaced or unloaded since
		}
		// Each pass removes one edge, so the loop ends; the bound is a
		// guard against a graph changing under us.
		for i := 0; i < 1024; i++ {
			path := findCycleUnless(r, service.DependencyType.Waits, dl.loopFree)
			if path == nil {
				break
			}
			if e := dl.unorderedWants(path); e != nil {
				from, to := e.From.Record(), e.To
				// The new edge first: it takes its hold on to before the
				// old one lets go, which would stop a running service.
				from.AddDep(to, service.DepSoft)
				from.RmDep(to, service.DepWaitsFor)
				var updater service.DepDepthUpdater
				updater.AddPotentialUpdate(e.From)
				if err := updater.ProcessUpdates(); err != nil {
					updater.Rollback()
				} else {
					updater.Commit()
				}
				if OnSystemdUnitWarning != nil {
					OnSystemdUnitWarning(e.From.Name(), "", "NOTE", fmt.Sprintf(
						"Wants=%s is `wants:`, not `waits-for:`: %s is ordered after %s (%s), which starts without waiting for it",
						to.Name(), to.Name(), e.From.Name(), cycleString(path)))
				}
				continue
			}
			e := dl.orderingEdgeToBreak(path)
			if e == nil {
				orderingCycleWarn(fmt.Sprintf("dependency cycle %s has no ordering edge to drop; its services cannot start",
					cycleString(path)))
				break
			}
			from, to, dt := e.From, e.To, e.DepType
			from.Record().RmDep(to, dt)
			var updater service.DepDepthUpdater
			updater.AddPotentialUpdate(from)
			if err := updater.ProcessUpdates(); err != nil {
				updater.Rollback()
			} else {
				updater.Commit()
			}
			msg := fmt.Sprintf("start-order cycle %s: dropped %s, as systemd drops an ordering job on a cycle; "+
				"the services start, in an order the cycle could not give", cycleString(path), edgeString(e))
			orderingCycleWarn(msg)
			if OnSystemdUnitWarning != nil && dl.systemdLoaded[edgeDeclarer(e).Name()] {
				OnSystemdUnitWarning(edgeDeclarer(e).Name(), "", "WARN", msg)
			}
		}
	}
}

// unorderedWants returns an edge of the loop that is there only because
// Wants= is read as waits-for:, or nil: one of a systemd unit that has no
// After= for the service it wants. systemd starts the two without waiting
// (wickedd: Wants=wickedd-nanny; wickedd-nanny: After=wickedd, starts the
// nanny second), so the edge is to be a wants:, and the loop is gone with
// every ordering on it kept. A loop with no ordering edge is one of
// requirements, which that would not open.
func (dl *DirLoader) unorderedWants(path []*service.ServiceDep) *service.ServiceDep {
	if !slices.ContainsFunc(path, (*service.ServiceDep).IsOnlyOrdering) {
		return nil
	}
	for _, e := range path {
		if e.DepType == service.DepWaitsFor && dl.systemdLoaded[e.From.Name()] &&
			!slices.ContainsFunc(e.From.Record().Dependencies(), func(d *service.ServiceDep) bool {
				return d.To == e.To && d.DepType == service.DepAfter
			}) {
			return e
		}
	}
	return nil
}

// findStartCycle returns the edges of a loop from r back to r, following
// the edges a starting service waits on, or nil when there is none.
func findStartCycle(r service.Service) []*service.ServiceDep {
	return findCycle(r, service.DependencyType.Waits)
}

// findCycle is findStartCycle along the edges of the types follow admits.
func findCycle(r service.Service, follow func(service.DependencyType) bool) []*service.ServiceDep {
	return findCycleUnless(r, follow, func() bool { return false })
}

// findCycleUnless is findCycle, which stops if none, asked once the search
// has gone on for a while, says that there is no loop.
func findCycleUnless(r service.Service, follow func(service.DependencyType) bool, none func() bool) []*service.ServiceDep {
	visited := map[service.Service]bool{}
	over := false
	var path []*service.ServiceDep
	var dfs func(s service.Service) bool
	dfs = func(s service.Service) bool {
		visited[s] = true
		if len(visited) == smallSearch && none() {
			over = true
		}
		for _, d := range s.Record().Dependencies() {
			if over {
				return false
			}
			if !follow(d.DepType) {
				continue
			}
			path = append(path, d)
			if d.To == r {
				return true
			}
			if !visited[d.To] && dfs(d.To) {
				return true
			}
			path = path[:len(path)-1]
		}
		return false
	}
	if dfs(r) {
		return path
	}
	return nil
}

// onCycle reports whether a loop, along the edges of the types follow
// admits, can be reached from roots; when none can, none of them is on
// one. One walk of the graph says so for all of them, where findCycle
// walks everything below one service: asked of each service of a tree,
// that made a load cost the square of its size.
func onCycle(roots []service.Service, follow func(service.DependencyType) bool) bool {
	// false: on the walk's path; true: done, with no loop below it.
	done := map[service.Service]bool{}
	var walk func(s service.Service) bool
	walk = func(s service.Service) bool {
		done[s] = false
		for _, d := range s.Record().Dependencies() {
			if !follow(d.DepType) {
				continue
			}
			clear, seen := done[d.To]
			if seen && !clear || !seen && walk(d.To) {
				return true
			}
		}
		done[s] = true
		return false
	}
	for _, r := range roots {
		if _, seen := done[r]; !seen && walk(r) {
			return true
		}
	}
	return false
}

// edgeDeclarer is the service whose description declared e: the holder,
// except for a before: edge, which its declarer puts on the other end.
func edgeDeclarer(e *service.ServiceDep) service.Service {
	if e.DepType == service.DepBefore {
		return e.To
	}
	return e.From
}

// orderingEdgeToBreak picks the edge of a loop to remove: an ordering
// edge a systemd unit declared, else any ordering edge.
func (dl *DirLoader) orderingEdgeToBreak(path []*service.ServiceDep) *service.ServiceDep {
	var native *service.ServiceDep
	for _, e := range path {
		if !e.IsOnlyOrdering() {
			continue
		}
		if dl.systemdLoaded[edgeDeclarer(e).Name()] {
			return e
		}
		if native == nil {
			native = e
		}
	}
	return native
}

func edgeString(e *service.ServiceDep) string {
	if e.DepType == service.DepBefore {
		return fmt.Sprintf("%s's `before: %s`", e.To.Name(), e.From.Name())
	}
	return fmt.Sprintf("%s's `%s: %s`", e.From.Name(), depKeyword(e.DepType), e.To.Name())
}

func depKeyword(dt service.DependencyType) string {
	switch dt {
	case service.DepRegular:
		return "depends-on"
	case service.DepWaitsFor:
		return "waits-for"
	case service.DepMilestone:
		return "depends-ms"
	case service.DepPreparedBy:
		return "prepared-by"
	case service.DepAfter:
		return "after"
	}
	return dt.String()
}

// cycleString names the services of a loop in the order they wait:
// "a -> b -> c -> a".
func cycleString(path []*service.ServiceDep) string {
	names := []string{path[0].From.Name()}
	for _, e := range path {
		names = append(names, e.To.Name())
	}
	return strings.Join(names, " -> ")
}
