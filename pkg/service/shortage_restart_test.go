package service

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// refuseForks has the start of main processes fail with the errno stored,
// if any, and counts the attempts. With late the fork is good and the exec
// after it fails, as where slinit-runner has set the user first.
func refuseForks(t *testing.T, late bool) (errno, tries *atomic.Int32) {
	errno, tries = new(atomic.Int32), new(atomic.Int32)
	real := startMain
	swapVar(t, &startMain, func(p process.ExecParams) (int, <-chan process.ChildExit, error) {
		tries.Add(1)
		if e := errno.Load(); e != 0 {
			err := &process.ExecError{Stage: process.StageDoExec,
				Err: &os.PathError{Op: "fork/exec", Path: p.Command[0], Err: syscall.Errno(e)}}
			if !late {
				return 0, nil, err
			}
			p.Command, p.Running = []string{"/bin/false"}, make(chan bool, 1) // it never says so
			pid, exits, startErr := real(p)
			if startErr != nil {
				return pid, exits, startErr
			}
			failed := make(chan process.ChildExit, 1)
			go func() {
				exit := <-exits
				exit.ExecErr = err
				failed <- exit
			}()
			return pid, failed, nil
		}
		return real(p)
	})
	return errno, tries
}

func startFailed(set *ServiceSet, s Service) bool {
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	return s.State() == StateStopped && s.Record().startFailed
}

func pending(set *ServiceSet, s Service) bool {
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	return s.Record().restartPending
}

// restartKind is a service of each type that restarts by itself, and what
// ends its run.
type restartKind struct {
	name string
	make func(t *testing.T, set *ServiceSet) (svc Service, end func())
}

func killMain(t *testing.T, s Service) {
	t.Helper()
	pid := s.PID()
	if pid <= 0 {
		t.Fatalf("no process to end: pid %d", pid)
	}
	syscall.Kill(pid, syscall.SIGKILL)
}

var restartKinds = []restartKind{
	{"process", func(t *testing.T, set *ServiceSet) (Service, func()) {
		s := NewProcessService(set, "svc")
		s.SetCommand([]string{"/bin/sleep", "1000"})
		s.SetRestartDelay(0)
		return s, func() { killMain(t, s) }
	}},
	{"bgprocess", func(t *testing.T, set *ServiceSet) (Service, func()) {
		pf := filepath.Join(t.TempDir(), "pid")
		s := NewBGProcessService(set, "svc")
		s.SetCommand([]string{"/bin/sh", "-c", "sleep 1000 >/dev/null 2>&1 & echo $! > " + pf})
		s.SetPIDFile(pf)
		s.SetRestartDelay(0)
		return s, func() { killMain(t, s) }
	}},
	// It has no process to lose: it restarts with what it depends on.
	{"scripted", func(t *testing.T, set *ServiceSet) (Service, func()) {
		dep := NewInternalService(set, "dep")
		set.AddService(dep)
		s := NewScriptedService(set, "svc")
		s.SetStartCommand([]string{"/bin/true"})
		s.Record().AddDep(dep, DepRegular)
		return s, func() {
			set.queueMu.Lock()
			defer set.queueMu.Unlock()
			dep.Record().stopReason = ReasonFailed
			dep.Record().ForcedStop()
			set.processQueuesLocked()
		}
	}},
}

// eachRestartKind runs f with a service that is up, about to end with
// forks refused.
func eachRestartKind(t *testing.T, f func(t *testing.T, set *ServiceSet, log *recordingLogger, svc Service, end func(), errno, tries *atomic.Int32)) {
	for _, k := range restartKinds {
		for _, late := range []bool{false, true} {
			t.Run(k.name+map[bool]string{false: " fork", true: " exec"}[late], func(t *testing.T) {
				swapVar(t, &shortageRetryDelay, 50*time.Millisecond)
				errno, tries := refuseForks(t, late)
				log := &recordingLogger{}
				set := NewServiceSet(log)
				svc, end := k.make(t, set)
				svc.Record().SetAutoRestart(RestartAlways)
				set.AddService(svc)
				set.StartService(svc)
				mustReachState(t, svc, StateStarted)
				t.Cleanup(func() {
					errno.Store(0)
					set.StopService(svc)
					mustReachState(t, svc, StateStopped)
				})
				f(t, set, log, svc, end, errno, tries)
			})
		}
	}
}

