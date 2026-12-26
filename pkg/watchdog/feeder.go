// Package watchdog implements a hardware watchdog feeder for slinit.
//
// On telco / 5G / digital-call gear, a daemon-level watchdog is mandatory:
// if slinit (or the kernel) hangs, the kernel watchdog timer expires and
// the system resets without operator intervention. The feeder opens
// /dev/watchdog{0}, sets the kernel-side timeout, then pings the device
// at a sub-timeout interval until it is closed.
//
// The Linux watchdog API (Documentation/watchdog/watchdog-api.rst) lets a
// userspace process keep the timer alive by writing any non-'V' byte to
// the device fd, and disarm it cleanly by writing the byte 'V' before
// close ("magic close"). We use byte writes for the keep-alive — that
// keeps Ping() trivially testable against a regular file or pipe and
// avoids a second ioctl on every tick.
package watchdog

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

const (
	// DefaultDevice is the canonical watchdog character device.
	DefaultDevice = "/dev/watchdog0"

	// FallbackDevice is the legacy single-watchdog name used on systems
	// that only expose one timer. We try DefaultDevice first and fall
	// back here only when the caller did not pin a path explicitly.
	FallbackDevice = "/dev/watchdog"

	// DefaultTimeout is the kernel-side timer used when none is supplied.
	// 60s is conservative enough to ride out a transient stall but tight
	// enough that a wedged kernel does not park the box for minutes.
	DefaultTimeout = 60 * time.Second

	// DefaultIntervalDivisor: ping at timeout/N. Three pings per timeout
	// window means a single dropped tick (e.g. brief CPU starvation)
	// still leaves two more chances before the watchdog expires.
	DefaultIntervalDivisor = 3

	// magicClose is the sentinel byte the kernel watches for on close
	// (CONFIG_WATCHDOG_NOWAYOUT=n). Writing 'V' immediately before
	// close() disarms the timer cleanly.
	magicClose = 'V'

	// keepAliveByte is any non-magic byte; the kernel resets the timer
	// on every byte write that is NOT 'V'. We use 0 for clarity.
	keepAliveByte = 0

	// wdiocSetTimeout is _IOWR('W', 6, int) — the WDIOC_SETTIMEOUT
	// ioctl number from <linux/watchdog.h>. It takes a pointer to an
	// int (seconds). We hard-code the constant rather than importing
	// from linux/watchdog so the package builds on non-Linux GOOS for
	// tests; the OS-conditional Open() never reaches the ioctl on
	// other platforms anyway.
	wdiocSetTimeout = 0xC0045706

	// wdiocGetTimeout is _IOR('W', 7, int), WDIOC_GETTIMEOUT.
	wdiocGetTimeout = 0x80045707

	// WDIOC_SETPRETIMEOUT and WDIOC_GETPRETIMEOUT, _IOWR('W', 8, int) and
	// _IOR('W', 9, int).
	wdiocSetPretimeout = 0xC0045708
	wdiocGetPretimeout = 0x80045709
)

// The timeout ioctls, swappable so tests can stand a regular file in for
// the device.
var (
	setTimeoutIoctl = func(fd, secs int) error {
		return unix.IoctlSetPointerInt(fd, wdiocSetTimeout, secs)
	}
	getTimeoutIoctl = func(fd int) (int, error) {
		return ioctlGetInt32(fd, wdiocGetTimeout)
	}
)

// ioctlGetInt32 reads a C int. unix.IoctlGetInt passes a Go int, of which
// the kernel fills the first four bytes: the upper half on a big-endian
// 64-bit machine.
func ioctlGetInt32(fd int, req uintptr) (int, error) {
	var v int32
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), req, uintptr(unsafe.Pointer(&v)))
	if errno != 0 {
		return 0, errno
	}
	return int(v), nil
}

