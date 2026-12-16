package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// -n takes a count, "all" and +N, as journalctl's parse_lines.
func TestLinesArgument(t *testing.T) {
	for _, c := range []struct {
		arg           []string
		limit, oldest int
		bad           bool
	}{
		{[]string{"-n", "5"}, 5, 0, false},
		{[]string{"-n5"}, 5, 0, false},
		{[]string{"--lines=7"}, 7, 0, false},
		{[]string{"-n", "all"}, 0, 0, false},
		{[]string{"--lines=all"}, 0, 0, false},
		{[]string{"-n", "+3"}, 0, 3, false},
		{[]string{"-n+3"}, 0, 3, false},
		{[]string{"--lines=+3"}, 0, 3, false},
		{[]string{"-n", "-3"}, 0, 0, true},
		{[]string{"-n", "++3"}, 0, 0, true},
		{[]string{"-n", "+"}, 0, 0, true},
		{[]string{"--lines=few"}, 0, 0, true},
	} {
		o, err := parseArgs(c.arg)
		if c.bad {
			if err == nil {
				t.Errorf("%q accepted", c.arg)
			}
			continue
		}
		if err != nil || o.limit != c.limit || o.oldest != c.oldest {
			t.Errorf("%q: limit %d oldest %d err %v, want %d %d", c.arg, o.limit, o.oldest, err, c.limit, c.oldest)
		}
	}
}

func TestOldestLinesRendered(t *testing.T) {
	var evs []*journal.Event
	for _, m := range []string{"a", "b", "c", "d"} {
		evs = append(evs, &journal.Event{Msg: m, SyslogIdentifier: "x"})
	}
	var out bytes.Buffer
	if err := renderResult(&out, options{format: fmtCat, oldest: 2}, evs); err != nil {
		t.Fatal(err)
	}
	if out.String() != "a\nb\n" {
		t.Errorf("got %q, want the first two", out.String())
	}
}

func TestShortDelta(t *testing.T) {
	mk := func(boot string, mts, ts int64, msg string) *journal.Event {
		return &journal.Event{BootID: boot, Mts: mts, Ts: ts, Msg: msg, SyslogIdentifier: "s"}
	}
	var out bytes.Buffer
	ro := buildRenderOpts(options{})
	for _, e := range []*journal.Event{
		mk("A", 1_000_000_000, 10_000_000_000, "one"),
		mk("A", 1_250_000_000, 11_000_000_000, "two"),
		mk("B", 2_000_000_000, 20_000_000_000, "three"),
		mk("B", 1_500_000_000, 20_000_000_001, "four"), // out of order: no negative delta
	} {
		if err := render(&out, fmtShortDelta, e, ro); err != nil {
			t.Fatal(err)
		}
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	for i, want := range []string{
		"[    1.000000                ] ",
		"[    1.250000 <    0.250000 >] ",
		"[    2.000000 <    9.000000*>] ",
		"[    1.500000 <    0.000000 >] ",
	} {
		if !strings.HasPrefix(lines[i], want) {
			t.Errorf("line %d: %q, want prefix %q", i, lines[i], want)
		}
	}
}
