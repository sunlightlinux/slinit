package shutdown

import (
	"bytes"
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
	origStep, origTick, origWrite, origStack, origDisarm := crashStepTimeout, crashDeadlineTick, consoleWriteTimeout, consoleStackTimeout, crashDisarmTimeout
	t.Cleanup(func() {
		crashStepTimeout, crashDeadlineTick, consoleWriteTimeout, consoleStackTimeout, crashDisarmTimeout = origStep, origTick, origWrite, origStack, origDisarm
	})
	crashStepTimeout, crashDeadlineTick = step, 5*time.Millisecond
	consoleWriteTimeout, consoleStackTimeout, crashDisarmTimeout = 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond
}

// feedLog records the pings of the fake watchdog device.
type feedLog struct {
	mu sync.Mutex
	at []time.Time
}

func watchFeeds(t *testing.T) *feedLog {
	t.Helper()
	l := &feedLog{}
	orig := watchdogFeed
	t.Cleanup(func() { watchdogFeed = orig })
	watchdogFeed = func() { l.mu.Lock(); l.at = append(l.at, time.Now()); l.mu.Unlock() }
	return l
}

func (l *feedLog) count() int { l.mu.Lock(); defer l.mu.Unlock(); return len(l.at) }

// maxGap is the longest time without a ping between from and to.
func (l *feedLog) maxGap(from, to time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	last, gap := from, time.Duration(0)
	for _, at := range l.at {
		if at.Before(from) || at.After(to) {
			continue
		}
		if d := at.Sub(last); d > gap {
			gap = d
		}
		last = at
	}
	if d := to.Sub(last); d > gap {
		gap = d
	}
	return gap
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
	feeds := watchFeeds(t)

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
	// Fed while the step had its time, and not once the deadline had
	// passed: the reboot call did not end the machine here, and what
	// is left to end it is the hardware.
	before := feeds.count()
	if before == 0 {
		t.Error("the watchdog was never fed while the step still had time")
	}
	time.Sleep(100 * time.Millisecond)
	if after := feeds.count(); after != before {
		t.Errorf("the watchdog was fed %d more times after the deadline had passed", after-before)
	}
}

// The crash path stopped the feeder and fed the watchdog itself only
// where a step began, in the sync once per progress check, ten seconds
// apart: with a watchdog timeout of ten seconds or less (there is no
// minimum) the hardware reset the machine in the middle of a sync that
// was getting somewhere, which the feeder, feeding by the clock, had not
// let happen. It is fed every tick of the deadline now, for as long as
// the deadline has not passed.
func TestCrashPathFeedsTheWatchdogThroughALongSync(t *testing.T) {
	f := fakeCrash(t)
	shortCrashBounds(t, 200*time.Millisecond)
	feeds := watchFeeds(t)
	syncFunc = func() { <-f.hangSync }
	// A sync that gets somewhere, checked every 600ms.
	syncCheckInterval = 600 * time.Millisecond
	meminfoPath = filepath.Join(t.TempDir(), "meminfo")
	dirty := 1 << 20
	writeMeminfo := func() {
		dirty -= 1000
		tmp := meminfoPath + ".tmp"
		os.WriteFile(tmp, []byte(fmt.Sprintf("Dirty:  %d kB\nWriteback:  12 kB\n", dirty)), 0o644)
		os.Rename(tmp, meminfoPath)
	}
	writeMeminfo()

	start := time.Now()
	go GoroutineCrashed(true, false, "a worker", "boom", nil)
	for time.Since(start) < 2*time.Second { // three checks and more
		writeMeminfo()
		time.Sleep(50 * time.Millisecond)
	}
	end := time.Now()
	select {
	case <-f.rebooted:
		t.Fatal("rebooted in the middle of a sync that was making progress")
	default:
	}
	// A watchdog with a timeout of half a second would have fired at
	// any gap longer than that; the checks are 600ms apart.
	if gap := feeds.maxGap(start.Add(100*time.Millisecond), end); gap > 400*time.Millisecond {
		t.Errorf("the watchdog went %v without a ping during the sync (%d pings in %v)",
			gap.Round(time.Millisecond), feeds.count(), end.Sub(start).Round(time.Millisecond))
	}
	f.finish(t)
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
	shortCrashBounds(t, time.Second)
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
	syncFunc = func() { <-f.hangSync }

	go GoroutineCrashed(true, false, "a worker", "boom", nil)
	time.Sleep(100 * time.Millisecond)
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
		t.Errorf("the path fed the watchdog %d times in 100ms, want one every 5ms: %v", feeds, events)
	}
}

