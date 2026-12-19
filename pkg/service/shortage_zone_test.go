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

// A retry that read the file before another change does not bring the old
// zone back, and one retry is armed however many events came.
func TestZoneRetryDoesNotUndoALaterChange(t *testing.T) {
	swapVar(t, &zoneRetryDelay, time.Millisecond)
	reading, goOn := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	load := func() (*time.Location, []byte, error) {
		switch calls.Add(1) {
		case 1: // newClockWatcher
			return time.UTC, []byte("old"), nil
		case 2:
			return nil, nil, failTimes(1)()
		case 3: // the retry
			close(reading)
			<-goOn
			return time.FixedZone("first", 3600), []byte("first"), nil
		}
		return time.FixedZone("second", 7200), []byte("second"), nil
	}
	w := newClockWatcher(&testLogger{}, nil, newFakeSource(), load)
	defer w.Close()
	got := make(chan string, 2)
	w.Subscribe(func(zone *time.Location) { got <- zone.String() })
	w.zoneChanged()
	<-reading
	later := make(chan struct{})
	go func() { w.zoneChanged(); close(later) }()
	select {
	case <-later: // it did not wait for the read under way
	case <-time.After(50 * time.Millisecond):
	}
	close(goOn)
	<-later
	if a, b := <-got, <-got; b != "second" {
		t.Errorf("zones %s, then %s; want the last change last", a, b)
	}
}
