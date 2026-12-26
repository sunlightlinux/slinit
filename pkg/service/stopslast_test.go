package service

import (
	"slices"
	"strings"
	"testing"
)

type stopRecorder struct{ order *[]string }

func (r stopRecorder) ServiceEvent(svc Service, ev ServiceEvent) {
	if ev == EventStopped {
		*r.order = append(*r.order, svc.Name())
	}
}

// A stops-last service — the log daemon — and the filesystems it
// depends on keep running through a shutdown until every other service
// has stopped, so what the others log on their way down is persisted.
// Without it the log daemon, depended on by nothing, stopped among the
// first.
func TestStopsLastStopsAfterEverythingElse(t *testing.T) {
	set, _ := newTestSet()
	names := []string{"boot", "filesystems", "journald", "app", "web"}
	svcs := map[string]*InternalService{}
	var order []string
	for _, n := range names {
		s := NewInternalService(set, n)
		svcs[n] = s
		set.AddService(s)
		s.AddListener(stopRecorder{&order})
	}
	svcs["journald"].Record().Flags.StopsLast = true
	svcs["journald"].Record().AddDep(svcs["filesystems"], DepRegular)
	svcs["app"].Record().AddDep(svcs["filesystems"], DepRegular)
	svcs["web"].Record().AddDep(svcs["app"], DepRegular)
	for _, n := range []string{"journald", "app", "web"} {
		svcs["boot"].Record().AddDep(svcs[n], DepWaitsFor)
	}

	set.StartService(svcs["boot"])
	for _, n := range names {
		if svcs[n].State() != StateStarted {
			t.Fatalf("%s not started", n)
		}
	}
	set.StopAllServices(ShutdownHalt)

	for _, n := range names {
		if svcs[n].State() != StateStopped {
			t.Errorf("%s still %v after shutdown", n, svcs[n].State())
		}
	}
	got := strings.Join(order, ",")
	if !strings.HasSuffix(got, "journald,filesystems") {
		t.Errorf("stop order %s: want journald then filesystems last", got)
	}
	if set.CountActiveServices() != 0 {
		t.Errorf("%d services still counted active", set.CountActiveServices())
	}
}

// releaseStopsLastLocked checks the service its last scan stopped at
// before scanning again. The answer must stay the scan's: blocked while
// any other service runs, even once the remembered one has stopped, has
// left the set or become dependency-pinned; released once all have
// stopped.
func TestReleaseStopsLastRemembersItsBlocker(t *testing.T) {
	set, _ := newTestSet()
	last := NewInternalService(set, "last")
	set.AddService(last)
	a := NewInternalService(set, "a")
	set.AddService(a)
	b := NewInternalService(set, "b")
	set.AddService(b)
	last.Record().state.Store(StateStarted)
	a.Record().state.Store(StateStopping)
	b.Record().state.Store(StateStopping)

	release := func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		set.stopsLast = []Service{last}
		return set.releaseStopsLastLocked()
	}
	// Run the scan without letting the release stop anything: the
	// stops-last service is put back each time.
	blocked := func(why string) {
		t.Helper()
		if release() {
			t.Fatalf("released while %s", why)
		}
	}

	blocked("a and b are stopping")
	first := set.stopsLastBlocker
	if first != a && first != b {
		t.Fatalf("blocker = %v, want a or b", first)
	}
	other := a
	if first == a {
		other = b
	}

	// The remembered blocker stops: the other one still blocks.
	first.Record().state.Store(StateStopped)
	blocked("one service is still stopping")
	if set.stopsLastBlocker != other {
		t.Errorf("blocker = %v, want %v", set.stopsLastBlocker, other)
	}

	// It restarts but leaves the set; the other one is now pinned by a
	// dependent. Neither may block any more.
	first.Record().state.Store(StateStarting)
	set.RemoveService(first)
	other.Record().deptPinnedStarted = true
	set.stopsLastBlocker = first
	if !release() {
		t.Fatal("not released with only a removed service and a dependency-pinned one running")
	}
	if set.stopsLastBlocker != nil {
		t.Error("blocker kept after the release")
	}
}

