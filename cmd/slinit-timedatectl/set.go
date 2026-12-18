// set.go — setter handlers for time, timezone, local-RTC flag, and
// NTP enable/disable, plus list-timezones.
//
// set-time uses clock_settime(CLOCK_REALTIME); requires CAP_SYS_TIME.
// set-timezone swaps /etc/localtime atomically via a tmp-symlink +
// rename dance, and optionally writes /etc/timezone (Debian-family
// distros consult that file for hostname-independent timezone
// display). set-local-rtc rewrites /etc/adjtime line 3, and — with
// --adjust-system-clock — nudges the RTC to the new interpretation
// via hwclock's convention (write current wall time expressed under
// the new mode).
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
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/timedate"
)

// runSetTime parses TIME per systemd's accepted forms and calls
// clock_settime(CLOCK_REALTIME).
func runSetTime(opts options) error {
	if len(opts.args) == 0 {
		return errors.New("set-time requires a TIME argument")
	}
	t, err := parseTime(opts.args[0], time.Now)
	if err != nil {
		return err
	}
	return timedate.SetSystemTime(t)
}

// parseTime accepts (in order of specificity):
//   - @EPOCH        seconds since 1970 (float ok, but truncated)
//   - RFC3339       2006-01-02T15:04:05Z07:00
//   - systemd form  2006-01-02 15:04:05  (local TZ)
//   - short form    15:04:05             (today, local TZ)
//   - relative      +5min, -2h, +30s
//   - special       "now" (yields time.Now)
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
		sec := int64(f)
		nsec := int64((f - float64(sec)) * 1e9)
		return time.Unix(sec, nsec), nil
	case strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-"):
		d, err := parseRelative(s)
		if err != nil {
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
	return time.Duration(f * float64(mul)), nil
}

// runSetTimezone validates + atomically swaps /etc/localtime, and
// writes /etc/timezone when the file already exists (creating it
// would surprise on distros that pin to just the symlink).
func runSetTimezone(opts options) error {
	if len(opts.args) == 0 {
		return errors.New("set-timezone requires a ZONE argument")
	}
	return timedate.SetTimezone(opts.args[0])
}

// runSetLocalRTC parses BOOL, writes /etc/adjtime, and — when
// --adjust-system-clock is set — re-writes the RTC hardware register
// so the previously-recorded fields carry the new interpretation.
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
	if err := timedate.WriteAdjtimeMode(mode); err != nil {
		return err
	}
	if opts.adjustClock {
		if err := timedate.WriteRTCFromSystem(b); err != nil {
			return fmt.Errorf("adjust RTC: %w", err)
		}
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

// detectNTPService returns the first NTP-shaped service present on the
// host, whether it is running, and whether that could be found out (not
// without access to slinit's control socket). Used only by status output
// — set-ntp uses findNTPService for the same probe minus the running
// check.
func detectNTPService() (svc string, running, known bool) {
	svc = findNTPServiceFunc()
	if svc == "" {
		return "", false, true
	}
	running, known = serviceStateFunc(svc)
	if !known {
		// Without the control socket, ask slinit-timedated, which runs
		// as root, the way systemd's timedatectl asks timedated: its
		// NTP property is readable by anyone.
		running, known = ntpOverBus()
	}
	return svc, running, known
}

// findNTPServiceFunc and serviceStateFunc are variables so tests need
// neither the host's service directories nor a running slinit.
var (
	findNTPServiceFunc = timedate.FindNTPService
	serviceStateFunc   = timedate.ServiceState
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
