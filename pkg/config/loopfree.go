package config

import (
	"slices"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Reloading a service searches what is below it for a way back to it. On a
// graph with ordering edges that is most of the graph, so a reload of every
// service cost the square of their number, each search under the graph lock.
//
// A search that is not over after smallSearch services asks loopFree
// instead: one walk says it for the whole graph, and holds until the graph
// changes.

// smallSearch is how many services a search for a loop looks at before it
// asks loopFree. Most reloads end below it, and need no walk of the graph.
// A test sets it.
var smallSearch = 64

// loopFree reports whether the services loaded are known to be on no loop of
// either kind (Waits, Holds). False when an edge leads out of the set too:
// a search by name and one by record may differ then.
func (dl *DirLoader) loopFree() bool {
	gen := dl.set.GraphGen()
	if dl.loopFreeKnown && dl.loopFreeGen == gen {
		return dl.loopFreeSays
	}
	all := dl.set.ListServices()
	free := true
	for _, s := range all {
		if slices.ContainsFunc(s.Record().Dependencies(), func(d *service.ServiceDep) bool {
			return dl.set.FindService(d.To.Name(), true) != d.To
		}) {
			free = false
			break
		}
	}
	free = free && !onCycle(all, service.DependencyType.Waits) && !onCycle(all, service.DependencyType.Holds)
	dl.loopFreeKnown, dl.loopFreeGen, dl.loopFreeSays = true, gen, free
	return free
}

// hasEdges reports whether svc has an edge of a type follow admits to each
// of the services named.
func (dl *DirLoader) hasEdges(svc service.Service, named []string, follow func(service.DependencyType) bool) bool {
	have := map[service.Service]bool{}
	for _, d := range svc.Record().Dependencies() {
		if follow(d.DepType) {
			have[d.To] = true
		}
	}
	for _, n := range named {
		if to := dl.set.FindService(n, false); to == nil || !have[to] {
			return false
		}
	}
	return true
}
