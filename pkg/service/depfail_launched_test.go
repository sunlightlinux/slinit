package service

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A dependency that dies while a service that depends on it is starting, and
// does not come back, fails that start. What the start has launched by then
// is ended, as by a stop: the service was declared STOPPED at once, and its
// process ran on with nothing supervising it, past a shutdown too.

// flakyDep restarts when it ends, until gone; if slow, that start is not over.
type flakyDep struct {
	ServiceRecord
	gone, slow bool
}

func newFlakyDep(set *ServiceSet) *flakyDep {
	d := &flakyDep{}
	d.ServiceRecord = *NewServiceRecord(d, set, "dep", TypeInternal)
	d.SetAutoRestart(RestartAlways)
	set.AddService(d)
	return d
}

func (d *flakyDep) BringUp() bool {
	if !d.gone && !d.slow {
		d.Started()
	}
	return !d.gone
}

func (d *flakyDep) BringDown()              { d.Stopped() }
func (d *flakyDep) CanInterruptStart() bool { return true }
func (d *flakyDep) InterruptStart() bool    { return true }

// dies is what ProcessService.handleTerminationLocked does; the restart
// fails, or takes its time.
func (d *flakyDep) dies() {
	d.services.WithGraphLock(func() {
		d.gone = !d.slow
		d.stopReason = ReasonTerminated
		d.forceStop = true
		d.doStop(false)
		d.services.processQueuesLocked()
		if d.state.Load() == StateStopping && d.waitingForDeps {
			d.Stopped()
			d.services.processQueuesLocked()
		}
	})
}

// failWhileStarting starts s, which depends on a flakyDep by dt, and has the
// dependency fail for good once launched says that s has something running.
func failWhileStarting(t *testing.T, set *ServiceSet, s Service, dt DependencyType, launched func() bool) *flakyDep {
	t.Helper()
	d := newFlakyDep(set)
	s.Record().AddDep(d, dt)
	set.StartService(d)
	set.StartService(s)
	waitUntil(t, "the launch", launched)
	wantState(t, s, StateStarting)
	d.dies()
	wantState(t, d, StateStopped)
	return d
}

func fifo(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// letGo lets a command waiting to read path go on.
func letGo(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if _, err := f.WriteString("x\n"); err != nil {
		t.Fatal(err)
	}
}

func wantFailedStart(t *testing.T, set *ServiceSet, s Service) {
	t.Helper()
	reached(t, s, StateStopped)
	set.WithGraphLock(func() {
		if r := s.Record(); !r.startFailed || r.stopReason != ReasonDepFailed {
			t.Errorf("failed %v, stop reason %v; want a start failed by its dependency", r.startFailed, r.stopReason)
		}
	})
	wantActive(t, set, 0)
}

func TestDependencyFailureEndsLaunchedProcess(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	up, over := filepath.Join(dir, "up"), filepath.Join(dir, "over")
	goOn := fifo(t, dir, "goon")
	s := NewProcessService(set, "s")
	// It is told to end, and takes its time.
	s.SetCommand([]string{"/bin/sh", "-c", "trap 'read x < " + goOn + "; echo x > " + over + "; exit 0' INT TERM\n" +
		"echo x > " + up + "; while :; do sleep 0.02; done"})
	s.SetReadyNotification(-1, "READY_FD") // it never says so
	set.AddService(s)

	failWhileStarting(t, set, s, DepMilestone, func() bool { return linesIn(up) == 1 })
	pid := s.PID()
	t.Cleanup(func() { killIfAlive(pid) })
	wantState(t, s, StateStopping)
	if set.CountActiveServices() != 1 {
		t.Error("a shutdown does not wait for the process")
	}
	letGo(t, goOn)
	wantFailedStart(t, set, s)
	if linesIn(over) != 1 {
		t.Error("STOPPED before its process ended")
	}
	if processAlive(pid) {
		t.Error("its process still runs")
	}
}

func TestDependencyFailureCancelsDelayedLaunch(t *testing.T) {
	set, _ := newTestSet()
	s := NewProcessService(set, "s")
	s.SetCommand([]string{"/bin/sleep", "60"})
	s.SetStartDelay(time.Hour)
	set.AddService(s)
	failWhileStarting(t, set, s, DepMilestone, func() bool { return true })
	wantFailedStart(t, set, s)
	set.WithGraphLock(func() {
		if s.waitingToLaunch() {
			t.Error("the launch is still to come")
		}
	})
}

// A start-command that is not to be interrupted runs to its end, and what it
// did is undone. A start asked for meanwhile comes after that.
func TestDependencyFailureUndoesStartCommand(t *testing.T) {
	for _, dt := range []DependencyType{DepRegular, DepMilestone} {
		t.Run(dt.String(), func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			ups, downs := filepath.Join(dir, "ups"), filepath.Join(dir, "downs")
			goOn := fifo(t, dir, "goon")
			s := NewScriptedService(set, "s")
			s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + ups + "; read x < " + goOn})
			s.SetStopCommand([]string{"/bin/sh", "-c", "echo x >> " + downs})
			set.AddService(s)

			d := failWhileStarting(t, set, s, dt, func() bool { return linesIn(ups) == 1 })
			wantState(t, s, StateStopping)
			d.gone = false
			set.StartService(s)
			wantState(t, s, StateStopping)
			if n := linesIn(ups); n != 1 {
				t.Errorf("start-command ran %d times, want 1: the first still runs", n)
			}
			set.StopService(s)
			letGo(t, goOn)
			reached(t, s, StateStopped)
			if n := linesIn(downs); n != 1 {
				t.Errorf("stop-command ran %d times, want 1", n)
			}
		})
	}
}

