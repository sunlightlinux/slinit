package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A payload decides how many cgroups it leaves behind. Their removal holds
// the service in STOPPING, not the queue lock.
func TestLargeCgroupTreeIsRemovedWithoutTheLock(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "d")
	svc.Record().SetCgroupPath("/sys/fs/cgroup/x")
	svc.Record().SetDelegate(true, nil)
	set.AddService(svc)

	oldTree, oldWhole := removeCgroupTreeFunc, removeWholeCgroupTree
	defer func() { removeCgroupTreeFunc, removeWholeCgroupTree = oldTree, oldWhole }()
	first := 0
	removeCgroupTreeFunc = func(string) error { first++; return process.ErrCgroupsLeft }
	began, goOn := make(chan string, 4), make(chan struct{})
	removeWholeCgroupTree = func(p string) error { began <- p; <-goOn; return nil }

	for run := 1; run <= 2; run++ {
		set.StartService(svc)
		set.StopService(svc)
		select {
		case p := <-began:
			if p != "/sys/fs/cgroup/x" {
				t.Errorf("removed %s", p)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the rest is never removed")
		}
		if !set.queueMu.TryLock() {
			t.Fatal("the queue lock is held")
		}
		set.queueMu.Unlock()
		if st := svc.State(); st != StateStopping {
			t.Errorf("state %v during the removal, want STOPPING", st)
		}
		goOn <- struct{}{}
		for end := time.Now().Add(5 * time.Second); svc.State() != StateStopped; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("state %v after the removal", svc.State())
			}
		}
		if first != run {
			t.Errorf("run %d: %d first removals", run, first)
		}
	}
}

// A signal to the cgroup stops after a number of cgroups. What it did not
// reach does not outlive the service: cgroup.kill comes before STOPPED, or
// the missed signal where no SIGKILL is wanted.
func TestMissedProcessesDoNotOutliveTheStop(t *testing.T) {
	for _, survive := range []bool{false, true} {
		set, _ := newTestSet()
		svc := NewInternalService(set, "d")
		set.AddService(svc)
		rec := svc.Record()
		dir := t.TempDir()
		for i := range 4200 {
			if err := os.Mkdir(filepath.Join(dir, strconv.Itoa(i)), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		kill := filepath.Join(dir, "cgroup.kill")
		for f, v := range map[string]string{kill: "", filepath.Join(dir, "cgroup.events"): "populated 0\n"} {
			if err := os.WriteFile(f, []byte(v), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		rec.SetCgroupPath(dir)
		rec.SetSurviveFinalKillSignal(survive)
		set.StartService(svc)
		if err := rec.signalCgroup(dir, syscall.SIGTERM); !errors.Is(err, process.ErrCgroupsNotSignalled) {
			t.Fatalf("signalCgroup: %v", err)
		}
		// A process turns up in each cgroup (a sleep): the second round
		// must reach them all.
		cmd := exec.Command("sleep", "60")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		for i := range 4200 {
			if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i), "cgroup.procs"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		last := ""
		// In the order the walk reads them, not sorted.
		f, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		ents, err := f.ReadDir(-1)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if e.IsDir() {
				last = e.Name()
			}
		}
		_ = os.WriteFile(filepath.Join(dir, last, "cgroup.procs"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o644)
		set.StopService(svc)
		if !set.queueMu.TryLock() {
			t.Fatal("the queue lock is held")
		}
		set.queueMu.Unlock()
		for end := time.Now().Add(10 * time.Second); svc.State() != StateStopped; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("state %v", svc.State())
			}
		}
		b, _ := os.ReadFile(kill)
		if want := map[bool]string{false: "1", true: ""}[survive]; string(b) != want {
			t.Errorf("survive-final-kill-signal %v: cgroup.kill is %q when STOPPED, want %q", survive, b, want)
		}
		if survive {
			time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
			if ws, err := cmd.Process.Wait(); err != nil || ws.Sys().(syscall.WaitStatus).Signal() != syscall.SIGTERM {
				t.Errorf("the process the signal missed: %v, %v", ws, err)
			}
		}
	}
}
