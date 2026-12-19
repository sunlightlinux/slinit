package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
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
		{[]string{"-n", "+3", "-n"}, 10, 0, false},
		{[]string{"-n", "+3", "-n", "all"}, 0, 0, false},
		{[]string{"-n", "+3", "-f"}, 0, 0, true},
		{[]string{"-r", "-n", "+3"}, 0, 0, true},
		{[]string{"-f", "-n", "+0"}, 0, 0, true},
		{[]string{"-f", "-n", "3"}, 3, 0, false},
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
	for arg, want := range map[string]string{"+2": "a\nb\n", "+0": "", "+9": "a\nb\nc\nd\n", "all": "a\nb\nc\nd\n"} {
		opts, err := parseArgs([]string{"-ocat", "-n", arg})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := renderResult(&out, opts, refsOf(evs)); err != nil {
			t.Fatal(err)
		}
		if out.String() != want {
			t.Errorf("-n %s: got %q, want %q", arg, out.String(), want)
		}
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
		mk("A", 1_500_000_000, 10_000_000_000, "five"), // nor from the wall clock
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
		"[    1.500000 <    0.000000*>] ",
	} {
		if !strings.HasPrefix(lines[i], want) {
			t.Errorf("line %d: %q, want prefix %q", i, lines[i], want)
		}
	}
}

// -n 0 asks for no entry at all, as journalctl's does (journalctl -f -n 0
// shows only what is logged from then on); it is not "all".
func TestLinesZeroIsNone(t *testing.T) {
	for _, c := range []struct {
		arg  []string
		none bool
	}{
		{[]string{"-n", "0"}, true},
		{[]string{"--lines=0"}, true},
		{[]string{"-n0"}, true},
		{[]string{"-n", "all"}, false},
		{[]string{"-n", "5"}, false},
		{[]string{"-n", "+0"}, false},
		{[]string{"-n", "0", "-n"}, false},
		{[]string{"-n", "0", "-n", "7"}, false},
		{[]string{"-f", "-n", "0"}, true},
	} {
		o, err := parseArgs(c.arg)
		if err != nil {
			t.Errorf("%q: %v", c.arg, err)
			continue
		}
		if o.noLines != c.none {
			t.Errorf("%q: noLines %v, want %v", c.arg, o.noLines, c.none)
		}
	}
}

// --since after --until is refused, as journalctl does, instead of
// printing nothing.
func TestSinceAfterUntilRefused(t *testing.T) {
	if _, err := parseArgs([]string{"--since", "2026-12-19", "--until", "2026-12-18"}); err == nil {
		t.Error("--since after --until accepted")
	}
	if _, err := parseArgs([]string{"-S", "2026-12-18", "--until", "2026-12-19"}); err != nil {
		t.Errorf("--since before --until refused: %v", err)
	}
	if _, err := parseArgs([]string{"--since", "2026-12-18", "--until", "2026-12-18"}); err != nil {
		t.Errorf("equal times refused: %v", err)
	}
}

// --verify without --file printed the journal and exited 0; with
// --directory it checks the files there.
func TestVerifyNeedsFilesAndFailsInDirectory(t *testing.T) {
	dir := t.TempDir()
	keyPath := dir + "/journal-key"
	key, err := journalbin.NewFSSKey(0, 60_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if err := journalbin.SaveFSSKey(keyPath, key); err != nil {
		t.Fatal(err)
	}
	w, err := journalbin.NewWriter(dir+"/plain.journal", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append(&journal.Event{Ts: 1000, Msg: "m"}); err != nil {
		t.Fatal(err)
	}
	w.Close()
	quiet := func(fn func() error) error {
		stdout, stderr := os.Stdout, os.Stderr
		os.Stdout, _ = os.Open(os.DevNull)
		os.Stderr, _ = os.Open(os.DevNull)
		defer func() { os.Stdout, os.Stderr = stdout, stderr }()
		return fn()
	}
	if err := quiet(func() error { return runQuery(options{verify: true, socketPath: dir + "/none"}) }); err == nil {
		t.Error("--verify with nothing to verify succeeded")
	}
	if err := quiet(func() error {
		return runQuery(options{verify: true, directory: dir, fssKeyPath: keyPath})
	}); err == nil {
		t.Error("--verify --directory of an unsealed file succeeded")
	}
	if err := quiet(func() error {
		return runQuery(options{verify: true, directory: t.TempDir(), fssKeyPath: keyPath})
	}); err == nil {
		t.Error("--verify --directory of an empty directory succeeded")
	}
}
