package config

import (
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// The 4.14.0 timer directives parse, reach the record, and a reload
// that changes only one of them re-arms the timers.
func TestTimerStableAndChangeDirectives(t *testing.T) {
	d, err := Parse(strings.NewReader("type = scripted\ncommand = /bin/true\nstart-on-calendar = weekly\n"+
		"start-on-calendar-randomized-delay = 1h\nstart-on-calendar-fixed-random-delay = yes\n"+
		"start-on-calendar-randomized-offset = 144h\nstart-on-clock-change = yes\nstart-on-timezone-change = true\n"), "c", "c")
	if err != nil {
		t.Fatal(err)
	}
	if !d.StartOnCalendarFixedRandomDelay || d.StartOnCalendarRandomizedOffset != 144*time.Hour ||
		!d.StartOnClockChange || !d.StartOnTimezoneChange {
		t.Errorf("%+v", d)
	}
	for _, bad := range []string{
		"start-on-calendar-randomized-offset = -1h", "start-on-calendar-randomized-offset = 6d",
		"start-on-calendar-fixed-random-delay = maybe", "start-on-clock-change = 2", "start-on-timezone-change = x",
	} {
		if _, err := Parse(strings.NewReader("type = scripted\ncommand = /bin/true\n"+bad+"\n"), "c", "c"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}

	dir := t.TempDir()
	ss := service.NewServiceSet(&testReloadLogger{})
	loader := NewDirLoader(ss, []string{dir})
	ss.SetLoader(loader)
	var timers int
	ss.OnServiceTimersChanged = func(service.Service) { timers++ }
	base := "type = scripted\ncommand = /bin/true\nstart-on-calendar = daily\n"
	writeServiceFile(t, dir, "t", base)
	svc, err := loader.LoadService("t")
	if err != nil {
		t.Fatal(err)
	}
	for i, extra := range []string{
		"start-on-calendar-randomized-offset = 1h\n",
		"start-on-calendar-randomized-offset = 1h\nstart-on-calendar-fixed-random-delay = yes\n",
		"start-on-calendar-randomized-offset = 1h\nstart-on-calendar-fixed-random-delay = yes\nstart-on-clock-change = yes\n",
		"start-on-calendar-randomized-offset = 1h\nstart-on-calendar-fixed-random-delay = yes\nstart-on-clock-change = yes\n" +
			"start-on-timezone-change = yes\n",
	} {
		writeServiceFile(t, dir, "t", base+extra)
		if _, err := loader.ReloadService(svc); err != nil {
			t.Fatal(err)
		}
		if timers != i+1 {
			t.Fatalf("reload adding %q: %d timer re-arms, want %d", extra, timers, i+1)
		}
	}
	r := svc.Record()
	clock, zone := r.StartOnClockChange()
	if r.StartOnCalendarRandomizedOffset() != time.Hour || !r.StartOnCalendarFixedRandomDelay() || !clock || !zone {
		t.Errorf("record: offset %v fixed %v clock %v zone %v", r.StartOnCalendarRandomizedOffset(),
			r.StartOnCalendarFixedRandomDelay(), clock, zone)
	}
}
