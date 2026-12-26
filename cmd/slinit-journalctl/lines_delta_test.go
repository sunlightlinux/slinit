package main

import (
	"bytes"
	"io"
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
// --directory it checks each file there, names the one that fails and
// passes a directory whose files all verify.
func TestVerifyNeedsFilesAndFailsInDirectory(t *testing.T) {
	keyDir := t.TempDir()
	keyPath := keyDir + "/journal-key"
	key, err := journalbin.NewFSSKey(0, 60_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if err := journalbin.SaveFSSKey(keyPath, key); err != nil {
		t.Fatal(err)
	}
	write := func(path string, sealed bool) {
		t.Helper()
		o := journalbin.WriterOptions{}
		if sealed {
			o.FSSKey, o.TagEvery = key, 2
		}
		w, err := journalbin.NewWriterWithOptions(path, o)
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 4; i++ {
			if _, err := w.Append(&journal.Event{Ts: int64(i) * 1000, Msg: "m"}); err != nil {
				t.Fatal(err)
			}
		}
		w.Close()
	}
	good, mixed := t.TempDir(), t.TempDir()
	write(good+"/a.journal", true)
	write(mixed+"/a.journal", true)
	write(mixed+"/b.journal", false)

	run := func(o options) (stdout, stderr string, err error) {
		t.Helper()
		var errOut string
		out, err := captureStdout(t, func() error {
			var e error
			errOut, e = captureStderr(t, func() error { return runQuery(o) })
			return e
		})
		return out, errOut, err
	}
	// Alone it is for the system's journal, here of a host that has none.
	old := listBootsJournalDirs
	listBootsJournalDirs = []string{t.TempDir()}
	t.Cleanup(func() { listBootsJournalDirs = old })
	if _, _, err := run(options{verify: true, socketPath: keyDir + "/none"}); err == nil ||
		!strings.Contains(err.Error(), "no binary journal files") {
		t.Errorf("--verify with nothing to verify: %v", err)
	}
	listBootsJournalDirs = []string{good}
	if out, _, err := run(options{verify: true, fssKeyPath: keyPath}); err != nil || !strings.Contains(out, "a.journal: OK") {
		t.Errorf("--verify of the system's journal: %q, %v", out, err)
	}
	out, _, err := run(options{verify: true, directory: good, fssKeyPath: keyPath})
	if err != nil || !strings.Contains(out, "a.journal: OK") {
		t.Errorf("a directory of sealed files: %q, %v", out, err)
	}
	out, errOut, err := run(options{verify: true, directory: mixed, fssKeyPath: keyPath})
	if err == nil || !strings.Contains(err.Error(), "1 of 2 files failed") ||
		!strings.Contains(errOut, "b.journal") || strings.Contains(errOut, "a.journal") ||
		!strings.Contains(out, "a.journal: OK") {
		t.Errorf("one good, one unsealed file: out %q err %q, %v", out, errOut, err)
	}
	if _, _, err := run(options{verify: true, directory: t.TempDir(), fssKeyPath: keyPath}); err == nil {
		t.Error("--verify --directory of an empty directory succeeded")
	}
}

// captureStderr is captureStdout for os.Stderr.
func captureStderr(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = w
	done := make(chan []byte)
	go func() {
		b, _ := io.ReadAll(r)
		done <- b
	}()
	ferr := fn()
	os.Stderr = saved
	w.Close()
	out := <-done
	r.Close()
	return string(out), ferr
}
