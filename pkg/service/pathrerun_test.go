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
	s.SetStartOnPaths([]StartOnPathSpec{{Path: "/p", Trigger: 1}})
	set.AddService(s)
	l := &recordRearm{}
	s.AddListener(l)
	return s, l
}

// startOnPath is StartOnPath; it returns whether it had the paths watched
// for the next change, which a refused activation does on another goroutine
// before it can be seen.
func startOnPath(t *testing.T, set *ServiceSet, s Service, path string) (next bool) {
	t.Helper()
	asked := make(chan struct{})
	var refused bool
	set.WithGraphLock(func() { refused = set.activationRefusedLocked(s, path) })
	if !set.StartOnPath(s, path, func() { close(asked) }) {
		t.Fatal("refused as in a shutdown")
	}
	if refused {
		select {
		case <-asked:
			return true
		case <-time.After(10 * time.Second):
			t.Error("refused, and the paths not watched again")
		}
	}
	return false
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
	if startOnPath(t, set, s, "/p") {
		t.Fatal("refused")
	}
	waitRun(t, s, 2)
	if got := l.take(set); !samePathRearms(got, []PathRearm{PathKeep, PathWatchAgain}) {
		t.Errorf("second run: %v, want kept at the stop and watched again at the end", got)
	}
	if n := s.restarts.Load(); n != 0 {
		t.Errorf("a run for a path counted as %d restarts", n)
	}
	set.StopService(s)
	mustState(t, s, StateStopped, 5*time.Second)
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
	if startOnPath(t, set, s, "/p") || s.startGen.Load() != 1 || s.State() != StateStarted {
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
		if startOnPath(t, set, s, "/p") {
			t.Fatal("refused")
		}
		waitRun(t, s, i+2)
	}
	// The oldest leaves the window in a moment.
	set.WithGraphLock(func() { s.pathRuns[0] = time.Now().Add(200*time.Millisecond - pathRerunInterval) })
	if startOnPath(t, set, s, "/p") {
		t.Fatal("refused")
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
	// The run held back at the end is due in some 9 s, in another test.
	defer set.StopAllServices(ShutdownPoweroff)
	s, l := pathJob(set, "job", "/bin/false")
	for i := range uint64(pathRerunBurst) {
		startOnPath(t, set, s, "/p")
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
	if startOnPath(t, set, s, "/p") {
		t.Error("refused")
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
	startOnPath(t, set, s, "/p")
	mustState(t, s, StateStopped, 10*time.Second)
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
	if startOnPath(t, set, s, "/p") {
		t.Fatal("refused")
	}
	waitRun(t, s, 2)
	if got := l.take(set); !samePathRearms(got, []PathRearm{PathKeep, PathWatchNext}) {
		t.Errorf("skipped again: %v, want watched for the next change", got)
	}
	set.WithGraphLock(func() { s.SetPredicates([]Predicate{{Kind: PredPathExists, Param: gate}}) })
	startOnPath(t, set, s, "/p")
	waitRun(t, s, 3)
	if s.PID() <= 0 {
		t.Error("not running though its condition holds now")
	}
	if startOnPath(t, set, s, "/p") || s.startGen.Load() != 3 || s.State() != StateStarted {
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
	mustState(t, user, StateStarted, 10*time.Second)
	if !startOnPath(t, set, s, "/p") {
		t.Error("needed by a running service: not refused")
	}
	set.StopService(user)
	mustState(t, user, StateStopped, 10*time.Second)
	mustState(t, s, StateStopped, 10*time.Second)
	set.WithGraphLock(s.PinStop)
	if !startOnPath(t, set, s, "/p") {
		t.Error("pinned stopped: not refused")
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
	set.StartOnPath(s, "/p", func() { close(asked) })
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

// A service a condition skipped is left alone while another that needs it
// is up: that one would be stopped, and not started again.
func TestPathActivationLeavesASkippedServiceSomethingNeeds(t *testing.T) {
	set, _ := newTestSet()
	s := sleeper(set, "gated")
	s.SetPredicates([]Predicate{{Kind: PredPathExists, Param: t.TempDir() + "/no"}})
	user := sleeper(set, "user")
	user.Record().AddDep(s, DepRegular)
	set.StartService(s)
	waitRun(t, s, 1)
	set.StartService(user)
	mustState(t, user, StateStarted, 10*time.Second)
	if !startOnPath(t, set, s, "/p") {
		t.Error("not refused")
	}
	if st := user.State(); st != StateStarted {
		t.Errorf("the service that needs it is %v", st)
	}
	set.StopService(user)
	mustState(t, user, StateStopped, 10*time.Second)
	if startOnPath(t, set, s, "/p") {
		t.Error("refused with that one stopped")
	}
	waitRun(t, s, 2)
	set.StopService(s)
}

// A reload that changes the type while a run is held back: the new record
// has the fired watch, so the run is made on it. One that takes the path
// away calls the run off.
func TestPathRerunReplacedDuringTheWait(t *testing.T) {
	for _, keeps := range []bool{true, false} {
		set, _ := newTestSet()
		s, _ := pathJob(set, "job", "/bin/false")
		set.WithGraphLock(func() {
			for range pathRerunBurst {
				s.notePathRerun(time.Now().Add(200*time.Millisecond - pathRerunInterval))
			}
		})
		set.StartOnPath(s, "/p", func() {})
		n := NewProcessService(set, "job")
		n.SetCommand([]string{"/bin/sleep", "60"})
		if keeps {
			n.SetStartOnPaths([]StartOnPathSpec{{Path: "/p/", Trigger: 1}})
		}
		if !set.ReplaceService(s, n) {
			t.Fatal("not replaced")
		}
		if keeps {
			waitRun(t, n, 1)
			set.StopService(n)
			mustState(t, n, StateStopped, 10*time.Second)
			continue
		}
		// A run held back after it, for a path it still has, marks the time.
		mark, _ := pathJob(set, "mark", "/bin/true")
		set.WithGraphLock(func() { set.holdPathRunLocked(mark, "/p", 300*time.Millisecond, func() {}) })
		waitRun(t, mark, 1)
		if g := n.Record().startGen.Load(); g != 0 {
			t.Error("started for a path that is no longer its own")
		}
	}
}

// A mount is checked for like a changed path: a service a condition skipped
// has its conditions checked again at the next one, and was left STARTED
// with nothing running before. Not while another service needs it or it is
// pinned, and a running service or a finished job is left alone.
func TestMountActivationChecksASkippedServiceAgain(t *testing.T) {
	set, _ := newTestSet()
	s := sleeper(set, "gated")
	defer set.StopService(s)
	gate := t.TempDir()
	s.SetPredicates([]Predicate{{Kind: PredPathExists, Param: gate + "/no"}})
	l := &recordRearm{}
	s.AddListener(l)
	mount := func() {
		t.Helper()
		if !set.StartOnMount(s, "/mnt") {
			t.Fatal("refused as in a shutdown")
		}
	}
	mount()
	waitRun(t, s, 1)
	mount()
	waitRun(t, s, 2)
	// No fire for a path between its stop and its start.
	if got := l.take(set); !samePathRearms(got, []PathRearm{PathWatchNext, PathKeep, PathWatchNext}) {
		t.Errorf("the service's paths: %v", got)
	}

	user := sleeper(set, "user")
	user.Record().AddDep(s, DepRegular)
	set.StartService(user)
	mustState(t, user, StateStarted, 10*time.Second)
	mount()
	if g := s.startGen.Load(); g != 2 || user.State() != StateStarted {
		t.Errorf("start %d, the service that needs it %v; want both left alone", g, user.State())
	}
	set.StopService(user)
	mustState(t, user, StateStopped, 10*time.Second)

	set.WithGraphLock(s.PinStart)
	mount()
	if g := s.startGen.Load(); g != 2 {
		t.Errorf("start %d of one pinned started", g)
	}
	set.WithGraphLock(s.Unpin)

	set.WithGraphLock(func() { s.SetPredicates([]Predicate{{Kind: PredPathExists, Param: gate}}) })
	mount()
	waitRun(t, s, 3)
	if s.PID() <= 0 {
		t.Error("not running though its condition holds now")
	}
	mount()
	if g := s.startGen.Load(); g != 3 || s.State() != StateStarted {
		t.Errorf("start %d, %v: a running service was not left alone", g, s.State())
	}
}

func TestMountActivationLeavesAFinishedJob(t *testing.T) {
	set, _ := newTestSet()
	s, _ := pathJob(set, "job", "/bin/true")
	set.StartOnMount(s, "/mnt")
	waitRun(t, s, 1)
	set.StartOnMount(s, "/mnt")
	if g := s.startGen.Load(); g != 1 || s.State() != StateStarted {
		t.Errorf("start %d, %v; want the finished job left STARTED", g, s.State())
	}
}

func TestMountActivationInAShutdown(t *testing.T) {
	set, _ := newTestSet()
	s := sleeper(set, "s")
	set.StopAllServices(ShutdownPoweroff)
	if set.StartOnMount(s, "/mnt") || s.State() != StateStopped {
		t.Errorf("started in a shutdown: %v", s.State())
	}
}

// A held run is for the path that matched a pattern, which is not how the
// setting names it.
func TestStartsOnPathGlob(t *testing.T) {
	s := NewScriptedService(NewServiceSet(&testLogger{}), "g")
	s.SetStartOnPaths([]StartOnPathSpec{{Path: "/run//q/{*.req,sub/ready}", Trigger: pathTriggerGlob}, {Path: "/p/*", Trigger: 1}})
	for path, want := range map[string]bool{
		"/run/q/a.req": true, "/run/q/sub/ready": true, "/run/q/a.tmp": false, "/run/q/x/a.req": false,
		"/p/*": true, "/p/x": false,
	} {
		if got := s.startsOnPath(path); got != want {
			t.Errorf("startsOnPath(%s) = %v, want %v", path, got, want)
		}
	}
}
