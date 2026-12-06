package service

import (
	"testing"
	"time"
)

// Several start-on-calendar expressions: the earliest next time any of
// them names, as a timer with several OnCalendar= lines elapses.
func TestParseCalendarsEarliest(t *testing.T) {
	spec, err := ParseCalendars("*-*-* 03:00:00 UTC", "*-*-* 15:00:00 UTC", "Sat *-*-* 09:00:00 UTC")
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC) // a Monday
	for _, tc := range []struct{ from, want time.Time }{
		{day.Add(4 * time.Hour), day.Add(15 * time.Hour)},
		{day.Add(16 * time.Hour), day.Add(27 * time.Hour)},
		{day, day.Add(3 * time.Hour)},
		// Saturday 2026-12-12: 09:00 is the earliest of the three.
		{day.AddDate(0, 0, 5).Add(4 * time.Hour), day.AddDate(0, 0, 5).Add(9 * time.Hour)},
	} {
		if got := spec.NextAfter(tc.from); !got.Equal(tc.want) {
			t.Errorf("after %v: %v, want %v", tc.from, got, tc.want)
		}
	}
	if _, err := ParseCalendars("daily", "no such time"); err == nil {
		t.Error("a malformed second expression was accepted")
	}
	one, err := ParseCalendars("*-*-* 03:00:00 UTC")
	if err != nil || one.NextAfter(day).IsZero() {
		t.Errorf("a single expression: %v", err)
	}
}

// The record keeps every expression; the first stays what
// StartOnCalendarExpr reports.
func TestSetStartOnCalendarSeveral(t *testing.T) {
	set, _ := newTestSet()
	s := sleeper(set, "multi-cal")
	r := s.Record()
	if err := r.SetStartOnCalendar("*-*-* 03:00:00", "hourly"); err != nil {
		t.Fatal(err)
	}
	if got := r.StartOnCalendarExprs(); len(got) != 2 || got[0] != "*-*-* 03:00:00" || got[1] != "hourly" {
		t.Errorf("exprs %q", got)
	}
	if r.StartOnCalendarExpr() != "*-*-* 03:00:00" {
		t.Errorf("first %q", r.StartOnCalendarExpr())
	}
	if err := r.SetStartOnCalendar("daily", "bogus"); err == nil {
		t.Error("a malformed one was accepted")
	}
	if err := r.SetStartOnCalendar(""); err != nil || r.StartOnCalendar() != nil || len(r.StartOnCalendarExprs()) != 0 {
		t.Errorf("cleared: %v %v %q", err, r.StartOnCalendar(), r.StartOnCalendarExprs())
	}
}

// The calendar fires for the second expression when the first is hours
// away.
func TestCalendarStarterSecondExpression(t *testing.T) {
	set, logger := newTestSet()
	s := sleeper(set, "c2")
	if err := s.Record().SetStartOnCalendar("*-*-* 03:00:00 UTC", "*-*-* *:*:*"); err != nil {
		t.Fatal(err)
	}
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	defer set.StopService(s)
	cs.Add(s)
	if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("%v, want started by the second expression", got)
	}
}

// start-on-active-sec: once, that long after the timer was armed (the
// service loaded), nothing before, and not again on a reload.
func TestMonoActiveSecOnceFromLoad(t *testing.T) {
	set, logger := newTestSet()
	s, runs := monoJob(t, set, "act")
	s.Record().SetStartOnActiveSec(time.Second)
	m := NewMonoStarter(set, logger)
	defer m.Close()
	defer set.StopService(s)
	m.Add(s)
	time.Sleep(500 * time.Millisecond)
	if runs() != 0 {
		t.Fatal("ran before its time")
	}
	waitRuns(t, runs, 1, 2*time.Second)
	set.StopService(s)
	waitState(t, s, StateStopped, 3*time.Second)
	m.Remove("act")
	m.Add(s)
	time.Sleep(1500 * time.Millisecond)
	if n := runs(); n != 1 {
		t.Errorf("ran %d times across a reload, want once", n)
	}
}

