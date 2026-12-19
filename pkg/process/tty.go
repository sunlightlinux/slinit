package process

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// consoleActivePath is the kernel's list of active console tty names,
// space-separated, in kernel-priority order. The LAST entry is the
// console /dev/console redirects to and where oops messages land —
// that's the one we pick when resolving the "@console" tty-path
// sentinel. Overridable at package level so tests can point at a
// fixture instead of the real sysfs entry.
var consoleActivePath = "/sys/class/tty/console/active"

// resolveConsolePath expands the finit-parity "@console" sentinel to
// the /dev/tty* path the kernel currently uses as its primary
// console. Returns an error when sysfs is unmounted or the file is
// empty (kernel booted with `console=null` or every console blacklist-
// ed) — no silent fallback because a getty pointed at the wrong tty
// is worse than a service that fails loudly and can be fixed.
func resolveConsolePath() (string, error) {
	data, err := os.ReadFile(consoleActivePath)
	if err != nil {
		return "", fmt.Errorf("@console: read %s: %w", consoleActivePath, err)
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return "", fmt.Errorf("@console: %s is empty — kernel reports no active console", consoleActivePath)
	}
	// Kernel doc: "the console at the end of the list is the console
	// where the kernel oops messages go" — matches /dev/console's
	// redirect target and what an operator running a login prompt on
	// "the console" would expect.
	return "/dev/" + fields[len(fields)-1], nil
}

// setupTTY opens p.TTYPath (O_RDWR|O_NOCTTY) and applies every knob
// the operator requested: VT_DISALLOCATE for /dev/ttyN, vhangup(),
// terminal reset (ESC c), TIOCSWINSZ. Returns the opened fd so the
// caller can wire it as stdin/stdout/stderr; nil is returned when
// TTYPath is unset (no work to do).
//
// Ordering is load-bearing:
//  1. VT_DISALLOCATE first — the ioctl works on /dev/tty0 (parent
//     of every VT); disallocation FREES the VT number, and the
//     subsequent open reallocates a fresh one with clean state.
//  2. Open the TTY (O_NONBLOCK, see openServiceTTY; O_NOCTTY so we don't accidentally
//     steal it as controlling terminal — the caller does that
//     later via Setctty).
//  3. Hang up any prior session (TIOCVHANGUP on the fd), then reopen:
//     the hangup also kills our own fd, so the service gets a fresh
//     one.
//  4. Reset (ESC c) — after vhangup so the reset lands on the
//     fresh state, not on a hanging-up terminal.
//  5. WinSize — after reset (reset would otherwise clobber it).
func setupTTY(p ExecParams) (*os.File, error) {
	if p.TTYPath == "" {
		return nil, nil
	}
	ttyPath := p.TTYPath
	if ttyPath == "@console" {
		resolved, err := resolveConsolePath()
		if err != nil {
			return nil, err
		}
		ttyPath = resolved
	}
	if p.TTYVTDisallocate {
		vtDisallocate(ttyPath)
	}
	fd, err := openServiceTTY(ttyPath)
	if err != nil {
		return nil, err
	}
	if p.TTYVHangup {
		// TIOCVHANGUP hangs up the tty the fd refers to — what
		// systemd's TTYVHangup= does. vhangup(2) would not do: it
		// acts on the caller's controlling terminal, which is
		// slinit's own (or none), not tty-path. Best-effort like
		// systemd: without CAP_SYS_ADMIN the ioctl fails and the
		// service still gets its tty.
		if unix.IoctlSetInt(fd, unix.TIOCVHANGUP, 0) == nil {
			// Our fd is hung up too; reads now see EOF and writes
			// fail. Reopen for the service.
			unix.Close(fd)
			fd, err = openServiceTTY(ttyPath)
			if err != nil {
				return nil, err
			}
		}
	}
	if p.TTYReset {
		resetTTYModes(fd)
		// ESC c = RIS (Reset to Initial State) — full terminal
		// reset per ECMA-48. Ignored errors are fine: on a device
		// that doesn't understand the sequence, the bytes are
		// discarded harmlessly, and where the output is stalled they
		// are lost.
		_, _ = unix.Write(fd, []byte("\033c"))
	}
	if p.TTYColumns > 0 && p.TTYRows > 0 {
		var ws struct {
			Row, Col, XPixel, YPixel uint16
		}
		ws.Row = p.TTYRows
		ws.Col = p.TTYColumns
		_, _, _ = unix.Syscall(unix.SYS_IOCTL, uintptr(fd),
			uintptr(unix.TIOCSWINSZ), uintptr(unsafe.Pointer(&ws)))
	}
	// Only for slinit: the service gets a terminal it can wait on.
	if err := unix.SetNonblock(fd, false); err != nil {
		unix.Close(fd)
		return nil, &os.PathError{Op: "fcntl", Path: ttyPath, Err: err}
	}
	return os.NewFile(uintptr(fd), ttyPath), nil
}

