package process

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// TestSetupTTYNoPath: TTYPath empty = no work, returns (nil, nil).
// Load-bearing invariant: existing services (no tty-path) must keep
// their console path untouched.
func TestSetupTTYNoPath(t *testing.T) {
	f, err := setupTTY(ExecParams{})
	if err != nil {
		t.Fatalf("no-path setup should not error: %v", err)
	}
	if f != nil {
		t.Errorf("no-path setup should return nil fd, got %+v", f)
	}
}

// TestSetupTTYMissingDevice: opening a non-existent device surfaces
// the open error. The caller (StartProcess) currently falls back to
// inherited stdin/stdout/stderr on any open failure, which is the
// safe default — but the error must still surface so the caller can
// see it.
func TestSetupTTYMissingDevice(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "no-such-tty")
	_, err := setupTTY(ExecParams{TTYPath: missing})
	if err == nil {
		t.Errorf("expected error opening missing tty")
	}
}

// TestSetupTTYRegularFileWinsize: opening a regular file works
// (os.OpenFile is happy). The winsize ioctl will fail on it (not a
// tty), but that failure is swallowed inside setupTTY per the "best-
// effort ioctl" contract. The fd should still come back open and
// writable for the caller's stdin/stdout/stderr wiring. Confirms the
// happy path plumbing (open + write of reset seq + winsize) doesn't
// leak errors when the underlying device rejects them.
func TestSetupTTYRegularFileWinsize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fake-tty")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := setupTTY(ExecParams{
		TTYPath:    path,
		TTYColumns: 80,
		TTYRows:    24,
		TTYReset:   true,
	})
	if err != nil {
		t.Fatalf("open regular file for tty setup: %v", err)
	}
	defer f.Close()
	// The reset sequence \033c should have landed in the file
	// regardless of the winsize ioctl outcome.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "\033c" {
		t.Errorf("reset sequence not written; got %q", data)
	}
}