// start-on-unit-inactive-sec: counts from when the service last
// stopped; a process service that runs is not fired at, and its stop
// makes it due. With no stop yet, nothing.
func TestMonoUnitInactiveAfterStop(t *testing.T) {
	set, logger := newTestSet()
	s := sleeper(set, "inact")
	s.Record().SetStartOnUnitInactiveSec(300 * time.Millisecond)
	m := NewMonoStarter(set, logger)
	defer m.Close()
	defer set.StopService(s)
	m.Add(s)
	time.Sleep(600 * time.Millisecond)
	if st := s.State(); st != StateStopped {
		t.Fatalf("started with no stop to count from: %v", st)
	}
	set.StartService(s) // the operator's start
	waitState(t, s, StateStarted, 3*time.Second)
	time.Sleep(900 * time.Millisecond)
	fires := func() int {
		got := make(chan int)
		m.do(func() { got <- m.fires })
		return <-got
	}
	if n := fires(); n != 0 {
		t.Fatalf("%d elapses while the service ran", n)
	}
	stopped := time.Now()
	set.StopService(s)
	waitState(t, s, StateStopped, 3*time.Second)
	if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("not started again after its stop: %v", got)
	}
	if d := time.Since(stopped); d < 300*time.Millisecond {
		t.Errorf("started %v after the stop, want at least 300ms", d)
	}
}

// A scripted job stays STARTED once its command has run, which is a
// service that is active (systemd's RemainAfterExit=yes): it is not
// inactive, so start-on-unit-inactive-sec does not run it again while it
// stays up, however long. Once it is stopped the interval counts from
// that stop, as systemd's timer counts from inactive_enter.
func TestMonoUnitInactiveWaitsForAScriptedJobToStop(t *testing.T) {
	set, logger := newTestSet()
	s, runs := monoJob(t, set, "inact-job")
	s.Record().SetStartOnUnitInactiveSec(300 * time.Millisecond)
	m := NewMonoStarter(set, logger)
	defer m.Close()
	defer set.StopService(s)
	m.Add(s)
	set.StartService(s)
	waitRuns(t, runs, 1, 3*time.Second)
	waitState(t, s, StateStarted, 3*time.Second)
	time.Sleep(1200 * time.Millisecond)
	if n := runs(); n != 1 {
		t.Fatalf("ran %d times while the service stayed started, want once", n)
	}
	stopped := time.Now()
	set.StopService(s)
	waitState(t, s, StateStopped, 3*time.Second)
	waitRuns(t, runs, 2, 3*time.Second)
	if d := time.Since(stopped); d < 300*time.Millisecond {
		t.Errorf("run again %v after the stop, want at least 300ms", d)
	}
}

// start-on-active-sec fires once per load of a name: it outlives a
// reload (Remove and Add), but not an unload (Forget, which the set's
// OnServiceRemoved calls), so the same name loaded again counts again.
func TestMonoActiveSecCountsAgainAfterAnUnload(t *testing.T) {
	set, logger := newTestSet()
	s, runs := monoJob(t, set, "act-unload")
	s.Record().SetStartOnActiveSec(300 * time.Millisecond)
	m := NewMonoStarter(set, logger)
	defer m.Close()
	defer set.StopService(s)
	m.Add(s)
	waitRuns(t, runs, 1, 3*time.Second)
	set.StopService(s)
	waitState(t, s, StateStopped, 3*time.Second)
	m.Remove("act-unload") // a reload
	m.Add(s)
	time.Sleep(700 * time.Millisecond)
	if n := runs(); n != 1 {
		t.Fatalf("ran %d times across a reload, want once", n)
	}
	m.Remove("act-unload") // an unload ...
	m.Forget("act-unload")
	m.Add(s) // ... and a later load of the name
	waitRuns(t, runs, 2, 3*time.Second)
}

// The hook the starter is wired to fires from UnloadService only, not
// from a reload.
func TestOnServiceRemovedFiresOnUnload(t *testing.T) {
	set, _ := newTestSet()
	s := sleeper(set, "gone")
	var got []string
	set.OnServiceRemoved = func(svc Service) { got = append(got, svc.Name()) }
	set.UnloadService(s)
	if len(got) != 1 || got[0] != "gone" {
		t.Errorf("OnServiceRemoved called for %q", got)
	}
}