// Config configures a Feeder. Zero values trigger sensible defaults; see
// Resolve.
type Config struct {
	// Device is the path to the watchdog character device. Empty means
	// "try DefaultDevice, fall back to FallbackDevice".
	Device string

	// Timeout is the kernel-side timer programmed via WDIOC_SETTIMEOUT.
	// Zero means DefaultTimeout.
	Timeout time.Duration

	// Interval is how often we ping. Zero means Timeout / DefaultIntervalDivisor.
	Interval time.Duration

	// Pretimeout is how long before the device resets the machine the
	// kernel is told, and runs PretimeoutGovernor: "panic" leaves a crash
	// dump of a machine that hangs, where the reset alone leaves nothing.
	// Zero means none. An empty governor means the kernel's current one.
	Pretimeout         time.Duration
	PretimeoutGovernor string
}

// Resolve fills in defaults and validates the resulting configuration.
// It does not touch the filesystem; callers can use it ahead of Open()
// to surface flag errors before we commit to opening /dev/watchdog.
func (c Config) Resolve() (Config, error) {
	out := c
	if out.Timeout <= 0 {
		out.Timeout = DefaultTimeout
	}
	if out.Interval <= 0 {
		out.Interval = out.Timeout / DefaultIntervalDivisor
		if out.Interval <= 0 {
			out.Interval = time.Second
		}
	}
	if out.Interval >= out.Timeout {
		return out, fmt.Errorf("watchdog interval (%s) must be < timeout (%s)",
			out.Interval, out.Timeout)
	}
	return out, nil
}

// Feeder owns an open /dev/watchdog file descriptor and pings it on a
// timer until Close. All public methods are safe to call from any
// goroutine; an internal mutex serialises writes to the device.
type Feeder struct {
	cfg Config

	mu     sync.Mutex
	file   *os.File
	closed bool

	// OnPing, when set before Run, hears of the first failure in a row
	// of Run's pings, and (nil) of the ping that ends the row.
	OnPing func(err error)

	// PretimeoutErr says why the pretimeout asked for is not in force. The
	// watchdog is armed all the same.
	PretimeoutErr error

	// Probe, when set before Run, ties the pings to the main loop: Run
	// feeds the device only while the loop is alive. Pinged by Run's own
	// clock alone, the watchdog guarded the kernel and the Go runtime,
	// and a slinit whose loop hung was kept up, and dead, for ever.
	// OnStall, when set, hears of the pings being withheld.
	Probe   Probe
	OnStall func()
}

// Open opens the watchdog device and programs the kernel-side timeout.
// The returned Feeder is armed: the kernel timer is running and will
// expire (and reset the box) unless Run is started or Ping is called
// inside the configured interval.
//
// On platforms without /dev/watchdog (containers, non-Linux, missing
// kernel support) Open returns an error and the caller is expected to
// continue without a feeder.
func Open(cfg Config) (*Feeder, error) {
	resolved, err := cfg.Resolve()
	if err != nil {
		return nil, err
	}

	device := resolved.Device
	if device == "" {
		// Auto-discover: prefer the canonical numbered device, fall back
		// to the legacy unnumbered alias only if the first does not exist.
		if _, err := os.Stat(DefaultDevice); err == nil {
			device = DefaultDevice
		} else if _, err := os.Stat(FallbackDevice); err == nil {
			device = FallbackDevice
		} else {
			return nil, fmt.Errorf("%w (looked at %s, %s)",
				ErrNoDevice, DefaultDevice, FallbackDevice)
		}
		resolved.Device = device
	}

	// O_WRONLY | O_CLOEXEC: write-only is enough for keepalives and the
	// magic-close byte; CLOEXEC keeps the fd from leaking into services
	// we fork later.
	file, err := os.OpenFile(device, os.O_WRONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", device, err)
	}

	f := &Feeder{cfg: resolved, file: file}

	if err := f.setKernelTimeout(resolved.Timeout); err != nil && !errors.Is(err, unix.ENOTTY) &&
		!errors.Is(err, unix.EOPNOTSUPP) && !errors.Is(err, unix.ENOSYS) {
		// (A driver with a fixed timeout refuses the call; it goes on
		// with its own, see adoptKernelTimeout.)
		// We could not program the timer; bail out cleanly so the kernel
		// timer is disarmed (via magic-close) before we return.
		_ = f.Close()
		return nil, fmt.Errorf("set watchdog timeout: %w", err)
	}
	f.adoptKernelTimeout()
	f.PretimeoutErr = f.setPretimeout()

	// Initial ping so the just-programmed timer starts from "now"
	// rather than from whatever value the device had before we opened it.
	if err := f.Ping(); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("initial watchdog ping: %w", err)
	}

	opened.Store(f)
	return f, nil
}

