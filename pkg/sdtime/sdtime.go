// Package sdtime parses the timestamps and time spans of systemd.time(7)
// the way systemd's parse_timestamp() and parse_sec() read them, for the
// --since/--until options of slinit-journalctl and slinit-coredumpctl.
//
// The one deliberate difference: a time must fall between the epoch and
// the end of Go's nanosecond range (2262-04-11), where systemd goes on
// to the year 9999; a later one is refused rather than wrapped.
package sdtime

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// maxTime is the last instant whose UnixNano does not overflow.
var maxTime = time.Unix(0, math.MaxInt64)

// spanUnits is extract_multiplier()'s table, in its order: the first
// prefix of what follows the number wins, so "ms" is a millisecond and
// "m" a minute, and the units are case-sensitive ("M" is a month).
var spanUnits = []struct {
	suffix string
	d      time.Duration
}{
	{"seconds", time.Second}, {"second", time.Second}, {"sec", time.Second}, {"s", time.Second},
	{"minutes", time.Minute}, {"minute", time.Minute}, {"min", time.Minute},
	{"months", month}, {"month", month}, {"M", month},
	{"msec", time.Millisecond}, {"ms", time.Millisecond},
	{"m", time.Minute},
	{"hours", time.Hour}, {"hour", time.Hour}, {"hr", time.Hour}, {"h", time.Hour},
	{"days", day}, {"day", day}, {"d", day},
	{"weeks", 7 * day}, {"week", 7 * day}, {"w", 7 * day},
	{"years", year}, {"year", year}, {"y", year},
	{"usec", time.Microsecond}, {"us", time.Microsecond},
	{"μs", time.Microsecond}, {"µs", time.Microsecond},
}

const (
	day   = 24 * time.Hour
	month = 2629800 * time.Second  // systemd's USEC_PER_MONTH, 30.44 days
	year  = 31557600 * time.Second // USEC_PER_YEAR, 365.25 days
)

// ParseSpan reads a time span as parse_sec() does: one or more numbers,
// each with an optional fraction and an optional unit (seconds without
// one), with or without spaces between them: "1h 30min", "1h30min",
// "10 min", "1.5h", ".5h". A fraction needs a digit after its point.
func ParseSpan(s string) (time.Duration, error) {
	var total time.Duration
	p := strings.TrimLeft(s, " \t\n")
	if p == "" {
		return 0, fmt.Errorf("empty time span")
	}
	add := func(d time.Duration) error {
		if d < 0 || total > math.MaxInt64-d {
			return fmt.Errorf("time span %q is too large", s)
		}
		total += d
		return nil
	}
	for p != "" {
		p = strings.TrimPrefix(p, "+") // as strtoll does
		i := 0
		for i < len(p) && p[i] >= '0' && p[i] <= '9' {
			i++
		}
		whole, frac := p[:i], ""
		rest := p[i:]
		if strings.HasPrefix(rest, ".") {
			j := 1
			for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
				j++
			}
			frac, rest = rest[1:j], rest[j:]
			if frac == "" {
				return 0, fmt.Errorf("bad time span %q: no digit after the point", s)
			}
		} else if whole == "" {
			return 0, fmt.Errorf("bad time span %q", s)
		}
		unit := time.Second
		after := strings.TrimLeft(rest, " \t\n")
		matched := false
		for _, u := range spanUnits {
			if r, ok := strings.CutPrefix(after, u.suffix); ok {
				unit, after, matched = u.d, r, true
				break
			}
		}
		if !matched && after == rest && after != "" {
			// Something other than a unit or a space follows the number.
			return 0, fmt.Errorf("bad time span %q", s)
		}
		n := int64(0)
		if whole != "" {
			v, err := strconv.ParseInt(whole, 10, 64)
			if err != nil || v > math.MaxInt64/int64(unit) {
				return 0, fmt.Errorf("time span %q is too large", s)
			}
			n = v
		}
		if err := add(time.Duration(n) * unit); err != nil {
			return 0, err
		}
		m := unit / 10
		for _, c := range frac {
			if err := add(time.Duration(c-'0') * m); err != nil {
				return 0, err
			}
			m /= 10
		}
		p = strings.TrimLeft(after, " \t\n")
	}
	return total, nil
}

