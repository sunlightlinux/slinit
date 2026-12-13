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
//  2. Open the TTY (O_RDWR|O_NOCTTY so we don't accidentally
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
	fd, err := os.OpenFile(ttyPath, os.O_RDWR|syscall.O_NOCTTY, 0)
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
		if unix.IoctlSetInt(int(fd.Fd()), unix.TIOCVHANGUP, 0) == nil {
			// Our fd is hung up too; reads now see EOF and writes
			// fail. Reopen for the service.
			fd.Close()
			fd, err = os.OpenFile(ttyPath, os.O_RDWR|syscall.O_NOCTTY, 0)
			if err != nil {
				return nil, err
			}
		}
	}
	if p.TTYReset {
		// ESC c = RIS (Reset to Initial State) — full terminal
		// reset per ECMA-48. Ignored errors are fine: on a device
		// that doesn't understand the sequence, the bytes are
		// discarded harmlessly.
		_, _ = fd.Write([]byte("\033c"))
	}
	if p.TTYColumns > 0 && p.TTYRows > 0 {
		var ws struct {
			Row, Col, XPixel, YPixel uint16
		}
		ws.Row = p.TTYRows
		ws.Col = p.TTYColumns
		_, _, _ = unix.Syscall(unix.SYS_IOCTL, fd.Fd(),
			uintptr(unix.TIOCSWINSZ), uintptr(unsafe.Pointer(&ws)))
	}
	return fd, nil
}

// ErrHangupNotPermitted is HangupTTY's answer when slinit lacks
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

// HangupTTY hangs up the terminal at path (TIOCVHANGUP), as tty-vhangup
// does before a service runs, for after it has stopped: systemd hangs
// TTYPath= up on both sides (exec_context_tty_reset from
// exec_context_revert_tty, when the service goes dead), so nothing the
// service left behind keeps the terminal. "@console" is resolved as
// setupTTY resolves it.
//
// Its caller holds the scheduling lock, so nothing here may wait on the
// terminal:
//   - Without CAP_SYS_ADMIN (a user instance) the ioctl cannot succeed,
//     and the tty is not opened at all (ErrHangupNotPermitted): the last
//     close of a serial line with output pending under stalled flow
//     control drains for up to closing_wait, 30 s by default.
//   - Opened O_NONBLOCK, unlike setupTTY's open: a serial line waiting
//     for carrier would otherwise hold the caller.
//   - After a hangup the close does not drain (the file is hung up). If
//     the ioctl fails anyway, the close is left to a goroutine nobody
//     waits for.
//
// Best-effort, as systemd's: an error is returned for the caller to
// note, and changes nothing else.
func HangupTTY(path string) error {
	if !hangupCapable() {
		return ErrHangupNotPermitted
	}
	if path == "@console" {
		resolved, err := resolveConsolePath()
		if err != nil {
			return err
		}
		path = resolved
	}
	fd, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	if err := unix.IoctlSetInt(int(fd.Fd()), unix.TIOCVHANGUP, 0); err != nil {
		crashguard.Go("process.HangupTTY/Close", func() { fd.Close() })
		return err
	}
	return fd.Close()
}

// vtDisallocate: for a virtual-terminal path like /dev/tty3, extract
// N=3 and ioctl(/dev/tty0, VT_DISALLOCATE, N). No-op on non-VT paths
// (serial, pty, generic tty). ioctl errors are ignored — the operator
// asked to try, worst case the terminal keeps its prior state.
func vtDisallocate(path string) {
	const vtDisallocateIoctl = 0x5608
	numStr := strings.TrimPrefix(path, "/dev/tty")
	if numStr == path { // no /dev/tty prefix
		return
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n < 1 || n > 63 {
		return
	}
	// /dev/tty0 is the "current" VT and accepts the ioctl on behalf
	// of any allocated N. Fall back silently on open failure.
	f, err := os.OpenFile("/dev/tty0", syscall.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return
	}
	defer f.Close()
	_, _, _ = unix.Syscall(unix.SYS_IOCTL, f.Fd(),
		uintptr(vtDisallocateIoctl), uintptr(n))
}
