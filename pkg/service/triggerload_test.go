package service

import (
	"testing"
	"time"
)

// scriptLoader has one service, late, whose load runs scripts that take
// until run is closed.
type scriptLoader struct {
	suffixLoader
	set       *ServiceSet
	begun     chan struct{}
	run       chan struct{}
	missing   bool
	underLock bool // it was loaded before the scripts had been run
}

func (l *scriptLoader) LoadRunsScripts(name string) bool { return name == "late" }
func (l *scriptLoader) PrepareLoad(string, bool)         { l.begun <- struct{}{}; <-l.run }
func (l *scriptLoader) LoadService(name string) (Service, error) {
	select {
	case <-l.run:
	default:
		l.underLock = true
	}
	if name != "late" || l.missing {
		return nil, &ServiceNotFound{Name: name}
	}
	s := NewInternalService(l.set, name)
	l.set.AddService(s)
	return s, nil
}

// trigger is a set in which origin has just started late in the way how, and
// late's scripts run.
func trigger(t *testing.T, how string) (*scriptLoader, *recordingLogger, *ProcessService) {
	t.Helper()
	log := &recordingLogger{}
	set := NewServiceSet(log)
	l := &scriptLoader{set: set, begun: make(chan struct{}, 8), run: make(chan struct{})}
	set.SetLoader(l)
	origin := NewProcessService(set, "origin")
	origin.SetCommand([]string{"/bin/true"})
	switch how {
	case "on-failure":
		origin.SetCommand([]string{"/bin/false"})
		origin.Record().SetOnFailure([]string{"late"})
	case "on-success":
		origin.Record().SetOnSuccess([]string{"late"})
	case "chain-to":
		origin.Record().SetChainTo("late")
	}
	set.AddService(origin)
	set.StartService(origin)
	select {
	case <-l.begun:
	case <-time.After(20 * time.Second):
		t.Fatal("the scripts are not run")
	}
	return l, log, origin
}

func lateState(set *ServiceSet) ServiceState {
	if s := set.FindService("late", false); s != nil {
		return s.State()
	}
	return StateStopped
}

// While the scripts run the lock is free, and slinit does not take the lack
// of an active service for the end.
func TestTriggerLoadsOffTheLock(t *testing.T) {
	for _, how := range []string{"on-failure", "on-success", "chain-to"} {
		t.Run(how, func(t *testing.T) {
			l, _, origin := trigger(t, how)
			other := NewInternalService(l.set, "other")
			l.set.AddService(other)
			l.set.StartService(other)
			if other.State() != StateStarted {
				t.Errorf("another service is %v meanwhile", other.State())
			}
			l.set.StopService(other)
			waitUntil(t, "only the load to be left", func() bool {
				return origin.State() == StateStopped && l.set.CountActiveServices() == 1
			})
			close(l.run)
			waitUntil(t, "late to start", func() bool { return lateState(l.set) == StateStarted })
			waitUntil(t, "late alone to count", func() bool { return l.set.CountActiveServices() == 1 })
			l.set.WithGraphLock(func() {
				if l.underLock {
					t.Error("loaded before its scripts had been run")
				}
			})
		})
	}
}

// A load that fails is said, and the event loop looks again.
func TestTriggerLoadFails(t *testing.T) {
	for how, text := range map[string]string{
		"on-failure": "on-failure: cannot load 'late'", "chain-to": "Couldn't chain to service late"} {
		l, log, origin := trigger(t, how)
		waitUntil(t, "origin to stop", func() bool { return origin.State() == StateStopped })
		l.missing = true
		for len(l.set.InactiveCh()) > 0 {
			<-l.set.InactiveCh()
		}
		close(l.run)
		select {
		case <-l.set.InactiveCh():
		case <-time.After(20 * time.Second):
			t.Fatal("the event loop is not told")
		}
		if n := l.set.CountActiveServices(); n != 0 || log.count(text) != 1 {
			t.Errorf("%s: %d active, logged %d times", how, n, log.count(text))
		}
	}
}

// A shutdown does not wait for the scripts, and nothing starts after it.
func TestTriggerLoadShutdown(t *testing.T) {
	l, _, origin := trigger(t, "on-failure")
	waitUntil(t, "origin to stop", func() bool { return origin.State() == StateStopped })
	l.set.StopAllServices(ShutdownSoftReboot)
	if n := l.set.CountActiveServices(); n != 0 {
		t.Errorf("%d active", n)
	}
	close(l.run)
	time.Sleep(50 * time.Millisecond)
	if l.set.FindService("late", false) != nil {
		t.Error("loaded in the shutdown")
	}
}

// Loaded by a client meanwhile, the service starts all the same; a stop or a
// release asked for then holds, as it comes after the trigger.
func TestTriggerLoadedMeanwhile(t *testing.T) {
	for _, then := range []string{"", "stop", "release"} {
		l, _, _ := trigger(t, "on-failure")
		late := NewInternalService(l.set, "late")
		l.set.AddService(late)
		switch then {
		case "stop":
			l.set.StopService(late)
		case "release":
			l.set.ReleaseService(late)
		}
		close(l.run)
		waitUntil(t, "the load to end", func() bool {
			n := -1
			l.set.WithGraphLock(func() { n = len(l.set.triggerLoads) })
			return n == 0
		})
		if started := late.State() == StateStarted; started != (then == "") {
			t.Errorf("then %q: %v", then, late.State())
		}
	}
}

// The scripts are run once for all who name the service, and each start
// counts for the limit.
func TestTriggerLoadTwice(t *testing.T) {
	l, _, origin := trigger(t, "on-failure")
	waitUntil(t, "origin to stop", func() bool { return origin.State() == StateStopped })
	l.set.StartService(origin)
	waitUntil(t, "the second trigger", func() bool {
		n := 0
		l.set.WithGraphLock(func() { n = len(l.set.triggerLoads["late"].starts) })
		return n == 2
	})
	close(l.run)
	waitUntil(t, "late to start", func() bool { return lateState(l.set) == StateStarted })
	l.set.WithGraphLock(func() {
		if n := len(l.set.FindService("late", false).Record().onFailureStarts); n != 2 || len(l.begun) != 0 {
			t.Errorf("%d starts, %d more reads", n, len(l.begun))
		}
	})
}
