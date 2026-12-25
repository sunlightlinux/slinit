package service

// The by-name relations (partof.go, conflicts.go, upholds.go, and
// stop-propagated-from in stopprop.go) are kept on
// the service that declares them, and the other end asks at each of its
// starts or stops who names it. Asking every loaded service made starting
// or stopping N services cost N^2, with the scheduling lock held, even
// when none declared a relation. The set keeps the names of those that
// do: a superset is harmless, as the record's own list decides.
//
// No record of the set with a list is missing from it: the setter puts
// the name in, under the lock that guards the list too, AddService and
// ReplaceService put in what a record brings with it, and only
// RemoveService, after which the set has no record of the name, takes it
// out.

type relation int

const (
	relPartOf relation = iota
	relConflicts
	relUpholds
	relStopFrom
	relationCount
)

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

func (ss *ServiceSet) indexRelationLocked(rel relation, sr *ServiceRecord) {
	if len(*sr.relationList(rel)) == 0 {
		return
	}
	if ss.relNamers[rel] == nil {
		ss.relNamers[rel] = make(map[string]struct{})
	}
	ss.relNamers[rel][sr.serviceName] = struct{}{}
}

// indexRelationsLocked notes what a record put in the set declares.
// Caller holds mu.
func (ss *ServiceSet) indexRelationsLocked(svc Service) {
	for rel := range relationCount {
		ss.indexRelationLocked(rel, svc.Record())
	}
}

// unindexRelationsLocked forgets a name the set has no record of any
// more. Caller holds mu.
func (ss *ServiceSet) unindexRelationsLocked(name string) {
	for rel := range relationCount {
		delete(ss.relNamers[rel], name)
	}
}

// eachNamerLocked calls fn for each loaded service other than svc whose
// rel list names svc (namesLocked), in no order, until fn returns false.
// Caller holds mu (read).
func (ss *ServiceSet) eachNamerLocked(rel relation, svc Service, fn func(Service) bool) {
	for n := range ss.relNamers[rel] {
		s := ss.records[n]
		if s == nil || s == svc || !ss.namesLocked(*s.Record().relationList(rel), svc) {
			continue
		}
		if !fn(s) {
			return
		}
	}
}
