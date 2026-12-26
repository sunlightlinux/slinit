package shutdown

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/logging"
)

// fdIdentity returns the device and inode fd currently points at, which is
// how these tests tell "fd 1 is the console again" from "fd 1 is still the
// catch-all pipe".
func fdIdentity(t *testing.T, fd int) (uint64, uint64) {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		t.Fatalf("fstat fd %d: %v", fd, err)
	}
	return uint64(st.Dev), st.Ino
}

// TestSoftRebootRestoresConsoleFDs pins the invariant the next generation
// depends on: execve inherits fd 1 and fd 2, so a soft reboot must not hand
// them over still pointing at the outgoing instance's catch-all pipe. The
// new slinit samples isTerminal(1) at the top of main, long before it
// repairs the fds, and a pipe there costs it the boot console's colour and
// the clear-line before the [STOPPD] cascade.
func TestSoftRebootRestoresConsoleFDs(t *testing.T) {
	// Keep a private handle on the real fd 1/2 so a failure part-way
	// through does not leave the test binary writing into a closed pipe.
	savedOut, err := syscall.Dup(1)
	if err != nil {
		t.Fatalf("dup stdout: %v", err)
	}
	savedErr, err := syscall.Dup(2)
	if err != nil {
		t.Fatalf("dup stderr: %v", err)
	}
	// os.Stdout and os.Stderr are not put back: the catch-all replaced
	// them with *os.File values for fd 1 and 2, and dropping those lets
	// the GC finalize them, which closes fd 1 and 2 under the test
	// binary. The next file opened then took fd 1, and -count=2 died
	// with its output gone. The originals are kept by the catch-all and
	// name the same fds, which the Dup2s below restore.
	t.Cleanup(func() {
		util.Dup2(savedOut, 1)
		util.Dup2(savedErr, 2)
		syscall.Close(savedOut)
		syscall.Close(savedErr)
	})

	consoleDev, consoleIno := fdIdentity(t, 1)

	cal, err := logging.StartCatchAll(filepath.Join(t.TempDir(), "catch-all.log"))
	if err != nil {
		t.Fatalf("StartCatchAll: %v", err)
	}

	// Precondition: the catch-all really did take fd 1 away. Without this
	// the assertion below would pass even if SoftReboot did nothing.
	if dev, ino := fdIdentity(t, 1); dev == consoleDev && ino == consoleIno {
		t.Fatal("StartCatchAll left fd 1 on the console; test proves nothing")
	}

	origSync, origExec := syncFunc, execFunc
	syncFunc = func() {}
	var execCalled bool
	var fdAtExec [2]struct{ dev, ino uint64 }
	execFunc = func(argv0 string, argv []string, envv []string) error {
		execCalled = true
		// Sample inside the stub: what matters is the state of the fds at
		// the moment of the exec, not after SoftReboot has returned.
		fdAtExec[0].dev, fdAtExec[0].ino = fdIdentity(t, 1)
		fdAtExec[1].dev, fdAtExec[1].ino = fdIdentity(t, 2)
		return nil
	}
	t.Cleanup(func() {
		syncFunc = origSync
		execFunc = origExec
	})

	if err := SoftReboot(testLogger(), cal); err != nil {
		t.Fatalf("SoftReboot: %v", err)
	}
	if !execCalled {
		t.Fatal("exec was never reached")
	}

	for i, fd := range []int{1, 2} {
		if fdAtExec[i].dev != consoleDev || fdAtExec[i].ino != consoleIno {
			t.Errorf("fd %d at exec time: dev=%d ino=%d, want the console dev=%d ino=%d",
				fd, fdAtExec[i].dev, fdAtExec[i].ino, consoleDev, consoleIno)
		}
	}
}

// TestSoftRebootNilCatchAll covers the -B / start-failure case: no catch-all
// means fd 1/2 were never redirected, so there is nothing to restore and
// SoftReboot must not dereference the nil.
func TestSoftRebootNilCatchAll(t *testing.T) {
	origSync, origExec := syncFunc, execFunc
	syncFunc = func() {}
	var execCalled bool
	execFunc = func(argv0 string, argv []string, envv []string) error {
		execCalled = true
		return nil
	}
	t.Cleanup(func() {
		syncFunc = origSync
		execFunc = origExec
	})

	if err := SoftReboot(testLogger(), nil); err != nil {
		t.Fatalf("SoftReboot: %v", err)
	}
	if !execCalled {
		t.Fatal("exec was never reached")
	}
}

