package service

import (
	"testing"
	"time"
)

// suffixLoader is a loader that takes NAME.service for the service
// NAME, except for the names in own (descriptions of that very name).
type suffixLoader struct{ own map[string]bool }

func (suffixLoader) LoadService(name string) (Service, error) {
	return nil, &ServiceNotFound{Name: name}
}
func (suffixLoader) ReloadService(svc Service) (Service, error) { return svc, nil }
func (suffixLoader) ServiceDirs() []string                      { return nil }
func (l suffixLoader) ServiceSuffixTarget(name string) (string, bool) {
	if l.own[name] || len(name) <= len(".service") || name[len(name)-len(".service"):] != ".service" {
		return "", false
	}
	return name[:len(name)-len(".service")], true
}

// A persistent timer's last run recorded under NAME.service, by a
// release in which a service started under that name was a service of
// its own, is the service NAME's after the upgrade: read under the
// service's name alone it was not found, and the run missed while the
// machine was off was not caught up. Where NAME.service is a service of
// its own the record stays its own.
func TestPersistentStampUnderTheSuffixName(t *testing.T) {
	old := cronPersistDir
	cronPersistDir = t.TempDir()
	defer func() { cronPersistDir = old }()
	set, logger := newTestSet()
	set.SetLoader(suffixLoader{own: map[string]bool{"two.service": true}})
	before := time.Now().Add(-48 * time.Hour).Truncate(time.Second)

	// cron-persistent.
	for name, want := range map[string]bool{"job": true, "two": false} {
		svc := NewInternalService(set, name)
		set.AddService(svc)
		other := &CronRunner{svc: NewInternalService(set, name+".service"), logger: logger}
		other.writePersisted(before)
		cr := &CronRunner{svc: svc, logger: logger}
		got, ok := cr.readPersisted()
		if ok != want || (ok && !got.Equal(before)) {
			t.Errorf("cron record of %s, kept as %s.service: %v, %v; want found %v", name, name, got, ok, want)
		}
		// The service's own record, once written, is the one read, and
		// the record under the other name is removed with it: left
		// there, it would be read again as the newer one after a
		// downgrade and an upgrade. Another service's record stays.
		now := time.Now().Truncate(time.Second)
		cr.writePersisted(now)
		if got, ok := cr.readPersisted(); !ok || !got.Equal(now) {
			t.Errorf("cron record of %s after its own run: %v, %v", name, got, ok)
		}
		if _, left := readStamp(cronStampPath(name + ".service")); left == want {
			t.Errorf("after a run of %s the record %s.service is there: %v, want %v", name, name, left, !want)
		}
	}

	// Both records, as after a downgrade that ran the service under the
	// suffix name again: the newer is the last run, whichever name has
	// it. The own-name one alone was read, a run behind.
	mid := before.Add(24 * time.Hour)
	for _, tc := range []struct {
		name       string
		own, other time.Time
		want       time.Time
	}{
		{"dg1", before, mid, mid},
		{"dg2", mid, before, mid},
		{"two", before, mid, before}, // two.service is another service
	} {
		svc := NewInternalService(set, tc.name)
		cr := &CronRunner{svc: svc, logger: logger}
		writeStamp(cronStampPath(tc.name), tc.own)
		writeStamp(cronStampPath(tc.name+".service"), tc.other)
		if got, ok := cr.readPersisted(); !ok || !got.Equal(tc.want) {
			t.Errorf("cron record of %s (own %v, under %s.service %v): %v, %v; want %v", tc.name, tc.own, tc.name, tc.other, got, ok, tc.want)
		}
	}

	// start-on-calendar-persistent: the missed 03:00 is caught up from
	// the record under the other name.
	s := sleeper(set, "cal")
	s.Record().SetStartOnCalendar("*-*-* 03:00:00")
	s.Record().SetStartOnCalendarPersistent(true)
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	defer set.StopService(s)
	writeStamp(calendarStampPath("cal.service"), before)
	cs.Add(s)
	if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("a 03:00 missed since the record under cal.service was not caught up: %v", got)
	}
	time.Sleep(100 * time.Millisecond)
	if last, ok := readStamp(calendarStampPath("cal")); !ok || time.Since(last) > time.Minute {
		t.Errorf("the catch-up start was not recorded under the service's name: %v %v", last, ok)
	}
	if _, left := readStamp(calendarStampPath("cal.service")); left {
		t.Error("the record under cal.service is still there after the start was recorded under cal")
	}
}
