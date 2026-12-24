package service

import (
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A service with start-on-calendar is started at the times it names
// (every second here), again after it stopped, and no more once its
// timer is removed.
func TestCalendarStarter(t *testing.T) {
	set, logger := newTestSet()
	s := sleeper(set, "c")
	if err := s.Record().SetStartOnCalendar("*-*-* *:*:*"); err != nil {
		t.Fatal(err)
	}
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	defer set.StopService(s)
	cs.Add(s)
	if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("%v, want started by the calendar", got)
	}
	set.StopService(s)
	waitState(t, s, StateStopped, 3*time.Second)
	if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("%v, want started again at the next time", got)
	}
	cs.Remove("c")
	set.StopService(s)
	waitState(t, s, StateStopped, 3*time.Second)
	time.Sleep(1500 * time.Millisecond)
	if st := s.State(); st != StateStopped {
		t.Errorf("%v after the timer was removed, want STOPPED", st)
	}
}

// A service whose expression was cleared (a reload) is not started by a
// timer still armed for it.
func TestCalendarStarterHonoursACleared(t *testing.T) {
	set, logger := newTestSet()
	s := sleeper(set, "c")
	s.Record().SetStartOnCalendar("*-*-* *:*:*")
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	cs.Add(s)
	set.WithGraphLock(func() { s.Record().SetStartOnCalendar("") })
	time.Sleep(1500 * time.Millisecond)
	if st := s.State(); st != StateStopped {
		t.Errorf("%v, want left STOPPED", st)
	}
}

// A scripted job stays STARTED after its command: the calendar runs it
// again at each time, rather than once.
func TestCalendarStarterRerunsAScriptedJob(t *testing.T) {
	set, logger := newTestSet()
	runs := t.TempDir() + "/runs"
	s := NewScriptedService(set, "job")
	s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + runs})
	set.AddService(s)
	if err := s.Record().SetStartOnCalendar("*-*-* *:*:*"); err != nil {
		t.Fatal(err)
	}
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	defer set.StopService(s)
	cs.Add(s)
	time.Sleep(3500 * time.Millisecond)
	b, _ := os.ReadFile(runs)
	if n := strings.Count(string(b), "\n"); n < 2 {
		t.Errorf("the job ran %d times in 3.5s of a calendar firing every second", n)
	}
}

// A wall clock behind the time just fired for (stepped back while the
// timer ran) does not name that time again.
func TestNextCalendarFireAfterClockStep(t *testing.T) {
	spec, err := ParseCalendar("*-*-* 03:00:00 UTC")
	if err != nil {
		t.Fatal(err)
	}
	fired := time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)
	now := fired.Add(-5 * time.Millisecond)
	if got := nextCalendarFire(spec, now, fired); !got.Equal(fired.Add(24 * time.Hour)) {
		t.Errorf("next %v, want the next day's", got)
	}
}

// start-on-calendar-persistent: a time missed since the last recorded
// start is caught up when the timer is armed; with no record, nothing
// is; and each start is recorded.
func TestCalendarPersistentCatchUp(t *testing.T) {
	old := cronPersistDir
	cronPersistDir = t.TempDir()
	defer func() { cronPersistDir = old }()
	set, logger := newTestSet()
	s := sleeper(set, "p")
	s.Record().SetStartOnCalendar("*-*-* 03:00:00")
	s.Record().SetStartOnCalendarPersistent(true)
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	defer set.StopService(s)

	cs.Add(s) // no record yet: nothing to catch up
	time.Sleep(200 * time.Millisecond)
	if st := s.State(); st != StateStopped {
		t.Fatalf("started with no record of a last start: %v", st)
	}
	writeStamp(calendarStampPath("p"), time.Now().Add(-48*time.Hour))
	cs.Add(s)
	if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("a missed 03:00 was not caught up: %v", got)
	}
	time.Sleep(100 * time.Millisecond)
	if last, ok := readStamp(calendarStampPath("p")); !ok || time.Since(last) > time.Minute {
		t.Errorf("the catch-up start was not recorded: %v %v", last, ok)
	}
}