func setRestartLimit(set *ServiceSet, svc Service, n int) {
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	svc.(interface {
		SetRestartLimits(time.Duration, int)
	}).SetRestartLimits(time.Hour, n)
}

// A service whose automatic restart found no process, memory or descriptor
// to be had comes back once there are some, and so does what waits for it.
func TestAutomaticRestartOutlastsShortage(t *testing.T) {
	eachRestartKind(t, func(t *testing.T, set *ServiceSet, log *recordingLogger, svc Service, end func(), errno, tries *atomic.Int32) {
		if svc.Type() != TypeScripted {
			setRestartLimit(set, svc, 0)
		}
		dept := NewInternalService(set, "dept")
		dept.Record().SetAutoRestart(RestartAlways)
		set.queueMu.Lock()
		dept.Record().AddDep(svc, DepRegular)
		set.queueMu.Unlock()
		set.AddService(dept)
		set.StartService(dept)
		mustReachState(t, dept, StateStarted)

		before := tries.Load()
		errno.Store(int32(syscall.EAGAIN))
		end()
		waitUntil(t, "three tries", func() bool { return tries.Load() >= before+3 })
		if log.count("out of processes") == 0 || log.count("next try in 50ms") == 0 {
			t.Error("the log does not say what is short and when the next try is")
		}
		errno.Store(0)
		mustReachState(t, svc, StateStarted)
		mustReachState(t, dept, StateStarted)
		set.StopService(dept)
	})
}

// Each such attempt counts as a restart.
func TestShortageRetriesCountAgainstLimits(t *testing.T) {
	for _, consecutive := range []bool{false, true} {
		eachRestartKind(t, func(t *testing.T, set *ServiceSet, log *recordingLogger, svc Service, end func(), errno, tries *atomic.Int32) {
			if svc.Type() == TypeScripted {
				t.Skip("no restart limit")
			}
			if consecutive {
				setRestartLimit(set, svc, 0)
				set.queueMu.Lock()
				svc.Record().SetStability(time.Hour, true)
				svc.Record().SetRestartMaxConsecutive(3)
				set.queueMu.Unlock()
			} else {
				setRestartLimit(set, svc, 3)
			}
			before := tries.Load()
			errno.Store(int32(syscall.ENOMEM))
			end()
			waitUntil(t, "the end of the restarts", func() bool { return svc.State() == StateStopped && set.CountActiveServices() == 0 })
			if n := tries.Load() - before; n != 3 {
				t.Errorf("%d tries, want 3", n)
			}
			if !startFailed(set, svc) || pending(set, svc) {
				t.Errorf("failed %v, pending %v", startFailed(set, svc), pending(set, svc))
			}
		})
	}
}

// A stop, or a stop pin, ends the waiting.
func TestStopEndsShortageRetries(t *testing.T) {
	for _, how := range []string{"stop", "pin", "shutdown"} {
		eachRestartKind(t, func(t *testing.T, set *ServiceSet, log *recordingLogger, svc Service, end func(), errno, tries *atomic.Int32) {
			// A pin is looked at when the wait is over, as in any
			// restart-delay; a stop ends it at once.
			if shortageRetryDelay = time.Hour; how == "pin" {
				shortageRetryDelay = 2 * time.Second
			}
			errno.Store(int32(syscall.EMFILE))
			end()
			waitUntil(t, how+": the wait for the next try", func() bool { return pending(set, svc) })
			if log.count("out of file descriptors") == 0 {
				t.Error("the log does not say what is short")
			}
			n := tries.Load()
			switch how {
			case "stop":
				set.StopService(svc)
			case "pin":
				set.PinStopService(svc)
			case "shutdown":
				set.StopAllServices(ShutdownHalt)
			}
			waitUntil(t, how+": nothing active", func() bool { return set.CountActiveServices() == 0 })
			set.queueMu.Lock()
			armed := svc.Record().shortageTimer != nil
			set.queueMu.Unlock()
			if armed || pending(set, svc) || tries.Load() != n {
				t.Errorf("%s: still waiting to start", how)
			}
		})
	}
}