// The start-timeout goes on for such a start-command.
func TestDependencyFailureKeepsStartTimeout(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	ups := filepath.Join(dir, "ups")
	s := NewScriptedService(set, "s")
	s.SetStartCommand([]string{"/bin/sh", "-c", "trap '' INT; echo x >> " + ups + "; while :; do sleep 0.02; done"})
	s.SetStartTimeout(500 * time.Millisecond)
	s.SetStopTimeout(20 * time.Millisecond)
	set.AddService(s)
	ev := listen(s)
	failWhileStarting(t, set, s, DepRegular, func() bool { return linesIn(ups) == 1 })
	wantFailedStart(t, set, s)
	if n := ev.count(EventFailedStart); n != 1 {
		t.Errorf("%d failed starts reported, want 1", n)
	}
}

func TestDependencyFailureEndsBGProcess(t *testing.T) {
	for _, forked := range []bool{false, true} {
		t.Run(map[bool]string{false: "launcher", true: "daemon"}[forked], func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			pidFile, mark := filepath.Join(dir, "pid"), filepath.Join(dir, "mark")
			s := NewBGProcessService(set, "s")
			script := "echo $$ > " + mark + "; while :; do sleep 0.02; done"
			if forked { // its pid file comes later
				script = "sleep 60 > /dev/null 2>&1 & echo $! > " + mark
			}
			s.SetCommand([]string{"/bin/sh", "-c", script})
			s.SetPIDFile(pidFile)
			set.AddService(s)

			failWhileStarting(t, set, s, DepMilestone, func() bool {
				launcher := false
				set.WithGraphLock(func() { launcher = s.launcherPID > 0 })
				return linesIn(mark) == 1 && launcher != forked
			})
			pid := waitForDaemonPID(t, mark, 0, 10*time.Second)
			t.Cleanup(func() { killIfAlive(pid) })
			if forked {
				wantState(t, s, StateStopping)
				b, _ := os.ReadFile(mark)
				if err := os.WriteFile(pidFile, b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			wantFailedStart(t, set, s)
			if processAlive(pid) {
				t.Errorf("process %d still runs", pid)
			}
		})
	}
}

// A daemon whose pid file never comes is not waited for longer than the
// stop-timeout, or without one the start-timeout.
func TestDependencyFailureGivesUpOnPIDFile(t *testing.T) {
	for _, tc := range []struct {
		name        string
		start, stop time.Duration
	}{{"stop-timeout", time.Hour, 300 * time.Millisecond}, {"start-timeout", 300 * time.Millisecond, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			mark := filepath.Join(dir, "mark")
			s := NewBGProcessService(set, "s")
			s.SetCommand([]string{"/bin/sh", "-c", "sleep 60 > /dev/null 2>&1 & echo $! > " + mark})
			s.SetPIDFile(filepath.Join(dir, "pid"))
			s.SetStartTimeout(time.Hour)
			s.SetStopTimeout(tc.stop)
			set.AddService(s)
			failWhileStarting(t, set, s, DepMilestone, func() (forked bool) {
				set.WithGraphLock(func() {
					forked = linesIn(mark) == 1 && s.launcherPID == 0
					if forked {
						s.SetStartTimeout(tc.start)
					}
				})
				return forked
			})
			pid := waitForDaemonPID(t, mark, 0, 10*time.Second)
			t.Cleanup(func() { killIfAlive(pid) })
			wantState(t, s, StateStopping)
			wantFailedStart(t, set, s)
		})
	}
}

