package service

import (
	"slices"
	"strings"
	"testing"
)

// loopBreaker is a logger that ends an endless drain: left to a timeout, it
// went on with the memory of the machine.
type loopBreaker struct {
	testLogger
	lines int
}

// Info has a line for each stop for a conflict.
func (l *loopBreaker) Info(string, ...interface{}) {
	if l.lines++; l.lines > 5000 {
		panic(l)
	}
}

// ends runs f, and reports whether it came to an end by itself.
func (l *loopBreaker) ends(f func()) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			if r != any(l) {
				panic(r)
			}
			ok = false
		}
	}()
	f()
	return true
}

// Services without a process that start and stop each other: nothing in the
// loop takes time, and it went round in one drain of the queues, with
// queueMu held, so that slinit answered nothing any more.
func TestStartLoopEndsFailed(t *testing.T) {
	type env struct {
		set        *ServiceSet
		app, other Service
	}
	for _, tc := range []struct {
		name  string
		setUp func(e env)
	}{
		{"chain to a dependent that conflicts", func(e env) {
			e.app.Record().AddDep(e.other, DepRegular)
			e.app.Record().SetConflicts([]string{"other"})
		}},
		{"chain to a dependent it conflicts with", func(e env) {
			e.app.Record().AddDep(e.other, DepMilestone)
			e.other.Record().SetConflicts([]string{"app"})
		}},
		{"chain to one that waits for it", func(e env) {
			e.app.Record().AddDep(e.other, DepWaitsFor)
			e.app.Record().SetConflicts([]string{"other"})
		}},
	} {
		for _, kind := range []string{"internal", "scripted", "triggered"} {
			t.Run(tc.name+", "+kind, func(t *testing.T) {
				logger := &loopBreaker{}
				set := NewServiceSet(logger)
				mk := func(name string) Service {
					switch kind {
					case "scripted":
						return NewScriptedService(set, name)
					case "triggered":
						s := NewTriggeredService(set, name)
						s.SetTrigger(true)
						return s
					}
					return NewInternalService(set, name)
				}
				e := env{set, mk("app"), mk("other")}
				bystander := NewInternalService(set, "bystander")
				for _, s := range []Service{e.app, e.other, bystander} {
					set.AddService(s)
				}
				e.other.Record().SetChainTo("app")
				e.other.Record().Flags.AlwaysChain = true
				tc.setUp(e)

				if !logger.ends(func() {
					set.StartService(e.app)
					set.StartService(bystander)
				}) {
					t.Fatal("the start does not return: the queues are drained without end")
				}
				set.queueMu.Lock()
				defer set.queueMu.Unlock()
				if bystander.State() != StateStarted {
					t.Errorf("the bystander is %v, want STARTED", bystander.State())
				}
				// Whichever comes to the limit first fails for itself.
				if !slices.ContainsFunc([]Service{e.app, e.other}, func(s Service) bool {
					return s.State() == StateStopped && s.Record().DidStartFail() && s.Record().stopReason == ReasonFailed
				}) {
					t.Errorf("app is %v (%v), other %v (%v); want one STOPPED and failed",
						e.app.State(), e.app.Record().stopReason, e.other.State(), e.other.Record().stopReason)
				}
				if !slices.ContainsFunc(logger.errors, func(m string) bool {
					return strings.Contains(m, "round in a loop")
				}) {
					t.Errorf("the loop is not logged: %q", logger.errors)
				}
			})
		}
	}
}

// The count is for one drain: a service started often, each time by a
// request of its own, is not held to it.
func TestStartsInSeparateDrainsAreNotALoop(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "svc")
	set.AddService(svc)
	for i := range 3 * maxStartsInDrain {
		set.StartService(svc)
		if svc.State() != StateStarted {
			t.Fatalf("start %d: %v, want STARTED", i+1, svc.State())
		}
		set.StopService(svc)
		if svc.State() != StateStopped {
			t.Fatalf("stop %d: %v, want STOPPED", i+1, svc.State())
		}
	}
}

// A restart refused as part of a loop is over: the next start, asked for
// later, does not restart what is part of the service.
func TestStartAfterLoopLeavesMembersAlone(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "x", "m")
	x, m := svcs[0], svcs[1]
	x.SetAutoRestart(RestartAlways)
	m.Record().SetPartOf([]string{"x"})
	set.StartService(x)
	set.StartService(m)
	// Its restart is one too many in this drain.
	set.WithGraphLock(func() { x.drainOfStarts, x.startsInDrain = set.drain, maxStartsInDrain })
	x.endProcess(ExitStatus{})
	wantState(t, x, StateStopped)
	if !x.DidStartFail() {
		t.Fatal("the restart was not refused")
	}
	set.StartService(x)
	wantState(t, x, StateStarted)
	wantCounts(t, m, 1, 0)
}
