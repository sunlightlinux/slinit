package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// analyzeCalOpts are analyze calendar's options; they are refused for
// the other analyze subcommands.
var analyzeCalOpts = []cmdOpt{
	{names: "--iterations", arg: "N", help: "calendar: show the next N elapses (default 1)"},
	{names: "--base-time", arg: "TIME", help: "calendar: count from TIME, not from now"},
}

// isOfflineAnalyze is an analyze subcommand that needs no daemon.
func isOfflineAnalyze(args []string) bool {
	return len(args) > 0 && (args[0] == "calendar" || args[0] == "timespan")
}

// runOfflineAnalyze is analyze calendar and analyze timespan, which
// read their arguments with the parsers slinit's service files are
// read with, as systemd-analyze calendar and timespan do.
func runOfflineAnalyze(w io.Writer, args []string, now time.Time) error {
	sub, rest := args[0], args[1:]
	iterations, base, baseGiven := 1, now, false
	var operands []string
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		name, val, hasVal := strings.Cut(a, "=")
		if analyzeOptOwner(name) == "security" {
			return usagef("analyze %s: %s is for analyze security", sub, name)
		}
		if name != "--iterations" && name != "--base-time" {
			operands = append(operands, a)
			continue
		}
		if sub != "calendar" {
			return usagef("analyze %s: %s is for analyze calendar", sub, name)
		}
		if !hasVal {
			if i+1 >= len(rest) {
				return usagef("analyze calendar: %s requires a value", name)
			}
			i++
			val = rest[i]
		}
		var err error
		if name == "--iterations" {
			if iterations, err = strconv.Atoi(val); err != nil || iterations < 1 {
				return usagef("analyze calendar: --iterations must be a number above 0, not %q", val)
			}
		} else {
			if base, err = parseBaseTime(val); err != nil {
				return usagef("analyze calendar: --base-time: %v", err)
			}
			baseGiven = true
		}
	}
	if len(operands) == 0 {
		return usagef("Usage: slinitctl analyze %s %s...", sub, map[string]string{"calendar": "EXPRESSION", "timespan": "SPAN"}[sub])
	}
	if sub == "calendar" {
		return cmdAnalyzeCalendar(w, operands, iterations, base, !baseGiven)
	}
	return cmdAnalyzeTimespan(w, operands)
}

// parseBaseTime reads --base-time: RFC 3339, "YYYY-MM-DD[ HH:MM[:SS]]"
// in local time, or @SECONDS since the epoch.
func parseBaseTime(s string) (time.Time, error) {
	if secs, ok := strings.CutPrefix(s, "@"); ok {
		n, err := strconv.ParseInt(secs, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("%q is not @SECONDS", s)
		}
		return time.Unix(n, 0), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a time (RFC 3339, YYYY-MM-DD[ HH:MM[:SS]] or @SECONDS)", s)
}

// cmdAnalyzeCalendar prints, for each expression, its normalized form
// and its next elapses after base, as systemd-analyze calendar does.
// fromNow says base is now, so the distance is "left" rather than
// "after the base time".
func cmdAnalyzeCalendar(w io.Writer, exprs []string, iterations int, base time.Time, fromNow bool) error {
	for i, expr := range exprs {
		spec, err := service.ParseCalendar(expr)
		if err != nil {
			return usagef("analyze calendar: %v", err)
		}
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "  Original form: %s\n", expr)
		fmt.Fprintf(w, "Normalized form: %s\n", spec.String())
		at := base
		for n := 1; n <= iterations; n++ {
			label := "    Next elapse"
			if n > 1 {
				label = fmt.Sprintf("%15s", fmt.Sprintf("Iteration #%d", n))
			}
			next := spec.NextAfter(at)
			if next.IsZero() {
				fmt.Fprintf(w, "%s: never\n", label)
				break
			}
			fmt.Fprintf(w, "%s: %s\n", label, next.Local().Format("Mon 2006-01-02 15:04:05 MST"))
			fmt.Fprintf(w, "       (in UTC): %s\n", next.UTC().Format("Mon 2006-01-02 15:04:05 MST"))
			// To the second, as the elapse is.
			left := humanSpan(next.Sub(base).Truncate(time.Second))
			if fromNow {
				fmt.Fprintf(w, "       From now: %s left\n", left)
			} else {
				fmt.Fprintf(w, "      From base: %s later\n", left)
			}
			at = next
		}
	}
	return nil
}

// cmdAnalyzeTimespan prints each span as systemd units read it, and in
// the seconds slinit's own timeout and interval settings are written in.
func cmdAnalyzeTimespan(w io.Writer, spans []string) error {
	for i, s := range spans {
		d, ok := config.SystemdTimespan(s)
		if !ok {
			return usagef("analyze timespan: %q is not a time span (e.g. 90, 1h 30s, 250ms)", s)
		}
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "Original: %s\n", s)
		fmt.Fprintf(w, "      μs: %d\n", d.Microseconds())
		fmt.Fprintf(w, "   Human: %s\n", humanSpan(d))
		fmt.Fprintf(w, " Seconds: %s\n", strconv.FormatFloat(d.Seconds(), 'f', -1, 64))
	}
	return nil
}

// humanSpan writes a duration with systemd's units: "1h 30s", "250ms".
func humanSpan(d time.Duration) string {
	if d <= 0 {
		return "0"
	}
	units := []struct {
		name string
		d    time.Duration
	}{
		{"y", 31557600 * time.Second}, {"month", 2629800 * time.Second}, {"w", 7 * 24 * time.Hour},
		{"d", 24 * time.Hour}, {"h", time.Hour}, {"min", time.Minute},
		{"s", time.Second}, {"ms", time.Millisecond}, {"us", time.Microsecond},
	}
	var parts []string
	for _, u := range units {
		if d >= u.d {
			parts = append(parts, fmt.Sprintf("%d%s", d/u.d, u.name))
			d %= u.d
		}
	}
	return strings.Join(parts, " ")
}
