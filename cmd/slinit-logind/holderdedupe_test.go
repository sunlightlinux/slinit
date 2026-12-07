package main

import (
	"os"
	"testing"
)

// The lid re-check runs every second while the lid is shut, and each
// holder it asks about costs a read of every session record and of
// /proc/PID/cgroup. A thousand locks from one process are one holder:
// it is asked about once per check, not once per lock.
func TestHandleInhibitedByResolvesEachHolderOnce(t *testing.T) {
	m := &manager{inhibitors: newInhibitRegistry()}
	pid := uint32(os.Getpid())
	for i := 0; i < 1000; i++ {
		f, _, err := m.inhibitors.add("handle-lid-switch", "spam", "x", "block", 1000, pid)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
	}
	// A second holder, also in the background.
	f, _, err := m.inhibitors.add("handle-lid-switch", "other", "y", "block", 1000, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })

	calls := map[uint32]int{}
	orig := holderActive
	holderActive = func(in *inhibitor) bool { calls[in.PID]++; return false }
	t.Cleanup(func() { holderActive = orig })

	if in := m.handleInhibitedBy("handle-lid-switch"); in != nil {
		t.Fatalf("a background holder handles the switch: %+v", in)
	}
	if calls[pid] != 1 || calls[1] != 1 {
		t.Errorf("holders resolved %v times, want once each", calls)
	}

	// Active: the first of its locks is the answer, as before.
	holderActive = func(in *inhibitor) bool { calls[in.PID]++; return in.PID == 1 }
	if in := m.handleInhibitedBy("handle-lid-switch"); in == nil || in.Who != "other" {
		t.Errorf("active holder's lock not returned: %+v", in)
	}
}
