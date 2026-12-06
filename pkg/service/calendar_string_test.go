package service

import (
	"testing"
	"time"
)

// String is the normalized form slinitctl analyze calendar prints: the
// expression spelled out field by field, as systemd-analyze does, and
// parsed back it is the same expression.
func TestCalendarSpecString(t *testing.T) {
	for in, want := range map[string]string{
		"daily":                      "*-*-* 00:00:00",
		"hourly":                     "*-*-* *:00:00",
		"minutely":                   "*-*-* *:*:00",
		"weekly":                     "Mon *-*-* 00:00:00",
		"quarterly":                  "*-01,04,07,10-01 00:00:00",
		"Mon..Fri 09:00":             "Mon..Fri *-*-* 09:00:00",
		"Sat,Sun 10:30":              "Sun,Sat *-*-* 10:30:00",
		"*:0/15":                     "*-*-* *:00,15,30,45:00",
		"2027-*-~1 23:00 UTC":        "2027-*-~01 23:00:00 UTC",
		"*-*-~3..~1 12:00":           "*-*-~03,~02,~01 12:00:00",
		"*-*-01..07 08..18:00":       "*-*-01..07 08..18:00:00",
		"Mon 01-15 Europe/Bucharest": "Mon *-01-15 00:00:00 Europe/Bucharest",
	} {
		spec, err := ParseCalendar(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		got := spec.String()
		if got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
			continue
		}
		again, err := ParseCalendar(got)
		if err != nil {
			t.Errorf("%q does not parse back: %v", got, err)
			continue
		}
		if again.String() != got {
			t.Errorf("%q parses back as %q", got, again.String())
		}
		at := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
		for i := 0; i < 5; i++ {
			a, b := spec.NextAfter(at), again.NextAfter(at)
			if !a.Equal(b) {
				t.Errorf("%q: next %v, parsed back %v", in, a, b)
				break
			}
			at = a
		}
	}
}
