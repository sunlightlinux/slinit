package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

// cgroupWithWorker is a started service with exit-type = cgroup whose main
// process, main, runs while one other process, worker, is in its cgroup: a
// directory with files standing in for the kernel's. empty makes the cgroup
// read as empty once the worker is gone.
func cgroupWithWorker(t *testing.T, worker *exec.Cmd, setup func(*ProcessService)) (set *ServiceSet, svc *ProcessService, main int, workerDone chan syscall.WaitStatus, empty func()) {
	t.Helper()
	set, _ = newTestSet()
	dir := t.TempDir()
	cg := filepath.Join(dir, "cg")
	if err := os.Mkdir(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, v string) {
		tmp := filepath.Join(dir, name+".tmp")
		if err := os.WriteFile(tmp, []byte(v), 0o644); err != nil {
			t.Error(err)
			return
		}
		if err := os.Rename(tmp, filepath.Join(cg, name)); err != nil {
			t.Error(err)
		}
	}
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	workerDone = make(chan syscall.WaitStatus, 1)
	go func() {
		_ = worker.Wait()
		workerDone <- worker.ProcessState.Sys().(syscall.WaitStatus)
	}()
	t.Cleanup(func() { _ = worker.Process.Kill() })
	write("cgroup.events", "populated 1\nfrozen 0\n")
	write("cgroup.procs", strconv.Itoa(worker.Process.Pid)+"\n")

	svc = NewProcessService(set, "p")
	svc.SetCommand(trappingMain(t, dir))
	svc.SetExitType(ExitTypeCgroup)
	if setup != nil {
		setup(svc)
	}
	main = startStopTest(t, set, svc, dir)
	runsIn(svc.Record(), cg)
	return set, svc, main, workerDone, func() { write("cgroup.events", "populated 0\nfrozen 0\n") }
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
	// On this line a stop signals the cgroup with kill-mode = control-group.
	set, svc, _, done, empty := cgroupWithWorker(t, exec.Command("sleep", "60"), func(s *ProcessService) {
		s.Record().SetKillMode(KillModeControlGroup)
	})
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
