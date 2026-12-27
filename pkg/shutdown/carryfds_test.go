package shutdown

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// carrying makes a soft reboot of this process have a stored descriptor to
// pass on, and returns a function that says which of the copy and the list
// are open ("copy", "list"), with a "+" for one that a child would get.
func carrying(t *testing.T) (open func() string) {
	t.Helper()
	origArgs, origExec, origCarry, origBefore := os.Args, execFunc, carryFDs, beforeExec
	origGrace, origCmd, origClose, origFork := killGracePeriod, syncChildCmd, closeWait, forkLockWait
	origKnows := knowsStoredFDs
	t.Cleanup(func() {
		os.Args, execFunc, carryFDs, beforeExec = origArgs, origExec, origCarry, origBefore
		killGracePeriod, syncChildCmd, closeWait, forkLockWait = origGrace, origCmd, origClose, origFork
		knowsStoredFDs = origKnows
	})
	knowsStoredFDs = func(string) bool { return true }
	shortLateWrites(t)
	killGracePeriod, closeWait = 0, 20*time.Second
	syncChildCmd = func() *exec.Cmd { return exec.Command("true") }
	os.Args = []string{"/sbin/slinit", "--stored-fds=5", "-t", "a", "quiet"}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	carryFDs = func() *process.Carried {
		c, err := process.CarryFDs(map[string][]process.FDStoreEntry{"web": {{Name: "a", File: w}}})
		if c == nil || err != nil {
			t.Fatalf("CarryFDs: %v, %v", c, err)
		}
		return c
	}
	own := int(w.Fd())
	var st unix.Stat_t
	if err := unix.Fstat(own, &st); err != nil {
		t.Fatal(err)
	}
	return func() string {
		dir, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for _, e := range dir {
			var fd int
			fmt.Sscan(e.Name(), &fd)
			link, err := os.Readlink("/proc/self/fd/" + e.Name())
			flags, ferr := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
			if err != nil || ferr != nil || fd == own || fd == int(r.Fd()) {
				continue
			}
			what := ""
			if link == fmt.Sprintf("pipe:[%d]", st.Ino) {
				what = "copy"
			} else if strings.Contains(link, "slinit-stored-fds") {
				what = "list"
			} else {
				continue
			}
			if flags&unix.FD_CLOEXEC == 0 {
				what += "+"
			}
			found = append(found, what)
		}
		slices.Sort(found) // whichever got the lower number
		return strings.Join(found, " ")
	}
}

// canFork checks that the soft reboot has let go of the fork lock.
func canFork(t *testing.T) {
	t.Helper()
	if !syscall.ForkLock.TryLock() {
		t.Fatal("no child can be started any more")
	}
	syscall.ForkLock.Unlock()
}

// The stored descriptors go to the next image as --stored-fds, ahead of the
// kernel's words, and one generation's number never reaches the next. They
// are copied before what the exec would close is closed. No child gets them:
// only the exec itself does, with no fork beside it. When it fails, the full
// reboot after it finds none of them open.
func TestSoftRebootPassesTheStoredFDs(t *testing.T) {
	open := carrying(t)
	beforeExec = func() {
		if got := open(); got != "copy list" {
			t.Errorf("before the exec: %q, want both, for no child", got)
		}
	}
	argv := ""
	execFunc = func(_ string, args, _ []string) error {
		argv = strings.Join(args, " ")
		if got := open(); got != "copy+ list+" {
			t.Errorf("at the exec: %q, want both, for the new image", got)
		}
		if syscall.ForkLock.TryLock() {
			syscall.ForkLock.Unlock()
			t.Error("a child can be started with them")
		}
		return errors.New("exec refused")
	}
	if err := SoftReboot(testLogger(), nil); err == nil || err.Error() != "exec refused" {
		t.Errorf("SoftReboot: %v", err)
	}
	var fd int
	if n, _ := fmt.Sscanf(argv, "/sbin/slinit --stored-fds=%d -t a quiet", &fd); n != 1 || fd < 3 || strings.Count(argv, "stored-fds") != 1 {
		t.Errorf("argv %q", argv)
	}
	if got := open(); got != "" {
		t.Errorf("after the failed exec: %q still open", got)
	}
	canFork(t)

	carryFDs = func() *process.Carried { return nil }
	beforeExec = func() {}
	execFunc = func(_ string, args, _ []string) error { argv = strings.Join(args, " "); return nil }
	if err := SoftReboot(testLogger(), nil); err != nil || argv != "/sbin/slinit -t a quiet" {
		t.Errorf("with nothing stored: argv %q, %v", argv, err)
	}
}

