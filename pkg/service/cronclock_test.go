package service

import (
	"testing"
	"time"
)

// A cron-calendar loop waits on a Go timer, which counts on the
// monotonic clock; a wall-clock step or a zone change must wake it so
// the next time is reckoned again.
func TestCronWaitWakesOnClockChange(t *testing.T) {
	cr := &CronRunner{stopCh: make(chan struct{})}
	res := make(chan wallWait, 1)
	go func() { res <- cr.sleepUntilWall(time.Now().Add(time.Hour), wallClockChange(), nil) }()
	time.Sleep(20 * time.Millisecond)
	WallClockChanged(nil)
	select {
	case got := <-res:
		if got != wallChanged {
			t.Fatalf("got %v, want wallChanged", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("an hour-long wait was not woken by a clock change")
	}

	go func() { res <- cr.sleepUntilWall(time.Now().Add(time.Hour), wallClockChange(), nil) }()
	time.Sleep(20 * time.Millisecond)
	close(cr.stopCh)
	if got := <-res; got != wallStop {
		t.Fatalf("got %v after stop, want wallStop", got)
	}
	if got := cr.sleepUntilWall(time.Now().Add(-time.Second), wallClockChange(), nil); got != wallElapsed {
		t.Fatalf("a past time: got %v, want wallElapsed", got)
	}
}

// wallNow reckons in the zone last reported.
func TestWallNowFollowsTheReportedZone(t *testing.T) {
	t.Cleanup(func() {
		wallClock.Lock()
		wallClock.zone = nil
		wallClock.Unlock()
	})
	zone := time.FixedZone("TEST+5", 5*3600)
	WallClockChanged(zone)
	if got := wallNow().Location(); got != zone {
		t.Fatalf("wallNow in %v, want %v", got, zone)
	}
}

// A change between taking the channel and waiting is not lost: the
// loop takes the channel before it reads the time.
func TestCronWaitSeesAChangeBeforeTheWait(t *testing.T) {
	cr := &CronRunner{stopCh: make(chan struct{})}
	ch := wallClockChange()
	WallClockChanged(nil)
	if got := cr.sleepUntilWall(time.Now().Add(time.Hour), ch, nil); got != wallChanged {
		t.Fatalf("got %v, want wallChanged", got)
	}
}

// The recorded run has the offset it was written with; the time missed
// since is reckoned in the zone in force.
func TestCronCatchUpZone(t *testing.T) {
	t.Cleanup(func() {
		wallClock.Lock()
		wallClock.zone = nil
		wallClock.Unlock()
	})
	zone := time.FixedZone("TEST+5", 5*3600)
	WallClockChanged(zone)
	cr := &CronRunner{
		calendar: mustParse(t, "03:00"),
		lastRun:  time.Date(2026, 1, 10, 3, 0, 0, 0, time.FixedZone("", 2*3600)),
	}
	if got, want := cr.nextAfterLastRun(), time.Date(2026, 1, 11, 3, 0, 0, 0, zone); !got.Equal(want) {
		t.Errorf("next after the recorded run: %v, want %v", got, want)
	}
}
