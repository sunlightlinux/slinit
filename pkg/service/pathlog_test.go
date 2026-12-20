package service

import (
	"testing"
	"time"
)

// A service that ends with its path's condition standing is started again
// at once, for good. Each run is started, but the log does not grow with
// them: past a number in an interval it says so once.
func TestPathStartsPastANumberAreNotLogged(t *testing.T) {
	proc := func(argv ...string) func(*ServiceSet) Service {
		return func(set *ServiceSet) Service {
			s := NewProcessService(set, "j")
			s.SetCommand(argv)
			return s
		}
	}
	for name, mk := range map[string]func(*ServiceSet) Service{
		"process":         proc("/bin/true"),
		"failing process": proc("/bin/false"),
		"failing job": func(set *ServiceSet) Service {
			s := NewScriptedService(set, "j")
			s.SetStartCommand([]string{"/bin/false"})
			return s
		},
	} {
		t.Run(name, func(t *testing.T) {
			log := &wholeLogger{}
			set := NewServiceSet(log)
			s := mk(set)
			set.AddService(s)
			r := s.Record()
			lines := func() int {
				log.mu.Lock()
				defer log.mu.Unlock()
				return len(log.infos) + len(log.started) + len(log.stopped) + len(log.failed) + len(log.errors)
			}
			gen := uint64(0)
			run := func(start func()) {
				t.Helper()
				start()
				gen++
				for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
					over := false
					set.WithGraphLock(func() { over = r.startGen.Load() == gen && r.State() == StateStopped })
					if over {
						return
					}
					if time.Now().After(end) {
						t.Fatalf("run %d of %d, %v", r.startGen.Load(), gen, s.State())
					}
				}
			}
			byPath := func() { set.StartOnPath(s, "/p", func() {}) }
			run(byPath)
			perRun := lines()
			if perRun < 3 {
				t.Fatalf("%d lines for a run, want its start and its end at least", perRun)
			}
			set.WithGraphLock(func() { r.pathLogCount = pathLogBurst })
			run(byPath)
			if n := lines() - perRun; n != 1 || log.count("the next ones are not logged") != 1 {
				t.Errorf("%d lines for the run past the limit, want the one that says so: %q", n, log.infos)
			}
			before := lines()
			run(byPath)
			run(byPath)
			if n := lines() - before; n != 0 {
				t.Errorf("%d lines for two more runs, want none: %q", n, log.infos)
			}
			// Only the path's runs, and only for the interval.
			run(func() { set.StartService(s) })
			if n := lines() - before; n == 0 {
				t.Error("a start by hand is not logged")
			}
			set.WithGraphLock(func() { r.pathLogFrom = r.pathLogFrom.Add(-pathLogInterval) })
			before = lines()
			run(byPath)
			if n := lines() - before; n != perRun+1 || log.count("3 more starts were not logged") != 1 {
				t.Errorf("%d lines in a new interval, want %d and the number left out: %q", n, perRun, log.infos)
			}
		})
	}
}

// A run begun when the path's runs are left out, and which stays up, has its
// end logged as any other.
func TestEndOfALongPathRunIsLogged(t *testing.T) {
	for _, long := range []bool{false, true} {
		log := &infoLogger{}
		set := NewServiceSet(log)
		s := addTestSvcs(t, set, "j")[0]
		r := s.Record()
		set.WithGraphLock(func() { r.pathLogFrom, r.pathLogCount = time.Now(), pathLogBurst })
		set.StartOnPath(s, "/p", func() {})
		if s.State() != StateStarted || len(log.started) != 0 {
			t.Fatalf("setup: %v, started %q", s.State(), log.started)
		}
		if long {
			set.WithGraphLock(func() { r.pathLogFrom = r.pathLogFrom.Add(-pathLogInterval) })
		}
		s.endProcess(ExitStatus{})
		if s.State() != StateStopped {
			t.Fatal("setup:", s.State())
		}
		if got := len(log.stopped) != 0; got != long {
			t.Errorf("past the interval %v: end logged %v", long, got)
		}
	}
}

// wholeLogger keeps the errors with the other lines, whole.
type wholeLogger struct{ infoLogger }

func (l *wholeLogger) Error(format string, args ...interface{}) { l.Info(format, args...) }

// Why a service stays down is told at the end of the interval, also when the
// path starts nothing more.
func TestErrorsOfTheLastQuietRunAreReported(t *testing.T) {
	t.Run("restart", func(t *testing.T) { testQuietRunErrors(t, false, 1) })
	// Each recovery is an error of the same run, before the one that counts.
	t.Run("smooth recoveries", func(t *testing.T) { testQuietRunErrors(t, true, 2*maxQuietErrs) })
}

func testQuietRunErrors(t *testing.T, smooth bool, restarts int) {
	log := &wholeLogger{}
	set := NewServiceSet(log)
	s := NewProcessService(set, "j")
	s.SetCommand([]string{"/bin/sh", "-c", "kill -SEGV $$"})
	s.SetAutoRestart(RestartAlways)
	s.SetRestartDelay(0)
	s.SetSmoothRecovery(smooth)
	s.SetRestartLimits(time.Minute, restarts)
	set.AddService(s)
	set.WithGraphLock(func() {
		// The next start is the one that says the rest is left out.
		s.pathLogFrom, s.pathLogCount = time.Now().Add(time.Second-pathLogInterval), pathLogBurst
		if !smooth { // an earlier run has used the restarts
			s.restartIntervalTime, s.restartIntervalCount = time.Now(), restarts
		}
	})
	set.StartOnPath(s, "/p", func() {})
	// On a slow machine the run outlives the interval: its last errors are
	// then logged themselves, after the report.
	for _, what := range []string{"1 more starts were not logged", "killed by", "too quickly", "exhausted"} {
		for limit := time.Now().Add(20 * time.Second); log.count(what) == 0; time.Sleep(2 * time.Millisecond) {
			if time.Now().After(limit) {
				t.Fatalf("%q is not told: %q", what, log.infos)
			}
		}
	}
}
