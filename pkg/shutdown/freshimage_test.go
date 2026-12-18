package shutdown

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestMapsHoldDeletedFile(t *testing.T) {
	const live = "7f1c2a000000-7f1c2a028000 r--p 00000000 08:03 1311 /usr/lib/libc.so.6\n"
	for name, tc := range map[string]struct {
		maps string
		want bool
	}{
		"nothing deleted": {live + "7ffd1000-7ffd2000 rw-p 00000000 00:00 0 [stack]\n", false},
		"replaced libc":   {live + "7f1c2b000000-7f1c2b028000 r-xp 00028000 08:03 99 /usr/lib/libc.so.6 (deleted)\n", true},
		"replaced binary": {"00400000-00a00000 r-xp 00000000 08:03 77 /usr/bin/slinit (deleted)\n", true},
		"path with space": {"00400000-00a00000 r-xp 00000000 08:03 77 /opt/my dir/lib.so (deleted)\n", true},
		"memfd":           {"7f00-7f01 rw-s 00000000 00:01 5 /memfd:slinit-shutdown (deleted)\n", false},
		"shared memory":   {"7f00-7f01 rw-s 00000000 00:01 5 /SYSV00000000 (deleted)\n7f02-7f03 rw-s 00000000 00:01 6 /dev/zero (deleted)\n", false},
		"anonymous":       {"7f00-7f01 rw-p 00000000 00:00 0 \n", false},
	} {
		if got := mapsHoldDeletedFile([]byte(tc.maps)); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

// A binary that was renamed over is seen as stale; the one on disk is not.
func TestStaleImageSeesUnlinkedBinary(t *testing.T) {
	origExe, origMaps := selfExePath, selfMapsPath
	t.Cleanup(func() { selfExePath, selfMapsPath = origExe, origMaps })
	dir := t.TempDir()
	selfMapsPath = filepath.Join(dir, "maps")
	if err := os.WriteFile(selfMapsPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "slinit")
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	selfExePath = "/proc/self/fd/" + itoa(int(held.Fd()))
	if staleImage() {
		t.Fatal("a binary still on disk reported stale")
	}
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	if !staleImage() {
		t.Fatal("an unlinked binary not reported stale")
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func freshImageHooks(t *testing.T, pid int, stale bool) {
	t.Helper()
	origPid, origStale, origFresh, origExec, origBefore := getpidFunc, staleImageFunc, freshImageFunc, execFunc, beforeFreshImage
	t.Cleanup(func() {
		getpidFunc, staleImageFunc, freshImageFunc, execFunc, beforeFreshImage = origPid, origStale, origFresh, origExec, origBefore
	})
	getpidFunc = func() int { return pid }
	staleImageFunc = func() bool { return stale }
	allowFreshImage(t)
}

// allowFreshImage opts in as cmd/slinit does, for one test.
func allowFreshImage(t *testing.T) {
	t.Helper()
	orig := freshImageAllowed.Load()
	t.Cleanup(func() { freshImageAllowed.Store(orig) })
	AllowFreshImage()
}

// Only a program that knows ResumeArg may execute itself with it. For
// slinit-shutdown --system run as PID 1 the argument is an unknown
// option: it would exit, and PID 1 with it.
func TestNoFreshImageWithoutTheOptIn(t *testing.T) {
	freshImageHooks(t, 1, true)
	freshImageAllowed.Store(false)
	freshImageFunc = func(finalState, *logging.Logger) error {
		t.Error("a fresh image was executed by a program that did not ask for it")
		return errors.New("not executed")
	}
	l := logging.New(logging.LevelError)
	l.SetOutput(io.Discard)
	continueInFreshImage(service.ShutdownReboot, l)
}

// The copy is executed with the state the last part needs, after the
// console has been handed back.
func TestExecFreshImagePassesTheState(t *testing.T) {
	freshImageHooks(t, 1, true)
	origSync, origDelay, origArg := syncEnabled, rebootDelay, rebootArgument.Load()
	t.Cleanup(func() { syncEnabled, rebootDelay = origSync, origDelay; rebootArgument.Store(origArg) })
	syncEnabled, rebootDelay = false, 3*time.Second
	SetRebootArgument("recovery")

	var order []string
	beforeFreshImage = func() { order = append(order, "console") }
	var path string
	var argv []string
	var image []byte
	execFunc = func(p string, a []string, _ []string) error {
		order = append(order, "exec")
		path, argv = p, a
		image, _ = os.ReadFile(p)
		return errors.New("exec refused")
	}

	var out strings.Builder
	l := logging.New(logging.LevelWarn)
	l.SetOutput(&out)
	continueInFreshImage(service.ShutdownReboot, l)

	if strings.Join(order, ",") != "console,exec" {
		t.Fatalf("order = %v, want the console handed back, then the exec", order)
	}
	if !strings.HasPrefix(path, "/proc/self/fd/") || len(argv) != 3 || argv[1] != ResumeArg {
		t.Fatalf("exec(%q, %q)", path, argv)
	}
	self, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	if string(image) != string(self) {
		t.Errorf("the executed file holds %d bytes, not this binary's %d", len(image), len(self))
	}
	var st finalState
	if err := json.Unmarshal([]byte(argv[2]), &st); err != nil {
		t.Fatal(err)
	}
	if st.Type != service.ShutdownReboot || st.Sync || st.RebootDelay != 3*time.Second ||
		st.RebootArg == nil || *st.RebootArg != "recovery" || st.ConsoleLevel != logging.LevelWarn {
		t.Errorf("state = %+v", st)
	}
	if !strings.Contains(out.String(), "Could not continue the shutdown in a fresh image: exec refused") {
		t.Errorf("a failed exec was not reported: %q", out.String())
	}
}

// No exec for an image that holds nothing deleted, nor outside PID 1.
func TestContinueInFreshImageOnlyWhenNeeded(t *testing.T) {
	for name, tc := range map[string]struct {
		pid   int
		stale bool
	}{"clean image": {1, false}, "not PID 1": {4242, true}} {
		freshImageHooks(t, tc.pid, tc.stale)
		freshImageFunc = func(finalState, *logging.Logger) error {
			t.Errorf("%s: a fresh image was executed", name)
			return nil
		}
		l := logging.New(logging.LevelError)
		l.SetOutput(io.Discard)
		continueInFreshImage(service.ShutdownPoweroff, l)
	}
}

func TestResumeRefusesWhatItCannotUse(t *testing.T) {
	freshImageHooks(t, 4242, false)
	if err := Resume(`{"type":4,"sync":true,"console_level":1}`); !errors.Is(err, errNotPID1) {
		t.Errorf("outside PID 1: %v, want errNotPID1", err)
	}
	if err := Resume("{"); !errors.Is(err, errNotPID1) {
		t.Errorf("outside PID 1, unusable state: %v, want errNotPID1", err)
	}
}

// PID 1 with a state it cannot use has nothing to return to: what
// follows in main is a boot, on top of a shutdown that has killed
// everything and may have unmounted half. It reboots, by the same last
// part of a shutdown.
func TestResumeAsPID1RebootsOnAnUnusableState(t *testing.T) {
	for _, bad := range []string{"", "{", `{"type":0,"console_level":1}`, `{"type":4,"console_level":99}`} {
		t.Run(bad, func(t *testing.T) {
			f := fakeCrash(t) // claims PID 1; its reboot fake reports and holds
			resumeState(t, service.ShutdownReboot)
			origOut := resumeErrOutput
			t.Cleanup(func() { resumeErrOutput = origOut })
			var out syncBuffer
			resumeErrOutput = &out
			returned := make(chan error, 1)
			go func() { returned <- Resume(bad) }()
			select {
			case cmd := <-f.rebooted:
				if cmd != syscall.LINUX_REBOOT_CMD_RESTART {
					t.Errorf("ended in reboot command %#x, want RESTART", cmd)
				}
			case err := <-returned:
				t.Fatalf("Resume returned (%v): main goes on into a boot", err)
			case <-time.After(10 * time.Second):
				t.Fatal("no reboot call")
			}
			if !strings.Contains(out.String(), "shutdown state") {
				t.Errorf("the reason was not logged: %q", out.String())
			}
			if st := service.ShutdownType(shutdownNoted.Load()); st != service.ShutdownReboot {
				t.Errorf("shutdown noted for the crash path: %v, want reboot", st)
			}
		})
	}
}

// syncBuffer is a strings.Builder two goroutines may use.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// resumeState is the argument a fresh image gets for a shutdown of type
// st, and puts back what Resume sets from it.
func resumeState(t *testing.T, st service.ShutdownType) string {
	t.Helper()
	origSync, origDelay, origWd, origWait, origArg := syncEnabled, rebootDelay, watchdogRebootEnabled, watchdogRebootTimeout, rebootArgument.Load()
	t.Cleanup(func() {
		syncEnabled, rebootDelay, watchdogRebootEnabled, watchdogRebootTimeout = origSync, origDelay, origWd, origWait
		rebootArgument.Store(origArg)
	})
	b, err := json.Marshal(finalState{Type: st, ConsoleLevel: logging.LevelError})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The fresh image knows of no shutdown but the one its state names: a
// panic in it has to end in that one. Without the type noted again the
// crash path of a power-off rebooted the machine.
func TestCrashInTheFreshImageEndsInTheShutdownItResumed(t *testing.T) {
	for _, c := range []struct {
		st   service.ShutdownType
		want int
	}{
		{service.ShutdownPoweroff, syscall.LINUX_REBOOT_CMD_POWER_OFF},
		{service.ShutdownHalt, syscall.LINUX_REBOOT_CMD_HALT},
		{service.ShutdownReboot, syscall.LINUX_REBOOT_CMD_RESTART},
	} {
		t.Run(c.st.String(), func(t *testing.T) {
			f := fakeCrash(t) // claims PID 1, and forgets any shutdown noted
			state := resumeState(t, c.st)
			origHook := runHookFunc
			t.Cleanup(func() { runHookFunc = origHook })
			runHookFunc = func(service.ShutdownType, *logging.Logger) bool { panic("in the fresh image") }
			go func() {
				defer CrashRecovery(true, false)
				_ = Resume(state)
			}()
			if cmd := f.finish(t); cmd != c.want {
				t.Errorf("crash in a resumed %v ended in reboot command %#x, want %#x", c.st, cmd, c.want)
			}
		})
	}
}

// The watchdog's descriptor loses close-on-exec for the exec only: when
// the exec fails this image goes on to run the shutdown hook and the
// system-shutdown scripts, which must not inherit the device.
func TestFailedFreshImageExecPutsCloseOnExecBack(t *testing.T) {
	freshImageHooks(t, 1, true)
	wd, err := os.CreateTemp(t.TempDir(), "watchdog")
	if err != nil {
		t.Fatal(err)
	}
	defer wd.Close()
	origHeld := heldWatchdog
	t.Cleanup(func() { heldWatchdog = origHeld })
	heldWatchdog = wd
	cloexec := func() bool {
		flags, err := unix.FcntlInt(wd.Fd(), unix.F_GETFD, 0)
		if err != nil {
			t.Fatal(err)
		}
		return flags&unix.FD_CLOEXEC != 0
	}
	if !cloexec() {
		t.Fatal("the stand-in device is not close-on-exec to begin with")
	}
	var passed int
	execFunc = func(_ string, argv []string, _ []string) error {
		if cloexec() {
			t.Error("the watchdog is close-on-exec at the exec: the fresh image would not get it")
		}
		var st finalState
		if err := json.Unmarshal([]byte(argv[2]), &st); err != nil {
			t.Error(err)
		}
		passed = st.WatchdogFD
		return errors.New("exec refused")
	}
	l := logging.New(logging.LevelError)
	l.SetOutput(io.Discard)
	continueInFreshImage(service.ShutdownReboot, l)
	if passed != int(wd.Fd()) {
		t.Errorf("the state named descriptor %d, the watchdog is %d", passed, wd.Fd())
	}
	if !cloexec() {
		t.Error("after the failed exec the watchdog is inherited by every process this image starts")
	}
}

// A crash path under way owns the end of the machine. An exec beside it
// ends its goroutines, the deadline with them, and waits for a thread of
// it that is inside sync(2) for as long as that sync hangs.
func TestNoFreshImageWhileTheCrashPathRuns(t *testing.T) {
	freshImageHooks(t, 1, true)
	resetCrashState()
	t.Cleanup(resetCrashState)
	crashLatch.Store(true)
	freshImageFunc = func(finalState, *logging.Logger) error {
		t.Error("a fresh image was executed beside a crash path")
		return errors.New("not executed")
	}
	l := logging.New(logging.LevelError)
	l.SetOutput(io.Discard)
	continueInFreshImage(service.ShutdownReboot, l)
}

// The log file is let go of after the fresh image was tried and before
// the hook. Before the exec it would put the catch-all logger's pipe on
// the log file's descriptor, and the stop of that logger for the exec
// would wait for the pipe's end for ever.
func TestExecuteReleasesTheLogFileAfterTheFreshImage(t *testing.T) {
	origPid, origStale, origFresh, origRelease := getpidFunc, staleImageFunc, freshImageFunc, releaseLogFile
	t.Cleanup(func() {
		getpidFunc, staleImageFunc, freshImageFunc, releaseLogFile = origPid, origStale, origFresh, origRelease
	})
	allowFreshImage(t)
	var order []string
	runExecuteWithMocksHook(t, func() {
		getpidFunc = func() int { return 1 }
		staleImageFunc = func() bool { return true }
		freshImageFunc = func(finalState, *logging.Logger) error {
			order = append(order, "exec")
			return errors.New("exec refused")
		}
		releaseLogFile = func() { order = append(order, "release") }
		runHookFunc = func(service.ShutdownType, *logging.Logger) bool {
			order = append(order, "hook")
			return true
		}
	})
	if got := strings.Join(order, ","); got != "exec,release,hook" {
		t.Errorf("order = %s, want exec,release,hook", got)
	}
}

// The fresh image takes the handed-over watchdog back: held, so that
// nothing closes it (a close can disarm it) and the reboot-watchdog step
// finds the device, and close-on-exec again, for the hook.
func TestResumeHoldsTheHandedOverWatchdog(t *testing.T) {
	fakeCrash(t) // claims PID 1, fakes the calls that reach the machine
	resumeState(t, service.ShutdownReboot)
	origHeld, origHook := heldWatchdog, runHookFunc
	t.Cleanup(func() { heldWatchdog, runHookFunc = origHeld, origHook })
	tmp, err := os.CreateTemp(t.TempDir(), "watchdog")
	if err != nil {
		t.Fatal(err)
	}
	defer tmp.Close()
	fd, err := unix.Dup(int(tmp.Fd())) // inheritable, as after the exec
	if err != nil {
		t.Fatal(err)
	}
	state, _ := json.Marshal(finalState{Type: service.ShutdownReboot, ConsoleLevel: logging.LevelError, WatchdogFD: fd})
	inHook := make(chan struct{})
	runHookFunc = func(service.ShutdownType, *logging.Logger) bool {
		close(inHook)
		select {}
	}
	go Resume(string(state))
	select {
	case <-inHook:
	case <-time.After(10 * time.Second):
		t.Fatal("the resumed shutdown never reached the hook")
	}
	if heldWatchdog == nil {
		unix.Close(fd)
		t.Fatal("the watchdog descriptor is not held")
	}
	defer heldWatchdog.Close()
	if got := int(heldWatchdog.Fd()); got != fd {
		t.Errorf("held descriptor %d, want %d", got, fd)
	}
	if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Errorf("the watchdog descriptor is not close-on-exec in the fresh image (flags %#x, %v)", flags, err)
	}
}

// vm.memfd_noexec=1 makes a memory file executable only for a caller that
// asks; a kernel before 6.3 refuses the flag, and is asked without it.
func TestExecutableMemfd(t *testing.T) {
	orig := memfdCreate
	t.Cleanup(func() { memfdCreate = orig })
	for _, tc := range []struct {
		name  string
		known int // the flags the kernel knows
		want  int // the flags of the file made
	}{
		{"current", unix.MFD_CLOEXEC | unix.MFD_EXEC, unix.MFD_CLOEXEC | unix.MFD_EXEC},
		{"before 6.3", unix.MFD_CLOEXEC, unix.MFD_CLOEXEC},
	} {
		made := -1
		memfdCreate = func(_ string, flags int) (int, error) {
			if flags&^tc.known != 0 {
				return -1, unix.EINVAL
			}
			made = flags
			return 7, nil
		}
		if fd, err := executableMemfd("x"); fd != 7 || err != nil {
			t.Errorf("%s: fd %d, %v", tc.name, fd, err)
		}
		if made != tc.want {
			t.Errorf("%s: made with flags %#x, want %#x", tc.name, made, tc.want)
		}
	}
}
