package shutdown

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/bootmode"
	"github.com/sunlightlinux/slinit/pkg/service"
	"golang.org/x/sys/unix"
)

// TestCrashRecoveryNoPanic verifies that CrashRecovery is a no-op when
// there is no panic — it returns normally without side effects.
func TestCrashRecoveryNoPanic(t *testing.T) {
	// Should not panic or call os.Exit
	func() {
		defer CrashRecovery(false, false)
	}()
}

// TestCrashRecoveryContainerMode verifies that a panic in container mode
// causes an exit with code 111. We use a subprocess to test os.Exit behavior.
func TestCrashRecoveryContainerMode(t *testing.T) {
	if os.Getenv("SLINIT_TEST_CRASH") == "container" {
		func() {
			defer CrashRecovery(false, true)
			panic("test crash")
		}()
		// Should not reach here
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestCrashRecoveryContainerMode")
	cmd.Env = append(os.Environ(), "SLINIT_TEST_CRASH=container")
	err := cmd.Run()
	if err == nil {
		t.Fatal("expected non-zero exit")
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected ExitError, got %T: %v", err, err)
	}
	if exitErr.ExitCode() != 111 {
		t.Errorf("exit code = %d, want 111", exitErr.ExitCode())
	}
}

// TestCrashRecoveryNonPID1 verifies that a panic in non-PID1 system mode
// causes an exit with code 111.
func TestCrashRecoveryNonPID1(t *testing.T) {
	if os.Getenv("SLINIT_TEST_CRASH") == "nonpid1" {
		func() {
			defer CrashRecovery(false, false)
			panic("test crash non-pid1")
		}()
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestCrashRecoveryNonPID1")
	cmd.Env = append(os.Environ(), "SLINIT_TEST_CRASH=nonpid1")
	err := cmd.Run()
	if err == nil {
		t.Fatal("expected non-zero exit")
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected ExitError, got %T: %v", err, err)
	}
	if exitErr.ExitCode() != 111 {
		t.Errorf("exit code = %d, want 111", exitErr.ExitCode())
	}
}

// TestWriteConsoleFallback verifies that writeConsole does not panic
// when /dev/console is not available (falls back to stderr).
func TestWriteConsoleFallback(t *testing.T) {
	// On CI/test environments /dev/console may not exist —
	// writeConsole should silently fall back to stderr.
	writeConsole("test message\n")
}

// After a panic in PID 1 the crash path kills everything, syncs and
// reboots. The sync was a bare sync(2): with a file system that cannot
// be written (a dead NFS or iSCSI server) it never returned, and a
// machine whose init had crashed sat there for ever instead of
// rebooting - with the hardware watchdog still being fed by its own
// goroutine. It is bounded as the regular shutdown's sync is.
func TestCrashRecoveryRebootsPastAHungSync(t *testing.T) {
	resetCrashState()
	t.Cleanup(resetCrashState)
	if opts, err := bootmode.ParseFromProc(); err == nil && opts.CrashShell {
		t.Skip("slinit.crash-shell is on this machine's command line")
	}
	origKill, origSync, origReboot, origGetpid := killFunc, syncFunc, rebootFunc, getpidFunc
	origInterval, origMeminfo := syncCheckInterval, meminfoPath
	release := make(chan struct{})
	t.Cleanup(func() {
		close(release)
		killFunc, syncFunc, rebootFunc, getpidFunc = origKill, origSync, origReboot, origGetpid
		syncCheckInterval, meminfoPath = origInterval, origMeminfo
	})
	meminfoPath = filepath.Join(t.TempDir(), "meminfo")
	os.WriteFile(meminfoPath, []byte("Dirty:  4096 kB\nWriteback:  12 kB\n"), 0o644)
	syncCheckInterval = 20 * time.Millisecond

	// The fakes go in before the claim to be PID 1. Should one of them
	// be lost, what is left is the package-wide fake of TestMain, and
	// behind that a kill(-1) that the code refuses outside PID 1.
	var killed atomic.Int32
	killFunc = func(pid int, sig syscall.Signal) error {
		if pid == -1 && sig == syscall.SIGKILL {
			killed.Add(1)
		}
		return nil
	}
	syncFunc = func() { <-release } // the server is gone
	rebooted := make(chan int, 1)
	rebootFunc = func(cmd int) error {
		rebooted <- cmd
		select {} // the machine is gone
	}

	getpidFunc = func() int { return 1 }
	go func() {
		defer CrashRecovery(true, false)
		panic("test crash as PID 1")
	}()

	select {
	case cmd := <-rebooted:
		if cmd != syscall.LINUX_REBOOT_CMD_RESTART {
			t.Errorf("reboot command %#x, want RESTART", cmd)
		}
		if killed.Load() != 2 {
			t.Errorf("kill(-1, SIGKILL) sent %d times before the reboot, want 2", killed.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the crash path never reached the reboot syscall: it is still waiting for sync")
	}
}

// A panic on a goroutine other than main never reached CrashRecovery,
// which is deferred by main: the runtime ended the process there and
// then. GoroutineCrashed is the crash path for those, given by
// cmd/slinit to internal/crashguard: the same kill, bounded sync and
// reboot, with the goroutine's name and stack on the console, since
// nothing else will say where PID 1 died.
func TestGoroutineCrashedTakesTheCrashPath(t *testing.T) {
	resetCrashState()
	t.Cleanup(resetCrashState)
	if opts, err := bootmode.ParseFromProc(); err == nil && opts.CrashShell {
		t.Skip("slinit.crash-shell is on this machine's command line")
	}
	origKill, origSync, origReboot, origGetpid := killFunc, syncFunc, rebootFunc, getpidFunc
	t.Cleanup(func() {
		killFunc, syncFunc, rebootFunc, getpidFunc = origKill, origSync, origReboot, origGetpid
	})
	// The fakes go in before the claim to be PID 1, as above.
	var killed, synced atomic.Int32
	killFunc = func(pid int, sig syscall.Signal) error {
		if pid == -1 && sig == syscall.SIGKILL {
			killed.Add(1)
		}
		return nil
	}
	syncFunc = func() { synced.Add(1) }
	rebooted := make(chan int, 1)
	rebootFunc = func(cmd int) error {
		rebooted <- cmd
		select {} // the machine is gone
	}
	testConsole.Lock()
	testConsole.Reset()
	testConsole.Unlock()

	getpidFunc = func() int { return 1 }
	go GoroutineCrashed(true, false, "service.startProcess/monitorProcess", "index out of range",
		[]byte("goroutine 7 [running]:\nmain.somewhere()\n"))

	select {
	case cmd := <-rebooted:
		if cmd != syscall.LINUX_REBOOT_CMD_RESTART {
			t.Errorf("reboot command %#x, want RESTART", cmd)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the crash path never reached the reboot syscall")
	}
	if killed.Load() != 2 || synced.Load() != 1 {
		t.Errorf("kill(-1, SIGKILL) %d times and sync %d times before the reboot, want 2 and 1",
			killed.Load(), synced.Load())
	}
	testConsole.Lock()
	console := testConsole.String()
	testConsole.Unlock()
	for _, want := range []string{
		"slinit: FATAL PANIC in service.startProcess/monitorProcess: index out of range\n",
		"goroutine 7 [running]:\nmain.somewhere()\n",
		"slinit: PID 1 crashed",
	} {
		if !strings.Contains(console, want) {
			t.Errorf("console lacks %q:\n%s", want, console)
		}
	}
}

// crashFakes puts fakes behind the crash path's seams, claims to be
// PID 1 and returns counters of the sweeps and the reboot commands. The
// fakes go in before the claim, as above.
type crashFakes struct {
	killed   atomic.Int32
	rebooted chan int
	hangSync chan struct{}
}

func fakeCrash(t *testing.T) *crashFakes {
	t.Helper()
	if opts, err := bootmode.ParseFromProc(); err == nil && opts.CrashShell {
		t.Skip("slinit.crash-shell is on this machine's command line")
	}
	f := &crashFakes{rebooted: make(chan int, 8), hangSync: make(chan struct{})}
	origKill, origSync, origReboot, origGetpid := killFunc, syncFunc, rebootFunc, getpidFunc
	origInterval, origMeminfo := syncCheckInterval, meminfoPath
	t.Cleanup(func() {
		killFunc, syncFunc, rebootFunc, getpidFunc = origKill, origSync, origReboot, origGetpid
		syncCheckInterval, meminfoPath = origInterval, origMeminfo
		resetCrashState()
	})
	resetCrashState()
	killFunc = func(pid int, sig syscall.Signal) error {
		if pid == -1 && sig == syscall.SIGKILL {
			f.killed.Add(1)
		}
		return nil
	}
	syncFunc = func() {}
	rebootFunc = func(cmd int) error {
		f.rebooted <- cmd
		select {} // the machine is gone
	}
	testConsole.Lock()
	testConsole.Reset()
	testConsole.Unlock()
	getpidFunc = func() int { return 1 }
	return f
}

// finish lets a sync made to wait on hangSync go and waits for the crash
// path to reach the reboot call, where the fake keeps it: a test must not
// return, and its seams be put back, under a crash path still running.
func (f *crashFakes) finish(t *testing.T) int {
	t.Helper()
	close(f.hangSync)
	select {
	case cmd := <-f.rebooted:
		return cmd
	case <-time.After(10 * time.Second):
		t.Fatal("the crash path never reached the reboot syscall")
	}
	return 0
}

// Two panics at once, one on main and one on another goroutine, each
// ran a crash path of its own: two sweeps, two syncs, two reboot calls,
// and with slinit.crash-shell two shells on one console. main's
// CrashRecovery did not take the latch internal/crashguard has for the
// goroutines. The latch is the crash path's own now.
func TestOnlyOneCrashPath(t *testing.T) {
	f := fakeCrash(t)
	inSync := make(chan struct{}, 4)
	syncFunc = func() { inSync <- struct{}{}; <-f.hangSync }
	meminfoPath = filepath.Join(t.TempDir(), "meminfo") // unreadable: the sync is waited for

	go GoroutineCrashed(true, false, "a worker", "first", nil)
	select {
	case <-inSync:
	case <-time.After(5 * time.Second):
		t.Fatal("the first crash never reached its sync")
	}
	go func() {
		defer CrashRecovery(true, false)
		panic("second, on main")
	}()
	select {
	case <-inSync:
		t.Error("a second crash path ran beside the first: it reached its own sync")
	case <-time.After(300 * time.Millisecond):
	}
	if n := f.killed.Load(); n != 1 {
		t.Errorf("kill(-1, SIGKILL) sent %d times, want 1", n)
	}
	f.finish(t)
}

// shortCrashBounds makes the crash path's bounds a few milliseconds.
func shortCrashBounds(t *testing.T, step time.Duration) {
	t.Helper()
	origStep, origTick, origWrite := crashStepTimeout, crashDeadlineTick, consoleWriteTimeout
	t.Cleanup(func() { crashStepTimeout, crashDeadlineTick, consoleWriteTimeout = origStep, origTick, origWrite })
	crashStepTimeout, crashDeadlineTick, consoleWriteTimeout = step, 5*time.Millisecond, 50*time.Millisecond
}

// The crash path had no bound of its own: whatever blocked in it (the
// console first of all) kept a PID 1 that had already given up from
// rebooting, with the watchdog fed beside it. A deadline armed for each
// step now ends in the sweep and the reboot call whatever the path
// itself is doing.
func TestCrashPathRebootsPastAStuckStep(t *testing.T) {
	f := fakeCrash(t)
	shortCrashBounds(t, 100*time.Millisecond)
	origSink := consoleSink
	t.Cleanup(func() { consoleSink = origSink })
	// A console that takes no more. For good: the goroutine stuck here
	// must not go on down the crash path under the tests that follow.
	entered := make(chan struct{}, 1)
	consoleSink = func(string) { entered <- struct{}{}; select {} }

	go GoroutineCrashed(true, false, "a worker", "boom", nil)

	select {
	case cmd := <-f.rebooted:
		if cmd != syscall.LINUX_REBOOT_CMD_RESTART {
			t.Errorf("reboot command %#x, want RESTART", cmd)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the crash path never reached the reboot syscall: it is stuck in its first console write")
	}
	<-entered
	if n := f.killed.Load(); n != 1 {
		t.Errorf("kill(-1, SIGKILL) sent %d times before the forced reboot, want 1", n)
	}
}

// The deadline bounds a step, not the sync: a sync that is waited for
// longer than one step's allowance (it is given three checks without
// progress) is not cut short, and nothing is swept or rebooted twice.
func TestCrashDeadlineLetsTheSyncRunItsCourse(t *testing.T) {
	f := fakeCrash(t)
	shortCrashBounds(t, 60*time.Millisecond)
	syncFunc = func() { <-f.hangSync }
	meminfoPath = filepath.Join(t.TempDir(), "meminfo")
	os.WriteFile(meminfoPath, []byte("Dirty:  4096 kB\nWriteback:  12 kB\n"), 0o644)
	syncCheckInterval = 50 * time.Millisecond // three stalled checks: 150ms, more than a step

	go GoroutineCrashed(true, false, "a worker", "boom", nil)

	select {
	case <-f.rebooted:
	case <-time.After(5 * time.Second):
		t.Fatal("the crash path never reached the reboot syscall")
	}
	time.Sleep(150 * time.Millisecond) // a deadline still running would fire by now
	if n := f.killed.Load(); n != 2 {
		t.Errorf("kill(-1, SIGKILL) sent %d times, want 2: the deadline fired during the sync or after the reboot call", n)
	}
	select {
	case <-f.rebooted:
		t.Error("reboot called a second time")
	default:
	}
	testConsole.Lock()
	console := testConsole.String()
	testConsole.Unlock()
	if !strings.Contains(console, "sync is making no progress") {
		t.Errorf("the sync was not waited out by its own rules:\n%s", console)
	}
}

// The hardware watchdog's feeder keeps a hung crash path alive for ever.
// On entry the path stops it and feeds the device itself at each step,
// so that a step that never ends is ended by the hardware.
func TestCrashPathTakesOverTheWatchdog(t *testing.T) {
	f := fakeCrash(t)
	origSuspend, origResume, origFeed, origSink := watchdogSuspend, watchdogResume, watchdogFeed, consoleSink
	t.Cleanup(func() {
		watchdogSuspend, watchdogResume, watchdogFeed, consoleSink = origSuspend, origResume, origFeed, origSink
	})
	var mu sync.Mutex
	var events []string
	note := func(e string) func() {
		return func() { mu.Lock(); events = append(events, e); mu.Unlock() }
	}
	watchdogSuspend, watchdogResume, watchdogFeed = note("suspend"), note("resume"), note("feed")
	consoleSink = func(string) { note("console")() }

	go GoroutineCrashed(true, false, "a worker", "boom", nil)
	f.finish(t)

	mu.Lock()
	defer mu.Unlock()
	if len(events) == 0 || events[0] != "suspend" {
		t.Fatalf("the feeder was not stopped before anything else: %v", events)
	}
	feeds := 0
	for _, e := range events {
		switch e {
		case "feed":
			feeds++
		case "resume":
			t.Errorf("the feeder was started again without a crash shell: %v", events)
		}
	}
	if feeds < 3 {
		t.Errorf("the path fed the watchdog %d times, want once a step: %v", feeds, events)
	}
}

// A console that takes no more (a serial line with flow control and
// nobody listening; here a pty nobody reads) blocked the crash path's
// first write for ever. The write is bounded, and after one that did not
// fit the console gets no more.
func TestWriteConsoleNeverBlocks(t *testing.T) {
	ptm, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer ptm.Close()
	if err := unix.IoctlSetPointerInt(int(ptm.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Skipf("unlock pty: %v", err)
	}
	n, err := unix.IoctlGetInt(int(ptm.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Skipf("pty number: %v", err)
	}
	pts := fmt.Sprintf("/dev/pts/%d", n)
	fd, err := unix.Open(pts, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("open %s: %v", pts, err)
	}
	defer unix.Close(fd)
	// Full, and still full a moment later: the kernel moves what was
	// written towards the reader in the background, which makes a
	// little room again after the first refusal.
	for chunk, refused := make([]byte, 1024), 0; refused < 10; {
		if _, err := unix.Write(fd, chunk); err == unix.EAGAIN {
			refused++
			time.Sleep(20 * time.Millisecond)
		} else if err != nil && err != unix.EINTR {
			t.Skipf("filling the pty: %v", err)
		} else {
			refused = 0
		}
	}

	origSink, origPath := consoleSink, consolePath
	t.Cleanup(func() { consoleSink, consolePath = origSink, origPath; consoleDead.Store(false) })
	shortCrashBounds(t, time.Second)
	consoleSink, consolePath = nil, pts
	consoleDead.Store(false)

	done := make(chan struct{})
	go func() {
		writeConsole("slinit: FATAL PANIC: to a console that takes no more\n")
		writeConsole("slinit: and a second line\n")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("writeConsole is blocked on a full console")
	}
	if !consoleDead.Load() {
		t.Error("the console was not given up after a write that did not fit")
	}
}

// Without the crash shell nothing froze the service set: after the
// sweep the monitors, still running, saw their services die and started
// the `restart = yes` ones again, for as long as the sync was waited
// for, and those then ran into the reboot. The set is paused on entry,
// and whatever got through is swept once more right before the reboot.
func TestCrashPathPausesTheServicesAndSweepsTwice(t *testing.T) {
	f := fakeCrash(t)
	origPause := CrashPauseFn
	t.Cleanup(func() { CrashPauseFn = origPause })
	var mu sync.Mutex
	var events []string
	note := func(e string) { mu.Lock(); events = append(events, e); mu.Unlock() }
	CrashPauseFn = func(paused bool) { note(fmt.Sprintf("pause=%v", paused)) }
	killFunc = func(pid int, sig syscall.Signal) error {
		if pid == -1 && sig == syscall.SIGKILL {
			note("sweep")
		}
		return nil
	}
	syncFunc = func() { note("sync") }

	go GoroutineCrashed(true, false, "a worker", "boom", nil)
	f.finish(t)

	mu.Lock()
	defer mu.Unlock()
	if got, want := strings.Join(events, " "), "pause=true sweep sync sweep"; got != want {
		t.Errorf("crash path did %q, want %q", got, want)
	}
}

// A panic late in a poweroff or a halt ended in a reboot: the crash path
// knew one way out. A machine its operator powered off must not come
// back up because slinit crashed on the way down; any other crash still
// reboots.
func TestCrashDuringShutdownEndsInThatShutdown(t *testing.T) {
	for _, c := range []struct {
		st   service.ShutdownType
		want int
	}{
		{service.ShutdownNone, syscall.LINUX_REBOOT_CMD_RESTART},
		{service.ShutdownReboot, syscall.LINUX_REBOOT_CMD_RESTART},
		{service.ShutdownPoweroff, syscall.LINUX_REBOOT_CMD_POWER_OFF},
		{service.ShutdownHalt, syscall.LINUX_REBOOT_CMD_HALT},
		// No kexec from a crashed init, and no soft reboot into the
		// same binary: a clean boot.
		{service.ShutdownKexec, syscall.LINUX_REBOOT_CMD_RESTART},
		{service.ShutdownSoftReboot, syscall.LINUX_REBOOT_CMD_RESTART},
	} {
		t.Run(c.st.String(), func(t *testing.T) {
			f := fakeCrash(t)
			origDisarm := watchdogDisarm
			t.Cleanup(func() { NoteShutdown(service.ShutdownNone); watchdogDisarm = origDisarm })
			var disarmed atomic.Int32
			watchdogDisarm = func() { disarmed.Add(1) }
			NoteShutdown(c.st)
			go GoroutineCrashed(true, false, "a worker", "boom", nil)
			if cmd := f.finish(t); cmd != c.want {
				t.Errorf("crash during %v ended in reboot command %#x, want %#x", c.st, cmd, c.want)
			}
			// An armed watchdog resets a halted machine: it comes
			// back up after all. Before a reboot it stays armed.
			wantDisarm := int32(0)
			if c.want != syscall.LINUX_REBOOT_CMD_RESTART {
				wantDisarm = 1
			}
			if n := disarmed.Load(); n != wantDisarm {
				t.Errorf("watchdog disarmed %d times before the end, want %d", n, wantDisarm)
			}
		})
	}
}

// The deadline forces the same way out.
func TestCrashDeadlineDuringPoweroffPowersOff(t *testing.T) {
	f := fakeCrash(t)
	shortCrashBounds(t, 50*time.Millisecond)
	origSink := consoleSink
	t.Cleanup(func() { consoleSink = origSink; NoteShutdown(service.ShutdownNone) })
	entered := make(chan struct{}, 1)
	consoleSink = func(string) { entered <- struct{}{}; select {} }
	NoteShutdown(service.ShutdownPoweroff)
	go GoroutineCrashed(true, false, "a worker", "boom", nil)
	select {
	case cmd := <-f.rebooted:
		if cmd != syscall.LINUX_REBOOT_CMD_POWER_OFF {
			t.Errorf("forced with reboot command %#x, want POWER_OFF", cmd)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the deadline did not fire")
	}
	<-entered
}