// A soft reboot that ends before its exec, for a close that hangs, leaves
// none of them to the full reboot.
func TestSoftRebootGivenUpKeepsNoStoredFDs(t *testing.T) {
	open := carrying(t)
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold); unixsock.Settle(20 * time.Second) })
	closeWait = 10 * time.Millisecond
	beforeExec = func() { unixsock.CloseWithin(closerFunc(func() { <-hold }), nil, 0) }
	execFunc = func(string, []string, []string) error { t.Error("executed"); return nil }
	if err := SoftReboot(testLogger(), nil); err != errLateWrite {
		t.Errorf("SoftReboot: %v", err)
	}
	if got := open(); got != "" {
		t.Errorf("%q still open", got)
	}
}

// A fork that hangs does not hold up the soft reboot, which then passes
// nothing on: that child would have the descriptors for good.
func TestSoftRebootBesideAHangingFork(t *testing.T) {
	open := carrying(t)
	forkLockWait = 10 * time.Millisecond
	locked := false
	beforeExec = func() { syscall.ForkLock.Lock(); locked = true }
	defer func() {
		if locked {
			syscall.ForkLock.Unlock()
		}
	}()
	argv := ""
	execFunc = func(_ string, args, _ []string) error {
		argv = strings.Join(args, " ")
		if got := open(); got != "" {
			t.Errorf("at the exec: %q still open", got)
		}
		return nil
	}
	if err := SoftReboot(testLogger(), nil); err != nil || argv != "/sbin/slinit -t a quiet" {
		t.Errorf("argv %q, %v", argv, err)
	}
}

// A slinit that does not know the option, an older one put back, is not
// given the descriptors: it would leave them to its services.
func TestSoftRebootToAnOlderSlinitPassesNoStoredFDs(t *testing.T) {
	open := carrying(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	asked := ""
	knowsStoredFDs = func(path string) bool { asked = path; return false }
	argv := ""
	execFunc = func(_ string, args, _ []string) error {
		argv = strings.Join(args, " ")
		if got := open(); got != "" {
			t.Errorf("at the exec: %q still open", got)
		}
		return nil
	}
	if err := SoftReboot(testLogger(), nil); err != nil || argv != "/sbin/slinit -t a quiet" {
		t.Errorf("argv %q, %v", argv, err)
	}
	if asked != self {
		t.Errorf("looked at %q, not at what is executed, %q", asked, self)
	}
}

// Where one of them cannot be handed over, none is, and the full reboot that
// follows a failed exec can still start its children.
func TestSoftRebootWithAStoredFDItCannotPass(t *testing.T) {
	open := carrying(t)
	prepare := carryFDs
	var c *process.Carried
	// Lower numbers than the copy's, free again once it is closed: what is
	// opened after that, a console for the log, takes one of those.
	var lower []*os.File
	carryFDs = func() *process.Carried {
		for range 4 {
			f, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatal(err)
			}
			lower = append(lower, f)
		}
		c = prepare()
		return c
	}
	beforeExec = func() {
		unix.Close(c.FDs()[0])
		for _, f := range lower {
			f.Close()
		}
	}
	argv := ""
	execFunc = func(_ string, args, _ []string) error {
		argv = strings.Join(args, " ")
		if got := open(); got != "" {
			t.Errorf("at the exec: %q still open", got)
		}
		canFork(t)
		return errors.New("exec refused")
	}
	if err := SoftReboot(testLogger(), nil); err == nil || err.Error() != "exec refused" || argv != "/sbin/slinit -t a quiet" {
		t.Errorf("argv %q, %v", argv, err)
	}
}

// A panic on the way to the exec is caught further up, and ends in a reboot
// that starts children: none of them is kept from it, or gets a descriptor.
func TestSoftRebootPanicLetsForksGo(t *testing.T) {
	open := carrying(t)
	execFunc = func(string, []string, []string) error { panic("at the exec") }
	func() {
		defer func() {
			if r := recover(); r != "at the exec" {
				t.Errorf("recovered %v", r)
			}
		}()
		_ = SoftReboot(testLogger(), nil)
	}()
	if got := open(); got != "" {
		t.Errorf("%q still open", got)
	}
	canFork(t)
}

// The program is on a disk that does not answer: the soft reboot does not
// wait for it, and becomes a full one, as the exec would wait as well.
func TestSoftRebootBesideAHangingRead(t *testing.T) {
	open := carrying(t)
	origWait := knowsStoredFDsWait
	t.Cleanup(func() { knowsStoredFDsWait = origWait })
	knowsStoredFDsWait = 10 * time.Millisecond
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	knowsStoredFDs = func(string) bool { <-hold; return true }
	execFunc = func(string, []string, []string) error { t.Error("executed"); return nil }
	done := make(chan error, 1)
	go func() { done <- SoftReboot(testLogger(), nil) }()
	select {
	case err := <-done:
		if err != errLateWrite {
			t.Errorf("SoftReboot: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the soft reboot waits for the read")
	}
	if got := open(); got != "" {
		t.Errorf("%q still open", got)
	}
}
