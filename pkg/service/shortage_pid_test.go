package service

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// The daemon's pid could not be looked up for want of a descriptor: the
// start waits for it, as for a pid file not written yet, rather than fail
// and leave the daemon running with nothing supervising it.
func TestDaemonPIDWithoutDescriptors(t *testing.T) {
	for _, guess := range []bool{false, true} {
		t.Run(fmt.Sprintf("guess-main-pid=%v", guess), func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "daemon.pid")
			fail := failTimes(2)
			swapVar(t, &readPIDFileInfo, func(p string) (int, process.PIDResult, process.PIDFileInfo, error) {
				if err := fail(); err != nil {
					return 0, process.PIDResultFailed, process.PIDFileInfo{}, err
				}
				return process.ReadPIDFileInfo(p)
			})
			swapVar(t, &guessMainPID, func(string) (int, error) {
				if err := fail(); err != nil {
					return 0, fmt.Errorf("guess-main-pid: %w", err)
				}
				pid, _, err := process.ReadPIDFile(pidFile)
				return pid, err
			})
			set, log := newTestSet()
			svc := NewBGProcessService(set, "bg")
			svc.SetCommand(bgTestLongDaemon(pidFile))
			if guess {
				svc.Record().SetGuessMainPID(true)
			} else {
				svc.SetPIDFile(pidFile)
			}
			set.AddService(svc)
			set.StartService(svc)
			t.Cleanup(func() { stopBGTestService(t, set, svc, pidFile) })
			waitUntil(t, "the start to end", func() bool { return svc.State() != StateStarting })
			if st := svc.State(); st != StateStarted {
				t.Fatalf("state = %v, want STARTED; errors %q", st, log.errors)
			}
			want := waitForDaemonPID(t, pidFile, 0, time.Second)
			if got := svc.PID(); got != want {
				t.Errorf("PID = %d, want the daemon's, %d", got, want)
			}
		})
	}
}

// The same for a stop that comes while the launcher runs: it must find
// the daemon and end it.
func TestStopDuringStartWithoutDescriptors(t *testing.T) {
	dir := t.TempDir()
	pidFile, launched := filepath.Join(dir, "daemon.pid"), filepath.Join(dir, "launched")
	fail := failTimes(2)
	swapVar(t, &guessMainPID, func(string) (int, error) {
		if err := fail(); err != nil {
			return 0, err
		}
		pid, _, err := process.ReadPIDFile(pidFile)
		return pid, err
	})
	set, _ := newTestSet()
	svc := NewBGProcessService(set, "bg")
	// The launcher takes SIGTERM and SIGINT as "finish now", and exits 0.
	svc.SetCommand([]string{"/bin/sh", "-c", "trap 'exit 0' TERM INT; sleep 300 & echo $! > " + pidFile +
		"; : > " + launched + "; while :; do sleep 0.05; done"})
	svc.Record().SetGuessMainPID(true)
	set.AddService(svc)
	set.StartService(svc)
	waitUntil(t, "the launcher", func() bool { _, err := os.Stat(launched); return err == nil })
	pid := waitForDaemonPID(t, pidFile, 0, time.Second)
	set.StopService(svc)
	if got := waitState(t, svc, StateStopped, 20*time.Second); got != StateStopped {
		t.Fatalf("state = %v, want STOPPED", got)
	}
	if processAlive(pid) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Error("the daemon outlived the stop")
	}
}

// The start time that tells the daemon from a later process of its pid is
// read again when it could not be at first.
func TestDaemonStartTimeReadLater(t *testing.T) {
	var calls atomic.Int32
	swapVar(t, &watchDaemon, func(int) (*process.ExitNotice, error) { return nil, syscall.EMFILE })
	swapVar(t, &procStartTime, func(int) string {
		switch calls.Add(1) {
		case 1:
			return "" // no descriptor
		case 2:
			return "100"
		}
		return "200" // the pid now is another process's
	})
	pidFile := filepath.Join(t.TempDir(), "daemon.pid")
	set, _ := newTestSet()
	svc := NewBGProcessService(set, "bg")
	svc.SetCommand(bgTestLongDaemon(pidFile))
	svc.SetPIDFile(pidFile)
	set.AddService(svc)
	set.StartService(svc)
	pid := waitForDaemonPID(t, pidFile, 0, 5*time.Second)
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
	waitUntil(t, "the pid to count as reused", func() bool { return calls.Load() > 2 && svc.State() == StateStopped })
}
