package snapshot_test

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
	"github.com/sunlightlinux/slinit/pkg/snapshot"
)

// A snapshot written by a release in which x.service was a service of
// its own, beside x, has an entry for each, and each is something the
// operator did (only such services are captured). Restored by a release
// where x.service is another name of x, both reach the one record, and
// the two are merged: activated or triggered if either was, stop-pinned
// if either was (the stop pin wins, as within one entry), start-pinned
// if either was and neither is stop-pinned. Applied one after the
// other, the result followed the order of the file, which is the order
// of the writer's map.
func TestRestoreMergesTwoEntriesForOneService(t *testing.T) {
	type S = snapshot.ServiceSnapshot
	for _, tc := range []struct {
		what                                    string
		own, other                              S
		started, pinStart, pinStop, isTriggered bool
	}{
		{"activated under one, stop-pinned under the other",
			S{Activated: true}, S{PinnedStop: true}, false, false, true, false},
		{"activated under one, start-pinned under the other",
			S{Activated: true}, S{PinnedStart: true}, true, true, false, false},
		{"start-pinned and activated under one, stop-pinned under the other",
			S{Activated: true, PinnedStart: true}, S{PinnedStop: true}, false, false, true, false},
		{"triggered under one, activated under the other",
			S{Triggered: true}, S{Activated: true}, true, false, false, true},
	} {
		tc.own.Name, tc.other.Name = "x", "x.service"
		for _, entries := range [][]S{{tc.own, tc.other}, {tc.other, tc.own}} {
			set := newSet()
			// A triggered service only where a trigger is restored:
			// without one it waits in STARTING.
			var x service.Service = service.NewInternalService(set, "x")
			ts := service.NewTriggeredService(set, "x")
			if tc.isTriggered {
				x = ts
			}
			set.AddService(x)
			set.RegisterAlias("x.service", x)
			snap := &snapshot.Snapshot{Version: snapshot.CurrentVersion, Services: entries}
			n, err := snapshot.Restore(set, snap, nil)
			if err != nil {
				t.Fatal(err)
			}
			started := x.State() == service.StateStarted
			if n != 1 || started != tc.started || x.Record().IsExplicitlyStartPinned() != tc.pinStart ||
				x.Record().IsStopPinned() != tc.pinStop || ts.IsTriggered() != tc.isTriggered {
				t.Errorf("%s (%s first): %d applied, started %v, start-pinned %v, stop-pinned %v, triggered %v; want 1, %v, %v, %v, %v",
					tc.what, entries[0].Name, n, started, x.Record().IsExplicitlyStartPinned(), x.Record().IsStopPinned(), ts.IsTriggered(),
					tc.started, tc.pinStart, tc.pinStop, tc.isTriggered)
			}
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
