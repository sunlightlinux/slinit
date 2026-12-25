package main

import (
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// With nothing pressed the button loop sleeps to the next scan, and to a
// late one while uevents say what appears; it woke every second. A closed
// lid is still looked at again every second, and a stop ends the wait.
func TestButtonLoopRests(t *testing.T) {
	for _, c := range []struct {
		name       string
		live, shut bool
		want       time.Duration
	}{
		{"no uevents", false, false, 10 * time.Second},
		{"uevents", true, false, 5 * time.Minute},
		{"lid closed", true, true, time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			newFakeInput(t, 1, keyPower)
			buttonRescanEvery = 10 * time.Second
			asked := make(chan time.Duration, 100)
			real := pollButtons
			pollButtons = func(p []unix.PollFd, ms int) (int, error) {
				asked <- time.Duration(ms) * time.Millisecond
				return real(p, ms)
			}
			cfg := defaultButtonConfig()
			cfg.PowerKey, cfg.LidSwitch = actionSuspend, actionLock
			w, _ := watcherWithStub(t, cfg)
			w.m.ueventsLive.Store(c.live)
			w.lidShut = c.shut
			w.readLid = func() (bool, bool) { return c.shut, true }
			w.Start()
			got := <-asked
			begun := time.Now()
			w.Stop()
			select {
			case <-w.done:
			default:
				t.Error("still in its poll after Stop")
			}
			if c.want > time.Second && time.Since(begun) > c.want/2 {
				t.Error("Stop waited for the poll")
			}
			pollButtons = real
			if got > c.want || got < c.want*9/10 {
				t.Errorf("sleeps for %v, want %v", got, c.want)
			}
		})
	}
}
