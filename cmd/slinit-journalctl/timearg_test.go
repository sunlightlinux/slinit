package main

import (
	"testing"
	"time"
)

// --since and --until take systemd.time(7) timestamps. The forms below
// are the ones scripts and guides use ("--since '1 hour ago'" above
// all); each was refused with "could not parse".
func TestParseTimeArgSystemdForms(t *testing.T) {
	loc := time.Local
	now := time.Date(2026, 7, 31, 15, 4, 5, 0, loc)
	day := func(h, m, s int) time.Time { return time.Date(2026, 7, 31, h, m, s, 0, loc) }
	for _, c := range []struct {
		in   string
		want time.Time
	}{
		{"1 hour ago", now.Add(-time.Hour)},
		{"10 min ago", now.Add(-10 * time.Minute)},
		{"2 days ago", now.Add(-48 * time.Hour)},
		{"1h 30min ago", now.Add(-90 * time.Minute)},
		{"1h30min ago", now.Add(-90 * time.Minute)},
		{"-1h30m", now.Add(-90 * time.Minute)},
		{"-5min", now.Add(-5 * time.Minute)},
		{"-2weeks", now.Add(-14 * 24 * time.Hour)},
		{"-1.5h", now.Add(-90 * time.Minute)},
		{"+1h", now.Add(time.Hour)},
		{"1h left", now.Add(time.Hour)},
		{"500ms ago", now.Add(-500 * time.Millisecond)},
		{"@1700000000", time.Unix(1700000000, 0)},
		{"@1700000000.25", time.Unix(1700000000, 250_000_000)},
		{"09:00", day(9, 0, 0)},
		{"09:00:30", day(9, 0, 30)},
		{"2026-07-30 10:00", time.Date(2026, 7, 30, 10, 0, 0, 0, loc)},
		{"2026-07-30 10:00:01.5", time.Date(2026, 7, 30, 10, 0, 1, 500_000_000, loc)},
		{"2026-07-30T10:00", time.Date(2026, 7, 30, 10, 0, 0, 0, loc)},
		{"2026-07-30T10:00:01", time.Date(2026, 7, 30, 10, 0, 1, 0, loc)},
		{"Thu 2026-07-30 10:00:00", time.Date(2026, 7, 30, 10, 0, 0, 0, loc)},
		{"2026-07-30 10:00:00 UTC", time.Date(2026, 7, 30, 10, 0, 0, 0, time.UTC)},
		{"tomorrow", time.Date(2026, 8, 1, 0, 0, 0, 0, loc)},
		// What parsed before still does.
		{"-1h", now.Add(-time.Hour)},
		{"2026-07-30", time.Date(2026, 7, 30, 0, 0, 0, 0, loc)},
		{"2026-07-30 10:00:00", time.Date(2026, 7, 30, 10, 0, 0, 0, loc)},
		{"2026-07-31T12:00:00Z", time.Date(2026, 7, 31, 12, 0, 0, 0, time.UTC)},
	} {
		got, err := parseTimeArg(c.in, now)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if !got.Equal(c.want) {
			t.Errorf("%q: %v, want %v", c.in, got, c.want)
		}
	}
	for _, in := range []string{"1h", "ago", "1 parsec ago", "-", "@", "@x", "25:00", "2026-13-01",
		"1h ago ago", "Thu", "-1h left", "+1h ago", "99999999999999999h ago"} {
		if got, err := parseTimeArg(in, now); err == nil {
			t.Errorf("%q accepted as %v", in, got)
		}
	}
}

// --since and --until are read against one "now": each read the clock
// itself, so "--since -1h --until -1h" was an empty, inverted window by
// the time between the two calls.
func TestSinceUntilShareNow(t *testing.T) {
	opts, err := parseArgs([]string{"--since", "-1h", "--until=-1h"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.since != opts.until {
		t.Errorf("since %d, until %d: two different nows", opts.since, opts.until)
	}
}