// The crash path of PID 1 takes the feeding over: from then on the
// device is pinged when that path gets somewhere (Feed) and not by the
// clock, so that a crash path that hangs is ended by the hardware, as a
// kernel panic would have been. Run keeps running and pings again after
// ResumeFeeding (the crash shell: an operator at a prompt is not a
// hang).
var (
	feedingSuspended atomic.Bool
	opened           atomic.Pointer[Feeder]
)

// SuspendFeeding stops the periodic pings of every Feeder's Run. The
// device stays open and armed.
func SuspendFeeding() { feedingSuspended.Store(true) }

// ResumeFeeding undoes SuspendFeeding.
func ResumeFeeding() { feedingSuspended.Store(false) }

// Feed pings the device last opened, suspended or not. Nothing happens
// without one, or after it was closed.
func Feed() {
	if f := opened.Load(); f != nil {
		_ = f.Ping()
	}
}

// Disarm closes the device last opened, as its Close does (the magic
// close): for a crash path that ends in a halt, which an armed watchdog
// would turn into a reset.
func Disarm() {
	if f := opened.Load(); f != nil {
		_ = f.Close()
	}
}

// stallLimit is how long the main loop may go without a sign of life
// before Run stops feeding. No legitimate step of it takes as long: what
// waits for an operator or a hook runs beside it. A variable for tests.
var stallLimit = time.Minute

// Probe reports on the main loop: how many signs of life it has given,
// and whether it runs at all. Each call asks it for another one, and
// must not block. See eventloop.EventLoop.Probe.
type Probe func() (seen uint64, running bool)

// liveness counts the pings in a row for which the main loop gave no sign
// of life. Pings and not time, so that a machine that was itself stopped
// (a paused VM) is not taken for one with a hung loop.
type liveness struct {
	probe  Probe
	seen   uint64
	missed int
}

// stalled is asked once per interval, and reports whether the loop has
// been silent for stallLimit.
func (l *liveness) stalled(interval time.Duration) bool {
	if l.probe == nil {
		return false
	}
	seen, running := l.probe()
	if !running || seen != l.seen {
		l.seen, l.missed = seen, 0
		return false
	}
	l.missed++
	return time.Duration(l.missed)*interval >= stallLimit
}

// setKernelTimeout asks the kernel to use the given timeout. The kernel
// rounds to the nearest value its driver supports, which may be a much
// shorter one than asked for: see adoptKernelTimeout.
func (f *Feeder) setKernelTimeout(d time.Duration) error {
	secs := int(d.Round(time.Second).Seconds())
	if secs <= 0 {
		secs = 1
	}
	if err := setTimeoutIoctl(int(f.file.Fd()), secs); err != nil {
		return err
	}
	return nil
}

// adoptKernelTimeout takes over the timeout the device really has when
// it is shorter than the one asked for, and pings as often as that one
// needs. A driver may accept a timeout and use the longest it can do:
// pinged every 20s for the 60s asked for, a device that counts 16s
// reset a healthy machine on every boot.
func (f *Feeder) adoptKernelTimeout() {
	secs, err := getTimeoutIoctl(int(f.file.Fd()))
	if err != nil || secs <= 0 {
		return // not told: go by what was asked for
	}
	if d := time.Duration(secs) * time.Second; d < f.cfg.Timeout {
		f.cfg.Timeout = d
		f.cfg.Interval = min(f.cfg.Interval, d/DefaultIntervalDivisor)
	}
}

