package sdtime

import (
	"testing"
	"time"
	_ "time/tzdata" // the zones the cases name, whatever the host has
)

// The expected values were taken from systemd-analyze timestamp
// (systemd 257) on a host in Europe/Bucharest on 2026-12-13, the
// relative ones from their definition.
func TestParse(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Bucharest")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 2, 0, 0, 0, loc) // a Sunday
	at := func(sec int64) time.Time { return time.Unix(sec, 0) }
	for _, c := range []struct {
		in   string
		want time.Time
	}{
		{"now", now},
		{"today", at(1797112800)},
		{"yesterday", at(1797026400)},
		{"tomorrow", at(1797199200)},
		{"today UTC", at(1797120000)},
		{"tomorrow UTC", at(1797206400)},
		{"1 hour ago", now.Add(-time.Hour)},
		{"10 min ago", now.Add(-10 * time.Minute)},
		{"1h 30min ago", now.Add(-90 * time.Minute)},
		{"1h30min ago", now.Add(-90 * time.Minute)},
		{"-1h30m", now.Add(-90 * time.Minute)},
		{"-2weeks", now.Add(-14 * 24 * time.Hour)},
		{"-1.5h", now.Add(-90 * time.Minute)},
		{".5h ago", now.Add(-30 * time.Minute)},
		{"+1h", now.Add(time.Hour)},
		{"1h left", now.Add(time.Hour)},
		{"500ms ago", now.Add(-500 * time.Millisecond)},
		{"-0", now},
		{"@1700000000", at(1700000000)},
		{"@1700000000.25", time.Unix(1700000000, 250_000_000)},
		{"@1h", at(3600)},
		{"+200y", now.Add(200 * year)},
		{"2262-04-10", at(9223189200)},
		{"1970-01-01 00:00:01 UTC", at(1)},
		{"09:00", at(1797145200)},
		{"9:5", at(1797145500)},
		{"09:00:30.123456", time.Unix(1797145230, 123456000)},
		{"09:00:30.1234567", time.Unix(1797145230, 123457000)},
		{"2026-12-1", at(1796076000)},
		{"26-12-12", at(1797026400)},
		{"2026-12-12 10:00", at(1797062400)},
		{"2026-12-12 10:00:01.5", time.Unix(1797062401, 500_000_000)},
		{"2026-12-12T10:00", at(1797062400)},
		{"2026-12-12T10:00:01Z", at(1797069601)},
		{"2026-12-12T10:00:01+02:00", at(1797062401)},
		{"2026-12-12 10:00 +0200", at(1797062400)},
		{"2026-12-12 10:00 +02", at(1797062400)},
		{"2026-12-12 10:00 -0530", at(1797089400)},
		{"2026-12-12 10:00 UTC", at(1797069600)},
		{"2026-12-12 10:00 EET", at(1797062400)},
		// An abbreviation is its offset, whatever the season.
		{"2026-12-12 10:00 EEST", at(1797058800)},
		{"2026-08-13 12:00 EET", at(1786615200)},
		{"2026-08-13 12:00 EEST", at(1786611600)},
		{"2026-12-12 10:00 America/New_York", at(1797087600)},
		{"Sat 2026-12-12 10:00:00", at(1797062400)},
		{"sat 2026-12-12 10:00:00", at(1797062400)},
		{"Mon 2026-12-07", at(1796594400)},
		{"Sun 09:00", at(1797145200)},
		{"Dec 12 10:00:00.5", time.Unix(1797062400, 500_000_000)},
		{"December 12 10:00:00", at(1797062400)},
		{"2026-02-31", at(1772488800)},
		{"2026-12-12 10:00:61", at(1797062461)},
	} {
		got, err := Parse(c.in, now)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if !got.Equal(c.want) {
			t.Errorf("%q: %v, want %v", c.in, got, c.want)
		}
	}
	// Refused by systemd too, except the last three, which systemd takes
	// up to the year 9999 and which do not fit a time.Time's UnixNano.
	for _, in := range []string{"", "-1.h", "-1H", "-1 MIN", "1 Hour ago", "-1mo", "--1h",
		"-1h left", "+1h ago", "1h", "ago", "@", "@x", "@99999999999999", "1969-12-31",
		"25:00", "23:60", "2026-13-01", "2026-12-12T", "2026-12-12 10", "10", "2026/12/12",
		"Tue 2026-12-07", "Mon 09:00", "Dec 12 10:00", "2026-12-12 10:00 Nowhere/Zone",
		"now UTC", "1 hour ago UTC",
		"+290y", "2300-01-01", "2262-04-13"} {
		if got, err := Parse(in, now); err == nil {
			t.Errorf("%q accepted as %v", in, got)
		}
	}
}

func TestParseSpanPlus(t *testing.T) {
	for in, want := range map[string]time.Duration{"+5": 5 * time.Second, "1h +5min": 65 * time.Minute, ".5h": 30 * time.Minute} {
		if got, err := ParseSpan(in); err != nil || got != want {
			t.Errorf("%q: %v, %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"+", "++5", "+-5"} {
		if got, err := ParseSpan(in); err == nil {
			t.Errorf("%q: %v, want an error", in, got)
		}
	}
}
