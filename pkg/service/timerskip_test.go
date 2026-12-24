package service

import (
	"testing"
	"time"
)

// A timer checks the conditions of a skipped service again, but not while
// a service that needs it is up: that one would be stopped, and not
// started again.
func TestTimerLeavesASkippedServiceSomethingNeeds(t *testing.T) {
	set, _ := newTestSet()
	s := sleeper(set, "gated")
	s.SetPredicates([]Predicate{{Kind: PredPathExists, Param: t.TempDir() + "/no"}})
	user := sleeper(set, "user")
	user.Record().AddDep(s, DepRegular)
	set.StartService(s)
	waitRun(t, s, 1)
	set.StartService(user)
	mustState(t, user, StateStarted, 10*time.Second)
	armed := func(*ServiceRecord) bool { return true }
	if set.timerFire(s, "a timer", armed) {
		t.Error("the timer restarted a service another one needs")
	}
	if st := user.State(); st != StateStarted {
		t.Errorf("the service that needs it is %v", st)
	}
	set.StopService(user)
	mustState(t, user, StateStopped, 10*time.Second)
	if !set.timerFire(s, "a timer", armed) {
		t.Error("with that one stopped the conditions are not checked again")
	}
	waitRun(t, s, 2)
	set.StopService(s)
}
