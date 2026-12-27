package service

import (
	"os"
	"path/filepath"
	"syscall"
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
						wd = s.watchdogDue(s.watchdogTimeout)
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

// sdStarting is an sd-notify service whose process runs and has yet to say
// READY=1.
func sdStarting(t *testing.T, watchdog, runtimeMax, stop time.Duration) (*ServiceSet, *ProcessService) {
	t.Helper()
	set, _ := newTestSet()
	s := NewProcessService(set, "sd")
	s.SetReadyNotificationSD(true)
	s.SetWatchdogTimeout(watchdog)
	s.Record().SetRuntimeMax(runtimeMax)
	s.SetStopTimeout(stop)
	set.AddService(s)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	set.queueMu.Lock()
	s.desired.Store(StateStarted) // else it stops by itself once up
	s.state.Store(StateStarting)
	s.readyPipeRead, s.readyCh = pr, make(chan bool, 1)
	s.setSDPipe(pw)
	s.pid = 1 << 29 // no process has it
	set.queueMu.Unlock()
	t.Cleanup(func() {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		s.cancelRuntimeMaxTimer()
		s.stopWatchdogWatcherLocked()
		s.closeReadyPipe()
		s.pid = 0
	})
	return set, s
}

// A keepalive does not take back what STOPPING=1 or EXTEND_TIMEOUT_USEC=
// gave, be it in the same message or later.
func TestKeepaliveKeepsTheExtension(t *testing.T) {
	for _, msgs := range [][]string{
		{"WATCHDOG=1\nSTOPPING=1"},
		{"STOPPING=1", "WATCHDOG=1"},
		{"WATCHDOG=1\nEXTEND_TIMEOUT_USEC=3600000000"},
		{"EXTEND_TIMEOUT_USEC=3600000000", "WATCHDOG=1"},
		{"STOPPING=1", "WATCHDOG_USEC=30000000"},
	} {
		set, s := sdStarting(t, time.Minute, 0, time.Hour)
		say := func(m string) { s.Record().handleNotify(process.ParseNotifyMessage([]byte(m)), nil) }
		say("READY=1")
		if _, err := s.readyPipeRead.Read(make([]byte, 1)); err != nil { // the monitor
			t.Fatal(err)
		}
		s.handleReadyNotification(true)
		armed := s.watchdogKick.Load()
		for _, m := range msgs {
			say(m)
		}
		waitUntil(t, "the keepalive", func() bool { return s.watchdogKick.Load() != armed })
		set.queueMu.Lock()
		left := time.Until(s.watchdogDue(time.Minute))
		running := s.watchdogStop != nil
		set.queueMu.Unlock()
		if left < 59*time.Minute || !running {
			t.Errorf("%q: the watchdog acts in %v (runs: %v), want an hour", msgs, left, running)
		}
	}
}

// The watchdog does not act while the extension lasts, and does after it.
func TestWatchdogActsAfterTheExtension(t *testing.T) {
	set, s := sdStarting(t, time.Millisecond, 0, 0)
	s.Record().handleNotify(process.ParseNotifyMessage([]byte("READY=1")), nil)
	if _, err := s.readyPipeRead.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	// Counted before the watcher runs: once the lock is released it may
	// act before this goroutine is run again.
	before := set.WatchdogMisses()
	set.queueMu.Lock() // a miss waits for it
	s.state.Store(StateStarted)
	s.readyCh = nil
	s.startWatchdogWatcher()
	until := time.Now().Add(300 * time.Millisecond)
	s.extendRunLocked(until)
	done := s.watchdogDone
	set.queueMu.Unlock()
	<-done
	if time.Now().Before(until) {
		t.Error("acted before the end of the extension")
	}
	if set.WatchdogMisses() == before {
		t.Error("no watchdog miss")
	}
}

// STOPPING=1 right after READY=1, before slinit has acted on that, counts.
func TestNotifyStoppingRightAfterReady(t *testing.T) {
	for _, msgs := range [][]string{{"READY=1", "STOPPING=1"}, {"READY=1\nSTOPPING=1"}, {"STOPPING=1", "READY=1"}} {
		for _, stop := range []time.Duration{time.Hour, 0} {
			set, s := sdStarting(t, time.Minute, time.Minute, stop)
			for _, m := range msgs {
				s.Record().handleNotify(process.ParseNotifyMessage([]byte(m)), nil)
			}
			s.handleReadyNotification(true)
			set.queueMu.Lock()
			max, wd := time.Until(s.runtimeMaxUntil), time.Until(s.watchdogDue(time.Minute))
			off := s.runtimeMaxTimer == nil && s.watchdogStop == nil
			set.queueMu.Unlock()
			switch {
			case msgs[0] == "STOPPING=1": // not up yet, as in systemd
				if off || max > time.Minute || wd > time.Minute {
					t.Errorf("%q: off %v, limits in %v and %v", msgs, off, max, wd)
				}
			case stop == 0:
				if !off {
					t.Errorf("%q, stop-timeout = 0: the limits are still armed", msgs)
				}
			case max < 59*time.Minute || wd < 59*time.Minute:
				t.Errorf("%q: runtime-max in %v, watchdog in %v; want an hour", msgs, max, wd)
			}
		}
	}
}

// With stop-timeout = 0 STOPPING=1 takes the limits off the process that
// sent it, not off the one launched after it in a service that stays up.
func TestNotifyStoppingIsForOneProcess(t *testing.T) {
	armed := func(set *ServiceSet, s *ProcessService) bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return s.runtimeMaxTimer != nil && time.Until(s.runtimeMaxUntil) > 59*time.Minute
	}
	end := func(t *testing.T, set *ServiceSet, s *ProcessService) (next func() bool) {
		pid := lockedPID(set, s)
		s.Record().handleNotify(process.ParseNotifyMessage([]byte("STOPPING=1")), nil)
		if armed(set, s) {
			t.Error("STOPPING=1 left runtime-max-sec armed")
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
		return func() bool { p := lockedPID(set, s); return p > 0 && p != pid }
	}
	t.Run("smooth-recovery", func(t *testing.T) {
		set, _ := newTestSet()
		s := NewProcessService(set, "again")
		s.SetCommand([]string{"/bin/sh", "-c", "echo >&3; exec sleep 300"})
		s.SetReadyNotification(3, "")
		s.SetWatchdogTimeout(time.Hour)
		s.SetSmoothRecovery(true)
		s.SetRestartDelay(0)
		s.SetStopTimeout(0)
		s.Record().SetRuntimeMax(time.Hour)
		set.AddService(s)
		set.StartService(s)
		mustReachState(t, s, StateStarted)
		s.Record().handleNotify(process.ParseNotifyMessage([]byte("EXTEND_TIMEOUT_USEC=10800000000")), nil)
		waitUntil(t, "the recovery", end(t, set, s))
		if !armed(set, s) {
			t.Error("the process launched after it has no runtime-max-sec")
		}
		waitUntil(t, "its watchdog", func() bool {
			set.queueMu.Lock()
			defer set.queueMu.Unlock()
			return s.watchdogStop != nil
		})
		if left := time.Until(s.watchdogDue(time.Hour)); left > time.Hour {
			t.Errorf("its watchdog acts in %v, with the extension of the one before", left)
		}
		s.SetStopTimeout(10 * time.Second)
		set.StopService(s)
		mustReachState(t, s, StateStopped)
	})
	t.Run("on-demand", func(t *testing.T) {
		sock := filepath.Join(t.TempDir(), "od.sock")
		set, _ := newTestSet()
		s := newOnDemand(t, set, "od", sock, []string{"/bin/sleep", "300"})
		s.SetStopTimeout(0)
		s.Record().SetRuntimeMax(time.Hour)
		launchOnDemandFor(t, set, s, sock)
		// The client still waits: it is launched again at once.
		waitUntil(t, "the next launch", end(t, set, s))
		if !armed(set, s) {
			t.Error("the process launched after it has no runtime-max-sec")
		}
		s.SetStopTimeout(10 * time.Second)
		stopAndWait(t, set, s)
	})
}

// A service that closes its watchdog pipe on its way down has the rest of
// its stop-timeout all the same, and no more than that.
func TestNotifyStoppingThenWatchdogPipeClosed(t *testing.T) {
	old := watchdogEOFGrace
	watchdogEOFGrace = time.Millisecond
	set, s := sdStarting(t, time.Hour, 0, 300*time.Millisecond)
	set.queueMu.Lock()
	s.state.Store(StateStarted)
	s.readyCh = nil
	s.startWatchdogWatcher()
	done := s.watchdogDone
	set.queueMu.Unlock()
	defer func() {
		set.queueMu.Lock()
		s.stopWatchdogWatcherLocked()
		set.queueMu.Unlock()
		<-done
		watchdogEOFGrace = old
	}()
	began := time.Now()
	s.Record().handleNotify(process.ParseNotifyMessage([]byte("STOPPING=1")), nil)
	s.setSDPipe(nil) // the last write end
	waitUntil(t, "the watchdog to act", func() bool { return set.WatchdogMisses() > 0 })
	if d := time.Since(began); d < 300*time.Millisecond {
		t.Errorf("acted %v after STOPPING=1, want its stop-timeout first", d)
	}
}