// Each condition the remembered blocker is checked against matters on
// its own: a blocker that has stopped, left the set, become
// dependency-pinned or become the held service no longer blocks, and
// with nothing else running the release must happen.
func TestReleaseStopsLastStaleBlocker(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale func(set *ServiceSet, last, blk Service) []Service // returns stopsLast
	}{
		{"stopped", func(set *ServiceSet, last, blk Service) []Service {
			blk.Record().state.Store(StateStopped)
			return []Service{last}
		}},
		{"removed", func(set *ServiceSet, last, blk Service) []Service {
			set.RemoveService(blk)
			return []Service{last}
		}},
		{"dependency-pinned", func(set *ServiceSet, last, blk Service) []Service {
			blk.Record().deptPinnedStarted = true
			return []Service{last}
		}},
		{"held", func(set *ServiceSet, last, blk Service) []Service {
			return []Service{last, blk}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			last := NewInternalService(set, "last")
			set.AddService(last)
			blk := NewInternalService(set, "blk")
			set.AddService(blk)
			last.Record().state.Store(StateStarted)
			blk.Record().state.Store(StateStopping)

			set.queueMu.Lock()
			defer set.queueMu.Unlock()
			set.stopsLast = []Service{last}
			if set.releaseStopsLastLocked() {
				t.Fatal("released while blk is stopping")
			}
			if set.stopsLastBlocker != blk {
				t.Fatalf("blocker = %v, want blk", set.stopsLastBlocker)
			}
			set.stopsLast = tc.stale(set, last, blk)
			if !set.releaseStopsLastLocked() {
				t.Fatal("not released although nothing else blocks")
			}
		})
	}
}

// A soft dependency of a stops-last service, or of what such a service
// hard-depends on, stops with the others: the pin does not cover it. It was
// held by the one that waited for it to stop, and the shutdown for its
// timeout. One that is a hard dependency of a stops-last service too keeps
// running until the end.
func TestStopsLastSoftDependencyStopsBefore(t *testing.T) {
	set, _ := newTestSet()
	names := []string{"last", "base", "soft", "basesoft", "both"}
	svcs := map[string]*InternalService{}
	var order []string
	for _, n := range names {
		svcs[n] = NewInternalService(set, n)
		set.AddService(svcs[n])
		svcs[n].AddListener(stopRecorder{&order})
	}
	last, base := svcs["last"].Record(), svcs["base"].Record()
	last.Flags.StopsLast = true
	last.AddDep(svcs["base"], DepRegular)
	last.AddDep(svcs["both"], DepRegular)
	last.AddDep(svcs["soft"], DepWaitsFor)
	base.AddDep(svcs["basesoft"], DepWaitsFor)
	base.AddDep(svcs["both"], DepWaitsFor)

	set.StartService(svcs["last"])
	for _, n := range names {
		if svcs[n].State() != StateStarted {
			t.Fatalf("%s not started", n)
		}
	}
	set.StopAllServices(ShutdownHalt)

	for _, n := range names {
		if svcs[n].State() != StateStopped {
			t.Errorf("%s still %v after shutdown", n, svcs[n].State())
		}
		if r := svcs[n].Record().requiredBy; r != 0 {
			t.Errorf("%s: requiredBy = %d, want 0", n, r)
		}
	}
	if n := set.CountActiveServices(); n != 0 {
		t.Errorf("%d services still counted active", n)
	}
	at := func(n string) int { return slices.Index(order, n) }
	for _, n := range []string{"soft", "basesoft"} {
		if at(n) > at("last") {
			t.Errorf("stop order %v: want %s before last", order, n)
		}
	}
	for _, n := range []string{"base", "both"} {
		if at(n) < at("last") {
			t.Errorf("stop order %v: want %s after last", order, n)
		}
	}
}

