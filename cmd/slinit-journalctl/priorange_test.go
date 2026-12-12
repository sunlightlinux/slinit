package main

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// journalctl -p takes a range, FROM..TO, of either order: "err..warning"
// keeps err and warning only. It was refused as an unknown priority.
func TestPriorityRange(t *testing.T) {
	for _, tc := range []struct {
		arg      string
		from, to journal.Priority
	}{
		{"err..warning", 3, 4},
		{"warning..err", 3, 4},
		{"3..4", 3, 4},
		{"0..debug", 0, 7},
		{"notice..notice", 5, 5},
		{"err", 0, 3},
	} {
		opts, err := parseArgs([]string{"-p", tc.arg})
		if err != nil {
			t.Errorf("-p %s: %v", tc.arg, err)
			continue
		}
		if !opts.prioritySet || opts.priorityFrom != tc.from || opts.priority != tc.to {
			t.Errorf("-p %s: %d..%d, want %d..%d", tc.arg, opts.priorityFrom, opts.priority, tc.from, tc.to)
		}
	}
	for _, bad := range []string{"err..", "..err", "err..bogus", "8..9", "err...warning"} {
		if _, err := parseArgs([]string{"--priority=" + bad}); err == nil {
			t.Errorf("-p %s accepted", bad)
		}
	}

	opts, _ := parseArgs([]string{"-p", "err..warning", "-n", "2"})
	req := buildRequest(opts)
	// A server older than the range ignores its lower end: the client
	// filters again, so it must get every entry up to warning.
	if req.Limit != 0 {
		t.Errorf("wire limit %d with a range; an older server would cut before the client's filter", req.Limit)
	}
	var evs []*journal.Event
	for p := journal.Priority(0); p <= 7; p++ {
		evs = append(evs, &journal.Event{Ts: int64(p) + 1, Prio: p, Msg: "m"})
	}
	var got []journal.Priority
	for _, e := range clientSideFilter(evs, req) {
		got = append(got, e.Prio)
	}
	if len(got) != 2 || got[0] != 3 || got[1] != 4 {
		t.Errorf("kept priorities %v, want [3 4]", got)
	}
	// What a server applies.
	f := req.ToFilter()
	for p := journal.Priority(0); p <= 7; p++ {
		if want := p == 3 || p == 4; f.Match(&journal.Event{Ts: 1, Prio: p}) != want {
			t.Errorf("server filter on priority %d: %v, want %v", p, !want, want)
		}
	}
}