// Parse reads a timestamp as systemd's parse_timestamp() does, relative
// to now:
//
//   - "now", "today", "yesterday", "tomorrow" (midnight)
//   - "@SPAN" after the epoch ("@1700000000", "@1700000000.25")
//   - "+SPAN" or "SPAN left" after now, "-SPAN" or "SPAN ago" before it
//   - "[WEEKDAY ]YYYY-MM-DD[ HH:MM[:SS[.FRACTION]]]", with "T" for the
//     space, a two-digit year as 19YY or 20YY, fields unpadded or not
//   - "[WEEKDAY ]HH:MM[:SS[.FRACTION]]" today, "Mon DD HH:MM:SS[.F]"
//     this year (journalctl's short output)
//   - a time zone after the date and time: "Z" welded to it, "+HH:MM"
//     welded to it, or after a space "UTC", an offset ("+02", "+0200",
//     "+02:00"), the local zone's abbreviation, or a zone name
//     ("Europe/Bucharest"); with a zone the relative forms, "now" and
//     "@" are not taken
//
// A weekday that is not the date's is refused, as systemd refuses it.
// "Local" time is now's location (time.Now() gives time.Local).
func Parse(s string, now time.Time) (time.Time, error) {
	t, err := parse(s, now)
	if err != nil {
		return time.Time{}, err
	}
	if t.Before(time.Unix(0, 0)) || t.After(maxTime) {
		return time.Time{}, fmt.Errorf("time %q is out of range (1970 to 2262)", s)
	}
	return t, nil
}

var errBad = errors.New("not a timestamp")

func parse(s string, now time.Time) (time.Time, error) {
	bad := func() (time.Time, error) {
		return time.Time{}, fmt.Errorf("could not parse %q as a time", s)
	}
	if s == "" {
		return time.Time{}, errors.New("empty time")
	}
	n := len(s)
	if n > 2 && s[n-1] == 'Z' {
		if t, err := parseIn(s[:n-1], now, true, time.UTC, 0); err == nil {
			return t, nil
		}
	}
	if n > 7 && (s[n-6] == '+' || s[n-6] == '-') && s[n-7] != ' ' {
		if off, ok := parseOffset(s[n-6:]); ok {
			t, err := parseIn(s[:n-6], now, true, time.UTC, off)
			if err != nil {
				return bad()
			}
			return t, nil
		}
	}
	sp := strings.LastIndexByte(s, ' ')
	if sp < 0 {
		return orBad(parseIn(s, now, false, now.Location(), 0))(s)
	}
	head, tz := s[:sp], s[sp+1:]
	if tz == "UTC" {
		return orBad(parseIn(head, now, true, time.UTC, 0))(s)
	}
	if off, ok := parseOffset(tz); ok {
		return orBad(parseIn(head, now, true, time.UTC, off))(s)
	}
	if off, ok := localAbbreviation(tz, now); ok {
		return orBad(parseIn(head, now, true, time.FixedZone(tz, off), 0))(s)
	}
	if validZoneName(tz) {
		if loc, err := time.LoadLocation(tz); err == nil {
			return orBad(parseIn(head, now, true, loc, 0))(s)
		}
	}
	return orBad(parseIn(s, now, false, now.Location(), 0))(s)
}

func orBad(t time.Time, err error) func(string) (time.Time, error) {
	return func(s string) (time.Time, error) {
		if err != nil {
			if errors.Is(err, errBad) {
				return time.Time{}, fmt.Errorf("could not parse %q as a time", s)
			}
			return time.Time{}, err
		}
		return t, nil
	}
}