// A time that comes while the service is pinned stopped is not a run: it
// is not recorded as one, and is caught up once the pin is gone.
func TestCalendarPinnedStoppedIsNoRun(t *testing.T) {
	old := cronPersistDir
	cronPersistDir = t.TempDir()
	defer func() { cronPersistDir = old }()
	log := &recordingLogger{}
	set := NewServiceSet(log)
	s := sleeper(set, "p")
	s.Record().SetStartOnCalendar("*-*-* 03:00:00")
	s.Record().SetStartOnCalendarPersistent(true)
	set.WithGraphLock(s.Record().PinStop)
	writeStamp(calendarStampPath("p"), time.Now().Add(-48*time.Hour))
	cs := NewCalendarStarter(set, log)
	defer cs.Close()
	defer set.StopService(s)

	cs.Add(s)
	waitUntil(t, "the timer to fire", func() bool { return log.count("start-on-calendar fired") > 0 })
	time.Sleep(100 * time.Millisecond) // a record would follow
	if st := s.State(); st != StateStopped {
		t.Fatalf("%v, want left STOPPED", st)
	}
	if last, ok := readStamp(calendarStampPath("p")); !ok || time.Since(last) < 24*time.Hour {
		t.Errorf("recorded as run at %v (%v) though nothing was started", last, ok)
	}
	set.WithGraphLock(s.Record().Unpin)
	cs.Add(s)
	if got := waitState(t, s, StateStarted, 20*time.Second); got != StateStarted {
		t.Fatalf("%v, want the missed time caught up without the pin", got)
	}
	waitUntil(t, "that start to be recorded", func() bool {
		last, ok := readStamp(calendarStampPath("p"))
		return ok && time.Since(last) < time.Hour
	})
}

// Running the job again is not a restart: it is not counted as one;
// and one a running service depends on is not run again (its stop
// would wait for that service or take it down), the service keeping
// its process.
func TestCalendarRerunLeavesDependentsAlone(t *testing.T) {
	set, _ := newTestSet()
	runs := t.TempDir() + "/runs"
	job := NewScriptedService(set, "job")
	job.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + runs})
	set.AddService(job)
	if err := job.Record().SetStartOnCalendar("*-*-* 03:00:00"); err != nil {
		t.Fatal(err)
	}
	dep := sleeper(set, "dep")
	dep.Record().AddDep(job, DepRegular) // before either runs (-race)
	set.StartService(job)                // explicitly: it stays up when dep stops
	waitState(t, job, StateStarted, 3*time.Second)
	set.StartService(dep)
	defer set.StopService(dep)
	defer set.StopService(job)
	if got := waitState(t, dep, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("dep %v", got)
	}
	pid := dep.PID()
	if set.calendarFire(job) {
		t.Error("calendarFire ran a job a running service depends on")
	}
	time.Sleep(300 * time.Millisecond)
	if dep.PID() != pid || dep.State() != StateStarted || job.State() != StateStarted {
		t.Errorf("dep went from pid %d to %d (%v), job %v", pid, dep.PID(), dep.State(), job.State())
	}
	// With the dependent stopped it runs again, counted as no restart.
	set.StopService(dep)
	waitState(t, dep, StateStopped, 3*time.Second)
	if st := job.State(); st != StateStarted {
		t.Fatalf("job %v once dep stopped, want STARTED (the rerun path)", st)
	}
	if !set.calendarFire(job) {
		t.Fatal("calendarFire ran nothing")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		b, _ := os.ReadFile(runs)
		if strings.Count(string(b), "\n") >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the job did not run again: %q", b)
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitState(t, job, StateStarted, 3*time.Second)
	if n := job.Record().RestartCount(); n != 0 {
		t.Errorf("the rerun was counted as %d restarts", n)
	}
}

// start-on-calendar-randomized-delay: each start is up to the delay
// later than the time named.
func TestCalendarRandomizedDelay(t *testing.T) {
	for i := 0; i < 1000; i++ {
		if j := calendarJitter(time.Second); j < 0 || j >= time.Second {
			t.Fatalf("jitter %v out of [0, 1s)", j)
		}
	}
	if calendarJitter(0) != 0 {
		t.Fatal("jitter with no delay")
	}
	old := calendarJitter
	defer func() { calendarJitter = old }()
	calendarJitter = func(d time.Duration) time.Duration {
		if d != 1500*time.Millisecond {
			t.Errorf("jitter asked for %v, want the configured 1.5s", d)
		}
		return d
	}
	set, logger := newTestSet()
	runs := t.TempDir() + "/runs"
	s := NewScriptedService(set, "late")
	s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + runs})
	set.AddService(s)
	if err := s.Record().SetStartOnCalendar("*-*-* *:*:*"); err != nil {
		t.Fatal(err)
	}
	s.Record().SetStartOnCalendarRandomizedDelay(1500 * time.Millisecond)
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	defer set.StopService(s)
	cs.Add(s)
	time.Sleep(1200 * time.Millisecond)
	if b, _ := os.ReadFile(runs); len(b) != 0 {
		t.Fatalf("ran within 1.2s with every start 1.5s late: %q", b)
	}
	time.Sleep(1500 * time.Millisecond)
	if b, _ := os.ReadFile(runs); len(b) == 0 {
		t.Error("did not run by 2.7s: a time 1.5s late is at most 2.5s away")
	}
}