// lingering is a service whose process, told to end, does so once goOn is
// written to.
func lingering(t *testing.T, set *ServiceSet, dir string) (s *ProcessService, up, goOn string) {
	up, goOn = filepath.Join(dir, "up"), fifo(t, dir, "goon")
	s = NewProcessService(set, "s")
	s.SetCommand([]string{"/bin/sh", "-c", "trap 'read x < " + goOn + "; exit 0' INT TERM\n" +
		"echo x >> " + up + "; while :; do sleep 0.02; done"})
	s.SetReadyNotification(-1, "READY_FD") // it never says so
	set.AddService(s)
	return s, up, goOn
}

// A stop asked for while the failed start is still ending changes nothing of
// why it failed: on-failure is not for a dependency's failure.
func TestDependencyFailureKeepsReasonOverStop(t *testing.T) {
	for _, how := range []string{"stop", "force", "release"} {
		for _, counts := range []bool{false, true} {
			t.Run(how+map[bool]string{true: " counted"}[counts], func(t *testing.T) {
				set, _ := newTestSet()
				s, up, goOn := lingering(t, set, t.TempDir())
				rescue := addTestSvcs(t, set, "rescue")[0]
				s.SetOnFailure([]string{"rescue"})
				s.SetFailureConditions(FailureConditions{Dependency: counts})
				failWhileStarting(t, set, s, DepMilestone, func() bool { return linesIn(up) == 1 })
				pid := s.PID()
				t.Cleanup(func() { killIfAlive(pid) })
				wantState(t, s, StateStopping)
				switch how {
				case "stop":
					set.StopService(s)
				case "force":
					set.ForceStopService(s)
				case "release":
					set.ReleaseService(s)
				}
				letGo(t, goOn)
				reached(t, s, StateStopped)
				set.WithGraphLock(func() {
					if !s.startFailed || s.stopReason != ReasonDepFailed {
						t.Errorf("failed %v, stop reason %v", s.startFailed, s.stopReason)
					}
				})
				want := StateStopped
				if counts {
					want = StateStarted
				}
				wantState(t, rescue, want)
			})
		}
	}
}

// A start asked for while the failed one is still ending is a new start: it
// has the dependency started again, and fails if that fails.
func TestStartAfterDependencyFailureNeedsIt(t *testing.T) {
	for _, dt := range []DependencyType{DepRegular, DepMilestone} {
		for _, back := range []bool{true, false} {
			t.Run(dt.String()+map[bool]string{true: " back", false: " gone"}[back], func(t *testing.T) {
				set, _ := newTestSet()
				dir := t.TempDir()
				up, goOn := filepath.Join(dir, "up"), fifo(t, dir, "goon")
				s := NewScriptedService(set, "s")
				s.SetStartCommand([]string{"/bin/sh", "-c", "echo x >> " + up + "; [ $(wc -l < " + up + ") = 1 ] && read x < " + goOn + "; exit 0"})
				set.AddService(s)
				d := failWhileStarting(t, set, s, dt, func() bool { return linesIn(up) == 1 })
				wantState(t, s, StateStopping)
				wantState(t, d, StateStopped)
				d.gone = !back
				set.StartService(s)
				wantState(t, s, StateStopping)
				letGo(t, goOn)
				if !back {
					// STOPPED is also between the two starts.
					waitUntil(t, "the end", func() (over bool) {
						set.WithGraphLock(func() { over = s.State() == StateStopped })
						return over
					})
					if n := linesIn(up); n != 1 || !s.DidStartFail() {
						t.Errorf("launched %d times without its dependency", n)
					}
					wantActive(t, set, 0)
					return
				}
				reached(t, s, StateStarted)
				wantState(t, d, StateStarted)
				set.StopService(s)
				reached(t, s, StateStopped)
				wantState(t, d, StateStopped)
				wantActive(t, set, 0)
			})
		}
	}
}

// The same for a start after a plain stop, with a milestone the stop has let
// go of. A restart asked for is of the same run, which had its milestone.
func TestStartWhileStoppingNeedsMilestone(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "start", true: "restart"}[restart], func(t *testing.T) {
			set, _ := newTestSet()
			svcs := addTestSvcs(t, set, "stone", "s")
			stone, s := svcs[0], svcs[1]
			if err := set.AddDependency(s, stone, DepMilestone); err != nil {
				t.Fatal(err)
			}
			set.StartService(s)
			s.autoStop = false
			if restart {
				set.MarkRestartingService(s)
			}
			set.StopService(s)
			wantState(t, stone, StateStopped)
			set.StartService(s)
			stoppedNow(set, s)
			wantState(t, s, StateStarted)
			want := StateStarted
			if restart {
				want = StateStopped
			}
			wantState(t, stone, want)
			s.autoStop = true
			set.StopService(s)
			wantState(t, stone, StateStopped)
			wantActive(t, set, 0)
		})
	}
}

