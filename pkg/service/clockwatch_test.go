package service

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// fakeClock is the wall clock a CalendarStarter reads in these tests,
// stepped at will.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeClock) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

func (f *fakeClock) set(t time.Time) {
	f.mu.Lock()
	f.t = t
	f.mu.Unlock()
}

// A step forward over the time a timer waits for starts the service at
// once, rather than when the monotonic count the timer was armed with
// runs out (an hour here).
func TestCalendarStarterFollowsAStepForward(t *testing.T) {
	set, logger := newTestSet()
	s := sleeper(set, "c")
	if err := s.Record().SetStartOnCalendar("*-*-* 03:00:00"); err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{t: time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)}
	cs := NewCalendarStarter(set, logger)
	cs.now = clk.now
	defer cs.Close()
	defer set.StopService(s)
	cs.Add(s)
	time.Sleep(100 * time.Millisecond)
	if st := s.State(); st != StateStopped {
		t.Fatalf("%v before the step", st)
	}
	clk.set(time.Date(2026, 12, 2, 3, 0, 5, 0, time.UTC))
	cs.ClockChanged(nil)
	if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("%v after the clock was stepped past 03:00, want started", got)
	}
	// And armed for the next day, once.
	cs.mu.Lock()
	next := cs.nominal["c"]
	cs.mu.Unlock()
	if want := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC); !next.Equal(want) {
		t.Errorf("next %v, want %v", next, want)
	}
}

// A step back names the times again from the new now, as systemd does:
// armed at 10:00 for tomorrow's 03:00, stepped back to yesterday 23:00,
// the timer waits for today's 03:00.
func TestCalendarStarterFollowsAStepBack(t *testing.T) {
	set, logger := newTestSet()
	s := sleeper(set, "c")
	s.Record().SetStartOnCalendar("*-*-* 03:00:00")
	clk := &fakeClock{t: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	cs := NewCalendarStarter(set, logger)
	cs.now = clk.now
	defer cs.Close()
	cs.Add(s)
	cs.mu.Lock()
	before := cs.nominal["c"]
	cs.mu.Unlock()
	if want := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC); !before.Equal(want) {
		t.Fatalf("armed for %v, want %v", before, want)
	}
	clk.set(time.Date(2026, 12, 1, 23, 0, 0, 0, time.UTC))
	cs.ClockChanged(nil)
	cs.mu.Lock()
	after := cs.nominal["c"]
	cs.mu.Unlock()
	if want := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC); !after.Equal(want) {
		t.Errorf("after the step back armed for %v, want %v", after, want)
	}
	if st := s.State(); st != StateStopped {
		t.Errorf("%v: a step back started the service", st)
	}
}

// A time zone change names the same wall time in the new zone: 03:00
// at UTC+2 is 01:00 UTC.
func TestCalendarStarterFollowsAZoneChange(t *testing.T) {
	set, logger := newTestSet()
	s := sleeper(set, "c")
	s.Record().SetStartOnCalendar("*-*-* 03:00:00")
	instant := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	cs := NewCalendarStarter(set, logger)
	cs.now = func() time.Time { return instant.In(cs.zone.Load()) }
	cs.zone.Store(time.UTC)
	defer cs.Close()
	cs.Add(s)
	plus2 := time.FixedZone("UTC+2", 2*3600)
	cs.ClockChanged(plus2)
	cs.mu.Lock()
	next := cs.nominal["c"]
	cs.mu.Unlock()
	if want := time.Date(2026, 12, 3, 1, 0, 0, 0, time.UTC); !next.Equal(want) {
		t.Errorf("after the zone change armed for %v (%v UTC), want %v", next, next.UTC(), want)
	}
	if cs.now().Location() != plus2 {
		t.Errorf("reckons in %v, want the new zone", cs.now().Location())
	}
}

