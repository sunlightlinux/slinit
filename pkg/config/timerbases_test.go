package config

import (
	"strings"
	"testing"
	"time"
)

// start-on-calendar takes several expressions with +=, = replaces them;
// start-on-active-sec and start-on-unit-inactive-sec are durations, the
// second not under a second as start-on-unit-active-sec is not.
func TestStartOnCalendarListAndNewBases(t *testing.T) {
	hdr := "type = scripted\ncommand = /bin/true\n"
	d, err := Parse(strings.NewReader(hdr+"start-on-calendar = daily\nstart-on-calendar += Sat 09:00\nstart-on-calendar += hourly\n"), "x", "x")
	if err != nil || d.StartOnCalendar != "daily" || strings.Join(d.StartOnCalendarMore, "|") != "Sat 09:00|hourly" {
		t.Fatalf("%v %q %q", err, d.StartOnCalendar, d.StartOnCalendarMore)
	}
	d, err = Parse(strings.NewReader(hdr+"start-on-calendar = daily\nstart-on-calendar += hourly\nstart-on-calendar = weekly\n"), "x", "x")
	if err != nil || d.StartOnCalendar != "weekly" || len(d.StartOnCalendarMore) != 0 {
		t.Errorf("replace: %v %q %q", err, d.StartOnCalendar, d.StartOnCalendarMore)
	}
	d, err = Parse(strings.NewReader(hdr+"start-on-calendar += hourly\n"), "x", "x")
	if err != nil || d.StartOnCalendar != "hourly" || len(d.StartOnCalendarMore) != 0 {
		t.Errorf("+= first: %v %q %q", err, d.StartOnCalendar, d.StartOnCalendarMore)
	}
	if _, err := Parse(strings.NewReader(hdr+"start-on-calendar = daily\nstart-on-calendar += Funday\n"), "x", "x"); err == nil {
		t.Error("a malformed added expression was accepted")
	}
	d, err = Parse(strings.NewReader(hdr+"start-on-active-sec = 90s\nstart-on-unit-inactive-sec = 1h\n"), "x", "x")
	if err != nil || d.StartOnActiveSec != 90*time.Second || d.StartOnUnitInactiveSec != time.Hour {
		t.Errorf("%v %v %v", err, d.StartOnActiveSec, d.StartOnUnitInactiveSec)
	}
	for _, bad := range []string{"start-on-unit-inactive-sec = 1ms", "start-on-active-sec = -1s", "start-on-active-sec = soon"} {
		if _, err := Parse(strings.NewReader(hdr+bad+"\n"), "x", "x"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
