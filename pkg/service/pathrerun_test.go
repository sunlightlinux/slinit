package service

import (
	"testing"
	"time"
)

// recordRearm notes what becomes of the path watches at each event.
type recordRearm struct{ got []PathRearm }

func (l *recordRearm) ServiceEvent(svc Service, ev ServiceEvent) {
	if ev == EventStarted || ev == EventStopped {
		l.got = append(l.got, PathRearmOn(svc, ev))
	}
}

func (l *recordRearm) take(set *ServiceSet) (got []PathRearm) {
	set.WithGraphLock(func() { got, l.got = l.got, nil })
	return got
}

func samePathRearms(a, b []PathRearm) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func pathJob(set *ServiceSet, name string, argv ...string) (*ScriptedService, *recordRearm) {
	s := NewScriptedService(set, name)
	s.SetStartCommand(argv)
	s.SetStartOnPathRerun(true)
	set.AddService(s)
	l := &recordRearm{}
	s.AddListener(l)
	return s, l
}

// rerunOnPath is RerunOnPath, with next whether it had the paths watched
// for the next change. They are asked for before it returns, on another
// goroutine.
func rerunOnPath(set *ServiceSet, s Service, path string) (handled, next bool) {
	asked := make(chan struct{})
	var refused bool
	set.WithGraphLock(func() { refused = set.pathRunRefusedLocked(s, path) })
	handled = set.RerunOnPath(s, path, func() { close(asked) })
	if handled && refused {
		select {
		case <-asked:
			next = true
		case <-time.After(10 * time.Second):
		}
	}
	return handled, next
}

// waitRun waits for start number gen of s to have reached STARTED.
func waitRun(t *testing.T, s Service, gen uint64) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if s.Record().startGen.Load() == gen && s.State() == StateStarted {
			return
		}
	}
	t.Fatalf("start %d, %v; want start %d, STARTED", s.Record().startGen.Load(), s.State(), gen)
}

// The paths of a job run again are watched from the end of the run, and
// not between its stop and its next start, when the job itself may be
// writing to them.
func TestPathRerunWatchesAfterTheRun(t *testing.T) {
	set, _ := newTestSet()
	s, l := pathJob(set, "job", "/bin/true")
	set.StartActivated(s)
	waitRun(t, s, 1)
	if got := l.take(set); !samePathRearms(got, []PathRearm{PathWatchAgain}) {
		t.Errorf("first run: %v, want watched again at its end", got)
	}
	if handled, next := rerunOnPath(set, s, "/p"); !handled || next {
		t.Fatalf("a finished job: handled %v next %v, want run again", handled, next)
	}
	waitRun(t, s, 2)
	if got := l.take(set); !samePathRearms(got, []PathRearm{PathKeep, PathWatchAgain}) {
		t.Errorf("second run: %v, want kept at the stop and watched again at the end", got)
	}
	if n := s.restarts.Load(); n != 0 {
		t.Errorf("a run for a path counted as %d restarts", n)
	}
	set.StopService(s)
	waitState(t, s, StateStopped, 5*time.Second)
	if got := l.take(set); !samePathRearms(got, []PathRearm{PathWatchAgain}) {
		t.Errorf("stopped by hand: %v, want watched again", got)
	}
}

// Without the setting a scripted service is left STARTED, as it was.
func TestPathRerunOffLeavesTheJob(t *testing.T) {
	set, _ := newTestSet()
	s, l := pathJob(set, "job", "/bin/true")
	s.SetStartOnPathRerun(false)
	set.StartActivated(s)
	waitRun(t, s, 1)
	if got := l.take(set); !samePathRearms(got, []PathRearm{PathKeep}) {
		t.Errorf("%v, want the watch kept as it is", got)
	}
	if handled, _ := rerunOnPath(set, s, "/p"); handled {
		t.Error("run again without start-on-path-rerun")
	}
}

// Runs past the limit wait, rather than follow one another without end or
// be dropped; a stop in between calls the waiting one off.
func TestPathRerunIsHeldToALimit(t *testing.T) {
	set, _ := newTestSet()
	s, _ := pathJob(set, "job", "/bin/true")
	set.StartActivated(s)
	waitRun(t, s, 1)
	for i := range uint64(pathRerunBurst) {
		if handled, next := rerunOnPath(set, s, "/p"); !handled || next {
			t.Fatalf("run %d refused", i+2)
		}
		waitRun(t, s, i+2)
	}
	// The oldest leaves the window in a moment.
	set.WithGraphLock(func() { s.pathRuns[0] = time.Now().Add(200*time.Millisecond - pathRerunInterval) })
	if handled, next := rerunOnPath(set, s, "/p"); !handled || next {
		t.Fatalf("at the limit: handled %v next %v, want held back", handled, next)
	}
	if g := s.startGen.Load(); g != pathRerunBurst+1 {
		t.Errorf("start %d already, past the limit", g)
	}
	waitRun(t, s, pathRerunBurst+2)
	set.WithGraphLock(func() {
		if n := len(s.pathRuns); n != pathRerunBurst {
			t.Errorf("%d runs remembered, want %d", n, pathRerunBurst)
		}
	})
}

