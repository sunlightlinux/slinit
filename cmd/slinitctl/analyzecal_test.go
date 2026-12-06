package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// analyze calendar tests an expression before it goes into a service
// file, with the parser start-on-calendar uses.
func TestAnalyzeCalendar(t *testing.T) {
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) // a Sunday
	var buf bytes.Buffer
	if err := cmdAnalyzeCalendar(&buf, []string{"Mon..Fri 09:00 UTC"}, 2, base, true); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"  Original form: Mon..Fri 09:00 UTC\n",
		"Normalized form: Mon..Fri *-*-* 09:00:00 UTC\n",
		"       (in UTC): Mon 2026-12-07 09:00:00 UTC\n",
		"       From now: 21h left\n",
		"   Iteration #2: ",
		"       (in UTC): Tue 2026-12-08 09:00:00 UTC\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}

	buf.Reset()
	err := cmdAnalyzeCalendar(&buf, []string{"Mon 25:00"}, 1, base, true)
	var ue usageError
	if !errors.As(err, &ue) || !strings.Contains(err.Error(), "out of range") {
		t.Errorf("bad expression: %v", err)
	}

	buf.Reset()
	if err := cmdAnalyzeCalendar(&buf, []string{"2020-01-01"}, 1, base, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "    Next elapse: never") {
		t.Errorf("a past date:\n%s", buf.String())
	}
}

// analyze timespan reads a span as systemd units do, and says what
// slinit's own settings (seconds) take for it.
func TestAnalyzeTimespan(t *testing.T) {
	var buf bytes.Buffer
	if err := cmdAnalyzeTimespan(&buf, []string{"1h 30s", "250ms"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Original: 1h 30s\n", "      μs: 3630000000\n", "   Human: 1h 30s\n", " Seconds: 3630\n",
		"Original: 250ms\n", "   Human: 250ms\n", " Seconds: 0.25\n",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("lacks %q:\n%s", want, buf.String())
		}
	}
	var ue usageError
	if err := cmdAnalyzeTimespan(&buf, []string{"5 parsecs"}); !errors.As(err, &ue) {
		t.Errorf("bad span: %v", err)
	}
}

func TestRunOfflineAnalyze(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var buf bytes.Buffer
	if err := runOfflineAnalyze(&buf, []string{"calendar", "--iterations=3", "--base-time", "2026-12-06T00:00:00Z", "daily"}, now); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "   Iteration #3: ") || !strings.Contains(buf.String(), "      From base: 1d later\n") {
		t.Errorf("iterations from a base:\n%s", buf.String())
	}
	var ue usageError
	for _, args := range [][]string{
		{"calendar"}, {"timespan", "--iterations", "2", "1s"}, {"calendar", "--iterations", "0", "daily"},
		{"calendar", "--base-time", "soon", "daily"},
	} {
		if err := runOfflineAnalyze(&buf, args, now); !errors.As(err, &ue) {
			t.Errorf("%q: %v, want a usage error", args, err)
		}
	}
}

func TestParseBaseTime(t *testing.T) {
	for _, s := range []string{"2026-12-06T12:00:00Z", "2026-12-06 12:00:00", "2026-12-06 12:00", "2026-12-06", "@1796558400"} {
		if _, err := parseBaseTime(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	if _, err := parseBaseTime("yesterday-ish"); err == nil {
		t.Error("nonsense accepted")
	}
}
