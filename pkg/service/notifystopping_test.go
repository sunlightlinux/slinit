package service

import (
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// STOPPING=1 gives a service that is ending by itself its stop-timeout
// before runtime-max-sec or the watchdog may end it.
func TestNotifyStoppingPutsOffTheRunLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(s *ProcessService)
	}{
		{"runtime-max-sec", func(s *ProcessService) { s.Record().SetRuntimeMax(time.Hour) }},
		{"watchdog", func(s *ProcessService) { s.SetWatchdogTimeout(time.Hour) }},
	} {
		for _, stop := range []time.Duration{2 * time.Hour, time.Minute, 0} {
			t.Run(tc.name+"/"+stop.String(), func(t *testing.T) {
				set, _ := newTestSet()
				s := NewProcessService(set, "ending")
				s.SetCommand([]string{"/bin/sh", "-c", "echo >&3; exec sleep 300"})
				s.SetReadyNotification(3, "")
				s.SetStopTimeout(stop)
				tc.setup(s)
				set.AddService(s)
				set.StartService(s)
				mustReachState(t, s, StateStarted)
				// When each limit acts; zero for one that is off.
				limits := func() (max, wd time.Time) {
					set.queueMu.Lock()
					defer set.queueMu.Unlock()
					if s.runtimeMaxTimer != nil {
						max = s.runtimeMaxUntil
					}
					if s.watchdogStop != nil {
						wd = monoTime(s.watchdogKick.Load()).Add(s.watchdogTimeout)
					}
					return max, wd
				}
				max0, wd0 := limits()
				if max0.IsZero() == wd0.IsZero() {
					t.Fatalf("want one limit armed: %v, %v", max0, wd0)
				}
				before := time.Now()
				s.Record().handleNotify(process.ParseNotifyMessage([]byte("STOPPING=1")), nil)
				max1, wd1 := limits()
				was, is := max0, max1
				if was.IsZero() {
					was, is = wd0, wd1
				}
				switch {
				case stop == 0:
					if !is.IsZero() {
						t.Errorf("stop-timeout = 0: still acts at %v", is)
					}
				case stop < time.Hour:
					if !is.Equal(was) {
						t.Errorf("moved from %v to %v by a shorter stop-timeout", was, is)
					}
				case is.Before(before.Add(stop).Add(-time.Second)):
					t.Errorf("acts at %v, want stop-timeout from now (%v)", is, before.Add(stop))
				}
				if s.State() != StateStarted {
					t.Errorf("state %v", s.State())
				}
				set.queueMu.Lock()
				s.Record().forceStop = true
				set.queueMu.Unlock()
				s.SetStopTimeout(10 * time.Second)
				set.StopService(s)
				mustReachState(t, s, StateStopped)
			})
		}
	}
}