// A new run is under way while the stop still waits for a dependent, and its
// dependency fails: the command ends, the stop-command undoes the run before,
// and a start asked for meanwhile runs the command after that, once.
func TestDependencyFailureOfNewRunThenStart(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	log, goOn := filepath.Join(dir, "log"), fifo(t, dir, "goon")
	s := NewScriptedService(set, "job")
	s.SetStartCommand([]string{"/bin/sh", "-c", "echo up >> " + log + "; [ $(wc -l < " + log + ") = 2 ] && read x < " + goOn + "; exit 0"})
	s.SetStopCommand([]string{"/bin/sh", "-c", "echo down >> " + log})
	set.AddService(s)
	d := newFlakyDep(set)
	s.AddDep(d, DepMilestone)
	release := stopHeldByDependent(t, set, s)
	set.StartService(d)
	set.StartOnPath(s, "/y", func() {})
	waitUntil(t, "the new run", func() bool { return linesIn(log) == 2 })
	d.dies()
	wantState(t, d, StateStopped)
	d.gone = false
	set.StartService(s)
	wantState(t, d, StateStarted)
	release()
	letGo(t, goOn)
	reached(t, s, StateStarted)
	b, _ := os.ReadFile(log)
	if got := strings.Fields(string(b)); !slices.Equal(got, []string{"up", "up", "down", "up"}) {
		t.Errorf("commands %v", got)
	}
	set.StopService(s)
	reached(t, s, StateStopped)
	set.StopService(d)
	wantState(t, d, StateStopped)
	if n := linesIn(log); n != 5 {
		t.Errorf("%d commands in the end, want 5", n)
	}
}

// A shutdown that comes before such a start is made stops the milestone for
// good: brought back, it was waited for by the stops-last service that the
// start is for, and held by that one's dependency.
func TestStartWhileStoppingInShutdown(t *testing.T) {
	set, _ := newTestSet()
	svcs := addTestSvcs(t, set, "stone", "mid", "last")
	stone, mid, last := svcs[0], svcs[1], svcs[2]
	last.Flags.StopsLast = true
	if err := set.AddDependency(mid, stone, DepMilestone); err != nil {
		t.Fatal(err)
	}
	if err := set.AddDependency(last, mid, DepRegular); err != nil {
		t.Fatal(err)
	}
	set.StartService(last)
	stone.autoStop, mid.autoStop = false, false
	set.StopService(last)
	wantState(t, stone, StateStopping)
	wantState(t, mid, StateStopping)
	set.StartService(last)
	set.StopAllServices(ShutdownPoweroff)
	mid.autoStop = true
	stoppedNow(set, mid)
	stone.autoStop = true
	stoppedNow(set, stone)
	for _, s := range svcs {
		wantState(t, s, StateStopped)
	}
	wantActive(t, set, 0)
}

// What the dependency depends on fails, at its restart, another service as
// well, the only one to hold this one: let go of, it is stopping before the
// failure that comes by its dependency is acted on.
func TestDependencyFailureOfHolderToo(t *testing.T) {
	set, _ := newTestSet()
	s, up, goOn := lingering(t, set, t.TempDir())
	top := addTestSvcs(t, set, "top")[0]
	d := newFlakyDep(set)
	mid := newTestSvc(t, set, "mid")
	mid.SetAutoRestart(RestartAlways)
	set.AddService(mid)
	for _, e := range []struct {
		from, to Service
		dt       DependencyType
	}{{top, d, DepMilestone}, {top, s, DepRegular}, {mid, d, DepRegular}, {s, mid, DepMilestone}} {
		if err := set.AddDependency(e.from, e.to, e.dt); err != nil {
			t.Fatal(err)
		}
	}
	set.StartService(d)
	set.StartService(s)
	waitUntil(t, "the launch", func() bool { return linesIn(up) == 1 })
	pid := s.PID()
	t.Cleanup(func() { killIfAlive(pid) })
	d.slow = true
	d.dies()
	wantState(t, d, StateStarting)
	wantState(t, mid, StateStarting)
	set.StartService(top)
	set.ReleaseService(s)
	wantState(t, s, StateStarting)
	set.WithGraphLock(func() {
		d.stopReason = ReasonFailed
		d.failedToStart(false, true)
		set.processQueuesLocked()
	})
	wantState(t, top, StateStopped)
	wantState(t, s, StateStopping)
	letGo(t, goOn)
	reached(t, s, StateStopped)
	if processAlive(pid) {
		t.Error("its process still runs")
	}
	set.WithGraphLock(func() {
		if !s.startFailed || s.stopReason != ReasonDepFailed {
			t.Errorf("failed %v, stop reason %v", s.startFailed, s.stopReason)
		}
	})
	wantState(t, mid, StateStopped)
	wantActive(t, set, 0)
}