// ttyOpen is unix.Open. For tests.
var ttyOpen = unix.Open

// openServiceTTY opens a service's terminal without waiting for it: the
// caller holds the scheduling lock, and the open of a serial line with no
// carrier would not return until there is one.
func openServiceTTY(path string) (int, error) {
	for {
		fd, err := ttyOpen(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return -1, &os.PathError{Op: "open", Path: path, Err: err}
		}
		return fd, nil
	}
}

// ErrHangupNotPermitted is RevertTTY's answer when slinit lacks
// CAP_SYS_ADMIN, which TIOCVHANGUP needs: it did not try.
var ErrHangupNotPermitted = errors.New("tty hangup needs CAP_SYS_ADMIN")

// sysAdminEffective reports whether CAP_SYS_ADMIN is in this process's
// effective set.
func sysAdminEffective() bool {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return false
	}
	return data[0].Effective&(1<<unix.CAP_SYS_ADMIN) != 0
}

// hangupCapable is asked once: the daemon's capabilities do not change
// while it runs. A variable so tests can stand in for it.
var hangupCapable = sync.OnceValue(sysAdminEffective)

// TTYRevert says what RevertTTY does to a service's terminal.
type TTYRevert struct {
	Reset         bool // tty-reset
	Hangup        bool // tty-vhangup
	VTDisallocate bool // tty-vt-disallocate
}

// RevertTTY is the after-stop half of tty-reset, tty-vhangup and
// tty-vt-disallocate, in systemd's order (exec_context_tty_reset from
// exec_context_revert_tty, when the service goes dead): what the service
// left in the terminal's modes, who still holds it and what it shows do
// not reach the next user. "@console" is resolved as setupTTY resolves it.
//
// Its caller holds the scheduling lock, so nothing here may wait on the
// terminal:
//   - Opened O_NONBLOCK: a serial line waiting for carrier would
//     otherwise hold the caller. The escape sequences are
//     written the same way, and lost where the output is stalled.
//   - After a hangup the close does not drain (the file is hung up), and
//     a VT has nothing to drain. Any other close may, for up to
//     closing_wait (30 s by default), when it is the last one of a serial
//     line with output pending under stalled flow control, so it is left
//     to a goroutine nobody waits for.
//   - Without CAP_SYS_ADMIN (a user instance) the hangup cannot succeed;
//     asked for that alone, the tty is not opened (ErrHangupNotPermitted).
//
// Best-effort, as systemd's: an error is returned for the caller to
// note, and changes nothing else.
func RevertTTY(path string, r TTYRevert) error {
	hangup := r.Hangup && hangupCapable()
	if !r.Reset && !hangup && !r.VTDisallocate {
		if r.Hangup {
			return ErrHangupNotPermitted
		}
		return nil
	}
	if path == "@console" {
		resolved, err := resolveConsolePath()
		if err != nil {
			return err
		}
		path = resolved
	}
	var err error
	clear := r.VTDisallocate
	if r.Reset || hangup {
		var cleared bool
		cleared, err = resetHangupTTY(path, r.Reset, hangup, clear && vtNumber(path) == 0)
		clear = clear && !cleared
	}
	if clear && !vtDisallocate(path) {
		// Not a VT, or the one on the screen: cleared, with its
		// scrollback, as systemd does.
		if cerr := clearTTY(path); err == nil {
			err = cerr
		}
	}
	return err
}

// resetHangupTTY resets and hangs up the terminal at path. With clear it
// also clears one it did not hang up, and says so: clearing it through
// another open would wait, under the tty's lock, for this one's close to
// drain the line.
func resetHangupTTY(path string, reset, hangup, clear bool) (cleared bool, err error) {
	fd, err := openTTYNonblock(path, os.O_RDWR)
	if err != nil {
		return false, err
	}
	if reset {
		resetTTYModes(fd)
		// Not the ESC c of setupTTY, which clears the screen and with it
		// the last thing the service said.
		_, _ = unix.Write(fd, []byte(ttySoftReset))
	}
	hungUp := false
	if hangup {
		err = unix.IoctlSetInt(fd, unix.TIOCVHANGUP, 0)
		hungUp = err == nil
	}
	if clear && !hungUp {
		_, _ = unix.Write(fd, []byte(ttyClear))
		cleared = true
	}
	closeTTY(path, fd, hungUp)
	return cleared, err
}