// fullPty returns a pty whose slave takes no more, and its master.
func fullPty(t *testing.T) (ptm *os.File, pts string) {
	t.Helper()
	ptm, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { ptm.Close() })
	if err := unix.IoctlSetPointerInt(int(ptm.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Skipf("unlock pty: %v", err)
	}
	n, err := unix.IoctlGetInt(int(ptm.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Skipf("pty number: %v", err)
	}
	pts = fmt.Sprintf("/dev/pts/%d", n)
	fd, err := unix.Open(pts, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("open %s: %v", pts, err)
	}
	// Open until the end of the test: with nobody left on this side, a read
	// of the other one fails once it has read what there is.
	t.Cleanup(func() { unix.Close(fd) })
	// Full, and still full a moment later: the kernel moves what was
	// written towards the reader in the background, which makes a
	// little room again after the first refusal.
	for chunk, refused := bytes.Repeat([]byte("x"), 1024), 0; refused < 10; {
		if _, err := unix.Write(fd, chunk); err == unix.EAGAIN {
			refused++
			time.Sleep(20 * time.Millisecond)
		} else if err != nil && err != unix.EINTR {
			t.Skipf("filling the pty: %v", err)
		} else {
			refused = 0
		}
	}
	return ptm, pts
}

// A console that takes no more (a serial line with flow control and
// nobody listening; here a pty nobody reads) blocked the crash path's
// first write for ever. The write is bounded.
//
// And a console that was too slow for the stack lost every line after
// it as well, the crash shell's announcement included: one message that
// did not fit marked the console dead. Only the rest of that message is
// dropped now; the next is tried again.
func TestWriteConsoleNeverBlocksAndTriesAgain(t *testing.T) {
	ptm, pts := fullPty(t)
	origSink, origPath := consoleSink, consolePath
	t.Cleanup(func() { consoleSink, consolePath = origSink, origPath })
	shortCrashBounds(t, time.Second)
	consoleSink, consolePath = nil, pts

	done := make(chan struct{})
	start := time.Now()
	go func() {
		writeConsole("slinit: FATAL PANIC: to a console that takes no more\n")
		writeConsoleFor(strings.Repeat("goroutine 1 [running]: a frame of the stack\n", 200), consoleStackTimeout)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("writeConsole is blocked on a full console")
	}
	if d := time.Since(start); d > 4*time.Second { // a loaded machine is slow too
		t.Errorf("two messages to a full console took %v, want about the two bounds of 50ms", d)
	}

	// Somebody listens again (the line's flow control lets go).
	var mu sync.Mutex
	var got []byte
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := ptm.Read(buf)
			mu.Lock()
			got = append(got, buf[:n]...)
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	const line = "slinit: PID 1 crashed, and this line comes after the stack"
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		// Again and again: one is dropped when the reader above does not
		// get to run within its 50ms.
		writeConsole(line + "\n")
		mu.Lock()
		ok := bytes.Contains(got, []byte(line))
		mu.Unlock()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a line written after a message that did not fit never reached the console")
		}
	}
}