// A re-arm (a reload) inside the randomized delay, after the time named
// and before the late start, runs the job at once instead of losing it.
func TestCalendarRearmInsideDelayKeepsTheRun(t *testing.T) {
	old := calendarJitter
	defer func() { calendarJitter = old }()
	calendarJitter = func(d time.Duration) time.Duration { return d } // always the whole delay
	set, logger := newTestSet()
	runs := t.TempDir() + "/runs"
	s := NewScriptedService(set, "rearm")
	s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + runs})
	set.AddService(s)
	if err := s.Record().SetStartOnCalendar("*-*-* *:*:*"); err != nil {
		t.Fatal(err)
	}
	s.Record().SetStartOnCalendarRandomizedDelay(time.Hour)
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	defer set.StopService(s)
	cs.Add(s)
	time.Sleep(1100 * time.Millisecond) // the time named has gone by; its start is an hour off
	// A reload: OnServiceUnloaded's Remove, then OnServiceLoaded's Add.
	cs.Remove("rearm")
	cs.Add(s)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if b, _ := os.ReadFile(runs); len(b) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the run caught by the re-arm was lost")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A service a condition skipped is started over at the next fire, its
// conditions checked again, as systemd does at every elapse; a skipped
// job's stop runs no stop-command; one marked down is not started.
func TestTimerFireSkippedAndDown(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	gate := dir + "/gate"
	s := sleeper(set, "gated")
	s.Record().SetPredicates([]Predicate{{Kind: PredPathExists, Param: gate}})
	if err := s.Record().SetStartOnCalendar("*-*-* 03:00:00"); err != nil {
		t.Fatal(err)
	}
	set.StartService(s)
	defer set.StopService(s)
	waitState(t, s, StateStarted, 3*time.Second)
	if s.PID() > 0 {
		t.Fatal("ran with its condition false")
	}
	os.WriteFile(gate, nil, 0o644)
	if !set.calendarFire(s) {
		t.Fatal("the fire did nothing for a skipped service")
	}
	deadline := time.Now().Add(3 * time.Second)
	for s.PID() <= 0 {
		if time.Now().After(deadline) {
			t.Fatal("not started over with its condition now true")
		}
		time.Sleep(10 * time.Millisecond)
	}

	j := NewScriptedService(set, "skipjob")
	j.SetStartCommand([]string{"/bin/true"})
	j.SetStopCommand([]string{"/bin/sh", "-c", "touch " + dir + "/stopped"})
	j.Record().SetPredicates([]Predicate{{Kind: PredPathExists, Param: dir + "/never"}})
	set.AddService(j)
	set.StartService(j)
	waitState(t, j, StateStarted, 3*time.Second)
	set.StopService(j)
	waitState(t, j, StateStopped, 3*time.Second)
	if _, err := os.Stat(dir + "/stopped"); err == nil {
		t.Error("a skipped job's stop ran its stop-command")
	}

	d := sleeper(set, "down")
	if err := d.Record().SetStartOnCalendar("*-*-* 03:00:00"); err != nil {
		t.Fatal(err)
	}
	d.Record().SetMarkedDown(true)
	defer set.StopService(d)
	if set.calendarFire(d) {
		t.Error("a service marked down was started by its timer")
	}
}

// timerStore points the records at a directory of the test's own.
func timerStore(t *testing.T) {
	t.Helper()
	old := cronPersistDir
	cronPersistDir = t.TempDir()
	t.Cleanup(func() { cronPersistDir = old })
}

