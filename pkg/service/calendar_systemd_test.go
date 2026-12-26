package service

import (
	"fmt"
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

// The forms of systemd's calendar expressions slinit did not read.
func TestCalendarSystemdForms(t *testing.T) {
	for _, c := range []struct{ expr, want string }{
		{"*-*~01 12:00", "2028-01-31 12:00:00, 2028-02-29 12:00:00"},
		{"*-02~03", "2028-02-27 00:00:00, 2029-02-26 00:00:00"},
		{"2028-02~1..2", "2028-02-28 00:00:00, 2028-02-29 00:00:00, never"},
		{"Mon *-05~07/1", "2028-05-29 00:00:00, 2029-05-28 00:00:00"},
		{"*-01~7/3", "2028-01-25 00:00:00, 2028-01-28 00:00:00, 2028-01-31 00:00:00"},
		{"*-01~5,1", "2028-01-27 00:00:00, 2028-01-31 00:00:00"},
		{"*-*~*", "2028-01-02 00:00:00"},
		{"28..29-03-01", "2028-03-01 00:00:00, 2029-03-01 00:00:00, never"},
		{"93-03-01", "never"},
		{"Mon *-02-29", "2044-02-29 00:00:00, 2072-02-29 00:00:00, 2112-02-29 00:00:00"},
		{"*-02-30", "never"},
		{"@1835000000", "2028-02-24 10:13:20, never"},
		{"Mon-Tue,Sun", "2028-01-02 00:00:00, 2028-01-03 00:00:00, 2028-01-04 00:00:00, 2028-01-09 00:00:00"},
		{"Wed, 17:48", "2028-01-05 17:48:00"},
		{"12:00 utc", "2028-01-01 12:00:00"},
		{"12:00 Japan", "2028-01-01 03:00:00"},
		{"anually", "2029-01-01 00:00:00"},
		{"bi-annually", "2028-07-01 00:00:00"},
		// Refused, here as there.
		{"*~01-05", "error"}, {"*-*~", "error"}, {"~01", "error"}, {"2028~01-05", "error"},
		{"*-*~0", "error"}, {"@", "error"}, {"@-5", "error"}, {"@5 12:00", "error"},
		{"Mon..", "error"}, {",Mon", "error"}, {"12:00 Nowhere", "error"},
	} {
		n := strings.Count(c.want, ",") + 1
		if got := calendarTimes(t, c.expr, "UTC", "2028-01-01 00:00:00", n); got != c.want {
			t.Errorf("%q:\n got %s\nwant %s", c.expr, got, c.want)
		}
	}
}

// The zone of the last run's record does not decide what the missed time
// is: a record kept in another zone names the same 03:00.
func TestCalendarCatchUpZone(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	last := time.Date(2026, 1, 10, 3, 0, 0, 0, time.FixedZone("", 2*3600))
	c := &CalendarStarter{}
	c.now = func() time.Time { return time.Date(2026, 1, 10, 2, 30, 0, 0, loc) }
	got := c.missedSince(mustParse(t, "03:00"), last, 0)
	if want := time.Date(2026, 1, 10, 3, 0, 0, 0, loc); !got.Equal(want) {
		t.Errorf("next after the recorded run: %v, want %v", got, want)
	}
}

func ExampleCalendarSpec_String() {
	for _, e := range []string{"*-*~1", "*-*-~3..~1", "Mon 12-02~7/1 9:00"} {
		c, _ := ParseCalendar(e)
		fmt.Println(c)
	}
	// Output:
	// *-*~01 00:00:00
	// *-*~01..03 00:00:00
	// Mon 2012-02~01..07 09:00:00
}

// A year of two digits is 1970 to 2069.
func TestCalendarTwoDigitYear(t *testing.T) {
	after := time.Date(1960, 1, 1, 0, 0, 0, 0, time.UTC)
	for year, want := range map[string]int{"00": 2000, "69": 2069, "70": 1970, "99": 1999} {
		if got := mustParse(t, year+"-01-01").NextAfter(after); got.Year() != want {
			t.Errorf("%s: %v, want the year %d", year, got, want)
		}
	}
}

// The cases of systemd's calendarspec fixes after v257 (cf79f61238,
// e4bb033e2f and 9ed1b5567e): a step that overflows a unit starts the next
// one at its beginning, and Dublin's winter time, a negative summer time,
// holds nothing up.
func TestCalendarSystemdFixesAfter257(t *testing.T) {
	for _, tc := range []struct{ expr, zone, after, want string }{
		{"*-*-1/11 23:00:00 UTC", "UTC", "2025-11-23 23:00:00", "2025-12-01 23:00:00"},
		{"*-*-1/11 23:00:00 UTC", "UTC", "2025-12-23 23:00:00", "2026-01-01 23:00:00"},
		{"hourly", "Europe/Dublin", "2025-03-29 23:00:00", "2025-03-30 00:00:00, 2025-03-30 01:00:00, 2025-03-30 02:00:00"},
		{"*-*-* *:00/7:00 UTC", "UTC", "2022-03-06 22:57:00", "2022-03-06 23:00:00"},
		{"*-*-* *:00/7:00 UTC", "UTC", "2022-03-06 23:57:00", "2022-03-07 00:00:00"},
		{"*-*-* *:00/7:00 UTC", "UTC", "2022-04-30 23:57:00", "2022-05-01 00:00:00"},
		{"*-*-* *:00/7:00 UTC", "UTC", "2022-12-31 23:57:00", "2023-01-01 00:00:00"},
		{"*-*-* 00/5:00:00 UTC", "UTC", "2022-03-06 22:00:00", "2022-03-07 00:00:00"},
		{"*-*-* 00/5:00:00 UTC", "UTC", "2022-04-30 22:00:00", "2022-05-01 00:00:00"},
		{"*-*-* *:*:00/7 UTC", "UTC", "2022-03-06 10:59:57", "2022-03-06 11:00:00"},
		{"*-*-* *:*:00/7 UTC", "UTC", "2022-12-31 23:59:57", "2023-01-01 00:00:00"},
		{"*-02/8-10 00:00:50", "Europe/Berlin", "2022-10-31 23:00:00", "2023-02-09 23:00:50"},
	} {
		n := strings.Count(tc.want, ",") + 1
		if got := calendarTimes(t, tc.expr, tc.zone, tc.after, n); got != tc.want {
			t.Errorf("%q in %s after %s: %s, want %s", tc.expr, tc.zone, tc.after, got, tc.want)
		}
	}
}