// Run pings the device on a ticker until ctx is cancelled or the feeder
// is closed.
//
// A ping that fails is tried again at the next tick: the device stays
// armed, so giving up on the first failure, as Run did, turned one
// failed write into a reset of the machine.
func (f *Feeder) Run(ctx context.Context) error {
	t := time.NewTicker(f.cfg.Interval)
	defer t.Stop()
	failing := false
	live := liveness{probe: f.Probe}
	withheld := false

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if feedingSuspended.Load() {
				continue
			}
			if live.stalled(f.cfg.Interval) {
				if !withheld && f.OnStall != nil {
					// Not waited for: what it reports to may be what
					// the loop hangs on.
					crashguard.Go("watchdog.Run/OnStall", f.OnStall)
				}
				withheld = true
				continue
			}
			withheld = false
			err := f.Ping()
			// Don't treat a closed feeder as an error: Close is the
			// expected way to stop Run, and there is a short window
			// where the ticker can fire after Close acquires the
			// mutex but before the goroutine sees ctx cancelled.
			if errors.Is(err, errClosed) {
				return nil
			}
			if (err != nil) != failing {
				failing = err != nil
				if f.OnPing != nil {
					f.OnPing(err)
				}
			}
		}
	}
}

var errClosed = errors.New("watchdog: feeder closed")

// ErrNoDevice is Open failing to discover a device, which a driver loaded later
// may yet change. A path given explicitly fails differently.
var ErrNoDevice = errors.New("no watchdog device found")

// Ping resets the kernel-side timer. Safe to call concurrently with Run
// (e.g. from a service-level health-check probe in a future phase).
func (f *Feeder) Ping() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return errClosed
	}
	if _, err := f.file.Write([]byte{keepAliveByte}); err != nil {
		return fmt.Errorf("watchdog ping: %w", err)
	}
	return nil
}

// Close disarms the kernel watchdog (magic-close) and releases the fd.
// Idempotent: calling Close more than once is a no-op and returns nil.
//
// CRITICAL: Close MUST run before any normal shutdown / reboot path.
// If we exit without writing 'V' on a kernel built with NOWAYOUT=y the
// kernel will keep the timer armed and reset the box mid-shutdown,
// truncating the actual reboot sequence (filesystem sync, etc.).
func (f *Feeder) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	f.clearPretimeout()
	return f.disarm()
}

// disarm magic-closes the device. f.mu must be held.
func (f *Feeder) disarm() error {
	// Best-effort magic-close. If this fails (closed fd, EIO on a dead
	// device) we still want to close the underlying file so we don't
	// leak the descriptor.
	var writeErr error
	if _, err := f.file.Write([]byte{magicClose}); err != nil {
		writeErr = fmt.Errorf("watchdog magic-close: %w", err)
	}

	closeErr := f.file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return fmt.Errorf("watchdog close: %w", closeErr)
	}
	return nil
}

// Handover is Close for the final shutdown of a reboot. The pings stop,
// as after Close, but the device stays armed with timeout instead of
// being disarmed, so a hang in what is left of the shutdown resets the
// machine rather than holding it for ever. The open device is returned:
// the caller must keep it reachable, as a collected *os.File is closed.
//
// The device is never left armed with a shorter timeout than asked for,
// which nothing would feed: if the driver will not take timeout it is
// disarmed as by Close, and the error says why.
func (f *Feeder) Handover(timeout time.Duration) (*os.File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil, errClosed
	}
	f.closed = true

	// Not for the shutdown, as in systemd: a panic in it, of a machine
	// that was going down anyway, would be one more thing to go wrong.
	f.clearPretimeout()
	err := f.setKernelTimeout(timeout)
	if err == nil {
		var secs int
		secs, err = getTimeoutIoctl(int(f.file.Fd()))
		if err == nil && time.Duration(secs)*time.Second < timeout {
			err = fmt.Errorf("device took a %ds timeout, not %s", secs, timeout)
		}
	}
	if err == nil {
		// Start the long countdown from now.
		_, err = f.file.Write([]byte{keepAliveByte})
	}
	if err != nil {
		if derr := f.disarm(); derr != nil {
			err = fmt.Errorf("%w; %v", err, derr)
		}
		return nil, fmt.Errorf("watchdog handover: %w", err)
	}
	return f.file, nil
}

// Device returns the resolved device path the feeder is bound to.
func (f *Feeder) Device() string { return f.cfg.Device }

// Timeout returns the kernel-side timeout: the configured one, or the
// device's own when that is shorter.
func (f *Feeder) Timeout() time.Duration { return f.cfg.Timeout }

// Interval returns the ping period. Run() uses this verbatim.
func (f *Feeder) Interval() time.Duration { return f.cfg.Interval }