// recorded reports a start of name recorded after since.
func recorded(name string, since time.Time) func() bool {
	return func() bool {
		last, ok := readStamp(calendarStampPath(name))
		return ok && last.After(since)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

// A persistent timer that has never run leaves a record once the boot is
// over, so that the times a machine is off at are caught up from the
// first boot on; not before, when /var may not be mounted.
func TestCalendarPersistentFirstRecord(t *testing.T) {
	timerStore(t)
	set, logger := newTestSet()
	set.SetBootServiceName("boot")
	s := sleeper(set, "p")
	s.Record().SetStartOnCalendar("*-*-* 03:00:00")
	s.Record().SetStartOnCalendarPersistent(true)
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	cs.Add(s)
	eventually(t, "nothing waits for the end of the boot", func() bool {
		set.bootWaitMu.Lock()
		defer set.bootWaitMu.Unlock()
		return len(set.bootWait) > 0
	})
	if _, ok := readStamp(calendarStampPath("p")); ok {
		t.Fatal("a record was made during the boot")
	}
	set.bootOver()
	eventually(t, "no record after the boot of a timer that has never run", func() bool {
		last, ok := readStamp(calendarStampPath("p"))
		return ok && time.Since(last) < time.Minute
	})
	if st := s.State(); st != StateStopped {
		t.Errorf("%v: the first record started the service", st)
	}
}

// A record that comes into sight during the boot, /var being mounted
// after the service was loaded, is caught up from once the boot is over.
func TestCalendarPersistentRecordMountedLate(t *testing.T) {
	timerStore(t)
	set, logger := newTestSet()
	set.SetBootServiceName("boot")
	s := sleeper(set, "p")
	s.Record().SetStartOnCalendar("*-*-* 03:00:00")
	s.Record().SetStartOnCalendarPersistent(true)
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	defer set.StopService(s)
	cs.Add(s)
	eventually(t, "nothing waits for the end of the boot", func() bool {
		set.bootWaitMu.Lock()
		defer set.bootWaitMu.Unlock()
		return len(set.bootWait) > 0
	})
	writeStamp(calendarStampPath("p"), time.Now().Add(-48*time.Hour))
	set.bootOver()
	eventually(t, "a 03:00 missed was not caught up after the boot", recorded("p", time.Now().Add(-time.Minute)))
	if st := waitState(t, s, StateStarted, 10*time.Second); st != StateStarted {
		t.Errorf("%v after the catch-up", st)
	}
}

// A clock behind at boot and set right after: the job is not run again
// for a time before its recorded run, and is for one after it.
func TestCalendarPersistentClockBehindAtBoot(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  time.Time
		runs bool
	}{
		{"ran", time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC), false},
		{"due", time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			timerStore(t)
			set, logger := newTestSet()
			s := sleeper(set, "p")
			s.Record().SetStartOnCalendar("*-*-* 03:00:00 UTC")
			s.Record().SetStartOnCalendarPersistent(true)
			writeStamp(calendarStampPath("p"), time.Date(2026, 12, 18, 3, 0, 1, 0, time.UTC))
			clk := &fakeClock{t: time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)}
			cs := NewCalendarStarter(set, logger)
			cs.now = clk.now
			defer cs.Close()
			defer set.StopService(s)
			cs.Add(s)
			nominal := func() time.Time {
				cs.mu.Lock()
				defer cs.mu.Unlock()
				return cs.nominal["p"]
			}
			eventually(t, "not armed", func() bool { return !nominal().IsZero() })
			clk.set(tc.set)
			cs.ClockChanged(nil)
			if !tc.runs {
				if want := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC); !nominal().Equal(want) {
					t.Errorf("armed for %v, want %v", nominal(), want)
				}
				return
			}
			eventually(t, "a time after the recorded run did not start the job", recorded("p", tc.set.Add(-time.Second)))
		})
	}
}

