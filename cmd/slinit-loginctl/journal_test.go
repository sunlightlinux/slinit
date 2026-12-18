package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// user-status -n N ends with the user's last N journal lines, after a
// blank line, as loginctl's; without -n, or with -n 0, it prints none,
// as before. session-status and seat-status print none: the journal
// records no session, and loginctl's seat-status shows no journal.
func TestStatusJournalLines(t *testing.T) {
	type call struct {
		uid   uint32
		since uint64
		n     int
		out   string
	}
	var calls []call
	old := userJournal
	t.Cleanup(func() { userJournal = old })
	userJournal = func(uid uint32, since uint64, n int, output string) []byte {
		calls = append(calls, call{uid, since, n, output})
		return []byte("Dec 07 10:00:00 host bash[12]: one\nDec 07 10:00:01 host bash[12]: two\n")
	}
	b := newFakeBus()
	b.props["/org/freedesktop/login1/user/_1000"]["Timestamp"] = dbus.MakeVariant(uint64(1795899165000000))
	b.props["/org/freedesktop/login1/user/_0"] = map[string]dbus.Variant{
		"UID": dbus.MakeVariant(uint32(0)), "Name": dbus.MakeVariant("root"), "State": dbus.MakeVariant("online"),
		"Linger": dbus.MakeVariant(false), "Timestamp": dbus.MakeVariant(uint64(0)),
	}
	oldNow := now
	t.Cleanup(func() { now = oldNow })
	now = func() time.Time { return time.UnixMicro(1795899165000000).Add(time.Hour) }

	base := run(t, b, "user-status", "1000")
	if strings.Contains(base, "bash[12]") || len(calls) != 0 {
		t.Fatalf("user-status without -n showed journal lines (%d calls):\n%s", len(calls), base)
	}
	if got := run(t, b, "user-status", "-n", "0", "1000"); got != base || len(calls) != 0 {
		t.Errorf("-n 0 changed the output (%d calls):\n%s", len(calls), got)
	}
	got := run(t, b, "user-status", "-n", "2", "1000")
	want := base + "\nDec 07 10:00:00 host bash[12]: one\nDec 07 10:00:01 host bash[12]: two\n"
	if got != want {
		t.Errorf("user-status -n 2:\n%q\nwant:\n%q", got, want)
	}
	if len(calls) != 1 || calls[0] != (call{1000, 1795899165000000, 2, ""}) {
		t.Errorf("journal asked %+v, want uid 1000 since the user's login, 2 lines", calls)
	}
	calls = nil
	run(t, b, "user-status", "-n", "2", "-o", "json", "1000")
	if len(calls) != 1 || calls[0].out != "json" {
		t.Errorf("-o json: journal asked %+v", calls)
	}
	// Root: every system daemon's lines have that uid; none are shown.
	calls = nil
	if got := run(t, b, "user-status", "-n", "5", "0"); strings.Contains(got, "bash[12]") || len(calls) != 0 {
		t.Errorf("root's user-status asked the journal (%d calls):\n%s", len(calls), got)
	}
	for _, args := range [][]string{{"session-status", "-n", "5"}, {"seat-status", "-n", "5"}} {
		if got := run(t, b, args...); strings.Contains(got, "bash[12]") || len(calls) != 0 {
			t.Errorf("%v asked the journal (%d calls):\n%s", args, len(calls), got)
		}
	}
}

// The lines come from slinit-journalctl on PATH: _UID= of the user,
// since the user's login, the last N, short output; nothing when it is
// not there or fails.
func TestUserJournalRunsJournalctl(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\necho line\n"
	if err := os.WriteFile(filepath.Join(dir, "slinit-journalctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if got := string(userJournal(1000, 1795899165000000, 3, "")); got != "line\n" {
		t.Errorf("output %q", got)
	}
	args, _ := os.ReadFile(argsFile)
	since := time.UnixMicro(1795899165000000).UTC().Format(time.RFC3339)
	want := "--system\n-q\n--no-pager\n-o\nshort\n-n\n3\n--since\n" + since + "\n_UID=1000\n"
	if string(args) != want {
		t.Errorf("argv:\n%s\nwant:\n%s", args, want)
	}
	userJournal(1000, 0, 3, "cat")
	if args, _ = os.ReadFile(argsFile); !strings.Contains(string(args), "\n-o\ncat\n") {
		t.Errorf("-o cat: argv:\n%s", args)
	}
	os.Remove(argsFile)
	userJournal(1000, 0, 3, "")
	args, _ = os.ReadFile(argsFile)
	if strings.Contains(string(args), "--since") {
		t.Errorf("no login time, still a --since:\n%s", args)
	}

	if err := os.WriteFile(filepath.Join(dir, "slinit-journalctl"), []byte("#!/bin/sh\necho partial\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := userJournal(1000, 0, 3, ""); len(got) != 0 {
		t.Errorf("a failing query printed %q", got)
	}
	t.Setenv("PATH", t.TempDir())
	if got := userJournal(1000, 0, 3, ""); len(got) != 0 {
		t.Errorf("no slinit-journalctl, printed %q", got)
	}
}

// A query that does not finish (a wedged control socket) is given up
// after userJournalTimeout: no lines, and user-status returns.
func TestUserJournalBounded(t *testing.T) {
	dir := t.TempDir()
	// The child keeps stdout open after the shell is killed.
	if err := os.WriteFile(filepath.Join(dir, "slinit-journalctl"), []byte("#!/bin/sh\necho early\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	old := userJournalTimeout
	userJournalTimeout = 200 * time.Millisecond
	t.Cleanup(func() { userJournalTimeout = old })
	start := time.Now()
	got := userJournal(1000, 0, 3, "")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("userJournal took %v", d)
	}
	if len(got) != 0 {
		t.Errorf("a timed-out query printed %q", got)
	}
}
