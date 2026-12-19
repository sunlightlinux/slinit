// set.go — setter handlers for time, timezone, local-RTC flag, and
// NTP enable/disable, plus list-timezones.
//
// set-time uses clock_settime(CLOCK_REALTIME); requires CAP_SYS_TIME.
// set-timezone swaps /etc/localtime atomically via a tmp-symlink +
// rename dance, and optionally writes /etc/timezone (Debian-family
// distros consult that file for hostname-independent timezone
// display). set-local-rtc rewrites /etc/adjtime line 3, and — to keep
// the time kept — writes the RTC under the new interpretation through
// hwclock, or the next boot would read the old contents as the new kind.
//
// set-ntp is a best-effort adapter: for each of a small list of
// known time-sync services (systemd-timesyncd, chronyd, ntpd,
// openntpd, sntp), check whether it exists under /etc/slinit.d/ and
// enable/disable + start/stop the first one found. Failure to find
// any is reported clearly rather than silently succeeding.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/sdtime"
	"github.com/sunlightlinux/slinit/pkg/timedate"
)

// What changes the machine; variables so tests do not.
var (
	setSystemTime = timedate.SetSystemTime
	rtcFromSystem = timedate.WriteRTCFromSystem
	setKernelTZ   = timedate.SetKernelTimezone
	stderr        = io.Writer(os.Stderr)
)

// syncRTC writes the hardware clock from the system clock. A machine can be
// without one, or without hwclock(8), so a failure is only told of, as
// slinit-timedated logs it.
func syncRTC() {
	if err := rtcFromSystem(timedate.RTCInLocal()); err != nil {
		fmt.Fprintf(stderr, "timedatectl: the hardware clock was not updated: %v\n", err)
	}
}

// runSetTime parses TIME per systemd's accepted forms and calls
// clock_settime(CLOCK_REALTIME); the RTC follows, since the next boot
// starts from it.
func runSetTime(opts options) error {
	if len(opts.args) == 0 {
		return errors.New("set-time requires a TIME argument")
	}
	t, err := parseTime(opts.args[0], time.Now)
	if err != nil {
		return err
	}
	if err := setSystemTime(t); err != nil {
		return err
	}
	syncRTC()
	return nil
}

