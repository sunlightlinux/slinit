package service

import (
	"errors"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The alarm follows the first time of the services with
// start-on-calendar-wake, and there is none without them.
func TestCalendarWakeAlarm(t *testing.T) {
	old := setWakeAlarm
	defer func() { setWakeAlarm = old }()
	var set []time.Time
	setWakeAlarm = func(fd int, at time.Time) (int, error) {
		set = append(set, at)
		if fd < 0 {
			return unix.Open("/dev/null", unix.O_RDONLY|unix.O_CLOEXEC, 0)
		}
		return fd, nil
	}
	last := func() time.Time {
		t.Helper()
		if len(set) == 0 {
			t.Fatal("no alarm was set")
		}
		return set[len(set)-1]
	}
	ss, logger := newTestSet()
	cs := NewCalendarStarter(ss, logger)
	now := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	cs.now = func() time.Time { return now }
	add := func(name, cal string, wake bool) {
		s := sleeper(ss, name)
		if err := s.Record().SetStartOnCalendar(cal); err != nil {
			t.Fatal(err)
		}
		s.Record().SetStartOnCalendarWake(wake)
		cs.Add(s)
	}
	add("plain", "13:00", false)
	if len(set) != 0 {
		t.Fatalf("an alarm for a service that asks for none: %v", set)
	}
	add("late", "20:00", true)
	if want := now.Add(8 * time.Hour); !last().Equal(want) {
		t.Errorf("alarm at %v, want %v", last(), want)
	}
	add("early", "18:30", true)
	if want := now.Add(6*time.Hour + 30*time.Minute); !last().Equal(want) {
		t.Errorf("alarm at %v, want %v", last(), want)
	}
	n := len(set)
	add("later", "23:00", true)
	if len(set) != n {
		t.Errorf("a later service moved the alarm to %v", last())
	}
	cs.Remove("early")
	if want := now.Add(8 * time.Hour); !last().Equal(want) {
		t.Errorf("after a removal: alarm at %v, want %v", last(), want)
	}
	cs.Remove("late")
	cs.Remove("later")
	if !last().IsZero() {
		t.Errorf("no service left: alarm at %v", last())
	}
	cs.Close()
	if cs.wake.fd != -1 {
		t.Error("the alarm is left open")
	}

	// None to be had: said once, and the calendar goes on.
	setWakeAlarm = func(int, time.Time) (int, error) { return -1, errors.New("operation not permitted") }
	cs = NewCalendarStarter(ss, logger)
	defer cs.Close()
	cs.now = func() time.Time { return now }
	add("one", "20:00", true)
	add("two", "19:00", true)
	if len(cs.timers) != 2 || !cs.wake.failed {
		t.Errorf("%d timers armed, failed %v", len(cs.timers), cs.wake.failed)
	}
}
