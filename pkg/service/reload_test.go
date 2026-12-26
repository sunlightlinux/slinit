package service

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A scripted job reloads by its command while started, without
// $MAINPID; stopped, it reports not running.
func TestReloadCommandScripted(t *testing.T) {
	set, _ := newTestSet()
	out := t.TempDir() + "/reloaded"
	s := NewScriptedService(set, "nft")
	s.SetStartCommand([]string{"/bin/true"})
	s.SetReloadCommand([]string{"/bin/sh", "-c", `echo "pid=${MAINPID:-none}" > ` + out})
	set.AddService(s)
	if has, err := set.RunReloadCommand(s); has || err != nil {
		t.Errorf("stopped: has %v err %v, want not running", has, err)
	}
	set.StartService(s)
	defer set.StopService(s)
	mustState(t, s, StateStarted, 3*time.Second)
	if has, err := set.RunReloadCommand(s); !has || err != nil {
		t.Fatalf("started: has %v err %v", has, err)
	}
	if b, _ := os.ReadFile(out); strings.TrimSpace(string(b)) != "pid=none" {
		t.Errorf("reload saw %q", b)
	}
}

// A scripted job's reload has no bound with start-timeout 0 (a
// converted oneshot's), as systemd's; one a condition skipped is not
// running.
func TestReloadCommandScriptedBoundAndSkip(t *testing.T) {
	set, _ := newTestSet()
	s := NewScriptedService(set, "j")
	s.SetStartCommand([]string{"/bin/true"})
	s.SetReloadCommand([]string{"/bin/true"})
	s.SetStartTimeout(0)
	set.AddService(s)
	set.StartService(s)
	defer set.StopService(s)
	mustState(t, s, StateStarted, 3*time.Second)
	set.queueMu.Lock()
	spec, _ := s.reloadSpec(false)
	set.queueMu.Unlock()
	if !spec.running || spec.timeout != 0 {
		t.Errorf("start-timeout 0: running %v timeout %v, want no bound", spec.running, spec.timeout)
	}
	sk := NewScriptedService(set, "skipped")
	sk.SetStartCommand([]string{"/bin/true"})
	sk.SetReloadCommand([]string{"/bin/sh", "-c", "touch " + t.TempDir() + "/ran"})
	sk.Record().SetPredicates([]Predicate{{Kind: PredPathExists, Param: "/nonexistent/x"}})
	set.AddService(sk)
	set.StartService(sk)
	defer set.StopService(sk)
	mustState(t, sk, StateStarted, 3*time.Second)
	if has, err := set.RunReloadCommand(sk); has || err != nil {
		t.Errorf("skipped job: has %v err %v, want not running", has, err)
	}
}

// A stop, or a restart, asked for while a reload-command runs ends that
// command: it was left running beside the stop, and one that applies rules
// again (nftables) could do so after the stop-command had removed them.
func TestStopEndsReloadCommand(t *testing.T) {
	for _, restart := range []bool{false, true} {
		set, _ := newTestSet()
		dir := t.TempDir()
		s := NewScriptedService(set, "rules")
		s.SetStartCommand([]string{"/bin/true"})
		s.SetStartTimeout(0) // a converted oneshot's: the reload has no bound
		s.SetReloadCommand([]string{"/bin/sh", "-c", "trap 'echo term > " + dir + "/ended; exit 0' TERM; : > " + dir + "/running; while [ -d " + dir + " ]; do sleep 0.02; done"})
		set.AddService(s)
		set.StartService(s)
		mustState(t, s, StateStarted, 3*time.Second)
		res := make(chan error, 1)
		go func() {
			_, err := set.RunReloadCommand(s)
			res <- err
		}()
		waitFile(t, dir+"/running")
		if restart {
			if !restartAsked(set, s) {
				t.Fatal("not restarted")
			}
		} else {
			set.StopService(s)
		}
		select {
		case err := <-res:
			if err == nil || !strings.Contains(err.Error(), "stopped") {
				t.Errorf("restart=%v: reload returned %v, want an error naming the stop", restart, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("restart=%v: the reload-command outlived the stop", restart)
		}
		if b, _ := os.ReadFile(dir + "/ended"); strings.TrimSpace(string(b)) != "term" {
			t.Errorf("restart=%v: the reload-command got no SIGTERM", restart)
		}
		if restart {
			mustState(t, s, StateStarted, 3*time.Second)
			set.StopService(s)
		}
		mustState(t, s, StateStopped, 3*time.Second)
	}
}

// A main process that ends during its reload is not a stop asked for: the
// command, which may be what restarts the daemon, is left to finish.
func TestCrashLeavesReloadCommand(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	s := NewProcessService(set, "d")
	s.SetCommand([]string{"/bin/sleep", "100"})
	s.SetReloadCommand([]string{"/bin/sh", "-c", ": > " + dir + "/running; while [ -d " + dir + " ] && [ ! -e " + dir + "/go ]; do sleep 0.02; done"})
	set.AddService(s)
	set.StartService(s)
	mustState(t, s, StateStarted, 3*time.Second)
	res := make(chan error, 1)
	go func() {
		_, err := set.RunReloadCommand(s)
		res <- err
	}()
	waitFile(t, dir+"/running")
	if err := syscall.Kill(s.PID(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	mustState(t, s, StateStopped, 3*time.Second)
	if err := os.WriteFile(dir+"/go", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-res; err != nil {
		t.Errorf("reload returned %v", err)
	}
}

// restartAsked is a restart as a client asks for it.
func restartAsked(set *ServiceSet, s Service) bool {
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	ok := s.Restart()
	set.processQueuesLocked()
	return ok
}

// The command that a stop ends dies of the stop's SIGTERM: that is no failure
// of the service, whose stop was asked for (systemd 52ea5c8527), and what
// on-failure names does not start.
func TestStopDuringReloadIsNoFailure(t *testing.T) {
	for _, kind := range []string{"process", "scripted"} {
		t.Run(kind, func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			reload := []string{"/bin/sh", "-c", ": > " + dir + "/running; while [ -d " + dir + " ]; do sleep 0.02; done"}
			var s Service
			if kind == "process" {
				p := NewProcessService(set, "d")
				p.SetCommand([]string{"/bin/sleep", "100"})
				p.SetReloadCommand(reload)
				s = p
			} else {
				p := NewScriptedService(set, "d")
				p.SetStartCommand([]string{"/bin/true"})
				p.SetReloadCommand(reload)
				s = p
			}
			set.AddService(s)
			alarm := NewInternalService(set, "alarm")
			set.AddService(alarm)
			s.Record().SetOnFailure([]string{"alarm"})
			set.StartService(s)
			mustState(t, s, StateStarted, 3*time.Second)
			res := make(chan error, 1)
			go func() {
				_, err := set.RunReloadCommand(s)
				res <- err
			}()
			waitFile(t, dir+"/running")
			set.StopService(s)
			if err := <-res; err == nil {
				t.Error("the reload succeeded")
			}
			mustState(t, s, StateStopped, 3*time.Second)
			if s.Record().IsFailed() || alarm.State() != StateStopped {
				t.Errorf("failed %v, on-failure service %v", s.Record().IsFailed(), alarm.State())
			}
		})
	}
}
