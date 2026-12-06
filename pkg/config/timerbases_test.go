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

// Under systemd a timer never starts a unit that is still active, so a
// RemainAfterExit=yes oneshot is run once per activation; slinit runs a
// scripted job again at every elapse, whatever base. That combination,
// and only it, is warned about.
func TestSystemdTimerRemainAfterExitWarns(t *testing.T) {
	const timer = "[Timer]\nOnUnitInactiveSec=1h\n"
	for _, tc := range []struct {
		name, svc string
		warn      bool
	}{
		{"oneshot, remain", "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n", true},
		{"remain before the type", "[Service]\nRemainAfterExit=true\nExecStart=/bin/true\nType=oneshot\n", true},
		{"oneshot, no remain", "[Service]\nType=oneshot\nExecStart=/bin/true\n", false},
		{"oneshot, remain=no", "[Service]\nType=oneshot\nRemainAfterExit=no\nExecStart=/bin/true\n", false},
		{"remain reset", "[Service]\nType=oneshot\nRemainAfterExit=yes\nRemainAfterExit=no\nExecStart=/bin/true\n", false},
		{"simple, remain", "[Service]\nRemainAfterExit=yes\nExecStart=/bin/sleep 1\n", false},
	} {
		dir := t.TempDir()
		writeUnit(t, dir, "foo.timer", timer)
		_, warns := sockConvert(t, dir, tc.svc)
		got := false
		for _, w := range warns {
			got = got || w.Level == "WARN" && strings.Contains(w.Msg, "does not start a unit that is still active")
		}
		if got != tc.warn {
			t.Errorf("%s: warned %v, want %v: %v", tc.name, got, tc.warn, warns)
		}
	}
	// No timer, no warning.
	dir := t.TempDir()
	_, warns := sockConvert(t, dir, "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n")
	for _, w := range warns {
		if w.Level == "WARN" && strings.Contains(w.Msg, "timer") {
			t.Errorf("a timer warning with no timer: %v", w)
		}
	}
}
