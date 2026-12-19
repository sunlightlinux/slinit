package service

import (
	"sync/atomic"
	"testing"
	"time"
)

// A time zone change whose file slinit has no descriptor to read is
// followed once it has one: no second event comes for it.
func TestZoneChangeDuringShortage(t *testing.T) {
	swapVar(t, &zoneRetryDelay, time.Millisecond)
	var changed atomic.Bool
	fail := failTimes(3)
	load := func() (*time.Location, []byte, error) {
		if !changed.Load() {
			return time.UTC, []byte("old"), nil
		}
		if err := fail(); err != nil {
			return nil, nil, err
		}
		return time.FixedZone("new", 3600), []byte("new"), nil
	}
	zones := newFakeSource()
	w := newClockWatcher(&testLogger{}, nil, zones, load)
	defer w.Close()
	got := make(chan string, 1)
	w.Subscribe(func(zone *time.Location) { got <- zone.String() })
	changed.Store(true)
	w.Run()
	zones.ch <- true
	select {
	case z := <-got:
		if z != "new" {
			t.Errorf("zone %q, want the new one", z)
		}
	case <-time.After(20 * time.Second):
		t.Error("the change was not followed")
	}
}