// TestSoftRebootWritesTheRecords: the logins the sweep ends are closed in
// wtmp before it, as for a reboot, and the journal's tail is written after
// it, when nothing can log any more, and before the exec that drops it.
func TestSoftRebootWritesTheRecords(t *testing.T) {
	origPid, origKill, origGrace, origExec := getpidFunc, killFunc, killGracePeriod, execFunc
	origLogout, origShut, origTail, origWtmp := logoutAllUsersFunc, logShutdownFunc, persistJournalTail, wtmpEnabled
	t.Cleanup(func() {
		getpidFunc, killFunc, killGracePeriod, execFunc = origPid, origKill, origGrace, origExec
		logoutAllUsersFunc, logShutdownFunc, persistJournalTail, wtmpEnabled = origLogout, origShut, origTail, origWtmp
	})
	var order []string
	step := func(s string) { order = append(order, s) }
	getpidFunc = func() int { return 1 }
	killGracePeriod = 0
	killFunc = func(_ int, sig syscall.Signal) error { step(sig.String()); return syscall.ESRCH }
	logoutAllUsersFunc = func() int { step("logout"); return 1 }
	logShutdownFunc = func() bool { step("record"); return true }
	persistJournalTail = func(*logging.Logger) { step("tail") }
	execFunc = func(string, []string, []string) error { step("exec"); return nil }

	for _, tc := range []struct {
		wtmp bool
		want string
	}{
		{true, "logout record terminated killed tail exec"},
		{false, "terminated killed tail exec"}, // --no-wtmp
	} {
		order, wtmpEnabled = nil, tc.wtmp
		if err := SoftReboot(testLogger(), nil); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(order, " "); got != tc.want {
			t.Errorf("wtmp %v: order %q, want %q", tc.wtmp, got, tc.want)
		}
	}
}

// The descriptors --ready-fd and --wait-fd name are gone at the exec, with
// or without a snapshot, and their numbers mean something else after it.
func TestSoftRebootDropsTheDescriptorOptions(t *testing.T) {
	origArgs, origExec := os.Args, execFunc
	t.Cleanup(func() { os.Args, execFunc = origArgs, origExec })
	var got []string
	execFunc = func(_ string, argv, _ []string) error { got = argv; return nil }
	for _, opts := range [][]string{
		{"--ready-fd", "3", "--wait-fd", "4"},
		{"-F", "3", "-W", "4"},
		{"--ready-fd=3", "-wait-fd=4"},
	} {
		os.Args = append(append([]string{"/sbin/slinit", "-t", "a"}, opts...), "-d", "/etc/x")
		if err := SoftReboot(testLogger(), nil); err != nil {
			t.Fatal(err)
		}
		if want := "/sbin/slinit -t a -d /etc/x"; strings.Join(got, " ") != want {
			t.Errorf("%q: executed with %q, want %q", opts, got, want)
		}
	}
}

// The stored descriptors go to the next image as --stored-fds, ahead of
// the kernel's words, and one generation's number never reaches the next.
// They are taken before what the exec would close is closed.
func TestSoftRebootPassesTheStoredFDs(t *testing.T) {
	origArgs, origExec, origCarry, origBefore := os.Args, execFunc, carryFDs, beforeExec
	t.Cleanup(func() { os.Args, execFunc, carryFDs, beforeExec = origArgs, origExec, origCarry, origBefore })
	var got []string
	order := ""
	execFunc = func(_ string, argv, _ []string) error { got = argv; return nil }
	beforeExec = func() { order += "close" }
	for _, c := range []struct {
		n    int
		want string
	}{{7, "/sbin/slinit --stored-fds=7 -t a quiet"}, {-1, "/sbin/slinit -t a quiet"}} {
		order = ""
		carryFDs = func() int { order += "carry "; return c.n }
		os.Args = []string{"/sbin/slinit", "--stored-fds=5", "-t", "a", "quiet"}
		if err := SoftReboot(testLogger(), nil); err != nil {
			t.Fatal(err)
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("argv %q, want %q", s, c.want)
		}
		if order != "carry close" {
			t.Errorf("order %q", order)
		}
	}
}