// ttySoftReset is the sequence of systemd's terminal_reset_ansi_seq: soft
// reset, default palette and colours, line wrap on, and the rest of the
// screen from the start of the cursor's line on erased.
const ttySoftReset = "\033[!p\033]104\033\\\033[0m\033[?7h\033[1G\033[0J"

// ttyClear clears a terminal and its scrollback (the second half of
// systemd's vt_disallocate).
const ttyClear = "\033[r\033[H\033[3J\033c"

// clearTTY clears the terminal at path.
func clearTTY(path string) error {
	fd, err := openTTYNonblock(path, os.O_WRONLY)
	if err != nil {
		return err
	}
	_, err = unix.Write(fd, []byte(ttyClear))
	closeTTY(path, fd, false)
	return err
}

// openTTYNonblock opens path, which has to be a terminal: the sequences
// above are not for a file that stands in its place.
func openTTYNonblock(path string, mode int) (int, error) {
	fd, err := unix.Open(path, mode|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if _, err := unix.IoctlGetTermios(fd, unix.TCGETS); err != nil {
		unix.Close(fd)
		return -1, &os.PathError{Op: "tcgetattr", Path: path, Err: err}
	}
	return fd, nil
}

// closeTTY closes a descriptor of the terminal at path, off the caller's
// goroutine when the close may drain the line (see RevertTTY).
func closeTTY(path string, fd int, hungUp bool) {
	if hungUp || vtNumber(path) != 0 {
		unix.Close(fd)
		return
	}
	crashguard.Go("process.RevertTTY/Close", func() { unix.Close(fd) })
}

// resetTTYModes puts the terminal's software modes back to a sane state, as
// systemd's terminal_reset_ioctl: not exclusive, a VT in text mode with the
// default keyboard mode (a graphical program that died leaves neither), and
// the line settings a shell expects. Speed and parity are the hardware's and
// are left alone, as is output still pending. Best-effort: each ioctl fails
// where it does not apply.
func resetTTYModes(fd int) {
	const (
		kdsetmode, kdText               = 0x4b3a, 0
		kdskbmode, kXlate, kUnicode int = 0x4b45, 1, 3
	)
	_ = unix.IoctlSetInt(fd, unix.TIOCNXCL, 0)
	_ = unix.IoctlSetInt(fd, kdsetmode, kdText)
	kb := kUnicode
	if b, err := os.ReadFile("/sys/module/vt/parameters/default_utf8"); err == nil && strings.TrimSpace(string(b)) == "0" {
		kb = kXlate
	}
	_ = unix.IoctlSetInt(fd, uint(kdskbmode), kb)
	t, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return
	}
	t.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.IUCLC
	t.Iflag |= unix.ICRNL | unix.IMAXBEL | unix.IUTF8
	t.Oflag |= unix.ONLCR | unix.OPOST
	t.Cflag |= unix.CREAD
	t.Lflag = unix.ISIG | unix.ICANON | unix.IEXTEN | unix.ECHO | unix.ECHOE | unix.ECHOK | unix.ECHOCTL | unix.ECHOKE
	for i, c := range map[int]uint8{
		unix.VINTR: 3, unix.VQUIT: 28, unix.VERASE: 127, unix.VKILL: 21, unix.VEOF: 4,
		unix.VSTART: 17, unix.VSTOP: 19, unix.VSUSP: 26, unix.VLNEXT: 22, unix.VWERASE: 23,
		unix.VREPRINT: 18, unix.VEOL: 0, unix.VEOL2: 0, unix.VTIME: 0, unix.VMIN: 1,
	} {
		t.Cc[i] = c
	}
	_ = unix.IoctlSetTermios(fd, unix.TCSETS, t)
	_ = unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH)
}

// vtNumber is N for the virtual terminal /dev/ttyN, 1 to 63, and 0 for
// any other path.
func vtNumber(path string) int {
	numStr, ok := strings.CutPrefix(path, "/dev/tty")
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n < 1 || n > 63 {
		return 0
	}
	return n
}

// vtDisallocate: for a virtual-terminal path like /dev/tty3, extract
// N=3 and ioctl(/dev/tty0, VT_DISALLOCATE, N). No-op on non-VT paths
// (serial, pty, generic tty). It reports whether the kernel freed the VT;
// before a start that is ignored: the operator asked to try, worst case
// the terminal keeps its prior state.
func vtDisallocate(path string) bool {
	const vtDisallocateIoctl = 0x5608
	n := vtNumber(path)
	if n == 0 {
		return false
	}
	// /dev/tty0 is the "current" VT and accepts the ioctl on behalf
	// of any allocated N. Fall back silently on open failure.
	f, err := os.OpenFile("/dev/tty0", syscall.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(),
		uintptr(vtDisallocateIoctl), uintptr(n))
	return errno == 0
}