// With a record that cannot be written the missed time is caught up once,
// not again at each reload.
func TestCalendarPersistentUnwritableRecord(t *testing.T) {
	timerStore(t)
	set, logger := newTestSet()
	s := sleeper(set, "ro")
	s.Record().SetStartOnCalendar("*-*-* 03:00:00")
	s.Record().SetStartOnCalendarPersistent(true)
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	now := time.Now()
	// The records' directory is a file: no record is written, by root
	// either.
	if err := os.WriteFile(cronPersistDir+"/calendar", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cs.stamp(s)
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if last, ok := lastRun(cs, "ro"); !ok || last.Before(now) {
		t.Errorf("last run %v, %v, want the one just made", last, ok)
	}
	// Not one from a clock set back since.
	cs.now = func() time.Time { return now.Add(-time.Hour) }
	if last, ok := lastRun(cs, "ro"); ok {
		t.Errorf("last run %v, later than now", last)
	}
}

// A time that comes while the service is stopping starts it once it has
// stopped.
func TestCalendarFireWhileStopping(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	s := NewProcessService(set, "slow")
	// The stop lasts until the file "go" is there, or the directory is gone:
	// nothing waits for the last stop, and the shell ran on for ever.
	s.SetCommand([]string{"/bin/sh", "-c", "trap 'while [ -d " + dir + " ] && [ ! -e " + dir + "/go ]; do sleep 0.02; done; exit 0' TERM; " +
		"echo x >> " + dir + "/up; while [ -d " + dir + " ]; do sleep 0.02; done"})
	s.autoRestart = RestartNever
	set.AddService(s)
	if err := s.Record().SetStartOnCalendar("*-*-* 03:00:00"); err != nil {
		t.Fatal(err)
	}
	ups := func(n int) func() bool {
		return func() bool { b, _ := os.ReadFile(dir + "/up"); return strings.Count(string(b), "x") == n }
	}
	defer set.StopService(s)
	defer os.WriteFile(dir+"/go", nil, 0o644)
	set.StartService(s)
	eventually(t, "not up", ups(1))
	set.StopService(s)
	if st := s.State(); st != StateStopping {
		t.Fatalf("%v, want STOPPING", st)
	}
	if !set.calendarFire(s) {
		t.Error("a time that came while the service was stopping started nothing")
	}
	if set.calendarFire(s) {
		t.Error("a second time during the same stop counted as another start")
	}
	if err := os.WriteFile(dir+"/go", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	eventually(t, "not started again after the stop", ups(2))
}

// A reload that comes as the calendar timer fires does not lose the run:
// the timer's function finds itself replaced, and did nothing.
func TestCalendarReloadAsTheTimerFires(t *testing.T) {
	for _, unload := range []bool{false, true} {
		set, logger := newTestSet()
		s := sleeper(set, "c")
		if err := s.Record().SetStartOnCalendar("2020-01-01 00:00:00"); err != nil {
			t.Fatal(err)
		}
		cs := NewCalendarStarter(set, logger)
		defer cs.Close()
		defer set.StopService(s)
		due := time.Date(2020, 1, 1, 0, 0, 0, 0, time.Local)
		now := due
		cs.now = func() time.Time { return now }

		// Fired, its function waiting for cs.mu.
		fired := make(chan struct{})
		cs.mu.Lock()
		cs.timers["c"] = time.AfterFunc(0, func() { close(fired) })
		cs.nominal["c"], cs.timings["c"] = due, calTiming{}
		cs.mu.Unlock()
		<-fired
		now = due.Add(time.Millisecond)
		if unload {
			cs.Remove("c")
		}
		cs.Add(s)
		if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
			t.Errorf("unload %v: %v, want started for the time that came", unload, got)
		}
	}
}

// A calendar whose last time has come and gone, its run made, is not run
// again by a reload.
func TestCalendarReloadAfterTheLastTime(t *testing.T) {
	set, logger := newTestSet()
	s := sleeper(set, "c")
	if err := s.Record().SetStartOnCalendar("2020-01-01 00:00:00"); err != nil {
		t.Fatal(err)
	}
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()
	defer set.StopService(s)
	due := time.Date(2020, 1, 1, 0, 0, 0, 0, time.Local)
	cs.now = func() time.Time { return due.Add(time.Millisecond) }
	cs.mu.Lock()
	cs.armFromLocked("c", s.Record().StartOnCalendar(), due.Add(-time.Second), due, calTiming{})
	cs.mu.Unlock()
	mustReachState(t, s, StateStarted)
	for _, unload := range []bool{false, true} {
		if unload {
			cs.Remove("c")
		}
		cs.Add(s)
		cs.mu.Lock()
		armed := cs.timers["c"] != nil
		cs.mu.Unlock()
		if armed {
			t.Errorf("unload %v: a timer is armed for a time that had its run", unload)
		}
	}
}

// PendingRun has a start whose time has gone by and whose randomized delay
// has not, and nothing before that time or after a removal; show prints it.
func TestCalendarPendingRun(t *testing.T) {
	old := calendarJitter
	defer func() { calendarJitter = old }()
	calendarJitter = func(d time.Duration) time.Duration { return d }
	set, logger := newTestSet()
	s := NewScriptedService(set, "pending")
	s.SetStartCommand([]string{"/bin/true"})
	set.AddService(s)
	s.Record().SetStartOnCalendarRandomizedDelay(time.Hour)
	cs := NewCalendarStarter(set, logger)
	defer cs.Close()

	if err := s.Record().SetStartOnCalendar("2099-01-01 00:00:00"); err != nil {
		t.Fatal(err)
	}
	cs.Add(s)
	if p := cs.PendingRun("pending"); !p.IsZero() {
		t.Errorf("pending %v before the time named", p)
	}
	cs.Remove("pending")
	if err := s.Record().SetStartOnCalendar("*-*-* *:*:*"); err != nil {
		t.Fatal(err)
	}
	cs.Add(s)
	var due time.Time
	for end := time.Now().Add(10 * time.Second); due.IsZero() && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		due = cs.PendingRun("pending")
	}
	if left := time.Until(due); left < 59*time.Minute || left > time.Hour {
		t.Fatalf("pending %v, want just under an hour from now", due)
	}
	if show := RenderShow(s); !strings.Contains(show, "OnCalendarPendingTimestamp="+due.Format(time.RFC3339)+"\n") {
		t.Errorf("not in show:\n%s", show)
	}
	cs.Remove("pending")
	if p := cs.PendingRun("pending"); !p.IsZero() {
		t.Errorf("pending %v after Remove", p)
	}
}

