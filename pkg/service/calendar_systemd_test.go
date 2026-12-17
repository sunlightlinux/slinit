package service

import (
	"strings"
	"testing"
	"time"
)

// calendarTimes are the first n times expr names after `after`, read in
// the zone, as UTC "2006-01-02 15:04:05" joined by ", ".
func calendarTimes(t *testing.T, expr, zone, after string, n int) string {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse("2006-01-02 15:04:05", after)
	if err != nil {
		t.Fatal(err)
	}
	at = at.In(loc)
	spec, err := ParseCalendar(expr)
	if err != nil {
		return "error"
	}
	var out []string
	for range n {
		next := spec.NextAfter(at)
		if next.IsZero() {
			out = append(out, "never")
			break
		}
		if !next.After(at) {
			t.Errorf("%q in %s: %v is not after %v", expr, zone, next, at)
			return "not after"
		}
		out = append(out, next.UTC().Format("2006-01-02 15:04:05"))
		at = next
	}
	return strings.Join(out, ", ")
}

// The hour the clocks go back over: a time in it runs on its first pass
// whatever the zone, and reckoned from inside the second pass the next
// time is one still to come. The wanted times are systemd-analyze
// calendar's (systemd 257).
func TestCalendarRepeatedHour(t *testing.T) {
	for _, c := range []struct{ expr, zone, after, want string }{
		// 02:00 EDT is 01:00 EST again, at 06:00 UTC.
		{"*:0/15", "America/New_York", "2026-11-01 05:30:00", "2026-11-01 05:45:00, 2026-11-01 07:00:00"},
		{"*:0/15", "America/New_York", "2026-11-01 06:10:00", "2026-11-01 06:15:00, 2026-11-01 06:30:00, 2026-11-01 06:45:00, 2026-11-01 07:00:00"},
		{"01:30", "America/New_York", "2026-10-31 12:00:00", "2026-11-01 05:30:00, 2026-11-02 06:30:00"},
		{"01:30", "America/New_York", "2026-11-01 06:10:00", "2026-11-01 06:30:00, 2026-11-02 06:30:00"},
		{"01:30", "America/New_York", "2026-11-01 06:30:00", "2026-11-02 06:30:00"},
		// 04:00 EEST is 03:00 EET again, at 01:00 UTC.
		{"hourly", "Europe/Bucharest", "2026-10-24 23:30:00", "2026-10-25 00:00:00, 2026-10-25 02:00:00"},
		{"03:30", "Europe/Bucharest", "2026-10-24 12:00:00", "2026-10-25 00:30:00, 2026-10-26 01:30:00"},
		{"*:30", "Europe/Bucharest", "2026-10-25 01:10:00", "2026-10-25 01:30:00, 2026-10-25 02:30:00"},
		// The last second of the hour is in the second pass a second
		// later, and is still done with.
		{"01:59:59", "America/New_York", "2026-10-31 12:00:00", "2026-11-01 05:59:59, 2026-11-02 06:59:59"},
		{"*:*:59", "America/New_York", "2026-11-01 05:58:59", "2026-11-01 05:59:59, 2026-11-01 07:00:59"},
		{"03:59:59", "Europe/Bucharest", "2026-10-24 12:00:00", "2026-10-25 00:59:59, 2026-10-26 01:59:59"},
		{"01:59:59", "Australia/Lord_Howe", "2026-04-04 00:00:00", "2026-04-04 14:59:59, 2026-04-05 15:29:59"},
		{"23:59:59", "Asia/Beirut", "2026-10-24 12:00:00", "2026-10-24 20:59:59, 2026-10-25 21:59:59"},
		{"03:59:59", "Europe/Bucharest", "2026-10-25 01:10:00", "2026-10-25 01:59:59, 2026-10-26 01:59:59"},
		// Half an hour: 02:00 is 01:30 again, at 15:00 UTC.
		{"01:30", "Australia/Lord_Howe", "2026-04-04 00:00:00", "2026-04-04 14:30:00, 2026-04-05 15:00:00"},
		// Midnight is 23:00 of the day before again, at 21:00 UTC.
		{"*:0/30", "Asia/Beirut", "2026-10-24 19:30:00", "2026-10-24 20:00:00, 2026-10-24 20:30:00, 2026-10-24 22:00:00"},
		// The hour skipped, 03:00 to 04:00 at 01:00 UTC.
		{"03:30", "Europe/Bucharest", "2026-03-28 12:00:00", "2026-03-30 00:30:00"},
		// A day skipped altogether.
		{"*-*-30 12:00", "Pacific/Apia", "2011-12-29 12:00:00", "2012-01-29 22:00:00"},
		{"12:00", "Pacific/Apia", "2011-12-29 12:00:00", "2011-12-29 22:00:00, 2011-12-30 22:00:00"},
	} {
		n := strings.Count(c.want, ",") + 1
		if got := calendarTimes(t, c.expr, c.zone, c.after, n); got != c.want {
			t.Errorf("%q in %s after %s:\n got %s\nwant %s", c.expr, c.zone, c.after, got, c.want)
		}
	}
}
