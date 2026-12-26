package service

import (
	"os"
	"strings"
	"testing"
	"time"
)

func monoJob(t *testing.T, set *ServiceSet, name string) (*ScriptedService, func() int) {
	t.Helper()
	runs := t.TempDir() + "/runs"
	s := NewScriptedService(set, name)
	s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + runs})
	set.AddService(s)
	return s, func() int {
		b, _ := os.ReadFile(runs)
		return strings.Count(string(b), "\n")
	}
}

// endMono closes the timer, stops the services and waits until they have: a
// job that still ran wrote into the test's directory while it was removed.
func endMono(t *testing.T, set *ServiceSet, m *MonoStarter, services ...Service) {
	t.Helper()
	m.Close()
	for _, s := range services {
		set.StopService(s)
	}
	for _, s := range services {
		if got := waitState(t, s, StateStopped, 10*time.Second); got != StateStopped {
			t.Errorf("%s did not stop: %v", s.Name(), got)
		}
	}
}

func waitRuns(t *testing.T, n func() int, want int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for n() < want {
		if time.Now().After(deadline) {
			t.Fatalf("%d runs in %v, want %d", n(), within, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// start-on-boot-sec past already: once, at once, and not again.
func TestMonoBootSecOnce(t *testing.T) {
	set, logger := newTestSet()
	s, runs := monoJob(t, set, "boot")
	s.Record().SetStartOnMonotonic(time.Second, 0)
	m := NewMonoStarter(set, logger)
	m.bootTime = time.Now().Add(-time.Hour)
	defer endMono(t, set, m, s)
	m.Add(s)
	waitRuns(t, runs, 1, 2*time.Second)
	time.Sleep(1500 * time.Millisecond)
	if n := runs(); n != 1 {
		t.Errorf("start-on-boot-sec ran %d times, want once", n)
	}
	// Not yet due: nothing.
	s2, runs2 := monoJob(t, set, "boot-later")
	s2.Record().SetStartOnMonotonic(2*time.Hour, 0)
	defer set.StopService(s2)
	m.Add(s2)
	time.Sleep(300 * time.Millisecond)
	if runs2() != 0 {
		t.Error("ran an hour early")
	}
}

// start-on-unit-active-sec: a second after each start, again and
// again; with nothing to start from (never started) it waits for the
// first start, an operator's here.
func TestMonoUnitActiveSecRepeats(t *testing.T) {
	set, logger := newTestSet()
	s, runs := monoJob(t, set, "active")
	s.Record().SetStartOnMonotonic(0, time.Second)
	m := NewMonoStarter(set, logger)
	defer endMono(t, set, m, s)
	m.Add(s)
	time.Sleep(1300 * time.Millisecond)
	if runs() != 0 {
		t.Fatal("ran with no start to count from")
	}
	set.StartService(s) // the operator's first start
	waitRuns(t, runs, 3, 4*time.Second)
	if c := s.Record().RestartCount(); c != 0 {
		t.Errorf("reruns counted as %d restarts", c)
	}
}

// A slow job still coming up when its interval is past again: the last
// start the timer made counts, so it does not fire in a loop.
func TestMonoSlowJobNoLoop(t *testing.T) {
	set, logger := newTestSet()
	runs := t.TempDir() + "/runs"
	s := NewScriptedService(set, "slow")
	s.SetStartCommand([]string{"/bin/sh", "-c", "sleep 1.5; echo x >> " + runs})
	set.AddService(s)
	s.Record().SetStartOnMonotonic(0, 500*time.Millisecond)
	m := NewMonoStarter(set, logger)
	defer endMono(t, set, m, s)
	set.StartService(s)
	mustState(t, s, StateStarted, 3*time.Second)
	m.Add(s)
	time.Sleep(2 * time.Second)
	got := make(chan int)
	m.do(func() { got <- m.fires })
	if n := <-got; n > 5 {
		t.Errorf("%d elapses in 2s with a 0.5s interval and a 1.5s job: firing in a loop", n)
	}
}

// A reload (Remove, then Add) does not fire a start-on-boot-sec that
// has fired, as systemd disables a past OnBootSec= on reload.
func TestMonoBootSecNotAgainOnReload(t *testing.T) {
	set, logger := newTestSet()
	s, runs := monoJob(t, set, "boot-reload")
	s.Record().SetStartOnMonotonic(time.Second, 0)
	m := NewMonoStarter(set, logger)
	m.bootTime = time.Now().Add(-time.Hour)
	defer endMono(t, set, m, s)
	m.Add(s)
	waitRuns(t, runs, 1, 2*time.Second)
	set.StopService(s)
	mustState(t, s, StateStopped, 3*time.Second)
	m.Remove("boot-reload")
	m.Add(s)
	time.Sleep(700 * time.Millisecond)
	if n := runs(); n != 1 {
		t.Errorf("ran %d times across a reload, want once", n)
	}
}

// A type-change reload (OnServiceReplaced) moves the start listener to
// the new record: its starts still drive start-on-unit-active-sec.
func TestMonoReplaceMovesListener(t *testing.T) {
	set, logger := newTestSet()
	old := NewProcessService(set, "swap")
	old.SetCommand([]string{"/bin/sleep", "60"})
	old.Record().SetStartOnMonotonic(0, 500*time.Millisecond)
	set.AddService(old)
	m := NewMonoStarter(set, logger)
	m.Add(old)
	runs := t.TempDir() + "/runs"
	nu := NewScriptedService(set, "swap")
	nu.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + runs})
	nu.Record().SetStartOnMonotonic(0, 500*time.Millisecond)
	set.ReplaceService(old, nu)
	m.Replace(old, nu)
	defer endMono(t, set, m, nu)
	set.StartService(nu)
	waitRuns(t, func() int {
		b, _ := os.ReadFile(runs)
		return strings.Count(string(b), "\n")
	}, 3, 3*time.Second)
	got := make(chan bool)
	m.do(func() { got <- m.heard[old] })
	if <-got {
		t.Error("still listening to the replaced record")
	}
}

// A running process service is not fired at by start-on-unit-active-sec
// (no spinning, however short the interval); its stop makes it due.
func TestMonoUnitActiveWaitsForStop(t *testing.T) {
	set, logger := newTestSet()
	s := sleeper(set, "daemon")
	s.Record().SetStartOnMonotonic(0, 50*time.Millisecond)
	m := NewMonoStarter(set, logger)
	defer endMono(t, set, m, s)
	set.StartService(s)
	mustState(t, s, StateStarted, 3*time.Second)
	m.Add(s)
	time.Sleep(500 * time.Millisecond)
	fires := func() int {
		got := make(chan int)
		m.do(func() { got <- m.fires })
		return <-got
	}
	if n := fires(); n != 0 {
		t.Fatalf("%d elapses while the service ran", n)
	}
	// It is due at once, so STOPPED may last too short a time to be seen:
	// look for the new process.
	first := lockedPID(set, s)
	set.StopService(s)
	if waitForNewPID(set, s, first, 3*time.Second) == 0 {
		t.Errorf("not started again after its stop: %v", s.State())
	}
}

// start-on-calendar-fixed-random-delay holds for the monotonic timers
// too, as FixedRandomDelay= for every elapse: the delay is the stable
// one, never drawn.
func TestMonoFixedRandomDelay(t *testing.T) {
	withTimerHashInputs(t, []byte("0123456789abcdef0123456789abcdef\n"), 0, false)
	old := calendarJitter
	defer func() { calendarJitter = old }()
	drawn := make(chan struct{}, 1)
	calendarJitter = func(time.Duration) time.Duration {
		select {
		case drawn <- struct{}{}:
		default:
		}
		return 0
	}
	set, logger := newTestSet()
	s, runs := monoJob(t, set, "boot-fixed")
	s.Record().SetStartOnMonotonic(time.Second, 0)
	// A delay under a millisecond: the start is not held up.
	s.Record().SetStartOnCalendarRandomizedDelay(time.Millisecond)
	s.Record().SetStartOnCalendarFixedRandomDelay(true)
	m := NewMonoStarter(set, logger)
	m.bootTime = time.Now().Add(-time.Hour)
	defer endMono(t, set, m, s)
	m.Add(s)
	waitRuns(t, runs, 1, 2*time.Second)
	select {
	case <-drawn:
		t.Error("the fixed delay was drawn at random")
	default:
	}
}

// Several start-on-boot-sec: one start at each, the past ones together, and
// none of them again.
func TestMonoOnceAtEach(t *testing.T) {
	more := []time.Duration{20, 30}
	done := time.Duration(0)
	for _, want := range []time.Duration{10, 20, 30, 0} {
		next := onceNext(10, more, done)
		if next != want {
			t.Fatalf("after %d: next %d, want %d", done, next, want)
		}
		if next > 0 {
			done = onceDone(10, more, done, next)
		}
	}
	if d := onceDone(10, more, 0, 25); d != 20 {
		t.Errorf("at 25 the last passed is %d, want 20", d)
	}
	if d := onceDone(10, more, 0, 5); d != 0 {
		t.Errorf("at 5 one has passed: %d", d)
	}
	// A single one that has fired is over, whatever a reload made of it.
	if n := onceNext(50, nil, 10); n != 0 {
		t.Errorf("fires again at %d", n)
	}
	// Zero, unset: no time at all.
	if n, d := onceNext(0, nil, 0), onceDone(0, nil, 0, 99); n != 0 || d != 0 {
		t.Errorf("unset: next %d, done %d", n, d)
	}

	set, logger := newTestSet()
	s, runs := monoJob(t, set, "more")
	s.Record().SetStartOnMonotonic(time.Second, 0)
	s.Record().SetStartOnMore([]time.Duration{time.Hour + time.Second, 3 * time.Hour}, nil)
	m := NewMonoStarter(set, logger)
	m.bootTime = time.Now().Add(-time.Hour)
	defer endMono(t, set, m, s)
	m.Add(s)
	waitRuns(t, runs, 2, 10*time.Second)
	at := make(chan time.Time, 1)
	m.do(func() { next, _ := m.target("more"); at <- next })
	if next := <-at; !next.Equal(m.bootTime.Add(3 * time.Hour)) {
		t.Errorf("next at %v, want the third time", next)
	}
}