// A job that fails is limited as one that ends well: its condition may
// hold still, and each failure has the paths watched again.
func TestPathRerunFailingJobIsHeldToALimit(t *testing.T) {
	set, _ := newTestSet()
	s, l := pathJob(set, "job", "/bin/false")
	for i := range uint64(pathRerunBurst) {
		if handled, _ := rerunOnPath(set, s, "/p"); handled {
			t.Fatalf("run %d not left to an ordinary start", i+1)
		}
		set.StartActivated(s)
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(2 * time.Millisecond) {
			if s.startGen.Load() == i+1 && s.State() == StateStopped {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("run %d has not failed: %v", i+1, s.State())
			}
		}
		if got := l.take(set); !samePathRearms(got, []PathRearm{PathWatchAgain}) {
			t.Fatalf("a failed run: %v, want watched again once", got)
		}
	}
	if handled, next := rerunOnPath(set, s, "/p"); !handled || next {
		t.Errorf("at the limit: handled %v next %v, want held back", handled, next)
	}
}

// A run again that fails has the paths watched again, though the stop
// before it did not.
func TestPathRerunThatFailsWatchesAgain(t *testing.T) {
	set, _ := newTestSet()
	s, l := pathJob(set, "job", "/bin/true")
	set.StartActivated(s)
	waitRun(t, s, 1)
	s.SetStartCommand([]string{"/bin/false"})
	l.take(set)
	rerunOnPath(set, s, "/p")
	waitState(t, s, StateStopped, 10*time.Second)
	for end := time.Now().Add(10 * time.Second); s.startGen.Load() != 2 || s.State() != StateStopped; time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the second run has not failed")
		}
	}
	if got := l.take(set); !samePathRearms(got, []PathRearm{PathKeep, PathWatchAgain}) {
		t.Errorf("%v, want watched again once the run failed", got)
	}
}

// A start a condition skipped: the next change checks it again, and a
// condition of the path that still holds does not fire it in a loop.
func TestPathActivationChecksASkippedServiceAgain(t *testing.T) {
	set, _ := newTestSet()
	s := sleeper(set, "gated")
	defer set.StopService(s)
	gate := t.TempDir()
	s.SetPredicates([]Predicate{{Kind: PredPathExists, Param: gate + "/no"}})
	l := &recordRearm{}
	s.AddListener(l)
	set.StartActivated(s)
	waitRun(t, s, 1)
	if got := l.take(set); !samePathRearms(got, []PathRearm{PathWatchNext}) {
		t.Errorf("skipped: %v, want watched for the next change", got)
	}
	if handled, next := rerunOnPath(set, s, "/p"); !handled || next {
		t.Fatalf("skipped: handled %v next %v, want its conditions checked again", handled, next)
	}
	waitRun(t, s, 2)
	if got := l.take(set); !samePathRearms(got, []PathRearm{PathKeep, PathWatchNext}) {
		t.Errorf("skipped again: %v, want watched for the next change", got)
	}
	set.WithGraphLock(func() { s.SetPredicates([]Predicate{{Kind: PredPathExists, Param: gate}}) })
	rerunOnPath(set, s, "/p")
	waitRun(t, s, 3)
	if s.PID() <= 0 {
		t.Error("not running though its condition holds now")
	}
	if handled, _ := rerunOnPath(set, s, "/p"); handled {
		t.Error("an activation of a running service was not left alone")
	}
}

// Nothing is run again for a job a running service needs, or a pinned
// one, and the paths are then watched for the next change.
func TestPathRerunRefused(t *testing.T) {
	set, _ := newTestSet()
	s, _ := pathJob(set, "job", "/bin/true")
	user := sleeper(set, "user")
	user.Record().AddDep(s, DepRegular)
	set.StartService(user)
	waitState(t, user, StateStarted, 10*time.Second)
	if handled, next := rerunOnPath(set, s, "/p"); !handled || !next {
		t.Errorf("needed by a running service: handled %v next %v, want refused", handled, next)
	}
	set.StopService(user)
	waitState(t, user, StateStopped, 10*time.Second)
	waitState(t, s, StateStopped, 10*time.Second)
	set.WithGraphLock(s.PinStop)
	if handled, next := rerunOnPath(set, s, "/p"); !handled || !next {
		t.Errorf("pinned stopped: handled %v next %v, want refused", handled, next)
	}
	if g := s.startGen.Load(); g != 1 {
		t.Errorf("start %d, want none after the first", g)
	}
}

// A pin set while a run is held back: it is refused when its turn comes,
// and the paths are watched again rather than never.
func TestPathRerunPinnedDuringTheWait(t *testing.T) {
	set, _ := newTestSet()
	s, _ := pathJob(set, "job", "/bin/true")
	set.StartActivated(s)
	waitRun(t, s, 1)
	set.WithGraphLock(func() {
		for range pathRerunBurst {
			s.notePathRerun(time.Now().Add(200*time.Millisecond - pathRerunInterval))
		}
	})
	asked := make(chan struct{})
	if !set.RerunOnPath(s, "/p", func() { close(asked) }) {
		t.Fatal("not held back")
	}
	set.WithGraphLock(s.PinStart)
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Error("the paths are not watched again")
	}
	if g := s.startGen.Load(); g != 1 {
		t.Errorf("start %d of a pinned job", g)
	}
}
