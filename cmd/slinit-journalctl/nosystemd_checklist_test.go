// Regression tests derived from the systemd bug list on nosystemd.org.
// See pkg/journal/nosystemd_checklist_test.go for the rationale.
package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// buildJSONL renders n events numbered 0..n-1, oldest first, as the
// on-disk JSONL a journal file holds.
func buildJSONL(t *testing.T, n int) string {
	t.Helper()
	var sb strings.Builder
	for i := 0; i < n; i++ {
		evt := &journal.Event{
			Msg:  fmt.Sprintf("entry-%02d", i),
			Prio: journal.PriorityInfo,
			Ts:   int64(i + 1),
		}
		line, err := evt.MarshalJSONL()
		if err != nil {
			t.Fatalf("MarshalJSONL: %v", err)
		}
		sb.Write(line)
		if !strings.HasSuffix(string(line), "\n") {
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

func msgs(events []*journal.Event) []string {
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = e.Msg
	}
	return out
}

// systemd#1596: `journalctl -r -n N` processed the two flags in the
// wrong order, so it returned the wrong N entries rather than the N
// newest shown newest-first.
// https://github.com/systemd/systemd/issues/1596
//
// The contract: -n N selects the N *newest* matches (tail semantics),
// and -r only changes the order they are printed in. Getting this
// backwards — limiting from the head, then reversing — silently hands
// the operator the oldest entries when they asked for the latest, which
// is exactly the case where they are debugging something that just
// happened.
func TestLimitSelectsNewestThenReverseOnlyReorders_systemd1596(t *testing.T) {
	const total, limit = 10, 3
	all := journal.QueryFilter{MinPriority: -1}

	events, err := readJSONLFile(strings.NewReader(buildJSONL(t, total)), all, limit)
	if err != nil {
		t.Fatalf("readJSONLFile: %v", err)
	}
	if len(events) != limit {
		t.Fatalf("-n %d returned %d entries: %v", limit, len(events), msgs(events))
	}

	// The newest `limit` entries, still oldest-first.
	want := []string{"entry-07", "entry-08", "entry-09"}
	got := msgs(events)
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("-n %d selected the wrong entries:\n got %v\nwant %v\n"+
				"(selecting from the head instead of the tail is systemd#1596)",
				limit, got, want)
		}
	}

	// -r reverses that selection; it must not change *which* entries.
	for i, j := 0, len(events)-1; i < j; i, j = i+1, j-1 {
		events[i], events[j] = events[j], events[i]
	}
	wantRev := []string{"entry-09", "entry-08", "entry-07"}
	gotRev := msgs(events)
	for i := range wantRev {
		if gotRev[i] != wantRev[i] {
			t.Errorf("-r did not simply reverse the selection:\n got %v\nwant %v",
				gotRev, wantRev)
		}
	}
}

// -n larger than the number of matches returns everything, in order,
// rather than padding or erroring.
func TestLimitLargerThanMatchCount_systemd1596(t *testing.T) {
	all := journal.QueryFilter{MinPriority: -1}
	events, err := readJSONLFile(strings.NewReader(buildJSONL(t, 3)), all, 100)
	if err != nil {
		t.Fatalf("readJSONLFile: %v", err)
	}
	want := []string{"entry-00", "entry-01", "entry-02"}
	got := msgs(events)
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got %v, want %v", got, want)
			break
		}
	}
}

// systemd#2460: "Showing status of service via systemctl is slow
// (>10s) if disk journal is used". Asking for a service's last few log
// lines should not cost anything like the size of the journal.
// https://github.com/systemd/systemd/issues/2460
//
// `slinitctl status` does not have this bug, and not because of
// anything in this file: it runs `slinit-journalctl -u NAME -n 10`
// with no --file, which asks PID 1 over the control socket and is
// answered from the in-memory ring (pkg/journal, DefaultBufferCap
// events). That cost is bounded by the ring, whatever the size of the
// journal on disk, and there is no fallback to reading files.
//
// What does grow with journal size is the explicit file path —
// --file, --directory, and -b for a past boot — where readJSONLFile is
// a linear scan keeping the last N, at roughly 5 ms per megabyte. An
// operator asking to read a file gets a file read; the .idx companion
// does not shortcut it, since IdxReader bisects by timestamp and "last
// N entries of unit X" can be anywhere in the file.
//
// This test guards that file path against going super-linear, not its
// absolute speed. An absolute ceiling flaked: 46 ms alone on a 12-core
// box became 1.2 s under -race and 5.5 s under `go test -race ./...`,
// with nothing wrong in the code. So it times the same tail read on n
// and 4n entries (best of three each, to shed scheduler noise) and
// checks the ratio: linear gives ~4, quadratic ~16. Slowdowns from the
// race detector or a loaded box scale both sides and cancel out. A
// dropped early trim is TestTailReadKeepsMemoryFlat's job.
func TestTailReadDoesNotDegradeToSystemdLatency_systemd2460(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates a ~10 MB journal")
	}
	const small, large = 25000, 100000 // ~1.2 MB and ~5 MB of JSONL

	tailTime := func(n int) time.Duration {
		data := buildJSONL(t, n)
		best := time.Duration(1<<63 - 1)
		for run := 0; run < 3; run++ {
			start := time.Now()
			events, err := readJSONLFile(strings.NewReader(data),
				journal.QueryFilter{MinPriority: -1}, 10)
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("readJSONLFile: %v", err)
			}
			if len(events) != 10 {
				t.Fatalf("tail-10 returned %d entries", len(events))
			}
			if events[9].Msg == "" {
				t.Fatal("tail returned empty entries")
			}
			best = min(best, elapsed)
		}
		t.Logf("tail-10 of %d entries (%d bytes): best %v", n, len(data), best)
		return best
	}

	tSmall, tLarge := tailTime(small), tailTime(large)
	ratio := float64(tLarge) / float64(tSmall)
	t.Logf("4x the entries cost %.1fx the time", ratio)
	if ratio > 10 {
		t.Errorf("tail-10 of 4x the entries took %.1fx as long (%v vs %v) — "+
			"the scan has stopped being linear, which is systemd#2460 "+
			"territory", ratio, tLarge, tSmall)
	}
}

// The early trim is what keeps the scan's memory flat: readJSONLFile
// must not accumulate the whole journal and slice at the end. A
// regression there would not show up as wrong output, only as a daemon
// that falls over on a big file.
func TestTailReadKeepsMemoryFlat_systemd2460(t *testing.T) {
	all := journal.QueryFilter{MinPriority: -1}
	events, err := readJSONLFile(strings.NewReader(buildJSONL(t, 5000)), all, 3)
	if err != nil {
		t.Fatalf("readJSONLFile: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("got %d entries, want 3", len(events))
	}
	if cap(events) > 64 {
		t.Errorf("tail-3 returned a slice with capacity %d — the reader is "+
			"accumulating the whole journal before trimming", cap(events))
	}
}

// -n 1 is the operator's "what just happened" call and must give the
// single newest entry.
func TestLimitOneIsTheNewest_systemd1596(t *testing.T) {
	all := journal.QueryFilter{MinPriority: -1}
	events, err := readJSONLFile(strings.NewReader(buildJSONL(t, 10)), all, 1)
	if err != nil {
		t.Fatalf("readJSONLFile: %v", err)
	}
	if len(events) != 1 || events[0].Msg != "entry-09" {
		t.Errorf("-n 1 gave %v, want [entry-09]", msgs(events))
	}
}