// parseOffset is strptime's %z: +HH, +HHMM or +HH:MM, at most a day;
// it returns the offset east of UTC in seconds.
func parseOffset(s string) (int, bool) {
	if len(s) < 3 || (s[0] != '+' && s[0] != '-') {
		return 0, false
	}
	digits := s[1:]
	switch len(digits) {
	case 2, 4:
	case 5:
		if digits[2] != ':' {
			return 0, false
		}
		digits = digits[:2] + digits[3:]
	default:
		return 0, false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	h, _ := strconv.Atoi(digits[:2])
	m := 0
	if len(digits) == 4 {
		m, _ = strconv.Atoi(digits[2:])
	}
	if m > 59 || h*60+m > 24*60 {
		return 0, false
	}
	off := (h*60 + m) * 60
	if s[0] == '-' {
		off = -off
	}
	return off, true
}

// localAbbreviation returns the offset of tz when it is one of the local
// zone's abbreviations (tzname[]), its standard or its daylight-saving
// one: "12:00 EET" is at +02:00 in summer too.
func localAbbreviation(tz string, now time.Time) (int, bool) {
	for _, m := range []time.Month{time.January, time.July} {
		if name, off := time.Date(now.Year(), m, 1, 12, 0, 0, 0, now.Location()).Zone(); name == tz {
			return off, true
		}
	}
	return 0, false
}

// validZoneName is the shape of a zone file's name, so a word of a
// relative time ("ago") or of a date is not looked up as one.
func validZoneName(tz string) bool {
	if tz == "" || tz[0] == '/' || strings.Contains(tz, "..") {
		return false
	}
	for _, c := range tz {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
			c == '/' || c == '_' || c == '-' || c == '+') {
			return false
		}
	}
	return tz[0] >= 'A' && tz[0] <= 'Z'
}

var weekdays = []struct {
	name string
	day  time.Weekday
}{
	{"Sunday", time.Sunday}, {"Sun", time.Sunday},
	{"Monday", time.Monday}, {"Mon", time.Monday},
	{"Tuesday", time.Tuesday}, {"Tue", time.Tuesday},
	{"Wednesday", time.Wednesday}, {"Wed", time.Wednesday},
	{"Thursday", time.Thursday}, {"Thu", time.Thursday},
	{"Friday", time.Friday}, {"Fri", time.Friday},
	{"Saturday", time.Saturday}, {"Sat", time.Saturday},
}

var monthNames = []string{"january", "february", "march", "april", "may", "june",
	"july", "august", "september", "october", "november", "december"}

// parseIn is parse_timestamp_impl: t read in loc, then shifted west by
// off seconds. withTZ (a zone was given) turns off the forms relative to
// now.
func parseIn(t string, now time.Time, withTZ bool, loc *time.Location, off int) (time.Time, error) {
	if !withTZ {
		switch {
		case strings.HasPrefix(t, "@"):
			d, err := ParseSpan(t[1:])
			if err != nil {
				return time.Time{}, err
			}
			return time.Unix(0, 0).Add(d), nil
		case t == "now":
			return now, nil
		case strings.HasPrefix(t, "+"):
			return relative(now, t[1:], 1)
		case strings.HasPrefix(t, "-"):
			return relative(now, t[1:], -1)
		case strings.HasSuffix(t, " ago"):
			return relative(now, strings.TrimSuffix(t, " ago"), -1)
		case strings.HasSuffix(t, " left"):
			return relative(now, strings.TrimSuffix(t, " left"), 1)
		}
	}
	nl := now.In(loc)
	shift := func(r time.Time) (time.Time, error) {
		return r.Add(-time.Duration(off) * time.Second), nil
	}
	switch t {
	case "today", "yesterday", "tomorrow":
		days := map[string]int{"today": 0, "yesterday": -1, "tomorrow": 1}[t]
		return shift(time.Date(nl.Year(), nl.Month(), nl.Day()+days, 0, 0, 0, 0, loc))
	}
	weekday := time.Weekday(-1)
	for _, w := range weekdays {
		if len(t) > len(w.name) && strings.EqualFold(t[:len(w.name)], w.name) && t[len(w.name)] == ' ' {
			weekday, t = w.day, t[len(w.name)+1:]
			break
		}
	}
	r, ok := parseFields(t, nl, loc)
	if !ok {
		return time.Time{}, errBad
	}
	if weekday >= 0 && r.Weekday() != weekday {
		return time.Time{}, fmt.Errorf("%s is a %s, not a %s", r.Format("2006-01-02"), r.Weekday(), weekday)
	}
	return shift(r)
}

func relative(now time.Time, span string, sign int) (time.Time, error) {
	d, err := ParseSpan(span)
	if err != nil {
		return time.Time{}, err
	}
	if sign > 0 {
		if d > maxTime.Sub(now) {
			return time.Time{}, fmt.Errorf("+%s is out of range", span)
		}
		return now.Add(d), nil
	}
	return now.Add(-d), nil
}

