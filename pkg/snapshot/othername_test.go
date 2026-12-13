package snapshot_test

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
	"github.com/sunlightlinux/slinit/pkg/snapshot"
)

// A snapshot written by a release in which x.service was a service of
// its own, beside x, has an entry for each; restored by one where
// x.service is another name of x, both reach the one record. The entry
// under the service's own name decides, whichever comes first in the
// file (the writer's order is a map's): applied both, x came up started
// and stop-pinned in one order and stopped in the other.
func TestRestoreTwoEntriesForOneService(t *testing.T) {
	own := snapshot.ServiceSnapshot{Name: "x", Activated: true}
	other := snapshot.ServiceSnapshot{Name: "x.service", PinnedStop: true}
	for _, entries := range [][]snapshot.ServiceSnapshot{{own, other}, {other, own}} {
		set := newSet()
		x := service.NewInternalService(set, "x")
		set.AddService(x)
		set.RegisterAlias("x.service", x)
		snap := &snapshot.Snapshot{Version: snapshot.CurrentVersion, Services: entries}
		n, err := snapshot.Restore(set, snap, nil)
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 || x.State() != service.StateStarted || x.IsStopPinned() {
			t.Errorf("entries %s, %s: %d applied, x %v, stop-pinned %v; want 1, STARTED, not pinned",
				entries[0].Name, entries[1].Name, n, x.State(), x.IsStopPinned())
		}
	}

	// Alone, the entry under the other name is the service's.
	set := newSet()
	x := service.NewInternalService(set, "x")
	set.AddService(x)
	set.RegisterAlias("x.service", x)
	snap := &snapshot.Snapshot{Version: snapshot.CurrentVersion,
		Services: []snapshot.ServiceSnapshot{{Name: "x.service", Activated: true}}}
	if n, err := snapshot.Restore(set, snap, nil); err != nil || n != 1 || x.State() != service.StateStarted {
		t.Errorf("the entry x.service alone: %d applied (%v), x %v; want 1, STARTED", n, err, x.State())
	}
}