func lastRun(c *CalendarStarter, name string) (time.Time, bool) {
	last, ok := c.set.readNameStamp(calendarStampPath, name)
	return c.lastRunLocked(name, last, ok)
}

// A record that cannot be read for now (/var hangs) holds up the one timer:
// what a reload and show ask of the calendars, with the scheduling lock held,
// does not wait for it.
func TestCalendarRecordThatHangsHoldsUpNobody(t *testing.T) {
	for _, atBoot := range []bool{false, true} {
		old := cronPersistDir
		cronPersistDir = t.TempDir()
		defer func() { cronPersistDir = old }()
		set, logger := newTestSet()
		s := sleeper(set, "p")
		s.Record().SetStartOnCalendar("*-*-* 03:00:00")
		s.Record().SetStartOnCalendarPersistent(true)
		cs := NewCalendarStarter(set, logger)
		defer cs.Close()
		defer set.StopService(s)

		var hangs atomic.Bool
		begun := make(chan struct{}, 1)
		content := make(chan string, 1) // what the read returns in the end
		oldRead := readStampFile
		readStampFile = func(path string, max int64) ([]byte, error) {
			if !hangs.CompareAndSwap(true, false) {
				return oldRead(path, max)
			}
			begun <- struct{}{}
			return []byte(<-content), nil
		}
		defer func() { readStampFile = oldRead }()
		read := make(chan struct{}) // closed once recordFirst is done
		if atBoot {
			// With no record at load it is looked for again after the boot.
			set.bootServiceName = "boot"
			cs.Add(s)
			waitUntil(t, "the timer to have looked", func() bool {
				set.bootWaitMu.Lock()
				defer set.bootWaitMu.Unlock()
				return len(set.bootWait) == 1
			})
			hangs.Store(true)
			go func() { defer close(read); cs.recordFirst("p") }()
		} else {
			hangs.Store(true)
			cs.Add(s)
		}
		select {
		case <-begun:
		case <-time.After(20 * time.Second):
			t.Fatal("the record is not read")
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			cs.PendingRun("p") // show
			cs.Remove("other") // a reload
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("at boot %v: show and reload wait for the read", atBoot)
		}
		// Nothing missed at load, or the timer would go on to write a
		// record after this round.
		last := time.Now()
		if atBoot {
			last = last.Add(-48 * time.Hour)
		}
		content <- last.Format(time.RFC3339Nano)
		<-done
		if atBoot {
			<-read
			if got := waitState(t, s, StateStarted, 20*time.Second); got != StateStarted {
				t.Errorf("%v, want the missed time caught up", got)
			}
			continue
		}
		waitUntil(t, "the calendar to be armed", func() bool {
			cs.mu.Lock()
			defer cs.mu.Unlock()
			return cs.specs["p"] != nil
		})
	}
}