// The line that says what happened is a message of its own and the
// first: the stack after it can be cut short on a slow console, the
// line cannot be lost behind it.
func TestCrashSummaryIsItsOwnFirstMessage(t *testing.T) {
	f := fakeCrash(t)
	origSink := consoleSink
	t.Cleanup(func() { consoleSink = origSink })
	var mu sync.Mutex
	var msgs []string
	consoleSink = func(m string) { mu.Lock(); msgs = append(msgs, m); mu.Unlock() }

	go GoroutineCrashed(true, false, "a worker", "boom", []byte("goroutine 7 [running]:\nmain.f()\n\t/x.go:1\n"))
	f.finish(t)

	mu.Lock()
	defer mu.Unlock()
	if len(msgs) < 3 {
		t.Fatalf("console got %d messages: %q", len(msgs), msgs)
	}
	if msgs[0] != "slinit: FATAL PANIC in a worker: boom\n" {
		t.Errorf("first message is %q, want the one-line summary alone", msgs[0])
	}
	if msgs[1] != "goroutine 7 [running]:\nmain.f()\n\t/x.go:1\n" {
		t.Errorf("second message is %q, want the stack", msgs[1])
	}
	for _, m := range msgs[2:] {
		if strings.Count(m, "\n") != 1 {
			t.Errorf("a later message is not one line: %q", m)
		}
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

// crashShellFakes puts a fake crash shell on the path and records what
// happens around it.
type crashShellFakes struct {
	mu     sync.Mutex
	events []string
}

func (c *crashShellFakes) note(e string) { c.mu.Lock(); c.events = append(c.events, e); c.mu.Unlock() }
func (c *crashShellFakes) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.events, " ")
}

func fakeCrashShell(t *testing.T, start func(c *crashShellFakes) func()) *crashShellFakes {
	t.Helper()
	c := &crashShellFakes{}
	origWanted, origStart := crashShellWanted, startCrashShell
	origSuspend, origResume := watchdogSuspend, watchdogResume
	t.Cleanup(func() {
		crashShellWanted, startCrashShell = origWanted, origStart
		watchdogSuspend, watchdogResume = origSuspend, origResume
	})
	crashShellWanted = func() bool { return true }
	startCrashShell = func() func() { return start(c) }
	watchdogSuspend = func() { c.note("suspend") }
	watchdogResume = func() { c.note("resume") }
	return c
}

// With slinit.crash-shell an operator sits at a prompt for as long as
// it takes: no deadline may sweep and reboot under them, and the
// watchdog is fed by the clock meanwhile. Afterwards the path is under
// its deadline again, with the feeder stopped.
func TestCrashShellSuspendsTheDeadlineAndResumesTheFeeder(t *testing.T) {
	f := fakeCrash(t)
	shortCrashBounds(t, 50*time.Millisecond)
	leave := make(chan struct{})
	c := fakeCrashShell(t, func(c *crashShellFakes) func() {
		c.note("start")
		return func() {
			c.note("shell")
			<-leave
			c.note("exit")
		}
	})

	go GoroutineCrashed(true, false, "a worker", "boom", nil)

	// Six times the step's allowance at the prompt.
	time.Sleep(300 * time.Millisecond)
	select {
	case <-f.rebooted:
		t.Fatal("rebooted under the operator: the deadline ran on while the crash shell was open")
	default:
	}
	if n := f.killed.Load(); n != 0 {
		t.Fatalf("kill(-1, SIGKILL) sent %d times while the crash shell was open", n)
	}
	if got, want := c.String(), "suspend start resume shell"; got != want {
		t.Fatalf("up to the prompt: %q, want %q", got, want)
	}
	close(leave)
	f.finish(t)
	if got, want := c.String(), "suspend start resume shell exit suspend"; got != want {
		t.Errorf("around the crash shell: %q, want %q", got, want)
	}
}

