package service

// The by-name relations (partof.go, conflicts.go, upholds.go, and
// stop-propagated-from in stopprop.go) are kept on
// the service that declares them, and the other end asks at each of its
// starts or stops who names it. Asking every loaded service made starting
// or stopping N services cost N^2, with the scheduling lock held, even
// when none declared a relation; asking every one that declares it cost the
// same where all do. The set keeps, by the name they name, the names of
// those that do: a superset is harmless, as the record's own list decides.
//
// No record of the set with a list is missing from it: the setter puts
// the name in, under the lock that guards the list too, and so do
// AddService and ReplaceService for what a record brings with it. Only
// these two, which know the one record the name has from then on, and
// RemoveService, after which the set has none, take out what was there.

type relation int

const (
	relPartOf relation = iota
	relConflicts
	relUpholds
	relStopFrom
	relationCount
)

// relationNamers are the services that declare one relation.
type relationNamers struct {
	of map[string]map[string]struct{} // by a name in a list, whose lists
	in map[string][]string            // by service, where it is in of
}

// relationList is the list of names sr declares for rel.
func (sr *ServiceRecord) relationList(rel relation) *[]string {
	switch rel {
	case relPartOf:
		return &sr.partOf
	case relConflicts:
		return &sr.conflicts
	case relStopFrom:
		return &sr.stopFrom
	}
	return &sr.upholds
}

// setRelation sets the names sr declares for rel.
func (sr *ServiceRecord) setRelation(rel relation, names []string) {
	ss := sr.services
	ss.mu.Lock()
	defer ss.mu.Unlock()
	*sr.relationList(rel) = names
	ss.indexRelationLocked(rel, sr)
}

// indexRelationLocked puts in what sr, which may not be in the set yet,
// declares for rel. What another record of its name declared stays.
func (ss *ServiceSet) indexRelationLocked(rel relation, sr *ServiceRecord) {
	x := &ss.relNamers[rel]
	for _, n := range *sr.relationList(rel) {
		who := x.of[n]
		if _, there := who[sr.serviceName]; there {
			continue
		}
		if x.of == nil {
			x.of, x.in = make(map[string]map[string]struct{}), make(map[string][]string)
		}
		if who == nil {
			who = make(map[string]struct{})
			x.of[n] = who
		}
		who[sr.serviceName] = struct{}{}
		x.in[sr.serviceName] = append(x.in[sr.serviceName], n)
	}
}

// indexRelationsLocked notes what the record the set now has for a name
// declares, in place of what another one did. Caller holds mu.
func (ss *ServiceSet) indexRelationsLocked(svc Service) {
	ss.unindexRelationsLocked(svc.Name())
	for rel := range relationCount {
		ss.indexRelationLocked(rel, svc.Record())
	}
}

// unindexRelationsLocked forgets a name the set has no record of any
// more. Caller holds mu.
func (ss *ServiceSet) unindexRelationsLocked(name string) {
	for rel := range relationCount {
		x := &ss.relNamers[rel]
		for _, n := range x.in[name] {
			delete(x.of[n], name)
			if len(x.of[n]) == 0 {
				delete(x.of, n)
			}
		}
		delete(x.in, name)
	}
}

// eachNamerLocked calls fn for each loaded service other than svc whose
// rel list names svc (namesLocked), in no order, until fn returns false.
// Caller holds mu (read).
func (ss *ServiceSet) eachNamerLocked(rel relation, svc Service, fn func(Service) bool) {
	of := ss.relNamers[rel].of
	if len(of) == 0 {
		return
	}
	// those: the services whose list names it by n (one that does so twice,
	// by its name and an alias, comes once).
	those := func(n string) bool {
		for who := range of[n] {
			s := ss.records[who]
			if s == nil || s == svc || n == "" || ss.namesLocked(*s.Record().relationList(rel), svc) != n {
				continue
			}
			if !fn(s) {
				return false
			}
		}
		return true
	}
	if !those(svc.Name()) {
		return
	}
	// The aliases of svc that are in a list, from the shorter side.
	if len(ss.aliases) <= len(of) {
		for a, s := range ss.aliases {
			if s == svc && a != svc.Name() && !those(a) {
				return
			}
		}
		return
	}
	for n := range of {
		if ss.aliases[n] == svc && n != svc.Name() && !those(n) {
			return
		}
	}
}