// parseTime accepts (in order of specificity):
//   - @EPOCH        seconds since 1970 (float ok, but truncated)
//   - RFC3339       2006-01-02T15:04:05Z07:00
//   - systemd form  2006-01-02 15:04:05  (local TZ)
//   - short form    15:04:05             (today, local TZ)
//   - relative      +5min, -2h, +30s
//   - special       "now" (yields time.Now)
//   - anything else systemd.time(7) takes: a date alone, "tomorrow",
//     "+1h 30min", a time zone at the end
//
// The `now` injection point makes the parser deterministic under
// unit test.
func parseTime(s string, now func() time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "now":
		return now(), nil
	case strings.HasPrefix(s, "@"):
		f, err := strconv.ParseFloat(s[1:], 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid @epoch %q: %w", s, err)
		}
		if !(f >= 0 && f < 1<<53) { // NaN too
			return time.Time{}, fmt.Errorf("@epoch %q is out of range", s)
		}
		sec := int64(f)
		nsec := int64((f - float64(sec)) * 1e9)
		return time.Unix(sec, nsec), nil
	case strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-"):
		d, err := parseRelative(s)
		if err != nil {
			if t, serr := sdtime.Parse(s, now()); serr == nil {
				return t, nil
			}
			return time.Time{}, err
		}
		return now().Add(d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("15:04:05", s, time.Local); err == nil {
		n := now()
		return time.Date(n.Year(), n.Month(), n.Day(),
			t.Hour(), t.Minute(), t.Second(), 0, time.Local), nil
	}
	if t, err := time.ParseInLocation("15:04", s, time.Local); err == nil {
		n := now()
		return time.Date(n.Year(), n.Month(), n.Day(),
			t.Hour(), t.Minute(), 0, 0, time.Local), nil
	}
	if t, err := sdtime.Parse(s, now()); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("cannot parse time %q", s)
}

// parseRelative accepts `+5min`, `-2h`, `+1d`, `+30s`, matching the
// suffix vocabulary systemd-analyze timespan documents. Go's
// time.ParseDuration handles ns/us/ms/s/m/h natively but does not
// grok `min`, `d`, `day`, `days`, `w`, `week(s)` — this splits the
// leading sign+number from the trailing unit and applies a lookup
// table so `+1d` doesn't get mangled by a naive substring replace.
func parseRelative(s string) (time.Duration, error) {
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	// Split into leading sign+digits[.fraction] and trailing unit.
	i := 0
	if s[0] == '+' || s[0] == '-' {
		i++
	}
	numStart := i
	for i < len(s) {
		c := s[i]
		if (c >= '0' && c <= '9') || c == '.' {
			i++
			continue
		}
		break
	}
	if i == numStart {
		return 0, fmt.Errorf("no digits in duration %q", s)
	}
	numPart := s[:i]
	unit := strings.ToLower(s[i:])
	multipliers := map[string]time.Duration{
		"s": time.Second, "sec": time.Second, "second": time.Second, "seconds": time.Second,
		"m": time.Minute, "min": time.Minute, "minute": time.Minute, "minutes": time.Minute,
		"h": time.Hour, "hr": time.Hour, "hour": time.Hour, "hours": time.Hour,
		"d": 24 * time.Hour, "day": 24 * time.Hour, "days": 24 * time.Hour,
		"w": 7 * 24 * time.Hour, "week": 7 * 24 * time.Hour, "weeks": 7 * 24 * time.Hour,
		"ms": time.Millisecond, "msec": time.Millisecond,
		"us": time.Microsecond, "usec": time.Microsecond,
		"": time.Second, // bare number → seconds, per systemd-analyze
	}
	mul, ok := multipliers[unit]
	if !ok {
		return 0, fmt.Errorf("unknown duration unit %q in %q", unit, s)
	}
	f, err := strconv.ParseFloat(numPart, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q: %w", s, err)
	}
	d := f * float64(mul)
	if math.Abs(d) >= math.MaxInt64 {
		return 0, fmt.Errorf("duration %q is too large", s)
	}
	return time.Duration(d), nil
}

// runSetTimezone validates + atomically swaps /etc/localtime, and
// writes /etc/timezone when the file already exists (creating it
// would surprise on distros that pin to just the symlink).
func runSetTimezone(opts options) error {
	if len(opts.args) == 0 {
		return errors.New("set-timezone requires a ZONE argument")
	}
	zone := opts.args[0]
	// A failure once /etc/localtime is replaced, such as an rc.conf that
	// cannot be written, is told at the end: the zone has changed.
	setErr := timedate.SetTimezone(zone)
	if setErr != nil && timedate.CurrentZone() != zone {
		return setErr
	}
	// As slinit-timedated does: the kernel's offset follows, and so does
	// an RTC in local time, which just changed meaning.
	if loc, err := time.LoadLocation(zone); err == nil {
		setKernelTZ(loc)
	}
	if timedate.RTCInLocal() {
		syncRTC()
	}
	if setErr != nil {
		return fmt.Errorf("the time zone was changed, but not everywhere: %w", setErr)
	}
	return nil
}

// runSetLocalRTC parses BOOL, writes /etc/adjtime and, when that changes
// the mode, the RTC: left holding UTC and read as local time, or the
// other way round, it made the next boot's clock wrong by the zone's
// offset. With --adjust-system-clock the RTC is written even if the mode
// stays, and failing to is an error.
func runSetLocalRTC(opts options) error {
	if len(opts.args) == 0 {
		return errors.New("set-local-rtc requires a BOOL argument")
	}
	b, err := parseBool(opts.args[0])
	if err != nil {
		return err
	}
	mode := "UTC"
	if b {
		mode = "LOCAL"
	}
	was := timedate.RTCInLocal()
	if err := timedate.WriteAdjtimeMode(mode); err != nil {
		return err
	}
	if opts.adjustClock {
		if err := rtcFromSystem(b); err != nil {
			return fmt.Errorf("adjust RTC: %w", err)
		}
	} else if b != was {
		syncRTC()
	}
	return nil
}

// runSetNTP enables or disables the local time-sync service. Which
// service that is depends on what's installed; we probe a fixed
// small list (systemd-timesyncd, chronyd, ntpd, openntpd, sntp) and
// operate on the first match.
func runSetNTP(opts options) error {
	if len(opts.args) == 0 {
		return errors.New("set-ntp requires a BOOL argument")
	}
	b, err := parseBool(opts.args[0])
	if err != nil {
		return err
	}
	return timedate.SetNTP(b)
}

// runListTimezones prints the zone list one per line.
func runListTimezones(out io.Writer, opts options) error {
	zones, err := timedate.ListTimezones()
	if err != nil {
		return err
	}
	for _, z := range zones {
		fmt.Fprintln(out, z)
	}
	return nil
}

// parseBool accepts the same tokens systemd does — 0/1, yes/no,
// true/false, on/off, case-insensitive.
func parseBool(s string) (bool, error) {
	switch strings.ToLower(s) {
	case "1", "yes", "true", "on":
		return true, nil
	case "0", "no", "false", "off":
		return false, nil
	}
	return false, fmt.Errorf("invalid boolean %q (want yes/no, true/false, 1/0, on/off)", s)
}

// detectNTPService returns the NTP-shaped service that runs on the host,
// else the first one present, whether it is running, and whether that could be found out (not
// without access to slinit's control socket). Used only by status output
// — set-ntp uses findNTPService for the same probe minus the running
// check.
func detectNTPService() (svc string, running, known bool) {
	all := findNTPServicesFunc()
	if len(all) == 0 {
		return "", false, true
	}
	svc = all[0]
	for _, s := range all {
		if running, known = serviceStateFunc(s); running {
			return s, true, true
		}
	}
	if !known {
		// Without the control socket, ask slinit-timedated, which runs
		// as root, the way systemd's timedatectl asks timedated: its
		// NTP property is readable by anyone.
		running, known = ntpOverBus()
	}
	return svc, running, known
}

// findNTPServicesFunc and serviceStateFunc are variables so tests need
// neither the host's service directories nor a running slinit.
var (
	findNTPServicesFunc = timedate.FindNTPServices
	serviceStateFunc    = timedate.ServiceState
)

// ntpBusTimeout bounds ntpOverBus, the connection included. A variable for
// the tests.
var ntpBusTimeout = 5 * time.Second

// ntpOverBus reads org.freedesktop.timedate1's NTP property, activating
// slinit-timedated if need be. known is false when the bus or the
// service cannot be reached. A variable so tests need no bus.
var ntpOverBus = func() (running, known bool) {
	ctx, cancel := context.WithTimeout(context.Background(), ntpBusTimeout)
	defer cancel()
	// godbus has no bound of its own for a bus daemon that takes the
	// connection and says nothing. One given up on ends with the command.
	connected := make(chan *dbus.Conn, 1)
	go func() {
		conn, err := dbus.ConnectSystemBus()
		if err != nil {
			conn = nil
		}
		connected <- conn
	}()
	var conn *dbus.Conn
	select {
	case conn = <-connected:
	case <-ctx.Done():
	}
	if conn == nil {
		return false, false
	}
	defer conn.Close()
	var v dbus.Variant
	err := conn.Object("org.freedesktop.timedate1", "/org/freedesktop/timedate1").
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0,
			"org.freedesktop.timedate1", "NTP").Store(&v)
	if err != nil {
		return false, false
	}
	b, ok := v.Value().(bool)
	return b, ok
}
