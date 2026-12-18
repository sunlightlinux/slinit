package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// writeInvocations writes two boots, one file each. In boot 1 u.service
// has invocations a1 and a2, in boot 2 b1 and b2; every entry has a field
// ONLY_BOOT<n>. It returns the directory.
func writeInvocations(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	s, err := journald.NewFileSink(dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	for i, inv := range []string{"a1", "a2", "b1", "b2"} {
		boot, field := testBoot1, "ONLY_BOOT1"
		if i >= 2 {
			boot, field = testBoot2, "ONLY_BOOT2"
		}
		if i == 2 {
			if err := s.Rotate(); err != nil {
				t.Fatal(err)
			}
		}
		err := s.Handle(&journal.Event{Ts: base.Add(time.Duration(i) * time.Minute).UnixNano(), Mts: int64(i%2+1) * 1e9,
			BootID: boot, Unit: "u", Msg: "from " + inv, Prio: journal.PriorityInfo, Pid: 100 + i,
			Fields: map[string]string{"SLINIT_INVOCATION_ID": strings.Repeat(inv, 16), field: "x"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

// systemJournalIn makes dir the journal directory of the system, where -b
// finds the boots before the current one, for the test.
func systemJournalIn(t *testing.T, dir string) {
	t.Helper()
	old := listBootsJournalDirs
	listBootsJournalDirs = []string{dir}
	t.Cleanup(func() { listBootsJournalDirs = old })
}

// liveBoot2 serves a ring holding only boot 2's last entry.
func liveBoot2(t *testing.T) string {
	buf := journal.NewEventBuffer(10)
	buf.Push(&journal.Event{Ts: time.Now().UnixNano(), Mts: 9e9, BootID: testBoot2, Unit: "u", Pid: 999, Msg: "from ring",
		Fields: map[string]string{"SLINIT_INVOCATION_ID": strings.Repeat("c1", 16), "ONLY_RING": "x"}})
	return serveJournalBuffer(t, buf)
}

// The options that print something made of the entries read the entries
// the query names. With -D, -F and --header printed the entries instead,
// --list-invocations and -I asked the live journal; with -b of an older
// boot all but --header answered for the current one.
func TestIntrospectionReadsTheSelectedEntries(t *testing.T) {
	dir := writeInvocations(t)
	systemJournalIn(t, dir)
	sock := liveBoot2(t)
	for _, c := range []struct {
		args string
		want string
	}{
		{"-D " + dir + " -F _PID", "100\n101\n102\n103\n"},
		{"-D " + dir + " -F _PID -b -1", "100\n101\n"},
		{"-D " + dir + " -F _PID -n 1", "103\n"},
		{"-F _PID", "999\n"},
		{"-b -1 -F _PID", "100\n101\n"},
		{"-b -1 -F _SLINIT_UNIT", "u\n"},
		{"-D " + dir + " -u u -I", "from b2\n"},
		{"-b -1 -u u -I", "from a2\n"},
	} {
		if got, err := queryLive(t, sock, strings.Fields(c.args)...); err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", c.args, got, err, c.want)
		}
	}
	files, err := journalFilesUnder(dir)
	if err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string][]string{
		"-D " + dir + " -u u --list-invocations":             {"a1", "a2", "b1", "b2"},
		"-b -1 -u u --list-invocations":                      {"a1", "a2"},
		"--file " + files[0] + " -b -u u --list-invocations": {"a1", "a2"},
		"-u u --list-invocations":                            {"c1"},
	} {
		got, err := queryLive(t, sock, strings.Fields(args)...)
		var ids []string
		for _, l := range strings.Split(strings.TrimSpace(got), "\n") {
			ids = append(ids, l[:min(2, len(l))])
		}
		if err != nil || strings.Join(ids, " ") != strings.Join(want, " ") {
			t.Errorf("%s: %q, %v; want %v", args, got, err, want)
		}
	}
	got, err := queryLive(t, sock, "-D", dir, "--header")
	if err != nil || strings.Count(got, "File: ") != 2 {
		t.Errorf("-D --header: %q, %v; want a block for each of the 2 files", got, err)
	}
}

// --fields adds the names in use to the ones it always printed, and
// still prints those when there is no journal to read.
func TestFieldsFromTheJournal(t *testing.T) {
	dir := writeInvocations(t)
	systemJournalIn(t, dir)
	fixed := strings.Join(knownFields, "\n") + "\n"
	sock := liveBoot2(t)
	for args, want := range map[string]string{
		"-N":                   fixed + "ONLY_RING\nSLINIT_INVOCATION_ID\n",
		"-N -b -1":             fixed + "ONLY_BOOT1\nSLINIT_INVOCATION_ID\n",
		"-N -D " + dir:         fixed + "ONLY_BOOT1\nONLY_BOOT2\nSLINIT_INVOCATION_ID\n",
		"-N -D " + dir + " -b": fixed + "ONLY_BOOT2\nSLINIT_INVOCATION_ID\n",
	} {
		if got, err := queryLive(t, sock, strings.Fields(args)...); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", args, got, err, want)
		}
	}
	none := filepath.Join(t.TempDir(), "none")
	if got, err := queryLive(t, none, "-N", "-q"); err != nil || got != fixed {
		t.Errorf("no socket: %q, %v; want the known names", got, err)
	}
	if _, err := queryLive(t, sock, "-N", "--file", none); err == nil {
		t.Error("--fields --file of a missing file: no error")
	}
}
