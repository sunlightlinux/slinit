package service

import (
	"os"
	"strings"
	"testing"
	"time"
)

// start-on-calendar-randomized-offset: the next time is reckoned from
// before the offset, and the offset added after, as systemd's
// timer_enter_waiting does; so a time fired late (a catch-up, a delay)
// does not skip the next one.
func TestCalendarNextAfterOffset(t *testing.T) {
	spec, err := ParseCalendar("*-*-* *:00:00") // hourly
	if err != nil {
		t.Fatal(err)
	}
	at := func(h, m int) time.Time { return time.Date(2026, 12, 2, h, m, 0, 0, time.UTC) }
	off := 30 * time.Minute
	for _, c := range []struct {
		from, want time.Time
	}{
		{at(10, 5), at(10, 30)},
		{at(10, 29), at(10, 30)},
		{at(10, 30), at(11, 30)}, // the time just fired is not named again
		// Fired at 10:30 and running 20 minutes late: the next is
		// 11:30, not 12:30 (reckoning from 10:50 + 30min would skip it).
		{at(10, 50), at(11, 30)},
	} {
		if got := calendarNextAfter(spec, c.from, off); !got.Equal(c.want) {
			t.Errorf("from %v: %v, want %v", c.from.Format("15:04"), got.Format("15:04"), c.want.Format("15:04"))
		}
	}
	if got := calendarNextAfter(spec, at(10, 5), 0); !got.Equal(at(11, 0)) {
		t.Errorf("no offset: %v", got)
	}
}

// The starter arms each time moved by the service's stable offset, and
// the next after it.
func TestCalendarStarterArmsWithTheOffset(t *testing.T) {
	withTimerHashInputs(t, []byte("0123456789abcdef0123456789abcdef\n"), 0, false)
	set, logger := newTestSet()
	s := sleeper(set, "c")
	if err := s.Record().SetStartOnCalendar("*-*-* 03:00:00"); err != nil {
		t.Fatal(err)
	}
	s.Record().SetStartOnCalendarRandomizedOffset(6 * time.Hour)
	off := TimerOffset("c", 6*time.Hour)
	if off == 0 {
		t.Fatal("the test needs an offset")
	}
	clk := &fakeClock{t: time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)}
	cs := NewCalendarStarter(set, logger)
	cs.now = clk.now
	defer cs.Close()
	cs.Add(s)
	cs.mu.Lock()
	next := cs.nominal["c"]
	cs.mu.Unlock()
	if want := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC).Add(off); !next.Equal(want) {
		t.Errorf("armed for %v, want %v (03:00 + %v)", next, want, off)
	}
	// Past today's moved time: tomorrow's. (A new starter: a re-arm of
	// the same one past the time would take it for a missed run.)
	clk.set(time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC).Add(off + time.Second))
	cs.Close()
	cs = NewCalendarStarter(set, logger)
	cs.now = clk.now
	defer cs.Close()
	cs.Add(s)
	cs.mu.Lock()
	next = cs.nominal["c"]
	cs.mu.Unlock()
	if want := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC).Add(off); !next.Equal(want) {
		t.Errorf("after the moved time armed for %v, want %v", next, want)
	}
}

// start-on-clock-change starts the service on a step and not on a zone
// change; start-on-timezone-change the other way round; neither needs a
// calendar; a removed service is not started.
func TestCalendarStarterClockEventStarts(t *testing.T) {
	set, logger := newTestSet()
	onStep, onZone := sleeper(set, "on-step"), sleeper(set, "on-zone")
	onStep.Record().SetStartOnClockChange(true, false)
	onZone.Record().SetStartOnClockChange(false, true)
	gone := sleeper(set, "gone")
	gone.Record().SetStartOnClockChange(true, true)
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	defer set.StopService(onStep)
	defer set.StopService(onZone)
	cs.Add(onStep)
	cs.Add(onZone)
	cs.Add(gone)
	cs.Remove("gone")

	cs.ClockEvent(time.UTC, ClockZoneChanged)
	if got := waitState(t, onZone, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("start-on-timezone-change: %v after a zone change", got)
	}
	time.Sleep(50 * time.Millisecond)
	if st := onStep.State(); st != StateStopped {
		t.Errorf("start-on-clock-change: %v after a zone change", st)
	}
	cs.ClockEvent(time.UTC, ClockStepped)
	if got := waitState(t, onStep, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("start-on-clock-change: %v after a step", got)
	}
	if st := gone.State(); st != StateStopped {
		t.Errorf("a removed service was started: %v", st)
	}
	// A reload that clears it (Add again without it): not started.
	set.StopService(onStep)
	waitState(t, onStep, StateStopped, 3*time.Second)
	onStep.Record().SetStartOnClockChange(false, false)
	cs.Add(onStep)
	cs.ClockEvent(time.UTC, ClockStepped)
	time.Sleep(100 * time.Millisecond)
	if st := onStep.State(); st != StateStopped {
		t.Errorf("cleared start-on-clock-change still started it: %v", st)
	}
}

