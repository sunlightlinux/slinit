package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// invRing holds two invocations of u.service: A (older; info, pid 1)
// and B (newer; debug, pid 2).
func invRing() *journal.EventBuffer {
	buf := journal.NewEventBuffer(100)
	base := time.Now().Add(-time.Hour)
	for i, inv := range []struct {
		id   string
		pid  int
		prio journal.Priority
	}{{"aaaa", 1, journal.PriorityInfo}, {"bbbb", 2, journal.PriorityDebug}} {
		buf.Push(&journal.Event{Ts: base.Add(time.Duration(i) * time.Minute).UnixNano(), Mts: int64(i+1) * 1e9,
			BootID: testBoot1, Unit: "u.service", Pid: inv.pid, Prio: inv.prio, Transport: journal.TransportDriver,
			Msg: "from " + inv.id, Fields: map[string]string{"SLINIT_INVOCATION_ID": inv.id}})
	}
	return buf
}

// -I picks the unit's latest invocation from the unit (and boot) alone,
// as journalctl's journal_acquire_invocation does before any filter is
// added; the matches, -p and -g then apply to that invocation's lines.
// They used to pick the invocation: -I _PID=1 showed invocation A.
func TestLatestInvocationIgnoresFilters(t *testing.T) {
	sock := serveJournalBuffer(t, invRing())
	for _, args := range [][]string{
		{"-u", "u.service", "-I", "_PID=1"},
		{"-u", "u.service", "-I", "-p", "info"},
		{"-u", "u.service", "-I", "-g", "from aaaa"},
	} {
		got, err := queryLive(t, sock, args...)
		if err != nil || strings.Contains(got, "aaaa") {
			t.Errorf("%q: %q, %v; want nothing from invocation aaaa", args, got, err)
		}
	}
	if got, err := queryLive(t, sock, "-u", "u.service", "-I", "_PID=2"); err != nil || got != "from bbbb\n" {
		t.Errorf("-I _PID=2: %q, %v", got, err)
	}
}

// --list-invocations lists the unit's invocations whatever the matches.
func TestListInvocationsIgnoresMatches(t *testing.T) {
	sock := serveJournalBuffer(t, invRing())
	got, err := queryLive(t, sock, "-u", "u.service", "--list-invocations", "_PID=1")
	if err != nil || !strings.Contains(got, "aaaa") || !strings.Contains(got, "bbbb") {
		t.Errorf("--list-invocations _PID=1: %q, %v", got, err)
	}
}
