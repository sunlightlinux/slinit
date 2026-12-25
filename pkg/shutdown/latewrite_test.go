package shutdown

import (
	"fmt"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/statefile"
	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// shortLateWrites makes a write that hangs be given up at once, and
// forgets one left behind when the test ends.
func shortLateWrites(t *testing.T) {
	t.Helper()
	origTail, origClock, origPersist, origWrite := journalTailTimeout, clockWriteTimeout, persistJournalTail, writeClockFunc
	t.Cleanup(func() {
		journalTailTimeout, clockWriteTimeout, persistJournalTail, writeClockFunc = origTail, origClock, origPersist, origWrite
		lateWriteStuck.Store(false)
		lateFileStuck.Store(false)
	})
	journalTailTimeout, clockWriteTimeout = 10*time.Millisecond, 10*time.Millisecond
}

// reachesReboot runs shutdown, whose reboot call is the fake's of
// fakeCrash, and reports whether it got there.
func reachesReboot(t *testing.T, f *crashFakes, what string, shutdown func()) {
	t.Helper()
	go shutdown()
	select {
	case <-f.rebooted:
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: the shutdown never reached the reboot call", what)
	}
}

// The journal's tail and the clock timestamp are on /var. A write to a
// file system that does not answer does not return, and the shutdown
// waited for it for ever, before the unmounts and the reboot call.
func TestAWriteThatHangsDoesNotHoldTheShutdown(t *testing.T) {
	for _, c := range []struct {
		name        string
		tail, clock bool
		run         func()
	}{
		{"journal tail", true, false, func() { Execute(service.ShutdownReboot, testLogger()) }},
		{"clock timestamp", false, true, func() { Execute(service.ShutdownReboot, testLogger()) }},
		{"clock timestamp, forced", false, true, func() { ExecuteForce(service.ShutdownReboot, testLogger()) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := fakeCrash(t)
			shortLateWrites(t)
			origGrace := killGracePeriod
			t.Cleanup(func() { killGracePeriod = origGrace })
			killGracePeriod = 0
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			persistJournalTail = func(*logging.Logger) {
				if c.tail {
					<-release
				}
			}
			writeClockFunc = func() error {
				if c.clock {
					<-release
				}
				return nil
			}
			reachesReboot(t, f, c.name, c.run)
		})
	}
}

// An execve waits for every thread of the process, and the one left in a
// write that hangs does not end: no fresh image then, and no soft reboot,
// whose caller reboots the machine instead.
func TestNoExecBesideAWriteLeftBehind(t *testing.T) {
	f := fakeCrash(t)
	shortLateWrites(t)
	origGrace, origExec := killGracePeriod, execFunc
	t.Cleanup(func() { killGracePeriod, execFunc = origGrace, origExec })
	killGracePeriod = 0
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var writes atomic.Int32 // in a goroutine left behind
	persistJournalTail = func(*logging.Logger) { writes.Add(1); <-release }
	execs := 0
	execFunc = func(string, []string, []string) error { execs++; return syscall.EPERM }

	if err := SoftReboot(testLogger(), nil); err == nil {
		t.Error("SoftReboot reported no failure, so nothing reboots the machine")
	}
	if execs != 0 {
		t.Errorf("SoftReboot: %d exec(s) beside a write that does not return", execs)
	}

	freshImageHooks(t, 1, true)
	fresh := 0
	freshImageFunc = func(finalState, *logging.Logger) error { fresh++; return syscall.EPERM }
	reachesReboot(t, f, "after a failed soft reboot", func() { Execute(service.ShutdownReboot, testLogger()) })
	if fresh != 0 {
		t.Errorf("a fresh image was executed beside a write that does not return")
	}
	if n := writes.Load(); n != 1 {
		t.Errorf("the journal's tail was written %d times, want once: the second would wait too", n)
	}
}

// wtmp is on /var as well. A record left behind in a file system that does
// not answer holds an execve up like any other write; one that waited for
// a reader's lock ends with the reader, in the sweep, and is no reason to
// turn a soft reboot into a full one.
func TestUtmpWritesLeftBehind(t *testing.T) {
	for _, queued := range []bool{false, true} {
		for _, stuck := range []bool{true, false} {
			t.Run(fmt.Sprintf("queued %v, stuck %v", queued, stuck), func(t *testing.T) {
				f := fakeCrash(t)
				shortLateWrites(t)
				origGrace, origExec, origFlush, origLimit := killGracePeriod, execFunc, flushUtmp, utmpFlushTimeout
				origLogout, origShut, origPid, origKill, origWtmp := logoutAllUsersFunc, logShutdownFunc, getpidFunc, killFunc, wtmpEnabled
				t.Cleanup(func() {
					killGracePeriod, execFunc, flushUtmp, utmpFlushTimeout = origGrace, origExec, origFlush, origLimit
					logoutAllUsersFunc, logShutdownFunc, getpidFunc, killFunc, wtmpEnabled = origLogout, origShut, origPid, origKill, origWtmp
					utmpLeft = nil
				})
				killGracePeriod, wtmpEnabled = 0, true
				utmpFlushTimeout = 10 * time.Millisecond
				journalTailTimeout = 30 * time.Second
				tails, syncs := 0, 0
				persistJournalTail = func(*logging.Logger) { tails++ }
				origCmd := syncChildCmd
				t.Cleanup(func() { syncChildCmd = origCmd })
				syncChildCmd = func() *exec.Cmd { syncs++; return origCmd() }
				hold := make(chan struct{})
				end := sync.OnceFunc(func() { close(hold) })
				t.Cleanup(end)
				logoutAllUsersFunc = func() int { return 0 }
				logShutdownFunc = func() bool { return true }
				if queued {
					flushUtmp = func(limit time.Duration) bool {
						select {
						case <-hold:
							return true
						case <-time.After(limit):
							return false
						}
					}
				} else {
					logoutAllUsersFunc = func() int { <-hold; return 0 }
				}
				getpidFunc = func() int { return 1 }
				killFunc = func(_ int, sig syscall.Signal) error {
					if sig == syscall.SIGKILL && !stuck {
						end() // the reader that held the lock is gone
						utmpFlushTimeout = 30 * time.Second
					}
					return syscall.ESRCH
				}
				execs := 0
				execFunc = func(string, []string, []string) error { execs++; return nil }
				err := SoftReboot(testLogger(), nil)
				if want := !stuck; (execs == 1) != want || (err == nil) != want {
					t.Errorf("%d exec(s), %v; want the exec: %v", execs, err, want)
				}
				if !stuck {
					return
				}
				if tails+syncs != 0 {
					t.Errorf("%d sync(s) and %d journal tail(s) before a full reboot", syncs, tails)
				}
				// The journal may be on a disk that answers.
				writeJournalTail(testLogger())
				if tails != 1 {
					t.Error("the full reboot does not write the journal's tail")
				}
				lateWriteStuck.Store(false)
				freshImageHooks(t, 1, true)
				fresh := 0
				freshImageFunc = func(finalState, *logging.Logger) error { fresh++; return syscall.EPERM }
				reachesReboot(t, f, "the full one", func() { Execute(service.ShutdownReboot, testLogger()) })
				if fresh != 0 {
					t.Error("a fresh image was executed beside it")
				}
			})
		}
	}
}

// The record of a timer or a pin is written on a thread nobody in the
// shutdown knows: with its disk gone it held up either exec for good.
func TestNoExecBesideAStateWrite(t *testing.T) {
	for _, stuck := range []bool{true, false} {
		t.Run(fmt.Sprintf("stuck %v", stuck), func(t *testing.T) {
			f := fakeCrash(t)
			shortLateWrites(t)
			origGrace, origExec, origLimit, origCmd := killGracePeriod, execFunc, stateWriteTimeout, syncChildCmd
			t.Cleanup(func() {
				killGracePeriod, execFunc, stateWriteTimeout, syncChildCmd = origGrace, origExec, origLimit, origCmd
			})
			killGracePeriod = 0
			persistJournalTail = nil
			end := sync.OnceFunc(statefile.Begin())
			t.Cleanup(end)
			stateWriteTimeout = 10 * time.Millisecond
			if !stuck {
				// It ends while it is waited for.
				stateWriteTimeout = 30 * time.Second
				syncChildCmd = func() *exec.Cmd {
					time.AfterFunc(10*time.Millisecond, end)
					return origCmd()
				}
			}
			execs := 0
			execFunc = func(string, []string, []string) error { execs++; return nil }
			err := SoftReboot(testLogger(), nil)
			if want := !stuck; (execs == 1) != want || (err == nil) != want {
				t.Errorf("SoftReboot: %d exec(s), %v; want the exec: %v", execs, err, want)
			}
			if !stuck {
				return
			}
			lateWriteStuck.Store(false) // a shutdown with no soft reboot before it
			freshImageHooks(t, 1, true)
			fresh := 0
			freshImageFunc = func(finalState, *logging.Logger) error { fresh++; return syscall.EPERM }
			reachesReboot(t, f, "the full one", func() { Execute(service.ShutdownReboot, testLogger()) })
			if fresh != 0 {
				t.Error("a fresh image was executed beside it")
			}
		})
	}
}

func TestSettleForExec(t *testing.T) {
	shortLateWrites(t)
	origFlush, origLimit, origUtmp := flushUtmp, stateWriteTimeout, utmpFlushTimeout
	t.Cleanup(func() { flushUtmp, stateWriteTimeout, utmpFlushTimeout, utmpLeft = origFlush, origLimit, origUtmp, nil })
	stateWriteTimeout, utmpFlushTimeout = 10*time.Millisecond, 10*time.Millisecond
	flushUtmp = nil
	origBefore, origClose := beforeExec, switchCloseWait
	t.Cleanup(func() { beforeExec, switchCloseWait = origBefore, origClose })
	before := 0
	beforeExec = func() { before++ }
	if err := SettleForExec(testLogger()); err != nil || before != 1 {
		t.Errorf("with nothing under way: %v, %d call(s) of beforeExec", err, before)
	}
	end := statefile.Begin()
	err := SettleForExec(testLogger())
	end()
	if before != 1 {
		t.Error("closed beside a write that does not end")
	}
	if err == nil {
		t.Error("no error beside a write that does not end")
	}
	// Its thread may be there still, whatever is counted now.
	if err := SettleForExec(testLogger()); err == nil {
		t.Error("the write left behind is forgotten")
	}
	lateWriteStuck.Store(false)
	flushUtmp = func(time.Duration) bool { return false }
	if err := SettleForExec(testLogger()); err == nil {
		t.Error("no error beside a utmp write that does not end")
	}
	lateWriteStuck.Store(false)
	flushUtmp, switchCloseWait = nil, 10*time.Millisecond
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(func() { release(); unixsock.Settle(20 * time.Second) })
	beforeExec = func() { unixsock.CloseWithin(closerFunc(func() { <-hold }), nil, 0) }
	if err := SettleForExec(testLogger()); err == nil {
		t.Error("no error beside a close that does not end")
	}
	// It has ended when the switch is asked for again.
	release()
	beforeExec, switchCloseWait = func() {}, 20*time.Second
	if err := SettleForExec(testLogger()); err != nil {
		t.Errorf("again, with the close ended: %v", err)
	}
}
