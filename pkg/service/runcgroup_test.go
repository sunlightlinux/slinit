package service

import (
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// runsIn makes cg the cgroup of rec's run, as a launch there does.
func runsIn(rec *ServiceRecord, cg string) {
	rec.services.queueMu.Lock()
	defer rec.services.queueMu.Unlock()
	rec.SetCgroupPath(cg)
	rec.runCgroup.Store(nil)
	rec.enterCgroup()
}

// A reload that gives a running service another cgroup is for its next
// start: what acts on this run stays with the cgroup its processes are in.
func TestReloadedCgroupIsForTheNextStart(t *testing.T) {
	for _, kind := range []string{"process", "bgprocess", "scripted"} {
		t.Run(kind, func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			var svc Service
			switch kind {
			case "process":
				s := NewProcessService(set, kind)
				s.SetCommand([]string{"/bin/sleep", "60"})
				svc = s
			case "bgprocess":
				pidFile := filepath.Join(dir, "pid")
				s := NewBGProcessService(set, kind)
				s.SetCommand([]string{"/bin/sh", "-c", "sleep 60 & echo $! > " + pidFile})
				s.SetPIDFile(pidFile)
				svc = s
			case "scripted":
				s := NewScriptedService(set, kind)
				s.SetStartCommand([]string{"/bin/true"})
				svc = s
			}
			set.AddService(svc)
			rec := svc.Record()
			set.StartService(svc)
			defer func() {
				set.StopService(svc)
				waitState(t, svc, StateStopped, 10*time.Second)
			}()
			mustReachState(t, svc, StateStarted)

			set.queueMu.Lock()
			rec.SetCgroupPath("/sys/fs/cgroup/next")
			var p process.ExecParams
			rec.ApplyProcessAttrs(&p) // a reload-command, a stop-command
			own, configured := rec.OwnCgroupPath(), rec.ConfiguredCgroupPath()
			rec.SetCgroupPath("")
			set.queueMu.Unlock()
			if p.CgroupPath != "" || own != "" {
				t.Errorf("a command of the run goes to %q, its cgroup is %q, want none", p.CgroupPath, own)
			}
			if configured != "/sys/fs/cgroup/next" {
				t.Errorf("the next start goes to %q", configured)
			}
		})
	}
}

// Its stop ends the processes in the cgroup of the run.
func TestStopAfterAReloadedCgroup(t *testing.T) {
	set, svc, _, done, empty := cgroupWithWorker(t, exec.Command("sleep", "60"), nil)
	next := t.TempDir()
	set.queueMu.Lock()
	svc.Record().SetCgroupPath(next)
	set.queueMu.Unlock()
	set.StopService(svc)
	select {
	case ws := <-done:
		if ws.Signal() != syscall.SIGTERM {
			t.Errorf("the process in the cgroup ended with %v, want SIGTERM", ws.Signal())
		}
	case <-time.After(10 * time.Second):
		t.Error("the stop did not signal the process in the cgroup of the run")
	}
	empty()
	mustReachState(t, svc, StateStopped)
	if got := svc.OwnCgroupPath(); got != next {
		t.Errorf("once stopped its cgroup is %q, want %q", got, next)
	}
}

// So does a process launched again in place: the watches on the cgroup stay
// with it, and the stop removes the cgroup that was used.
func TestSmoothRecoveryStaysInItsCgroup(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "p")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.SetRestartDelay(0)
	svc.Record().SetSmoothRecovery(true)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	defer stopWithin(t, set, svc, 10*time.Second)
	set.queueMu.Lock()
	svc.Record().SetCgroupPath("/sys/fs/cgroup/next")
	pid := svc.pid
	set.queueMu.Unlock()
	killIfAlive(pid)
	waitUntil(t, "the next process", func() bool { p := svc.PID(); return p > 0 && p != pid })
	if got := svc.OwnCgroupPath(); got != "" {
		t.Errorf("the next process is in %q, want the cgroup of the run", got)
	}
}

// The cgroup a stop has to leave is removed by the next start, not the one a
// reload has set since, in which the service never ran; nor when the old one
// has become another service's.
func TestStartRemovesTheCgroupTheRunLeft(t *testing.T) {
	old := removeCgroupTreeFunc
	defer func() { removeCgroupTreeFunc = old }()
	for _, taken := range []bool{false, true} {
		set, _ := newTestSet()
		left, leftPopulated := fakeCgroup(t)
		next, nextPopulated := fakeCgroup(t)
		leftPopulated(true)
		nextPopulated(false)
		s := NewScriptedService(set, "s")
		s.SetStartCommand([]string{"/bin/true"})
		rec := s.Record()
		set.AddService(s)
		set.StartService(s)
		mustReachState(t, s, StateStarted)
		runsIn(rec, left)
		set.queueMu.Lock()
		removeCgroupTreeFunc = func(string) error { return syscall.EBUSY }
		rec.SetDelegate(true, nil)
		rec.SetCgroupPath(next)
		set.queueMu.Unlock()
		set.StopService(s)
		mustReachState(t, s, StateStopped)

		leftPopulated(false)
		want := []string{left}
		if taken {
			other := NewProcessService(set, "other")
			other.Record().SetCgroupPath(left)
			set.AddService(other)
			want = nil
		}
		set.queueMu.Lock()
		var removed []string
		removeCgroupTreeFunc = func(p string) error { removed = append(removed, p); return nil }
		rec.state.Store(StateStarting)
		rec.removeDeadCgroup()
		rec.removeDeadCgroup() // done with
		rec.state.Store(StateStopped)
		set.queueMu.Unlock()
		if !slices.Equal(removed, want) {
			t.Errorf("another service's now %v: the start removed %v, want %v (the new one is %s)", taken, removed, want, next)
		}
	}
}

// A run in another cgroup that goes away as it should does not forget the
// one left before.
func TestCgroupLeftIsKeptOverARunElsewhere(t *testing.T) {
	set, _ := newTestSet()
	rec := NewInternalService(set, "s").Record()
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	rec.noteCgroupRemoval("/a", syscall.EBUSY)
	rec.noteCgroupRemoval("/b", nil)
	if rec.cgroupLeft != "/a" {
		t.Errorf("cgroupLeft = %q, want /a", rec.cgroupLeft)
	}
	rec.noteCgroupRemoval("/a", nil)
	if rec.cgroupLeft != "" {
		t.Errorf("cgroupLeft = %q once removed", rec.cgroupLeft)
	}
}