// With a calendar too, a step forward over a time it names runs the job
// once: the change starts it, and the calendar is reckoned from then,
// as systemd reckons from that trigger, not from before the step.
func TestCalendarStarterClockEventRunsTheJobOnce(t *testing.T) {
	set, logger := newTestSet()
	runs := t.TempDir() + "/runs"
	s := NewScriptedService(set, "job")
	s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + runs})
	set.AddService(s)
	if err := s.Record().SetStartOnCalendar("*-*-* 03:00:00"); err != nil {
		t.Fatal(err)
	}
	s.Record().SetStartOnClockChange(true, false)
	clk := &fakeClock{t: time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)}
	cs := NewCalendarStarter(set, logger)
	cs.now = clk.now
	defer cs.Close()
	defer set.StopService(s)
	cs.Add(s)
	clk.set(time.Date(2026, 12, 2, 3, 0, 5, 0, time.UTC))
	cs.ClockEvent(time.UTC, ClockStepped)
	waitState(t, s, StateStarted, 3*time.Second)
	time.Sleep(300 * time.Millisecond)
	b, _ := os.ReadFile(runs)
	if n := strings.Count(string(b), "\n"); n != 1 {
		t.Errorf("the job ran %d times after a step over its time, want once", n)
	}
	cs.mu.Lock()
	next := cs.nominal["job"]
	cs.mu.Unlock()
	if want := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC); !next.Equal(want) {
		t.Errorf("next %v, want %v", next, want)
	}
}

// The re-arm of a timer whose service a clock change starts reckons
// from now; the others from where they were. Checked under the
// starter's lock, before any timer can fire and re-arm.
func TestCalendarRearmFromTheChange(t *testing.T) {
	set, logger := newTestSet()
	a, b := sleeper(set, "a"), sleeper(set, "b")
	for _, s := range []*ProcessService{a, b} {
		if err := s.Record().SetStartOnCalendar("*-*-* 03:00:00"); err != nil {
			t.Fatal(err)
		}
		s.Record().markedDown = true // nothing is started here
	}
	clk := &fakeClock{t: time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)}
	cs := NewCalendarStarter(set, logger)
	cs.now = clk.now
	defer cs.Close()
	cs.Add(a)
	cs.Add(b)
	clk.set(time.Date(2026, 12, 2, 3, 0, 5, 0, time.UTC))
	cs.mu.Lock()
	cs.rearmLocked(map[string]bool{"a": true})
	na, nb := cs.nominal["a"], cs.nominal["b"]
	cs.mu.Unlock()
	if want := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC); !na.Equal(want) {
		t.Errorf("started by the change: next %v, want %v", na, want)
	}
	if want := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC); !nb.Equal(want) {
		t.Errorf("not started by it: next %v, want the time the step passed, %v", nb, want)
	}
}

// show carries what list-timers reckons with: the stable offset and
// delay as slinit computes them (the hash is the daemon's: its uid and
// kind), and the clock and zone triggers.
func TestShowTimerFields(t *testing.T) {
	withTimerHashInputs(t, []byte("0123456789abcdef0123456789abcdef\n"), 0, false)
	set, _ := newTestSet()
	s := sleeper(set, "backup")
	r := s.Record()
	if err := r.SetStartOnCalendar("daily"); err != nil {
		t.Fatal(err)
	}
	r.SetStartOnCalendarRandomizedDelay(time.Hour)
	r.SetStartOnCalendarFixedRandomDelay(true)
	r.SetStartOnCalendarRandomizedOffset(6 * time.Hour)
	r.SetStartOnClockChange(true, true)
	body := RenderShow(s)
	for _, want := range []string{
		"OnCalendarFixedRandomDelay=yes\n",
		"OnCalendarFixedDelay=" + TimerFixedDelay("backup", time.Hour).String() + "\n",
		"OnCalendarRandomizedOffset=6h0m0s\n",
		"OnCalendarOffset=" + TimerOffset("backup", 6*time.Hour).String() + "\n",
		"OnClockChange=yes\n", "OnTimezoneChange=yes\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("show lacks %q", want)
		}
	}
}
