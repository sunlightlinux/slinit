package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestListTimersRows(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.Local)
	daily, ok := timerRowFrom("logrotate", "Type=scripted\nOnCalendar=daily\nOnCalendarRandomizedDelay=1h0m0s\n", now, now)
	if !ok || !daily.next.Equal(time.Date(2026, 11, 29, 0, 0, 0, 0, time.Local)) || daily.delay != "1h0m0s" {
		t.Fatalf("daily: %+v %v", daily, ok)
	}
	hourly, _ := timerRowFrom("fwupd", "OnCalendar=*-*-* *:30:00\n", now, now)
	if _, ok := timerRowFrom("sshd", "Type=process\n", now, now); ok {
		t.Error("a service without start-on-calendar listed")
	}
	past, _ := timerRowFrom("once", "OnCalendar=2020-01-01 00:00:00\n", now, now)
	var b bytes.Buffer
	printTimers(&b, []timerRow{daily, past, hourly}, now)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "NEXT") {
		t.Fatalf("%q", b.String())
	}
	// By next run: fwupd at 10:30, logrotate at midnight, the past one last.
	for i, want := range []string{"fwupd", "logrotate", "once"} {
		if !strings.Contains(lines[i+1], want) {
			t.Errorf("line %d %q, want %s", i+1, lines[i+1], want)
		}
	}
	if !strings.Contains(lines[1], "30min") || !strings.Contains(lines[2], "14h 0min (+ up to 1h0m0s)") {
		t.Errorf("left: %q / %q", lines[1], lines[2])
	}
	var e bytes.Buffer
	printTimers(&e, nil, now)
	// Monotonic: the boot time while ahead, then the interval after the
	// last start.
	mono, ok := timerRowFrom("clean", "OnBootSec=15m0s\nOnUnitActiveSec=24h0m0s\nActiveEnterTimestamp="+
		now.Add(-time.Hour).Format(time.RFC3339)+"\n", now, now.Add(-10*time.Minute))
	if !ok || !mono.next.Equal(now.Add(5*time.Minute)) || mono.expr != "boot+15m0s; every 24h0m0s after start" {
		t.Errorf("mono: %+v", mono)
	}
	mono, _ = timerRowFrom("clean", "OnBootSec=15m0s\nOnUnitActiveSec=24h0m0s\nActiveEnterTimestamp="+
		now.Add(-time.Hour).Format(time.RFC3339)+"\n", now, now.Add(-2*time.Hour))
	if !mono.next.Equal(now.Add(23 * time.Hour)) {
		t.Errorf("mono after boot: next %v", mono.next)
	}
	if !strings.Contains(e.String(), "No loaded service") {
		t.Errorf("empty: %q", e.String())
	}
}

// The stable offset and fixed delay are in the time shown; the clock
// and zone triggers are listed, with no time of their own.
func TestListTimersOffsetAndChanges(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.Local)
	r, ok := timerRowFrom("backup", "OnCalendar=daily\nOnCalendarRandomizedOffset=6h0m0s\nOnCalendarOffset=3h0m0s\n"+
		"OnCalendarRandomizedDelay=1h0m0s\nOnCalendarFixedRandomDelay=yes\nOnCalendarFixedDelay=20m0s\n", now, now)
	if !ok {
		t.Fatal("not listed")
	}
	if want := time.Date(2026, 11, 29, 3, 20, 0, 0, time.Local); !r.next.Equal(want) {
		t.Errorf("next %v, want %v (midnight + 3h offset + 20min delay)", r.next, want)
	}
	if r.delay != "" || r.expr != "daily + 3h0m0s" {
		t.Errorf("delay %q expr %q", r.delay, r.expr)
	}
	// Today's 03:20 start: still ahead at 03:10 though midnight+3h passed.
	r, _ = timerRowFrom("backup", "OnCalendar=daily\nOnCalendarOffset=3h0m0s\nOnCalendarFixedDelay=20m0s\n",
		time.Date(2026, 11, 28, 3, 10, 0, 0, time.Local), now)
	if want := time.Date(2026, 11, 28, 3, 20, 0, 0, time.Local); !r.next.Equal(want) {
		t.Errorf("inside the delay: next %v, want %v", r.next, want)
	}
	c, ok := timerRowFrom("ntp-hook", "OnClockChange=yes\nOnTimezoneChange=yes\n", now, now)
	if !ok || !c.next.IsZero() || c.expr != "on clock change; on time zone change" {
		t.Errorf("changes: %+v %v", c, ok)
	}
}

func TestRoughDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		40 * time.Second:             "40s",
		5 * time.Minute:              "5min",
		5*time.Hour + 12*time.Minute: "5h 12min",
		50 * time.Hour:               "2d 2h",
	} {
		if got := roughDuration(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

// Several OnCalendar lines are one timer, next at the earliest of them;
// OnActiveSec and OnUnitInactiveSec are listed, the second with its next
// time from the last stop.
func TestListTimersSeveralAndNewBases(t *testing.T) {
	now := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	r, ok := timerRowFrom("multi", "OnCalendar=*-*-* 15:00:00 UTC\nOnCalendar=*-*-* 03:00:00 UTC\n", now, now)
	if !ok || !r.next.Equal(time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)) || r.expr != "*-*-* 15:00:00 UTC; *-*-* 03:00:00 UTC" {
		t.Errorf("several: %v %v %q", ok, r.next, r.expr)
	}
	r, ok = timerRowFrom("inactive", "State=STOPPED\nOnActiveSec=5m0s\nOnUnitInactiveSec=1h0m0s\nInactiveEnterTimestamp="+
		now.Add(-20*time.Minute).Format(time.RFC3339)+"\n", now, now)
	if !ok || !r.next.Equal(now.Add(40*time.Minute)) ||
		r.expr != "once, 5m0s after it was armed; every 1h0m0s after stop" {
		t.Errorf("bases: %v %v %q", ok, r.next, r.expr)
	}
	// A scripted job that has finished stays STARTED and is armed from
	// when its command finished (ActiveEnterTimestamp); a stop after
	// that is a later base still.
	r, ok = timerRowFrom("job", "Type=scripted\nState=STARTED\nOnUnitInactiveSec=1h0m0s\nActiveEnterTimestamp="+
		now.Add(-20*time.Minute).Format(time.RFC3339)+"\nInactiveEnterTimestamp="+
		now.Add(-50*time.Minute).Format(time.RFC3339)+"\n", now, now)
	if !ok || !r.next.Equal(now.Add(40*time.Minute)) {
		t.Errorf("a finished scripted job: next %v, want %v", r.next, now.Add(40*time.Minute))
	}
	r, _ = timerRowFrom("job", "Type=scripted\nState=STARTING\nOnUnitInactiveSec=1h0m0s\nActiveEnterTimestamp="+
		now.Add(-20*time.Minute).Format(time.RFC3339)+"\n", now, now)
	if !r.next.IsZero() {
		t.Errorf("a scripted job still running its command: next %v, want none", r.next)
	}
	// Nothing is armed while the service is up (its last stop is only
	// the last, and no longer counts): no time, not a stale one.
	for _, state := range []string{"STARTED", "STARTING", "STOPPING"} {
		r, ok = timerRowFrom("up", "State="+state+"\nOnUnitInactiveSec=1h0m0s\nInactiveEnterTimestamp="+
			now.Add(-20*time.Minute).Format(time.RFC3339)+"\n", now, now)
		if !ok || !r.next.IsZero() {
			t.Errorf("%s: next %v, want none", state, r.next)
		}
	}
}

// start-on-active-sec counts from when the starter armed it, which only
// the daemon knows, and so is the last start a monotonic timer made:
// NEXT was "-" for a timer just armed and LAST "-" for any monotonic
// timer that had run. The daemon's show now carries both.
func TestListTimersDaemonMonotonicTimes(t *testing.T) {
	now := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	next, last := now.Add(3*time.Minute), now.Add(-2*time.Minute)
	r, ok := timerRowFrom("once", "State=STOPPED\nOnActiveSec=5m0s\nMonotonicNextElapseTimestamp="+
		next.Format(time.RFC3339)+"\n", now, now)
	if !ok || !r.next.Equal(next) {
		t.Errorf("a start-on-active-sec just armed: next %v, want %v", r.next, next)
	}
	r, ok = timerRowFrom("ran", "State=STOPPED\nOnActiveSec=5m0s\nMonotonicLastTriggerTimestamp="+
		last.Format(time.RFC3339)+"\n", now, now)
	if !ok || !r.last.Equal(last) || !r.next.IsZero() {
		t.Errorf("a monotonic timer that ran: last %v, want %v; next %v, want none", r.last, last, r.next)
	}
	// The daemon's time stands for the monotonic bases (it counts its
	// own last start, which the times in show do not have), and a
	// calendar time before it still comes first.
	r, _ = timerRowFrom("every", "State=STOPPED\nOnUnitInactiveSec=1h0m0s\nInactiveEnterTimestamp="+
		now.Add(-50*time.Minute).Format(time.RFC3339)+"\nMonotonicNextElapseTimestamp="+
		now.Add(58*time.Minute).Format(time.RFC3339)+"\n", now, now)
	if !r.next.Equal(now.Add(58 * time.Minute)) {
		t.Errorf("daemon's elapse not believed: next %v", r.next)
	}
	r, _ = timerRowFrom("both", "OnCalendar=*-*-* 04:01:00 UTC\nOnActiveSec=5m0s\nMonotonicNextElapseTimestamp="+
		next.Format(time.RFC3339)+"\n", now, now)
	if !r.next.Equal(now.Add(time.Minute)) {
		t.Errorf("calendar before the monotonic elapse: next %v", r.next)
	}
}

// A start inside its randomized delay is the next one, not the calendar's
// next time, which the listing used to go on to.
func TestListTimersPendingRun(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 10, 2, 0, time.UTC)
	due := time.Date(2026, 12, 20, 7, 42, 0, 0, time.UTC)
	r, ok := timerRowFrom("late", "OnCalendar=*-*-* 00:10:00 UTC\nOnCalendarRandomizedDelay=22h0m0s\n"+
		"OnCalendarPendingTimestamp="+due.Format(time.RFC3339)+"\n", now, now)
	if !ok || !r.next.Equal(due) || r.delay != "" {
		t.Errorf("next %v, delay %q, want %v and none", r.next, r.delay, due)
	}
}
