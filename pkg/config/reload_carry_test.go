package config

import (
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// checkHolds compares each service's required-by count with the edges
// that hold it, plus one for an explicit activation.
func checkHolds(t *testing.T, ss *service.ServiceSet) {
	t.Helper()
	ss.WithGraphLock(func() {
		for _, s := range ss.ListServices() {
			r := s.Record()
			n := 0
			if r.IsMarkedActive() {
				n++
			}
			for _, d := range r.Dependents() {
				if d.To != s {
					t.Errorf("%s: a dependent's edge points at another record", s.Name())
				}
				if ss.FindService(d.From.Name(), true) != d.From {
					t.Errorf("%s: dependent %s is not in the set", s.Name(), d.From.Name())
				}
				if d.HoldingAcq {
					n++
				}
			}
			for _, d := range r.Dependencies() {
				if ss.FindService(d.To.Name(), true) != d.To {
					t.Errorf("%s: dependency %s is not in the set", s.Name(), d.To.Name())
				}
			}
			if r.RequiredBy() != n {
				t.Errorf("%s: required-by %d, its holders make %d", s.Name(), r.RequiredBy(), n)
			}
		}
	})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); !cond(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// A reload that changes the type keeps what is not the description's: the
// holds of dependents, pins, the down marker, setenv, the last run.
func TestTypeChangeKeepsState(t *testing.T) {
	dir, ss := newLoaderSet(t)
	writeServiceFile(t, dir, "d", "type = internal\n")
	writeServiceFile(t, dir, "m", "type = internal\nmanual = yes\ndepends-on: d\n")
	writeServiceFile(t, dir, "h", "type = internal\nwaits-for: m\n")
	h := loadLocked(t, ss, "h")
	m, d := ss.FindService("m", false), ss.FindService("d", false)
	ss.StartService(m)
	ss.StopService(m)
	ss.StartService(h) // holds m, which manual = yes keeps stopped
	if m.State() != service.StateStopped || m.Record().RequiredBy() != 1 {
		t.Fatalf("m %v, required by %d; want STOPPED, 1", m.State(), m.Record().RequiredBy())
	}
	ss.PinStopService(m)
	ss.PinStartService(m)
	m.Record().SetMarkedDown(true)
	m.Record().SetEnvVar("OPER", "1")
	stopped := m.Record().StoppedTime()

	writeServiceFile(t, dir, "e", "type = internal\n")
	writeServiceFile(t, dir, "m", "type = scripted\ncommand = /bin/true\nmanual = yes\ndepends-on: d\ndepends-on: e\n")
	m2, err := reloadLocked(ss, m)
	if err != nil || m2 == m {
		t.Fatalf("reload: %v, replaced %v", err, m2 != m)
	}
	r := m2.Record()
	if !r.IsStopPinned() || !r.IsExplicitlyStartPinned() || !r.IsMarkedDown() {
		t.Errorf("stop-pinned %v, start-pinned %v, marked down %v; want all kept",
			r.IsStopPinned(), r.IsExplicitlyStartPinned(), r.IsMarkedDown())
	}
	if !d.Record().IsStartPinned() || !ss.FindService("e", false).Record().IsStartPinned() {
		t.Error("the pin does not reach d and the new dependency e")
	}
	if r.GetAllEnv()["OPER"] != "1" {
		t.Error("the variable set with setenv is gone")
	}
	if !r.StoppedTime().Equal(stopped) || stopped.IsZero() {
		t.Errorf("stopped time %v, was %v", r.StoppedTime(), stopped)
	}
	checkHolds(t, ss)
	ss.UnpinService(m2)
	ss.StopService(h)
	checkHolds(t, ss)
	if n := ss.CountActiveServices(); n != 0 || r.RequiredBy() != 0 || d.Record().IsStartPinned() {
		t.Errorf("after the stop: %d active, m required by %d, d pinned %v", n, r.RequiredBy(), d.Record().IsStartPinned())
	}
}

// A service waiting out its restart-delay is in its run: its type cannot
// change, and the rest of a reload leaves the restart in place.
func TestReloadDuringRestartDelay(t *testing.T) {
	dir, ss := newLoaderSet(t)
	const base = "type = process\nrestart = yes\nrestart-delay = 1\n"
	writeServiceFile(t, dir, "r", base+"command = /bin/true\n")
	writeServiceFile(t, dir, "dep", "type = internal\n")
	r := loadLocked(t, ss, "r")
	ss.StartService(r)
	waitFor(t, "the restart-delay", func() bool { return ss.RestartPending(r) })

	writeServiceFile(t, dir, "r", "type = internal\n")
	if n, err := reloadLocked(ss, r); err == nil {
		t.Errorf("type changed during the restart-delay, replaced %v", n != r)
	}
	if ss.FindService("r", false) != r {
		t.Fatal("the record was replaced")
	}
	waitFor(t, "the restart-delay", func() bool { return ss.RestartPending(r) })
	writeServiceFile(t, dir, "r", base+"command = /bin/sleep 1000\ndepends-on: dep\n")
	if _, err := reloadLocked(ss, r); err != nil {
		t.Fatal(err)
	}
	checkHolds(t, ss)
	waitFor(t, "the restart", func() bool { return r.State() == service.StateStarted })
	checkHolds(t, ss)
	ss.StopService(r)
	waitFor(t, "the stop", func() bool { return ss.CountActiveServices() == 0 })
	checkHolds(t, ss)
}