// A catch-up waiting to start the service at once is left alone, and a
// removed timer is not armed again.
func TestCalendarStarterClockChangeLeavesOthersAlone(t *testing.T) {
	set, logger := newTestSet()
	s := sleeper(set, "c")
	s.Record().SetStartOnCalendar("*-*-* 03:00:00")
	clk := &fakeClock{t: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	cs := NewCalendarStarter(set, logger)
	cs.now = clk.now
	defer cs.Close()
	cs.Add(s)
	cs.Remove("c")
	clk.set(time.Date(2026, 12, 3, 4, 0, 0, 0, time.UTC))
	cs.ClockChanged(nil)
	cs.mu.Lock()
	n := len(cs.timers)
	cs.mu.Unlock()
	if n != 0 {
		t.Errorf("%d timers after a removed one met a clock change", n)
	}
	time.Sleep(100 * time.Millisecond)
	if st := s.State(); st != StateStopped {
		t.Errorf("%v: a removed timer fired", st)
	}
}

// Clock changes racing with fires and re-arms (go test -race).
func TestCalendarStarterClockChangeRace(t *testing.T) {
	set, logger := newTestSet()
	var svcs []Service
	for _, n := range []string{"a", "b", "c"} {
		s := sleeper(set, n)
		s.Record().SetStartOnCalendar("*-*-* *:*:*")
		svcs = append(svcs, s)
	}
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	for _, s := range svcs {
		cs.Add(s)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			cs.ClockChanged(nil)
			if i%50 == 0 {
				cs.ClockChanged(time.FixedZone("x", i*60))
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	for i := 0; i < 20; i++ {
		cs.Add(svcs[i%3])
		time.Sleep(20 * time.Millisecond)
	}
	<-done
	for _, s := range svcs {
		set.StopService(s)
	}
}

// fakeSource stands in for the timerfd and the inotify watch.
type fakeSource struct {
	ch     chan bool
	closed chan struct{}
	once   sync.Once
}

func newFakeSource() *fakeSource {
	return &fakeSource{ch: make(chan bool), closed: make(chan struct{})}
}

func (f *fakeSource) Wait() (bool, error) {
	select {
	case v := <-f.ch:
		return v, nil
	case <-f.closed:
		return false, nil
	}
}

func (f *fakeSource) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

// A step reaches the subscribers with the zone unchanged; a zone change
// with the zone read again, and only when the file holds another; a
// file being replaced (missing for a moment) changes nothing.
func TestClockWatcherDispatch(t *testing.T) {
	_, logger := newTestSet()
	steps, zones := newFakeSource(), newFakeSource()
	plus2 := time.FixedZone("UTC+2", 2*3600)
	var mu sync.Mutex
	data, missing := []byte("zone-a"), false
	load := func() (*time.Location, []byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if missing {
			return nil, nil, os.ErrNotExist
		}
		return plus2, data, nil
	}
	w := newClockWatcher(logger, steps, zones, load)
	got := make(chan *time.Location, 10)
	w.Subscribe(func(z *time.Location) { got <- z })
	w.Run()
	defer w.Close()

	expect := func(what string, want *time.Location) {
		t.Helper()
		select {
		case z := <-got:
			if z != want {
				t.Errorf("%s: zone %v, want %v", what, z, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: no dispatch", what)
		}
	}
	none := func(what string) {
		t.Helper()
		select {
		case z := <-got:
			t.Errorf("%s: dispatched (%v)", what, z)
		case <-time.After(100 * time.Millisecond):
		}
	}

	steps.ch <- true
	expect("step", time.Local)
	zones.ch <- true
	none("zone file unchanged")
	mu.Lock()
	missing = true
	mu.Unlock()
	zones.ch <- true
	none("zone file missing")
	mu.Lock()
	missing, data = false, []byte("zone-b")
	mu.Unlock()
	zones.ch <- true
	expect("zone change", plus2)
	steps.ch <- true
	expect("step after the zone change", plus2)
}

// SubscribeEvents tells a step from a zone change.
func TestClockWatcherEventKinds(t *testing.T) {
	_, logger := newTestSet()
	steps, zones := newFakeSource(), newFakeSource()
	data := []byte("zone-a")
	w := newClockWatcher(logger, steps, zones, func() (*time.Location, []byte, error) {
		return time.UTC, data, nil
	})
	got := make(chan ClockEvent, 4)
	w.SubscribeEvents(func(_ *time.Location, ev ClockEvent) { got <- ev })
	w.Run()
	defer w.Close()
	expect := func(want ClockEvent) {
		t.Helper()
		select {
		case ev := <-got:
			if ev != want {
				t.Errorf("event %v, want %v", ev, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no dispatch")
		}
	}
	steps.ch <- true
	expect(ClockStepped)
	data = []byte("zone-b") // read by the watcher's goroutine after the send
	zones.ch <- true
	expect(ClockZoneChanged)
}

// Close ends Run's goroutines, also with nothing ever reported.
func TestClockWatcherClose(t *testing.T) {
	_, logger := newTestSet()
	w := newClockWatcher(logger, newFakeSource(), newFakeSource(), func() (*time.Location, []byte, error) {
		return time.UTC, nil, nil
	})
	w.Run()
	done := make(chan struct{})
	go func() { w.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not return")
	}
}

// What a read of the timerfd returned: ECANCELED is a step, reported
// after the timer was armed again; a closed file ends; an expiry is an
// error, as is a failed re-arm.
func TestTimerfdResult(t *testing.T) {
	rearmed := 0
	ok := func() error { rearmed++; return nil }
	if stepped, err := timerfdResult(&os.PathError{Op: "read", Path: "timerfd", Err: unix.ECANCELED}, ok); !stepped || err != nil || rearmed != 1 {
		t.Errorf("ECANCELED: %v %v, re-armed %d", stepped, err, rearmed)
	}
	if stepped, err := timerfdResult(os.ErrClosed, ok); stepped || err != nil {
		t.Errorf("closed: %v %v", stepped, err)
	}
	if _, err := timerfdResult(nil, ok); err == nil {
		t.Error("an expiry is not an error")
	}
	bad := errors.New("no")
	if _, err := timerfdResult(unix.ECANCELED, func() error { return bad }); !errors.Is(err, bad) {
		t.Errorf("failed re-arm: %v", err)
	}
	if _, err := timerfdResult(unix.EBADF, ok); err == nil {
		t.Error("another error is not reported")
	}
}

// The real timerfd: it arms (the far future is taken), Wait blocks while
// the clock is left alone, and Close wakes it. The step itself cannot be
// tested here without setting the host's clock; TestTimerfdResult
// covers what follows one.
func TestTimerfdSteps(t *testing.T) {
	s, err := newTimerfdSteps()
	if err != nil {
		t.Skipf("no timerfd: %v", err)
	}
	res := make(chan error, 1)
	go func() {
		stepped, err := s.Wait()
		if stepped {
			err = errors.New("reported a step (was the clock set during the test?)")
		}
		res <- err
	}()
	select {
	case err := <-res:
		t.Fatalf("Wait returned before Close: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	s.Close()
	select {
	case err := <-res:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not wake Wait")
	}
}

// The real inotify watch, on a directory of the test's: a rename over
// the file is seen, a write to another file is not.
func TestLocaltimeWatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "localtime")
	os.WriteFile(path, []byte("a"), 0o644)
	l, err := newLocaltimeWatch(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	res := make(chan bool, 4)
	go func() {
		for {
			changed, err := l.Wait()
			if err != nil || !changed {
				return
			}
			res <- changed
		}
	}()
	os.WriteFile(filepath.Join(dir, "other"), []byte("x"), 0o644)
	select {
	case <-res:
		t.Fatal("a write to another file was reported")
	case <-time.After(100 * time.Millisecond):
	}
	tmp := filepath.Join(dir, ".localtime.tmp")
	os.Symlink("/usr/share/zoneinfo/UTC", tmp)
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	select {
	case <-res:
	case <-time.After(2 * time.Second):
		t.Fatal("a rename over the zone file was not reported")
	}
}

// The zone file is read as Go reads time.Local's.
func TestLoadLocaltime(t *testing.T) {
	const zi = "/usr/share/zoneinfo/Europe/Bucharest"
	if _, err := os.Stat(zi); err != nil {
		t.Skip("no zoneinfo")
	}
	loc, data, err := loadLocaltime(zi)
	if err != nil || len(data) == 0 {
		t.Fatal(err)
	}
	if _, off := time.Date(2026, 7, 1, 0, 0, 0, 0, loc).Zone(); off != 3*3600 {
		t.Errorf("offset %d in July, want +3h", off)
	}
	if _, _, err := loadLocaltime(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("a missing file loaded")
	}
}