// Getting the shell up is not the operator's time. The console was
// opened with a blocking open after the deadline had been suspended and
// the feeder started again: where that open does not return (a serial
// line waiting for its carrier) the machine sat there, up and fed. The
// start runs under the deadline now, and the feeder stays stopped until
// there is a shell.
func TestCrashShellThatDoesNotStartIsUnderTheDeadline(t *testing.T) {
	f := fakeCrash(t)
	shortCrashBounds(t, 50*time.Millisecond)
	c := fakeCrashShell(t, func(c *crashShellFakes) func() {
		c.note("start")
		select {} // the open of the console never returns
	})

	go GoroutineCrashed(true, false, "a worker", "boom", nil)

	select {
	case <-f.rebooted:
	case <-time.After(5 * time.Second):
		t.Fatal("the crash path is stuck in the start of the crash shell: no deadline there")
	}
	if got, want := c.String(), "suspend start"; got != want {
		t.Errorf("around a crash shell that did not start: %q, want %q", got, want)
	}
}

// No shell to be had: the path goes on at once, feeder still stopped.
func TestCrashShellNotStartedGoesOn(t *testing.T) {
	f := fakeCrash(t)
	c := fakeCrashShell(t, func(c *crashShellFakes) func() { c.note("start"); return nil })
	go GoroutineCrashed(true, false, "a worker", "boom", nil)
	f.finish(t)
	if got, want := c.String(), "suspend start"; got != want {
		t.Errorf("around a crash shell that was not to be had: %q, want %q", got, want)
	}
}

// The crash shell's console is opened without blocking and handed to
// the shell in blocking mode.
func TestOpenCrashConsole(t *testing.T) {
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
	tty, err := openCrashConsole(fmt.Sprintf("/dev/pts/%d", n))
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	flags, err := unix.FcntlInt(tty.Fd(), unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if flags&unix.O_NONBLOCK != 0 {
		t.Error("the shell would get a non-blocking console")
	}
	if flags&unix.O_ACCMODE != unix.O_RDWR {
		t.Errorf("console opened with access mode %#o, want read and write", flags&unix.O_ACCMODE)
	}
	if fdflags, _ := unix.FcntlInt(tty.Fd(), unix.F_GETFD, 0); fdflags&unix.FD_CLOEXEC == 0 {
		t.Error("the console is not close-on-exec in PID 1")
	}
	if _, err := openCrashConsole(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("a console that is not there opened")
	}
}

// Disarming the watchdog before a crash-time halt takes the feeder's
// lock, and a ping stuck in the driver holds that for good: the halt
// was never called. The disarming is given a moment and the halt is
// called with or without it, by the path and by its deadline alike.
func TestCrashHaltGoesOnPastAStuckDisarm(t *testing.T) {
	for _, stuckStep := range []bool{false, true} {
		name := "the path"
		if stuckStep {
			name = "the deadline"
		}
		t.Run(name, func(t *testing.T) {
			f := fakeCrash(t)
			shortCrashBounds(t, 100*time.Millisecond)
			origDisarm, origSink := watchdogDisarm, consoleSink
			var feederLock sync.Mutex
			feederLock.Lock() // a ping that never came back
			t.Cleanup(func() {
				feederLock.Unlock()
				watchdogDisarm, consoleSink = origDisarm, origSink
				NoteShutdown(service.ShutdownNone)
			})
			tried := make(chan struct{}, 4)
			watchdogDisarm = func() {
				tried <- struct{}{}
				feederLock.Lock()
				feederLock.Unlock()
			}
			entered := make(chan struct{}, 1)
			if stuckStep {
				consoleSink = func(string) { entered <- struct{}{}; select {} }
			} else {
				entered <- struct{}{}
			}
			NoteShutdown(service.ShutdownHalt)

			go GoroutineCrashed(true, false, "a worker", "boom", nil)

			select {
			case cmd := <-f.rebooted:
				if cmd != syscall.LINUX_REBOOT_CMD_HALT {
					t.Errorf("ended in reboot command %#x, want HALT", cmd)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the halt was never called: stuck in the disarming of the watchdog")
			}
			<-entered
			select {
			case <-tried:
			default:
				t.Error("the disarming was not tried")
			}
		})
	}
}
