package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// The system's journal files hold root's user instance's entries beside
// the system's: --user-unit picks the former, -u takes both as before, and
// a live query sends the names it always sent.
func TestUserUnitInJournalFiles(t *testing.T) {
	dir := t.TempDir()
	ev := func(ts int64, msg, user string, pid int) *journal.Event {
		return &journal.Event{Ts: ts * 1e9, Mts: ts * 1e9, Msg: msg, Prio: journal.PriorityInfo,
			Unit: "web", UserUnit: user, Pid: pid, BootID: testBoot1}
	}
	path := filepath.Join(dir, "system.jsonl")
	writeJSONL(t, path, ev(1, "system", "", 1), ev(2, "user", "web", 700), ev(3, "old", "", 700))
	for _, src := range [][]string{{"--file", path}, {"--directory", dir}} {
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"-u", "web"}, "system\nuser\nold\n"},
			{[]string{"--user-unit", "web"}, "user\nold\n"},
			{[]string{"--user-unit=web.service"}, "user\nold\n"},
			{[]string{"_SLINIT_USER_UNIT=web"}, "user\n"},
		} {
			args := append(append(slices.Clone(src), "-o", "cat"), tc.args...)
			opts, err := parseArgs(args)
			if err != nil {
				t.Fatal(err)
			}
			got, err := captureStdout(t, func() error { return runQuery(opts) })
			if err != nil || got != tc.want {
				t.Errorf("%q: %q, %v; want %q", args, got, err, tc.want)
			}
		}
	}
	opts, err := parseArgs([]string{"-u", "a", "--user-unit", "b.service"})
	if err != nil {
		t.Fatal(err)
	}
	if req := buildRequest(opts); !slices.Equal(req.Units, []string{"a", "b.service", "b"}) {
		t.Errorf("the request carries %q", req.Units)
	}
}