// TestResolveConsolePath_PicksLastEntry: finit-parity @console
// resolution. Kernel doc says the LAST entry in
// /sys/class/tty/console/active is the primary console (where oops
// messages go); that's what /dev/console redirects to and what a
// login-prompt operator would expect. Regression against a naive
// "first entry wins" that would put the getty on the fallback tty.
func TestResolveConsolePath_PicksLastEntry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "active")
	// Realistic kernel output: VGA present at boot, serial console
	// added by kernel cmdline `console=ttyS0` — kernel lists them
	// in order, LAST one wins.
	if err := os.WriteFile(path, []byte("tty0 ttyS0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := consoleActivePath
	consoleActivePath = path
	defer func() { consoleActivePath = orig }()

	got, err := resolveConsolePath()
	if err != nil {
		t.Fatalf("resolveConsolePath: %v", err)
	}
	if got != "/dev/ttyS0" {
		t.Errorf("resolveConsolePath = %q, want /dev/ttyS0", got)
	}
}

// TestResolveConsolePath_SingleEntry: no serial console, just tty0.
func TestResolveConsolePath_SingleEntry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "active")
	if err := os.WriteFile(path, []byte("tty0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := consoleActivePath
	consoleActivePath = path
	defer func() { consoleActivePath = orig }()

	got, err := resolveConsolePath()
	if err != nil {
		t.Fatalf("resolveConsolePath: %v", err)
	}
	if got != "/dev/tty0" {
		t.Errorf("resolveConsolePath = %q, want /dev/tty0", got)
	}
}

// TestResolveConsolePath_Empty: kernel booted with `console=null` or
// every console blacklisted → empty file. Must return an error so
// the caller (setupTTY → StartProcess) fails loudly instead of
// silently opening the wrong tty or /dev/.
func TestResolveConsolePath_Empty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "active")
	if err := os.WriteFile(path, []byte("\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := consoleActivePath
	consoleActivePath = path
	defer func() { consoleActivePath = orig }()

	if _, err := resolveConsolePath(); err == nil {
		t.Fatal("expected error on empty console-active file")
	}
}

// TestResolveConsolePath_SysfsMissing: unreadable sysfs (e.g. /sys
// not mounted yet during very-early boot) surfaces the read error.
func TestResolveConsolePath_SysfsMissing(t *testing.T) {
	orig := consoleActivePath
	consoleActivePath = "/no/such/sysfs/entry"
	defer func() { consoleActivePath = orig }()

	if _, err := resolveConsolePath(); err == nil {
		t.Fatal("expected error when console-active file is missing")
	}
}

// TestSetupTTYAtConsole: end-to-end contract — TTYPath "@console"
// gets resolved to the sysfs-reported device, which setupTTY then
// opens like any regular tty path. Uses a fake sysfs pointing at a
// temp file (which OpenFile will accept — the winsize ioctl on it
// fails silently per the setupTTY contract).
func TestSetupTTYAtConsole(t *testing.T) {
	dir := t.TempDir()
	// Fake sysfs entry.
	activePath := filepath.Join(dir, "active")
	// The "device" resolveConsolePath will point at.
	fakeDevice := filepath.Join(dir, "myconsole")
	if err := os.WriteFile(fakeDevice, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// Write just the basename minus /dev/; resolveConsolePath
	// prefixes /dev/ unconditionally, so we override it too via
	// a symlink under /dev is not possible in tests — instead we
	// point consoleActivePath at a file containing the FULL path
	// beyond /dev/ that will still resolve correctly. To make
	// this work portably we simply put the fakeDevice basename
	// under a temp "dev" subdir and point the resolver at it.
	devDir := filepath.Join(dir, "dev")
	if err := os.MkdirAll(devDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realFake := filepath.Join(devDir, "faketty")
	if err := os.WriteFile(realFake, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// Skip the actual setupTTY end-to-end since resolveConsolePath
	// hardcodes /dev/ prefix. Verify the parser + resolver contract
	// deterministically instead — the setupTTY plumbing is covered
	// by TestSetupTTYRegularFileWinsize on the already-resolved
	// path branch.
	if err := os.WriteFile(activePath, []byte("faketty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := consoleActivePath
	consoleActivePath = activePath
	defer func() { consoleActivePath = orig }()

	resolved, err := resolveConsolePath()
	if err != nil {
		t.Fatalf("resolveConsolePath: %v", err)
	}
	if resolved != "/dev/faketty" {
		t.Errorf("resolved = %q, want /dev/faketty", resolved)
	}
	// The setupTTY entry path with "@console" flows through the
	// same resolver. Missing-device error path already covered by
	// TestSetupTTYMissingDevice with a hardcoded path; the
	// resolver-then-open case would need a mocked /dev, which is
	// disproportionate for the value gained.
}

// TestVTDisallocateNonVT: a non-VT path should silently return.
// Verifies the tty-path parser guard (numeric suffix required) via
// the vtDisallocate helper directly.
func TestVTDisallocateNonVT(t *testing.T) {
	for _, p := range []string{"/dev/pts/0", "/dev/ttyS0", "/dev/console", "relative-path",
		"/dev/tty", // no number
		"/dev/tty99999"} {
		if n := vtNumber(p); n != 0 {
			t.Errorf("%s taken for VT %d", p, n)
		} else if vtDisallocate(p) {
			t.Errorf("%s: a VT was disallocated", p)
		}
	}
}

// tty-vhangup must hang up whoever still holds tty-path. It used to call
// vhangup(2), which acts on the caller's controlling terminal — slinit's
// own, not tty-path — so a prior session kept its terminal.
func TestSetupTTYVHangupHangsUpPriorHolder(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("TIOCVHANGUP needs CAP_SYS_ADMIN")
	}
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pty support: %v", err)
	}
	defer master.Close()
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave := "/dev/pts/" + strconv.Itoa(n)

	// The "prior session": an fd on the tty opened before the service.
	prior, err := os.OpenFile(slave, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer prior.Close()

	f, err := setupTTY(ExecParams{TTYPath: slave, TTYVHangup: true})
	if err != nil {
		t.Fatalf("setupTTY: %v", err)
	}
	defer f.Close()

	if _, err := prior.Write([]byte("x")); err == nil {
		t.Error("prior holder can still write: the tty was not hung up")
	}
	// The fd handed to the service is a fresh open, unaffected.
	if _, err := f.Write([]byte("y")); err != nil {
		t.Errorf("service fd unusable after vhangup: %v", err)
	}
}

// RevertTTY does the after-stop half of tty-vhangup: whoever still holds
// the tty (what the service left behind) is hung up.
func TestHangupTTYHangsUpHolder(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("TIOCVHANGUP needs CAP_SYS_ADMIN")
	}
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pty support: %v", err)
	}
	defer master.Close()
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave := "/dev/pts/" + strconv.Itoa(n)
	left, err := os.OpenFile(slave, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer left.Close()

	if err := RevertTTY(slave, TTYRevert{Hangup: true}); err != nil {
		t.Fatalf("RevertTTY: %v", err)
	}
	if _, err := left.Write([]byte("x")); err == nil {
		t.Error("the holder can still write: the tty was not hung up")
	}
}

func TestHangupTTYMissing(t *testing.T) {
	old := hangupCapable
	hangupCapable = func() bool { return true }
	defer func() { hangupCapable = old }()
	if err := RevertTTY(filepath.Join(t.TempDir(), "no-tty"), TTYRevert{Hangup: true}); err == nil {
		t.Error("no error for a tty that does not exist")
	}
}

// Without CAP_SYS_ADMIN the ioctl cannot succeed, and RevertTTY does not
// open the tty at all: the close of a serial line it would leave behind
// could drain for closing_wait (30 s) under the caller's lock. It says
// so, rather than fail on the open.
func TestHangupTTYSkipsWithoutCapability(t *testing.T) {
	old := hangupCapable
	hangupCapable = func() bool { return false }
	defer func() { hangupCapable = old }()
	err := RevertTTY(filepath.Join(t.TempDir(), "no-tty"), TTYRevert{Hangup: true})
	if !errors.Is(err, ErrHangupNotPermitted) {
		t.Errorf("RevertTTY without the capability: %v, want ErrHangupNotPermitted (and no open)", err)
	}
}

// The capability probe reads the effective set (capget). The oracle is
// another source, /proc/self/status's CapEff, bit 21.
func TestHangupCapableMatchesCapEff(t *testing.T) {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Skip(err)
	}
	want := false
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "CapEff:" {
			v, err := strconv.ParseUint(f[1], 16, 64)
			if err != nil {
				t.Fatal(err)
			}
			want = v&(1<<21) != 0
		}
	}
	if got := sysAdminEffective(); got != want {
		t.Errorf("CAP_SYS_ADMIN effective = %v, CapEff says %v", got, want)
	}
}

// openPty returns a pty's master and the path of its slave.
func openPty(t *testing.T) (*os.File, string) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pty support: %v", err)
	}
	t.Cleanup(func() { master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	return master, "/dev/pts/" + strconv.Itoa(n)
}

// readPty reads what was written to slave; "" when nothing was. The kernel
// hands each write to the master from a work queue, so a read can come
// between two of them: an end mark written after them tells that all is there.
func readPty(t *testing.T, master *os.File, slave string) string {
	t.Helper()
	const end = "<end>"
	f, err := os.OpenFile(slave, os.O_WRONLY|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(end); err != nil {
		t.Fatal(err)
	}
	var got []byte
	buf := make([]byte, 256)
	pfd := []unix.PollFd{{Fd: int32(master.Fd()), Events: unix.POLLIN}}
	for !strings.HasSuffix(string(got), end) {
		if n, err := unix.Poll(pfd, 10000); err == unix.EINTR {
			continue
		} else if err != nil || n == 0 {
			t.Fatalf("the end mark did not come: read %q, %v", got, err)
		}
		n, err := master.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, buf[:n]...)
	}
	return strings.TrimSuffix(string(got), end)
}

// After a stop, tty-reset takes back the modes the service left: a pager
// killed in raw mode without echo leaves a terminal a shell cannot use. The
// sequence written is the soft one; ESC c would wipe the service's last
// words.
func TestRevertTTYReset(t *testing.T) {
	master, slave := openPty(t)
	left, err := os.OpenFile(slave, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer left.Close()
	fd := int(left.Fd())
	tio, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	tio.Lflag = 0
	tio.Iflag = unix.IGNCR
	tio.Oflag = 0
	tio.Cc[unix.VINTR] = 7
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, tio); err != nil {
		t.Fatal(err)
	}
	if err := RevertTTY(slave, TTYRevert{Reset: true}); err != nil {
		t.Fatalf("RevertTTY: %v", err)
	}
	if tio, err = unix.IoctlGetTermios(fd, unix.TCGETS); err != nil {
		t.Fatal(err)
	}
	if tio.Lflag&(unix.ECHO|unix.ICANON|unix.ISIG) != unix.ECHO|unix.ICANON|unix.ISIG ||
		tio.Iflag&(unix.IGNCR|unix.ICRNL) != unix.ICRNL || tio.Oflag&unix.OPOST == 0 || tio.Cc[unix.VINTR] != 3 {
		t.Errorf("modes after the reset: iflag %o oflag %o lflag %o intr %d", tio.Iflag, tio.Oflag, tio.Lflag, tio.Cc[unix.VINTR])
	}
	if got := readPty(t, master, slave); got != ttySoftReset || strings.Contains(got, "\033c") {
		t.Errorf("written to the terminal: %q, want %q", got, ttySoftReset)
	}
}

// What tty-vt-disallocate cannot free, a terminal that is no VT, is cleared
// with its scrollback after a stop.
func TestRevertTTYClears(t *testing.T) {
	master, slave := openPty(t)
	left, err := os.OpenFile(slave, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer left.Close()
	if err := RevertTTY(slave, TTYRevert{VTDisallocate: true}); err != nil {
		t.Fatalf("RevertTTY: %v", err)
	}
	if got := readPty(t, master, slave); !strings.Contains(got, "\033[3J") {
		t.Errorf("written to the terminal: %q, want the scrollback cleared", got)
	}
}

// The path is an administrator's, but a file standing at it is not written to.
func TestRevertTTYNotATerminal(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RevertTTY(p, TTYRevert{Reset: true, VTDisallocate: true}); err == nil {
		t.Error("no error for a regular file")
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "kept" {
		t.Errorf("the file holds %q, %v", b, err)
	}
}

// The close of a serial line may drain for 30 s, in a goroutine, with the
// tty's lock held, which the next open of it waits for: a terminal that is
// no VT is opened once, also when both its modes and its screen are reset.
func TestRevertTTYOpensASerialLineOnce(t *testing.T) {
	master, slave := openPty(t)
	ino, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Skip(err)
	}
	defer unix.Close(ino)
	if _, err := unix.InotifyAddWatch(ino, slave, unix.IN_OPEN|unix.IN_MODIFY); err != nil {
		t.Skip(err)
	}
	if err := RevertTTY(slave, TTYRevert{Reset: true, VTDisallocate: true}); err != nil {
		t.Fatalf("RevertTTY: %v", err)
	}
	// An event is queued before the call it is for returns. Equal ones in
	// a row are merged; the writes keep the opens apart.
	opens := 0
	buf := make([]byte, 4096)
	for {
		n, err := unix.Read(ino, buf)
		if err != nil || n <= 0 {
			break
		}
		for ; n >= unix.SizeofInotifyEvent; n -= unix.SizeofInotifyEvent {
			if binary.NativeEndian.Uint32(buf[n-12:])&unix.IN_OPEN != 0 { // the mask; no names on a file's watch
				opens++
			}
		}
	}
	if opens != 1 {
		t.Errorf("the terminal was opened %d times, want once", opens)
	}
	if got, want := readPty(t, master, slave), ttySoftReset+ttyClear; got != want {
		t.Errorf("written to the terminal: %q, want %q", got, want)
	}
}