// A start somebody asks for says at once that it failed: the first one, one
// after a stop, and one that takes over the wait.
func TestStartAskedForFailsWithShortage(t *testing.T) {
	eachRestartKind(t, func(t *testing.T, set *ServiceSet, log *recordingLogger, svc Service, end func(), errno, tries *atomic.Int32) {
		failed := func(what string) {
			t.Helper()
			waitUntil(t, what, func() bool { return startFailed(set, svc) })
			if pending(set, svc) {
				t.Errorf("%s: tried again", what)
			}
		}
		swapVar(t, &shortageRetryDelay, time.Hour)
		errno.Store(int32(syscall.EAGAIN))
		end()
		waitUntil(t, "the wait for the next try", func() bool { return pending(set, svc) })
		set.StartService(svc)
		failed("a start during the wait")
		set.StartService(svc)
		failed("a start after a failed one")
		errno.Store(0)
		set.StartService(svc)
		mustReachState(t, svc, StateStarted)
		errno.Store(int32(syscall.EAGAIN))
		set.RestartService(svc)
		failed("a restart asked for")
	})
}

// Any other failure of an automatic restart is final, as is every one where
// restart does not cover a failure.
func TestOtherRestartFailuresAreFinal(t *testing.T) {
	for _, c := range []struct {
		mode  AutoRestartMode
		errno syscall.Errno
	}{{RestartAlways, syscall.ENOENT}, {RestartAlways, syscall.EACCES}, {RestartOnSuccess, syscall.EAGAIN}} {
		t.Run(c.mode.String()+" "+c.errno.Error(), func(t *testing.T) {
			swapVar(t, &shortageRetryDelay, time.Millisecond)
			_, tries := refuseForks(t, false)
			counted := startMain
			startMain = func(p process.ExecParams) (int, <-chan process.ChildExit, error) {
				if tries.Load() == 0 {
					return counted(p)
				}
				tries.Add(1)
				return 0, nil, &process.ExecError{Stage: process.StageDoExec, Err: c.errno}
			}
			set, _ := newTestSet()
			svc := NewProcessService(set, "svc")
			svc.SetCommand([]string{"/bin/sleep", "0.1"})
			svc.SetRestartDelay(0)
			svc.Record().SetAutoRestart(c.mode)
			set.AddService(svc)
			set.StartService(svc)
			waitUntil(t, "the failed restart", func() bool { return startFailed(set, svc) })
			if n := tries.Load(); n != 2 || pending(set, svc) {
				t.Errorf("mode %v, %v: %d starts, want 2", c.mode, c.errno, n)
			}
		})
	}
}

// The next try comes after restart-delay, and not within a second.
func TestShortageRetryDelay(t *testing.T) {
	for delay, want := range map[time.Duration]string{0: "1s", 7 * time.Second: "7s"} {
		t.Run(want, func(t *testing.T) {
			log := &recordingLogger{}
			set := NewServiceSet(log)
			svc := NewProcessService(set, "svc")
			real, starts := startMain, 0
			swapVar(t, &startMain, func(p process.ExecParams) (int, <-chan process.ChildExit, error) {
				if starts++; starts == 1 {
					return real(p)
				}
				svc.SetRestartDelay(delay) // queueMu is held
				return 0, nil, &process.ExecError{Stage: process.StageDoExec, Err: syscall.EAGAIN}
			})
			svc.SetCommand([]string{"/bin/sleep", "0.1"})
			svc.SetRestartDelay(0)
			svc.Record().SetAutoRestart(RestartAlways)
			set.AddService(svc)
			set.StartService(svc)
			waitUntil(t, "the wait for the next try", func() bool { return log.count("next try in "+want) == 1 })
			set.StopService(svc)
			waitUntil(t, "the stop", func() bool { return !pending(set, svc) })
		})
	}
}