// A service held softly by one kept until last, and pinned until then by
// another, loses that pin when the other's start fails in the shutdown.
// Nothing let go of it, and the shutdown waited out its timeout.
func TestStopsLastFailingLeavesASoftHold(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "base", "last", "failing", "other")
	base, last, failing, other := sv[0], sv[1], sv[2], sv[3]
	failing.autoStart, other.autoStop = false, false
	last.Flags.StopsLast, failing.Flags.StopsLast = true, true
	last.AddDep(base, DepWaitsFor)
	failing.AddDep(base, DepRegular)
	for _, s := range sv[1:] {
		set.StartService(s)
	}
	set.StopAllServices(ShutdownHalt)
	wantState(t, base, StateStarted)
	wantState(t, last, StateStarted)
	wantState(t, failing, StateStarting)

	set.WithGraphLock(func() { failing.failedToStart(false, true); set.processQueuesLocked() })
	stoppedNow(set, other)
	for _, s := range sv {
		wantState(t, s, StateStopped)
	}
	wantActive(t, set, 0)
}

// The same where that service has a dependency of its own, which holds up the
// shutdown as well: whichever of the two is found first, the hold is let go of.
func TestStopsLastSoftHoldWithADependency(t *testing.T) {
	hung := 0
	for range 60 { // the order is that of a map
		set, _ := newTestSet()
		sv := addTestSvcs(t, set, "sub", "base", "last", "failing", "other")
		sub, base, last, failing, other := sv[0], sv[1], sv[2], sv[3], sv[4]
		failing.autoStart, other.autoStop = false, false
		last.Flags.StopsLast, failing.Flags.StopsLast = true, true
		base.AddDep(sub, DepRegular)
		last.AddDep(base, DepWaitsFor)
		failing.AddDep(base, DepRegular)
		for _, s := range sv[2:] {
			set.StartService(s)
		}
		set.StopAllServices(ShutdownHalt)
		set.WithGraphLock(func() { failing.failedToStart(false, true); set.processQueuesLocked() })
		stoppedNow(set, other)
		if set.CountActiveServices() != 0 {
			hung++
		}
	}
	if hung > 0 {
		t.Errorf("the shutdown waits for good in %d of 60 runs", hung)
	}
}

// The same for one started in the shutdown, where a dependency of a service
// kept until last comes back from its restart delay and starts what it needs.
func TestStopsLastStartingBringsUpASoftDependency(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "soft", "mid", "last", "other")
	soft, mid, last, other := sv[0], sv[1], sv[2], sv[3]
	other.autoStop = false
	dep := &settleSvc{cfg: settleCfg{delay: true, slowDown: true}}
	dep.ServiceRecord = *NewServiceRecord(dep, set, "dep", TypeProcess)
	set.AddService(dep)
	last.Flags.StopsLast = true
	last.AddDep(dep, DepRegular)
	dep.AddDep(mid, DepRegular)
	mid.AddDep(soft, DepWaitsFor)
	set.StartService(other)
	set.StartService(dep)
	set.StopService(dep)
	set.StartService(last) // wants dep once it has stopped
	set.WithGraphLock(func() { dep.end(0); set.processQueuesLocked() })
	wantState(t, last, StateStarting)
	wantState(t, soft, StateStopped)
	if !dep.delayed {
		t.Fatal("dep has no restart delay")
	}

	set.StopAllServices(ShutdownHalt)
	set.WithGraphLock(func() { dep.step() }) // the delay runs out
	wantState(t, mid, StateStarted)
	stoppedNow(set, other)
	set.WithGraphLock(func() { dep.step() }) // it is told to stop, and does
	for _, s := range []Service{soft, mid, last, other, dep} {
		if s.State() != StateStopped {
			t.Errorf("%s: %v after the shutdown", s.Name(), s.State())
		}
	}
	wantActive(t, set, 0)
}
