package service

import (
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// pathIndex finds the services by paths of theirs, for the questions a load,
// a start or a stop asks of all others: is anyone's cgroup this one or under
// it, who puts processes into this one, is anyone's directory this one or
// inside it. Going through every service for each cost the square of their
// number.
//
// It only names candidates: an answer is made from what a service says now.
// A service whose paths may have changed is marked (note), and looked at
// again before the next question. A run needs no mark: it begins in the
// cgroup configured, which is in the index, and once it is over it is only a
// candidate too many. The index is not kept until a question is asked.
type pathIndex struct {
	noteMu sync.Mutex
	on     bool
	noted  map[Service]struct{}
	most   int // noted may grow to this

	mu        sync.Mutex // before noteMu and ServiceSet.mu
	with      [2]string  // what the paths were made with
	at, under map[string]map[Service]struct{}
	in        map[Service][]string // the paths it is in at under
}

// note marks svc: its paths, or its place in the set, have changed. After
// the change, not before. With no question asked for long the index is given
// up instead: the marks would keep each record replaced or unloaded.
func (x *pathIndex) note(svc Service) {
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

// refresh brings the index up to date. paths are a service's; they are all
// looked at again when with, what they are made with, is another than last
// time. Caller holds x.mu.
func (x *pathIndex) refresh(ss *ServiceSet, with [2]string, paths func(*ServiceRecord) []string) {
	x.noteMu.Lock()
	noted, all := x.noted, !x.on || with != x.with
	x.on, x.noted, x.most = true, map[Service]struct{}{}, max(x.most, 1024)
	x.noteMu.Unlock()
	if all {
		x.with = with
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
		for _, p := range paths(svc.Record()) {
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

// notePaths marks svc, which has come into the set or left it, for the
// indexes.
func (ss *ServiceSet) notePaths(svc Service) {
	ss.cgroups.note(svc)
	ss.signalled.note(svc)
	ss.svcDirs.note(svc)
}

// lockCgroups returns the index of the services' cgroups, up to date, with
// its mu held.
func (ss *ServiceSet) lockCgroups() *pathIndex {
	x := &ss.cgroups
	x.mu.Lock()
	slice, _ := ss.SliceRoot() // "" is off
	x.refresh(ss, [2]string{ss.DefaultCgroupPath(), slice}, (*ServiceRecord).CgroupPaths)
	return x
}

// CgroupClaimedBy returns a service, not the one named except, whose cgroup
// is dir or under it, and that cgroup; nil if there is none. It is the
// cgroup of the next start or, where a reload has set that since, of the run.
func (ss *ServiceSet) CgroupClaimedBy(dir, except string) (Service, string) {
	return ss.cgroupClaimed(dir, except, (*ServiceRecord).CgroupPaths)
}

// cgroupClaimed is CgroupClaimedBy for the paths given, of CgroupPaths.
func (ss *ServiceSet) cgroupClaimed(dir, except string, paths func(*ServiceRecord) []string) (Service, string) {
	x := ss.lockCgroups()
	defer x.mu.Unlock()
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

// CgroupSignalledBy returns a service, not the one named except, that
// signals its whole cgroup (kill-all-on-stop, kill-mode, exit-type), where
// that is dir or holds it, and that cgroup; nil if there is none. Only such
// services are in its index: thousands may share a cgroup that none signals.
func (ss *ServiceSet) CgroupSignalledBy(dir, except string) (Service, string) {
	x := &ss.signalled
	x.mu.Lock()
	defer x.mu.Unlock()
	slice, _ := ss.SliceRoot()
	x.refresh(ss, [2]string{slice}, (*ServiceRecord).signalledCgroups)
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		for svc := range x.at[d] {
			if svc.Name() != except && slices.Contains(svc.Record().signalledCgroups(), d) {
				return svc, d
			}
		}
		if d == filepath.Dir(d) {
			return nil, ""
		}
	}
}

// signalledCgroups is the cgroup of its own the service signals as a whole,
// in the next run; none for one that signals its processes alone.
func (sr *ServiceRecord) signalledCgroups() []string {
	if own := sr.configuredCgroup().own; own != "" && sr.signalsWholeCgroup() {
		return []string{filepath.Clean(own)}
	}
	return nil
}

// signalsWholeCgroup reports a setting that has the service signal every
// process of its cgroup.
func (sr *ServiceRecord) signalsWholeCgroup() bool {
	switch sr.Type() {
	case TypeProcess, TypeBGProcess, TypeScripted:
	default:
		return false
	}
	exit := ExitTypeMain
	switch s := sr.self.(type) {
	case *ProcessService:
		exit = s.exitType
	case *BGProcessService:
		exit = s.exitType
	}
	return sr.Flags.KillAllOnStop || sr.killMode == KillModeControlGroup || sr.killMode == KillModeMixed || exit == ExitTypeCgroup
}

// signalsChanged marks the service for the index of CgroupSignalledBy.
func (sr *ServiceRecord) signalsChanged() {
	if sr.services != nil && sr.self != nil {
		sr.services.signalled.note(sr.self)
	}
}

// cgroupSpawner returns a service other than except that puts processes
// directly into dir (spawnCgroups), or nil.
func (ss *ServiceSet) cgroupSpawner(dir string, except *ServiceRecord) *ServiceRecord {
	x := ss.lockCgroups()
	defer x.mu.Unlock()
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

// cgroupChanged marks the service for the cgroup indexes.
func (sr *ServiceRecord) cgroupChanged() {
	if sr.services != nil && sr.self != nil {
		sr.services.cgroups.note(sr.self)
		sr.services.signalled.note(sr.self)
	}
}

// serviceDirPaths are the directories the service names, and those its start
// opened: a reload may have changed what it names since.
func (sr *ServiceRecord) serviceDirPaths() []string {
	var out []string
	for _, d := range sr.serviceDirs {
		out = append(out, d.Path)
	}
	for p := range sr.dirIDs {
		if !sr.namesServiceDir(p) {
			out = append(out, p)
		}
	}
	return out
}

// serviceDirsChanged marks the service for the index of directories.
func (sr *ServiceRecord) serviceDirsChanged() {
	if sr.services != nil && sr.self != nil {
		sr.services.svcDirs.note(sr.self)
	}
}
