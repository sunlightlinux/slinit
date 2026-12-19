package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/timedate"
)

// fakeHost is a scratch /etc and a machine that only records.
type fakeHost struct {
	clock  []time.Time
	rtc    []bool // the inLocal argument of each RTC write
	tz     []string
	rtcErr error
	errs   bytes.Buffer
	etc    string
}

func newHost(t *testing.T) *fakeHost {
	t.Helper()
	h := &fakeHost{etc: t.TempDir()}
	zi := filepath.Join(h.etc, "zoneinfo")
	os.MkdirAll(zi, 0o755)
	// EST is in every tzdata, and time.LoadLocation knows it.
	os.WriteFile(filepath.Join(zi, "EST"), []byte("TZif2\x00"), 0o644)
	for p, v := range map[*string]string{
		&timedate.ZoneinfoDir: zi, &timedate.LocaltimePath: filepath.Join(h.etc, "localtime"),
		&timedate.TimezoneFile: filepath.Join(h.etc, "timezone"), &timedate.AdjtimePath: filepath.Join(h.etc, "adjtime"),
		&timedate.RCConfPath: filepath.Join(h.etc, "rc.conf"),
	} {
		old := *p
		*p = v
		t.Cleanup(func() { *p = old })
	}
	o1, o2, o3, o4 := setSystemTime, rtcFromSystem, setKernelTZ, stderr
	t.Cleanup(func() { setSystemTime, rtcFromSystem, setKernelTZ, stderr = o1, o2, o3, o4 })
	setSystemTime = func(tm time.Time) error { h.clock = append(h.clock, tm); return nil }
	rtcFromSystem = func(l bool) error { h.rtc = append(h.rtc, l); return h.rtcErr }
	setKernelTZ = func(l *time.Location) { h.tz = append(h.tz, l.String()) }
	stderr = &h.errs
	return h
}

func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	opts, err := parseArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = dispatch(&out, opts)
	return out.String(), err
}

// The hardware clock is what the next boot starts from. set-local-rtc
// changed only how it is read, so that boot was wrong by the zone's offset;
// set-time and, in local time, set-timezone left it as it was.
func TestTheRTCFollows(t *testing.T) {
	h := newHost(t)
	step := func(want []bool, args ...string) {
		t.Helper()
		h.rtc = nil
		if _, err := run(t, args...); err != nil {
			t.Errorf("%v: %v", args, err)
		}
		if !reflect.DeepEqual(h.rtc, want) {
			t.Errorf("%v: RTC writes (local?) %v, want %v", args, h.rtc, want)
		}
	}
	step([]bool{false}, "set-time", "2027-01-02 03:04:05")
	step(nil, "set-timezone", "EST")
	step([]bool{true}, "set-local-rtc", "yes")
	step(nil, "set-local-rtc", "yes")
	step([]bool{true}, "--adjust-system-clock", "set-local-rtc", "yes")
	step([]bool{true}, "set-timezone", "EST")
	step([]bool{true}, "set-time", "2027-01-02 03:04:05")
	step([]bool{false}, "set-local-rtc", "no")
	if len(h.clock) != 2 || !reflect.DeepEqual(h.tz, []string{"EST", "EST"}) {
		t.Errorf("clock set %v, kernel zones %v", h.clock, h.tz)
	}

	// Without an RTC or hwclock the change stands, with a word about it.
	h.rtcErr = errors.New("no hwclock")
	step([]bool{false}, "set-time", "2027-01-02 03:04:05")
	if !strings.Contains(h.errs.String(), "no hwclock") {
		t.Errorf("stderr %q", h.errs.String())
	}
	if _, err := run(t, "--adjust-system-clock", "set-local-rtc", "yes"); err == nil {
		t.Error("--adjust-system-clock failed without an error")
	}
}

func TestTooManyArguments(t *testing.T) {
	h := newHost(t)
	for _, args := range [][]string{{"set-time", "10:00", "tomorrow"}, {"set-timezone", "EST", "x"},
		{"set-local-rtc", "yes", "x"}, {"set-ntp", "yes", "x"}, {"list-timezones", "x"}, {"show", "x"}} {
		if _, err := run(t, args...); err == nil || !strings.Contains(err.Error(), "too many arguments") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if len(h.clock) != 0 {
		t.Errorf("the clock was set: %v", h.clock)
	}
}

// Scripts ask for one value: "timedatectl show -p NTPSynchronized --value"
// printed every property with its name.
func TestShowFilter(t *testing.T) {
	stubNTP(t, "chronyd", true, true, false, false, true)
	h := newHost(t)
	os.WriteFile(filepath.Join(h.etc, "adjtime"), []byte("0.0 0 0\n0\nLOCAL\n"), 0o644)
	for _, c := range []struct{ args, want string }{
		{"show -p NTPSynchronized --value", "yes\n"},
		{"show -P Timezone", "UTC\n"},
		{"show -PTimezone", "UTC\n"},
		{"show -pNTP --property=LocalRTC", "LocalRTC=yes\nNTP=yes\n"},
		{"show --property Nothing", ""},
	} {
		if got, err := run(t, strings.Fields(c.args)...); err != nil || got != c.want {
			t.Errorf("%s: %q, %v, want %q", c.args, got, err, c.want)
		}
	}
	if err := renderShow(io.Discard, statusFields{}, options{}); err != nil {
		t.Error(err)
	}
}

func TestParseTimeMore(t *testing.T) {
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.Local)
	for in, want := range map[string]time.Time{
		"2027-01-02":     time.Date(2027, 1, 2, 0, 0, 0, 0, time.Local),
		"tomorrow":       time.Date(2026, 8, 10, 0, 0, 0, 0, time.Local),
		"+1h 30min":      now.Add(90 * time.Minute),
		"2027-01-02 UTC": time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC),
	} {
		if got, err := parseTime(in, func() time.Time { return now }); err != nil || !got.Equal(want) {
			t.Errorf("%q: %v, %v, want %v", in, got, err, want)
		}
	}
	// These became some other time.
	for _, bad := range []string{"@nan", "@1e30", "@-5", "+999999999999d"} {
		if got, err := parseTime(bad, func() time.Time { return now }); err == nil {
			t.Errorf("%q read as %v", bad, got)
		}
	}
}