// The fork of a pre-start-command is part of the restart.
func TestPreStartShortageIsRetried(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "svc")
	svc.SetCommand([]string{"/bin/true"})
	svc.Record().SetAutoRestart(RestartAlways)
	set.AddService(svc)
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	svc.desired.Store(StateStarted)
	svc.state.Store(StateStarting)
	svc.autoStart, svc.inAutoRestart = true, true
	svc.preStartDoneLocked(&os.PathError{Op: "fork/exec", Path: "/bin/true", Err: syscall.EAGAIN}, false)
	if !svc.restartPending {
		t.Error("not tried again")
	}
	svc.cancelRestartTimer()
}

// The tries after a shortage do not restart the services part of this one
// again each time: a member whose own fork is refused then stays down.
func TestShortageRetriesRestartMembersOnce(t *testing.T) {
	swapVar(t, &shortageRetryDelay, 20*time.Millisecond)
	real := startMain
	var refuse, xTries, mStarts atomic.Int32
	swapVar(t, &startMain, func(p process.ExecParams) (int, <-chan process.ChildExit, error) {
		if p.Command[1] == "1001" { // m
			mStarts.Add(1)
		} else if xTries.Add(1); refuse.Add(-1) >= 0 {
			return 0, nil, &process.ExecError{Stage: process.StageDoExec, Err: syscall.EAGAIN}
		}
		return real(p)
	})
	set := NewServiceSet(&recordingLogger{})
	x, m := NewProcessService(set, "x"), NewProcessService(set, "m")
	x.SetCommand([]string{"/bin/sleep", "1000"})
	m.SetCommand([]string{"/bin/sleep", "1001"})
	m.SetPartOf([]string{"x"})
	for _, s := range []*ProcessService{x, m} {
		s.SetRestartDelay(0)
		s.Record().SetAutoRestart(RestartAlways)
		set.AddService(s)
		set.StartService(s)
		mustReachState(t, s, StateStarted)
		t.Cleanup(func() { set.StopService(s); mustReachState(t, s, StateStopped) })
	}
	setRestartLimit(set, x, 0)

	refuse.Store(4)
	killMain(t, x)
	waitUntil(t, "x to try five times", func() bool { return xTries.Load() >= 6 })
	mustReachState(t, x, StateStarted)
	mustReachState(t, m, StateStarted)
	if n := mStarts.Load() - 1; n != 1 {
		t.Errorf("the member was restarted %d times, want once", n)
	}
}

// So is a smooth recovery's, which goes over to a restart.
func TestSmoothRecoveryOutlastsShortage(t *testing.T) {
	for _, k := range restartKinds[:2] {
		for _, late := range []bool{false, true} {
			t.Run(k.name+map[bool]string{false: " fork", true: " exec"}[late], func(t *testing.T) {
				swapVar(t, &shortageRetryDelay, 20*time.Millisecond)
				errno, tries := refuseForks(t, late)
				set, _ := newTestSet()
				svc, end := k.make(t, set)
				svc.Record().SetAutoRestart(RestartAlways)
				svc.(interface{ SetSmoothRecovery(bool) }).SetSmoothRecovery(true)
				setRestartLimit(set, svc, 0)
				set.AddService(svc)
				set.StartService(svc)
				mustReachState(t, svc, StateStarted)
				t.Cleanup(func() {
					errno.Store(0)
					set.StopService(svc)
					mustReachState(t, svc, StateStopped)
				})
				before := tries.Load()
				errno.Store(int32(syscall.EAGAIN))
				end()
				waitUntil(t, "three tries", func() bool { return tries.Load() >= before+3 })
				errno.Store(0)
				waitUntil(t, "a new process", func() bool { return svc.State() == StateStarted && svc.PID() > 0 })
			})
		}
	}
}