// parseFields reads the date and time forms; nl is now in loc, for the
// forms without a date or a year.
func parseFields(t string, nl time.Time, loc *time.Location) (time.Time, bool) {
	year, mon, mday := nl.Year(), int(nl.Month()), nl.Day()
	clock := t
	if f := strings.Fields(t); len(f) == 3 && monthIndex(f[0]) > 0 {
		// "Dec 12 10:00:00", journalctl's short form: this year.
		d, ok := number(f[1], 1, 2)
		if !ok {
			return time.Time{}, false
		}
		mon, mday, clock = monthIndex(f[0]), d, f[2]
		h, m, sec, ns, ok := parseClock(clock, true)
		if !ok {
			return time.Time{}, false
		}
		return build(year, mon, mday, h, m, sec, ns, loc)
	}
	if i := strings.IndexByte(t, '-'); i > 0 {
		date := t
		clock = ""
		if j := strings.IndexAny(t, " T"); j > 0 {
			date, clock = t[:j], strings.TrimLeft(t[j+1:], " ")
			if t[j] == 'T' && clock == "" {
				return time.Time{}, false
			}
		}
		parts := strings.Split(date, "-")
		if len(parts) != 3 {
			return time.Time{}, false
		}
		y, ok1 := number(parts[0], 1, 4)
		mo, ok2 := number(parts[1], 1, 2)
		d, ok3 := number(parts[2], 1, 2)
		if !ok1 || !ok2 || !ok3 {
			return time.Time{}, false
		}
		if len(parts[0]) <= 2 { // %y
			if y < 69 {
				y += 2000
			} else {
				y += 1900
			}
		}
		year, mon, mday = y, mo, d
		if clock == "" {
			return build(year, mon, mday, 0, 0, 0, 0, loc)
		}
	}
	h, m, sec, ns, ok := parseClock(clock, false)
	if !ok {
		return time.Time{}, false
	}
	return build(year, mon, mday, h, m, sec, ns, loc)
}

// parseClock reads H:M[:S[.FRACTION]]; withSeconds requires the seconds.
// The fraction is microseconds, the seventh digit rounding, as systemd.
func parseClock(s string, withSeconds bool) (h, m, sec, ns int, ok bool) {
	frac := ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		s, frac = s[:i], s[i+1:]
		if frac == "" {
			return 0, 0, 0, 0, false
		}
		for _, c := range frac {
			if c < '0' || c > '9' {
				return 0, 0, 0, 0, false
			}
		}
	}
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 || (withSeconds && len(parts) != 3) ||
		(frac != "" && len(parts) != 3) {
		return 0, 0, 0, 0, false
	}
	var ok1, ok2, ok3 bool
	h, ok1 = number(parts[0], 1, 2)
	m, ok2 = number(parts[1], 1, 2)
	ok3 = true
	if len(parts) == 3 {
		sec, ok3 = number(parts[2], 1, 2)
	}
	if !ok1 || !ok2 || !ok3 || h > 23 || m > 59 || sec > 61 {
		return 0, 0, 0, 0, false
	}
	if frac != "" {
		us, _ := strconv.Atoi((frac + "000000")[:6])
		if len(frac) > 6 && frac[6] >= '5' {
			us++
		}
		ns = us * 1000
	}
	return h, m, sec, ns, true
}

func build(year, mon, mday, h, m, sec, ns int, loc *time.Location) (time.Time, bool) {
	if mon < 1 || mon > 12 || mday < 1 || mday > 31 {
		return time.Time{}, false
	}
	return time.Date(year, time.Month(mon), mday, h, m, sec, ns, loc), true
}

// number reads digits only, between min and max of them.
func number(s string, min, max int) (int, bool) {
	if len(s) < min || len(s) > max {
		return 0, false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

// monthIndex is strptime's %b: a month's name or its first three
// letters, any case; 0 for neither.
func monthIndex(s string) int {
	l := strings.ToLower(s)
	for i, name := range monthNames {
		if l == name || l == name[:3] {
			return i + 1
		}
	}
	return 0
}
