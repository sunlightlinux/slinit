package service

import (
	"path/filepath"
	"strings"
	"sync"
)

// cgroupIndex finds the services by their cgroups, for the questions a load
// or a start asks of all others: is anyone's cgroup this one or under it, who
// puts processes into this one. Going through every service for each cost the
// square of their number.
//
// It only names candidates: an answer is made from what a service says now.
// A service whose cgroup may have changed is marked (note), and looked at
// again before the next question. A run needs no mark: it begins in the
// cgroup configured, which is in the index, and once it is over it is only a
// candidate too many. The index is not kept until a question is asked.
type cgroupIndex struct {
	noteMu sync.Mutex
	on     bool
	noted  map[Service]struct{}
	most   int // noted may grow to this

	mu            sync.Mutex // before noteMu and ServiceSet.mu
	shared, slice string     // what the paths were made with
	at, under     map[string]map[Service]struct{}
	in            map[Service][]string // the paths it is in at under
}

// note marks svc: its cgroup, or its place in the set, has changed. After
// the change, not before. With no question asked for long the index is given
// up instead: the marks would keep each record replaced or unloaded.
func (x *cgroupIndex) note(svc Service) {
	x.noteMu.Lock()
	if x.on {
		x.noted[svc] = struct{}{}
		if len(x.noted) > x.most {
			x.on, x.noted = false, nil
		}
	}
	x.noteMu.Unlock()
}

func setIn(m map[string]map[Service]struct{}, p string, svc Service) {
	if m[p] == nil {
		m[p] = map[Service]struct{}{}
	}
	m[p][svc] = struct{}{}
}

func unsetIn(m map[string]map[Service]struct{}, p string, svc Service) {
	delete(m[p], svc)
	if len(m[p]) == 0 {
		delete(m, p)
	}
}

// refresh brings the index up to date. Caller holds x.mu.
func (x *cgroupIndex) refresh(ss *ServiceSet) {
	shared := ss.DefaultCgroupPath()
	slice, _ := ss.SliceRoot() // "" is off
	x.noteMu.Lock()
	noted, all := x.noted, !x.on || shared != x.shared || slice != x.slice
	x.on, x.noted, x.most = true, map[Service]struct{}{}, max(x.most, 1024)
	x.noteMu.Unlock()
	if all {
		x.shared, x.slice = shared, slice
		x.at, x.under = map[string]map[Service]struct{}{}, map[string]map[Service]struct{}{}
		x.in = map[Service][]string{}
		noted = map[Service]struct{}{}
		for _, svc := range ss.ListServices() {
			noted[svc] = struct{}{}
		}
		x.noteMu.Lock()
		x.most = len(noted) + 1024
		x.noteMu.Unlock()
	}
	for svc := range noted {
		for _, p := range x.in[svc] {
			unsetIn(x.at, p, svc)
			for d := p; ; d = filepath.Dir(d) {
				unsetIn(x.under, d, svc)
				if d == filepath.Dir(d) {
					break
				}
			}
		}
		delete(x.in, svc)
		ss.mu.RLock()
		inSet := ss.records[svc.Name()] == svc
		ss.mu.RUnlock()
		if !inSet {
			continue
		}
		for _, p := range svc.Record().CgroupPaths() {
			if p == "" {
				continue
			}
			p = filepath.Clean(p)
			x.in[svc] = append(x.in[svc], p)
			setIn(x.at, p, svc)
			for d := p; ; d = filepath.Dir(d) {
				setIn(x.under, d, svc)
				if d == filepath.Dir(d) {
					break
				}
			}
		}
	}
}

// CgroupClaimedBy returns a service, not the one named except, whose cgroup
// is dir or under it, and that cgroup; nil if there is none. It is the
// cgroup of the next start or, where a reload has set that since, of the run.
func (ss *ServiceSet) CgroupClaimedBy(dir, except string) (Service, string) {
	return ss.cgroupClaimed(dir, except, (*ServiceRecord).CgroupPaths)
}

// cgroupClaimed is CgroupClaimedBy for the paths given, of CgroupPaths.
func (ss *ServiceSet) cgroupClaimed(dir, except string, paths func(*ServiceRecord) []string) (Service, string) {
	x := &ss.cgroups
	x.mu.Lock()
	defer x.mu.Unlock()
	x.refresh(ss)
	dir = filepath.Clean(dir)
	for svc := range x.under[dir] {
		if svc.Name() == except {
			continue
		}
		for _, p := range paths(svc.Record()) {
			if cgroupCovers(dir, p) {
				return svc, filepath.Clean(p)
			}
		}
	}
	return nil, ""
}

// cgroupSpawner returns a service other than except that puts processes
// directly into dir (spawnCgroups), or nil.
func (ss *ServiceSet) cgroupSpawner(dir string, except *ServiceRecord) *ServiceRecord {
	x := &ss.cgroups
	x.mu.Lock()
	defer x.mu.Unlock()
	x.refresh(ss)
	// A service's processes are in its cgroup, or in a child of it.
	for _, p := range []string{dir, filepath.Dir(dir)} {
		for svc := range x.at[p] {
			switch svc.Type() {
			case TypeProcess, TypeBGProcess, TypeScripted:
			default:
				continue // runs nothing in a cgroup
			}
			r := svc.Record()
			if r == except {
				continue
			}
			for _, d := range r.spawnCgroups() {
				if d == dir {
					return r
				}
			}
		}
	}
	return nil
}

// cgroupCovers reports whether the cgroup other is dir or under it.
func cgroupCovers(dir, other string) bool {
	other = filepath.Clean(other)
	return other != "." && (other == dir || strings.HasPrefix(other, dir+"/"))
}

// cgroupChanged marks the service for the cgroup index.
func (sr *ServiceRecord) cgroupChanged() {
	if sr.services != nil && sr.self != nil {
		sr.services.cgroups.note(sr.self)
	}
}
