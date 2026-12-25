package service

import (
	"os"
	"path/filepath"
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

// reached fails the test unless s gets to st.
func reached(t *testing.T, s Service, st ServiceState) {
	t.Helper()
	if got := waitState(t, s, st, 10*time.Second); got != st {
		t.Fatalf("%s stuck in %v, want %v", s.Name(), got, st)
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
		t.Run(map[DependencyType]string{DepRegular: "regular", DepMilestone: "milestone"}[dt], func(t *testing.T) {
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
