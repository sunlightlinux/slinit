package service

import (
	"os"
	"strconv"
	"strings"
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
	mustState(t, s, StateStopped, 3*time.Second)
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
	mustState(t, s, StateStarted, 3*time.Second)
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
	mustState(t, s, StateStopped, 3*time.Second)
	if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("not started again after its stop: %v", got)
	}
	if d := time.Since(stopped); d < 300*time.Millisecond {
		t.Errorf("started %v after the stop, want at least 300ms", d)
	}
}

// A scripted job stays STARTED once its command has finished, and every
// slinit timer base treats that as a systemd oneshot that went inactive
// (start-on-calendar and start-on-unit-active-sec run a STARTED job
// again; see TestCalendarStarterRerunsAScriptedJob and
// TestMonoUnitActiveSecRepeats). start-on-unit-inactive-sec is
// consistent with them: for a scripted job it counts from when the
// command last finished, and runs it again after each run, the gap
// measured from the end of the one before.
func TestMonoUnitInactiveRerunsAScriptedJob(t *testing.T) {
	set, logger := newTestSet()
	runs := t.TempDir() + "/runs"
	s := NewScriptedService(set, "inact-job")
	s.SetStartCommand([]string{"/bin/sh", "-c", "date +%s%N >> " + runs + "; sleep 0.3"})
	set.AddService(s)
	const gap = 700 * time.Millisecond
	s.Record().SetStartOnUnitInactiveSec(gap)
	m := NewMonoStarter(set, logger)
	defer m.Close()
	defer set.StopService(s)
	m.Add(s)
	set.StartService(s)
	var stamps []int64
	deadline := time.Now().Add(8 * time.Second)
	for len(stamps) < 3 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		b, _ := os.ReadFile(runs)
		stamps = stamps[:0]
		for _, l := range strings.Fields(string(b)) {
			n, _ := strconv.ParseInt(l, 10, 64)
			stamps = append(stamps, n)
		}
	}
	if len(stamps) < 3 {
		t.Fatalf("ran %d times, want three", len(stamps))
	}
	// A run starts at least the command's 0.3s plus the gap after the
	// one before began: the gap counts from its end.
	for i := 1; i < 3; i++ {
		if d := time.Duration(stamps[i] - stamps[i-1]); d < 300*time.Millisecond+gap-50*time.Millisecond {
			t.Errorf("run %d began %v after the one before, want at least 0.3s + %v", i+1, d, gap)
		}
	}
}

// A process service that is up has not gone inactive: nothing fires
// while it runs, however long, and the interval counts from its stop
// (TestMonoUnitInactiveAfterStop).
func TestMonoUnitInactiveNotWhileAProcessRuns(t *testing.T) {
	set, logger := newTestSet()
	s := sleeper(set, "inact-up")
	s.Record().SetStartOnUnitInactiveSec(200 * time.Millisecond)
	m := NewMonoStarter(set, logger)
	defer m.Close()
	defer set.StopService(s)
	m.Add(s)
	set.StartService(s)
	mustState(t, s, StateStarted, 3*time.Second)
	time.Sleep(900 * time.Millisecond)
	got := make(chan int)
	m.do(func() { got <- m.fires })
	if n := <-got; n != 0 {
		t.Errorf("%d elapses while the process ran", n)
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
	mustState(t, s, StateStopped, 3*time.Second)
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

// A start-on-boot-sec that has fired stays fired for the name, across an
// unload too: a service the operator stopped must not start because its
// name was loaded again. That is what `slinitctl unload` followed by
// `status` does, what a service file moved away and back under
// --watch-services-dir does, what loading another service that names it
// (waits-for) does, and mask/unmask: each ends in an unload and a later
// load, wired to the starter as cmd/slinit wires it. Forgetting the
// fire at the unload (to drop the one map entry a name leaves) started
// the stopped service at every such load.
func TestUnloadDoesNotRearmStartOnBootSec(t *testing.T) {
	set, logger := newTestSet()
	m := NewMonoStarter(set, logger)
	defer m.Close()
	set.OnServiceUnloaded = func(svc Service) { m.Remove(svc.Name()) }
	set.OnServiceRemoved = func(svc Service) { m.Forget(svc.Name()) }
	settle := func() {
		done := make(chan struct{})
		m.do(func() { close(done) })
		<-done
	}

	s, runs := monoJob(t, set, "late")
	s.Record().SetStartOnMonotonic(time.Millisecond, 0)
	m.Add(s)
	waitRuns(t, runs, 1, 3*time.Second)
	if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("state %v after the boot timer, want STARTED", got)
	}
	for round := 1; round <= 3; round++ {
		set.StopService(s)
		if got := waitState(t, s, StateStopped, 3*time.Second); got != StateStopped {
			t.Fatalf("round %d: state %v after the stop", round, got)
		}
		set.UnloadService(s)
		if set.FindService("late", false) != nil {
			t.Fatalf("round %d: still loaded after the unload", round)
		}
		settle()
		// The name is loaded again: a new record, as the loader makes.
		s, runs = monoJob(t, set, "late")
		s.Record().SetStartOnMonotonic(time.Millisecond, 0)
		m.Add(s)
		settle()
		time.Sleep(300 * time.Millisecond)
		if n, st := runs(), s.State(); n != 0 || st != StateStopped {
			t.Fatalf("round %d: the stopped service ran %d times and is %v after its name was loaded again", round, n, st)
		}
	}
}

// The starter notes on the record when the timer it armed elapses and
// what it last started, and show prints both, for slinitctl
// list-timers.
func TestMonoStarterShowsNextElapseAndLastTrigger(t *testing.T) {
	set, logger := newTestSet()
	s, runs := monoJob(t, set, "act-shown")
	s.Record().SetStartOnActiveSec(400 * time.Millisecond)
	m := NewMonoStarter(set, logger)
	defer m.Close()
	defer set.StopService(s)
	before := time.Now()
	m.Add(s)
	sync := make(chan struct{})
	m.do(func() { sync <- struct{}{} })
	<-sync
	set.queueMu.Lock()
	next, last := s.Record().monoNextElapse, s.Record().monoLastTrigger
	body := RenderShow(s)
	set.queueMu.Unlock()
	if d := next.Sub(before); d < 300*time.Millisecond || d > time.Second || !last.IsZero() {
		t.Fatalf("armed: next elapse in %v (want about 400ms), last trigger %v (want none)", d, last)
	}
	if !strings.Contains(body, "MonotonicNextElapseTimestamp=") || strings.Contains(body, "MonotonicLastTriggerTimestamp=") {
		t.Errorf("show of an armed timer:\n%s", body)
	}
	waitRuns(t, runs, 1, 3*time.Second)
	m.do(func() { sync <- struct{}{} })
	<-sync
	set.queueMu.Lock()
	next, last = s.Record().monoNextElapse, s.Record().monoLastTrigger
	body = RenderShow(s)
	set.queueMu.Unlock()
	if !next.IsZero() || last.Before(before) {
		t.Errorf("fired: next elapse %v (want none), last trigger %v", next, last)
	}
	if strings.Contains(body, "MonotonicNextElapseTimestamp=") || !strings.Contains(body, "MonotonicLastTriggerTimestamp=") {
		t.Errorf("show of a timer that fired:\n%s", body)
	}
}
