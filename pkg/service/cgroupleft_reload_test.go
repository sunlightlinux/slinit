package service

import (
	"slices"
	"syscall"
	"testing"
)

// The cgroup a stop has to leave is removed by the next start, not the one a
// reload has set since, in which the service never ran; nor when the old one
// has become another service's.
func TestStartRemovesTheCgroupTheRunLeft(t *testing.T) {
	old := removeCgroupTreeFunc
	defer func() { removeCgroupTreeFunc = old }()
	for _, taken := range []bool{false, true} {
		set, _ := newTestSet()
		left, leftPopulated := fakeCgroup(t)
		next, nextPopulated := fakeCgroup(t)
		leftPopulated(true)
		nextPopulated(false)
		s := NewScriptedService(set, "s")
		s.SetStartCommand([]string{"/bin/true"})
		rec := s.Record()
		set.AddService(s)
		set.StartService(s)
		mustReachState(t, s, StateStarted)
		// As if it ran in left: a stop on this line goes by the cgroup
		// that is set.
		set.queueMu.Lock()
		removeCgroupTreeFunc = func(string) error { return syscall.EBUSY }
		rec.SetDelegate(true, nil)
		rec.SetCgroupPath(left)
		set.queueMu.Unlock()
		set.StopService(s)
		mustReachState(t, s, StateStopped)

		// A reload of the stopped service sets another cgroup.
		set.queueMu.Lock()
		rec.SetCgroupPath(next)
		set.queueMu.Unlock()
		leftPopulated(false)
		want := []string{left}
		if taken {
			other := NewProcessService(set, "other")
			other.Record().SetCgroupPath(left)
			set.AddService(other)
			want = nil
		}
		set.queueMu.Lock()
		var removed []string
		removeCgroupTreeFunc = func(p string) error { removed = append(removed, p); return nil }
		rec.state.Store(StateStarting)
		rec.removeDeadCgroup()
		rec.removeDeadCgroup() // done with
		rec.state.Store(StateStopped)
		set.queueMu.Unlock()
		if !slices.Equal(removed, want) {
			t.Errorf("another service's now %v: the start removed %v, want %v (the new one is %s)", taken, removed, want, next)
		}
	}
}

// A run in another cgroup that goes away as it should does not forget the
// one left before.
func TestCgroupLeftIsKeptOverARunElsewhere(t *testing.T) {
	set, _ := newTestSet()
	rec := NewInternalService(set, "s").Record()
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	rec.noteCgroupRemoval("/a", syscall.EBUSY)
	rec.noteCgroupRemoval("/b", nil)
	if rec.cgroupLeft != "/a" {
		t.Errorf("cgroupLeft = %q, want /a", rec.cgroupLeft)
	}
	rec.noteCgroupRemoval("/a", nil)
	if rec.cgroupLeft != "" {
		t.Errorf("cgroupLeft = %q once removed", rec.cgroupLeft)
	}
}
