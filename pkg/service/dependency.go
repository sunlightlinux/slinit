package service

// ServiceDep represents a dependency relationship between two services.
// The 'From' service depends on the 'To' service.
//
// Dependency type behaviors:
//
//	REGULAR (hard): From waits for To to start. If To fails, From fails too.
//	  If To stops, From must stop. Stop/failure propagates through the chain.
//
//	SOFT (wants:): From's start starts To and does not wait for it, so To
//	  may be ordered after From (From: before: To), and the two edges are
//	  no loop. If To fails or stops, From is unaffected. The link is broken
//	  on non-restart stop, retained on restart.
//
//	WAITS_FOR: Like SOFT, but From waits for To to start or fail before
//	  proceeding. If To fails, From continues (no cascade). Link semantics
//	  same as SOFT.
//
//	MILESTONE: Hard until satisfied, then soft. While From is waiting (WaitingOn
//	  true), behaves like REGULAR. Once To starts and WaitingOn clears, behaves
//	  like SOFT - subsequent stop of To does not affect From.
//
//	BEFORE: Ordering constraint only. From starts before To. Does not
//	  participate in require/release semantics or stop propagation.
//
//	AFTER: Ordering constraint only. From starts after To. Same semantics
//	  as BEFORE regarding require/release.
//
//	PREPARED_BY: Like REGULAR (hard, propagates failure/stop), but with one
//	  extra rule: when From restarts, To is also restarted first. Use for
//	  per-execution prepare/cleanup steps that need a fresh run each cycle.
//	  Services using prepared-by should not enable smooth-recovery.
type ServiceDep struct {
	From Service
	To   Service

	// Whether the 'from' service is waiting for the 'to' service to start
	WaitingOn bool
	// Whether the 'from' service is holding an acquire on the 'to' service
	HoldingAcq bool

	DepType DependencyType

	// toStartGen is To's start count when From last reached STARTED
	// (PREPARED_BY only): a To that has started since needs no restart
	// when From comes back.
	toStartGen uint64
}

// NewServiceDep creates a new dependency from one service to another.
func NewServiceDep(from, to Service, depType DependencyType) *ServiceDep {
	return &ServiceDep{
		From:    from,
		To:      to,
		DepType: depType,
	}
}

// IsHard returns true if this is a hard dependency (REGULAR, PREPARED_BY,
// or MILESTONE still waiting).
func (d *ServiceDep) IsHard() bool {
	return d.DepType == DepRegular ||
		d.DepType == DepPreparedBy ||
		(d.DepType == DepMilestone && d.WaitingOn)
}

// carriesPin reports whether a start pin may have travelled along this
// edge, so that an unpin has to travel along it too. A milestone is hard
// only while its dependent waits for it: a pin set in that window
// reaches the target, and the edge is soft by the time the unpin comes.
// Walking only hard edges left the target pinned for good, past a
// forced stop and past shutdown. The target recomputes its pin from its
// hard edges, so a milestone already soft when the pin was set changes
// nothing.
func (d *ServiceDep) carriesPin() bool {
	return d.IsHard() || d.DepType == DepMilestone
}

// IsOnlyOrdering returns true if this is just an ordering constraint (BEFORE or AFTER).
func (d *ServiceDep) IsOnlyOrdering() bool {
	return d.DepType == DepBefore || d.DepType == DepAfter
}

// Waits returns true if From's start can wait for To's: every edge but a
// SOFT one. A loop of such edges is a start deadlock.
func (d *ServiceDep) Waits() bool { return d.DepType.Waits() }

// Waits is ServiceDep.Waits for an edge yet to be made.
func (t DependencyType) Waits() bool { return t != DepSoft }

// Holds returns true if From keeps To started while it is up itself:
// every edge but an ordering one. In a loop of such edges each service
// holds the next, and none of them would ever be released.
func (t DependencyType) Holds() bool { return t != DepBefore && t != DepAfter }

// PrelimDep holds preliminary dependency information used during service loading.
type PrelimDep struct {
	To      string
	DepType DependencyType
}
