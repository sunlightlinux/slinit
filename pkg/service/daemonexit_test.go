package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The end of a daemon is told, not found by a timer each daemon has.
func TestDaemonEndNeedsNoPolling(t *testing.T) {
	oldPoll, oldMin := daemonPollInterval.Load(), daemonMinRun.Load()
	daemonPollInterval.Store(time.Hour)
	t.Cleanup(func() { daemonPollInterval.Store(oldPoll); daemonMinRun.Store(oldMin) })
	start := func(min time.Duration) (*ServiceSet, *BGProcessService) {
		daemonMinRun.Store(min)
		set, _ := newTestSet()
		pf := filepath.Join(t.TempDir(), "pid")
		svc := NewBGProcessService(set, "svc")
		svc.SetCommand([]string{"/bin/sh", "-c", "sleep 1000 >/dev/null 2>&1 & echo $! > " + pf})
		svc.SetPIDFile(pf)
		set.AddService(svc)
		set.StartService(svc)
		mustReachState(t, svc, StateStarted)
		return set, svc
	}
	_, died := start(0)
	syscall.Kill(died.PID(), syscall.SIGKILL)
	mustReachState(t, died, StateStopped)

	set, stopped := start(time.Hour) // which holds back no stop
	set.StopService(stopped)
	mustReachState(t, stopped, StateStopped)
}

// A daemon that ends at once is not started again without a pause, as it
// was not while its end was polled for.
func TestDaemonThatEndsAtOnceIsHeldBack(t *testing.T) {
	old := daemonMinRun.Load()
	daemonMinRun.Store(time.Hour)
	t.Cleanup(func() { daemonMinRun.Store(old) })
	set, _ := newTestSet()
	pf := filepath.Join(t.TempDir(), "pid")
	svc := NewBGProcessService(set, "svc")
	svc.SetCommand([]string{"/bin/sh", "-c", "sleep 0.2 >/dev/null 2>&1 & echo $! > " + pf})
	svc.SetPIDFile(pf)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	pid := svc.PID()
	waitUntil(t, "the end of the daemon", func() bool { return syscall.Kill(pid, 0) != nil || procIsZombie(pid) })
	time.Sleep(100 * time.Millisecond) // time for a wrong reaction
	if st := svc.State(); st != StateStarted {
		t.Fatalf("state %v at once", st)
	}

	// A stop ends the wait, also without a stop-timeout to wake it.
	set.queueMu.Lock()
	svc.SetStopTimeout(0)
	set.queueMu.Unlock()
	set.StopService(svc)
	mustReachState(t, svc, StateStopped)
}

// A daemon that has just ended may have left workers. A stop before its end
// is acted on takes them down as it does with the daemon there: by the signal
// to its process group, by the stop-command, and by the one to the cgroup.
func TestStopReachesTheWorkersOfAnEndedDaemon(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip(err)
	}
	old := daemonMinRun.Load()
	daemonMinRun.Store(time.Hour)
	t.Cleanup(func() { daemonMinRun.Store(old) })
	for _, c := range []struct {
		name          string
		own           string // the worker is in a session of its own
		stopCommand   string // with the worker's pid for %s
		cgroup, alone bool
		timeout       time.Duration
		left          bool
	}{
		{name: "group"},
		{name: "group, stop-timeout", timeout: time.Hour},
		{name: "group after the stop-command", stopCommand: "true # %s"},
		{name: "group after the stop-command, stop-timeout", stopCommand: "true # %s", timeout: time.Hour},
		{name: "group after a stop-command that fails", stopCommand: "false # %s"},
		{name: "stop-command", own: "setsid ", stopCommand: "kill %s"},
		{name: "cgroup", own: "setsid ", cgroup: true},
		{name: "signal-process-only", alone: true, left: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			pf, wf := filepath.Join(dir, "pid"), filepath.Join(dir, "worker")
			script := filepath.Join(dir, "daemon")
			if err := os.WriteFile(script, []byte(c.own+"sleep 1000 &\necho $! > "+wf+"\nsleep 0.2\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			svc := NewBGProcessService(set, "svc")
			svc.SetCommand([]string{"/bin/sh", "-c", "setsid /bin/sh " + script + " >/dev/null 2>&1 & echo $! > " + pf})
			svc.SetPIDFile(pf)
			svc.SetStopTimeout(c.timeout)
			svc.Flags.SignalProcessOnly = c.alone
			set.AddService(svc)
			set.StartService(svc)
			mustReachState(t, svc, StateStarted)
			waitUntil(t, "the end of the daemon, seen by its monitor", func() bool {
				set.queueMu.Lock()
				defer set.queueMu.Unlock()
				return svc.endedDaemon > 0
			})
			b, _ := os.ReadFile(wf)
			worker, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			if worker <= 1 || syscall.Kill(worker, 0) != nil {
				t.Fatalf("no worker (%q)", b)
			}
			t.Cleanup(func() { killIfAlive(worker) })

			set.queueMu.Lock()
			if c.stopCommand != "" {
				svc.SetStopCommand([]string{"/bin/sh", "-c", fmt.Sprintf(c.stopCommand, strconv.Itoa(worker))})
			}
			if c.cgroup {
				if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), b, 0o644); err != nil {
					t.Error(err)
				}
				svc.Flags.KillAllOnStop = true
				svc.Record().SetCgroupPath(dir)
				svc.Record().runCgroup.Store(nil)
			}
			set.queueMu.Unlock()
			set.StopService(svc)
			mustReachState(t, svc, StateStopped)
			if c.left {
				if syscall.Kill(worker, 0) != nil || procIsZombie(worker) {
					t.Error("the worker was signalled")
				}
				return
			}
			waitUntil(t, "the end of the worker", func() bool { return syscall.Kill(worker, 0) != nil || procIsZombie(worker) })
		})
	}
}

// Of a daemon that has ended only the group it led is signalled, and never
// slinit's own, whose leader a pid file may name when slinit is not PID 1.
func TestSignalOfAnEndedDaemonSparesOwnGroup(t *testing.T) {
	spy := withKillSpy(t, stopCommandGrace)
	other := syscall.Getpgrp() + 1
	for _, c := range []struct {
		pid   int
		alone bool
		want  []int
	}{
		{syscall.Getpgrp(), false, nil},
		{1, false, nil},
		{0, false, nil},
		{other, true, nil},
		{other, false, []int{-other}},
	} {
		spy.pids = nil
		if err := signalDaemon(c.pid, syscall.SIGTERM, c.alone, true); err != nil {
			t.Error(err)
		}
		if got := spy.seen(); !slices.Equal(got, c.want) {
			t.Errorf("pid %d, alone %v: signalled %v, want %v", c.pid, c.alone, got, c.want)
		}
	}
}
