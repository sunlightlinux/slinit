package main

import (
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"
	"unsafe"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/util"
)

// The lid and power-button watcher — elogind's logind-button.c.
//
// Without this, closing a laptop's lid did nothing: the Handle*
// properties reported "ignore" because there was nothing to report. They
// now report what the config asks for, and this file is what makes that
// true.
//
// Everything is driven from evdev rather than ACPI procfs. /proc/acpi is
// a state file, good for answering "is the lid shut right now" (which is
// what the LidClosed property still uses) and useless for "the lid just
// shut" — there is no event to wait on. evdev delivers the transition.

// ioctl encoding. Linux's _IOC packs direction, type, number and size
// into one word; x/sys/unix exposes helpers for the common fixed-size
// cases but not for EVIOCGBIT, whose size is part of the request. Same
// hand-rolled approach as the DRM master constants in syscalls_linux.go.
const (
	iocWrite     = 1
	iocRead      = 2
	iocNRShift   = 0
	iocTypeShift = 8
	iocSizeShift = 16
	iocDirShift  = 30
)

func iocR(typ, nr, size uintptr) uintptr {
	return (iocRead << iocDirShift) | (size << iocSizeShift) |
		(typ << iocTypeShift) | (nr << iocNRShift)
}

func iocW(typ, nr, size uintptr) uintptr {
	return (iocWrite << iocDirShift) | (size << iocSizeShift) |
		(typ << iocTypeShift) | (nr << iocNRShift)
}

// evdev event types and codes, from linux/input-event-codes.h.
const (
	evSyn = 0x00
	evKey = 0x01
	evSW  = 0x05

	synDropped = 0x03

	swLID  = 0x00
	swDOCK = 0x05

	keyPower   = 116
	keyPower2  = 0x164 // KEY_POWER2: a second power key, handled as the first
	keySleep   = 142
	keySuspend = 205
	keyRestart = 0x198 // KEY_RESTART: the reboot key

	// The Secure Attention Key is Ctrl+Alt+Shift+Esc.
	keyEsc        = 1
	keyLeftCtrl   = 29
	keyLeftShift  = 42
	keyRightShift = 54
	keyLeftAlt    = 56
	keyRightCtrl  = 97
	keyRightAlt   = 100

	// Enough bits for every code in either type we query.
	evBitmapBytes = 96
)

// evdevEvent mirrors struct input_event. unix.Timeval keeps the layout
// right on both 32- and 64-bit, where a hand-written int64 pair would
// silently mis-size the struct on one of them.
type evdevEvent struct {
	Time  unix.Timeval
	Type  uint16
	Code  uint16
	Value int32
}

var evdevEventSize = int(unsafe.Sizeof(evdevEvent{}))

// buttonWatcher reads the input devices that can report a lid switch or
// a power/sleep key and applies the configured action.
type buttonWatcher struct {
	m   *manager
	cfg buttonConfig

	mu sync.Mutex
	// holdoffUntil suppresses lid handling. Set at start and after every
	// wake: a lid switch that still reads "closed" as the machine
	// resumes would otherwise suspend it again at once, which an
	// operator experiences as a laptop that will not wake up.
	holdoffUntil time.Time

	// lidShut is the lid's state, from its events and from the switch
	// read when the devices are opened. While it is set the lid action
	// is checked again (recheckLid). Guarded by mu.
	lidShut bool
	// lidKnown says a lid has reported its state at all. Guarded by mu.
	lidKnown bool
	// docked is the dock switch, from the events and the switch state of
	// the devices this watcher holds. Guarded by mu.
	docked bool

	// lidFiles are the held devices that have a lid switch, which a
	// re-check reads; touched only by the loop goroutine.
	lidFiles []*os.File
	// readLid reads the lid switch now (EVIOCGSW on lidFiles); ok false
	// when none answers. A variable for the tests.
	readLid func() (closed, ok bool)
	// lastFailure is the last failure a re-check logged, so a lid shut
	// on a machine that cannot sleep does not repeat it every holdoff.
	// Touched only by the loop goroutine.
	lastFailure string

	// held are the devices the loop follows, by path; dev is the
	// descriptor of the one whose events it is handling, and seat the
	// seat that one is on. Touched only by the loop goroutine.
	held map[string]*os.File
	dev  int
	seat string

	// pressed holds the long-press timer of each key held down, on each
	// device, that has a long-press action; nil once that action has
	// run. Guarded by mu.
	pressed map[heldKey]*time.Timer

	// mods holds each device's modifier keys held down (modShift, ...),
	// for the Secure Attention Key; touched only by the watcher's loop.
	mods map[int]uint8

	// look is sent to when an input device may have appeared: the loop
	// scans at its next turn.
	look chan struct{}

	stop chan struct{}
	// wakeFd is an eventfd that ends the loop's poll for either; -1
	// while there is none. Guarded by mu.
	wakeFd int
	// done is closed when run returns; nil when it never started.
	done chan struct{}
}

// heldKey is a key held down on one device: two keyboards each have a
// power key, and releasing one is not releasing the other.
type heldKey struct {
	dev  int
	code uint16
}

func newButtonWatcher(m *manager, cfg buttonConfig) *buttonWatcher {
	w := &buttonWatcher{m: m, cfg: cfg, look: make(chan struct{}, 1), stop: make(chan struct{}), wakeFd: -1}
	w.readLid = w.readLidSwitch
	return w
}

// inputDevGlob and openInput are how the input devices are found and
// opened: read-only and non-blocking, since this watcher never writes,
// and a blocking read on an idle node would wedge the loop. Variables
// for the tests.
var (
	inputDevGlob = "/dev/input/event*"
	openInput    = func(p string) (*os.File, error) {
		return os.OpenFile(p, os.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	}
)

// logindLogf writes one line of the daemon's log. A variable for the
// tests.
var logindLogf = func(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "slinit-logind: "+format+"\n", a...)
}

// readLidSwitch asks the held lid devices for the switch's state now.
func (w *buttonWatcher) readLidSwitch() (closed, ok bool) {
	for _, f := range w.lidFiles {
		if c, k := switchState(f, swLID); k {
			ok = true
			closed = closed || c
		}
	}
	return closed, ok
}

// enabled reports whether any handler is configured. With everything on
// "ignore" the devices are not opened at all — no reason to hold file
// descriptors on every input node to then discard what they say.
func (w *buttonWatcher) enabled() bool {
	for _, a := range []buttonAction{
		w.cfg.PowerKey, w.cfg.SuspendKey, w.cfg.HibernateKey, w.cfg.RebootKey,
		w.cfg.PowerKeyLongPress, w.cfg.SuspendKeyLongPress,
		w.cfg.HibernateKeyLongPress, w.cfg.RebootKeyLongPress, w.cfg.SecureAttentionKey,
		w.cfg.LidSwitch, w.cfg.LidSwitchExternalPower, w.cfg.LidSwitchDocked,
	} {
		if a != actionIgnore {
			return true
		}
	}
	return false
}

// Start begins watching. Returns immediately; the work happens in a
// goroutine. A no-op when nothing is configured.
func (w *buttonWatcher) Start() {
	if !w.enabled() {
		return
	}
	w.armHoldoff()
	w.done = make(chan struct{})
	if fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK); err == nil {
		w.wakeFd = fd
	}
	go func() {
		defer close(w.done)
		defer w.closeWake()
		w.run()
	}()
}

// Stop ends the watcher and waits for its loop to return, so a watcher
// started after it — a reload — does not handle the same key press. The
// wait is bounded: the loop runs an action itself, and a suspend holds
// it for as long as the machine sleeps; waiting that out would hold a
// reload, and the SIGTERM behind it, for as long. A loop that comes back
// later sees the stop at its next turn.
func (w *buttonWatcher) Stop() {
	close(w.stop)
	w.wake()
	if w.done != nil {
		select {
		case <-w.done:
		case <-time.After(2 * time.Second):
		}
	}
	w.forgetPresses()
}

func (w *buttonWatcher) stopped() bool {
	select {
	case <-w.stop:
		return true
	default:
		return false
	}
}

// armHoldoff starts the holdoff window.
func (w *buttonWatcher) armHoldoff() {
	w.mu.Lock()
	w.holdoffUntil = time.Now().Add(w.cfg.HoldoffTimeout)
	w.mu.Unlock()
}

func (w *buttonWatcher) inHoldoff() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return time.Now().Before(w.holdoffUntil)
}

// lookForDevices has the loop scan for devices that appeared without
// waiting for the routine rescan.
func (w *buttonWatcher) lookForDevices() {
	select {
	case w.look <- struct{}{}:
	default: // one is waiting already
	}
	w.wake()
}

// wake ends the loop's poll.
func (w *buttonWatcher) wake() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wakeFd >= 0 {
		_, _ = unix.Write(w.wakeFd, []byte{1, 0, 0, 0, 0, 0, 0, 0})
	}
}

func (w *buttonWatcher) closeWake() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wakeFd >= 0 {
		unix.Close(w.wakeFd)
	}
	w.wakeFd = -1
}

// buttonRescanEvery is how often run looks for devices that appeared when
// nothing told it of one, rescanListening the same while uevents tell
// it of them: a scan opens every input device, which wakes one that sleeps.
// Variables for the tests, as is pollButtons.
var (
	buttonRescanEvery = 10 * time.Second
	rescanListening   = 5 * time.Minute

	pollButtons = unix.Poll
)

// rescanEvery is how often to look now.
func (w *buttonWatcher) rescanEvery() time.Duration {
	if w.m != nil && w.m.ueventsLive.Load() {
		return max(buttonRescanEvery, rescanListening)
	}
	return buttonRescanEvery
}

// pollFor is how long the loop may sleep with the last scan so long ago: to
// the next one, but a second while a closed lid is looked at again.
func (w *buttonWatcher) pollFor(sinceScan time.Duration) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wakeFd < 0 || w.lidShut && w.lidConfigured() {
		return time.Second
	}
	return max(w.rescanEvery()-sinceScan, time.Second)
}

// run is the event loop. Devices are re-scanned when the uevent listener
// (hotplug.go) saw an input device appear, and periodically for a system
// without netlink. A burst of uevents costs a scan a turn at the most. An
// unplugged button wakes this loop by itself (POLLHUP).
func (w *buttonWatcher) run() {
	var (
		files    []*os.File
		lastScan time.Time
	)
	defer func() {
		for _, f := range w.held {
			_ = f.Close()
		}
	}()

	var lastRecheck time.Time
	for {
		select {
		case <-w.stop:
			return
		case <-w.look:
			lastScan = time.Time{}
		default:
		}

		if time.Since(lastScan) >= w.rescanEvery() {
			files = w.rescanDevices()
			lastScan = time.Now()
			if w.m != nil && w.m.debug.Load() {
				fmt.Fprintf(os.Stderr, "slinit-logind: button watcher following %d device(s)\n",
					len(files))
			}
		}
		if len(files) == 0 {
			// Nothing to watch yet — wait out the rescan interval
			// instead of spinning.
			select {
			case <-w.stop:
				return
			case <-w.look:
				lastScan = time.Time{}
			case <-time.After(w.rescanEvery()):
			}
			continue
		}

		pfds := make([]unix.PollFd, 0, len(files)+1)
		for _, f := range files {
			pfds = append(pfds, unix.PollFd{Fd: int32(f.Fd()), Events: unix.POLLIN})
		}
		pfds = append(pfds, unix.PollFd{Fd: int32(w.wakeFd), Events: unix.POLLIN})
		n, err := pollButtons(pfds, int(w.pollFor(time.Since(lastScan)).Milliseconds()))
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return
		}
		if wake := pfds[len(files)]; wake.Revents != 0 {
			var b [8]byte
			_, _ = unix.Read(w.wakeFd, b[:])
		}
		for i, pfd := range pfds[:len(files)] {
			if n == 0 {
				break
			}
			if pfd.Revents&unix.POLLIN != 0 {
				w.drain(files[i])
			}
			if pfd.Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
				// Device went away: let it go and rescan.
				w.dropDevice(files[i])
				lastScan = time.Time{}
			}
		}

		// systemd re-checks a closed lid after every event its loop
		// handles, at a priority below every event source, so what is
		// queued is read first; here, after the events just read, and
		// at most once a second (with a closed lid the loop wakes that often),
		// since deciding "docked" reads sysfs, and without an event mask
		// (maskEvents) a keyboard wakes the loop at typing speed.
		if time.Since(lastRecheck) >= time.Second {
			lastRecheck = time.Now()
			w.recheckLid()
		}
	}
}

// drain reads whatever events are queued on one device.
func (w *buttonWatcher) drain(f *os.File) {
	w.dev, w.seat = int(f.Fd()), deviceSeatFunc(f)
	buf := make([]byte, evdevEventSize*16)
	for {
		n, err := unix.Read(int(f.Fd()), buf)
		if n <= 0 || err != nil {
			return
		}
		for off := 0; off+evdevEventSize <= n; off += evdevEventSize {
			if w.stopped() {
				return // a reload's watcher has these devices now
			}
			ev := (*evdevEvent)(unsafe.Pointer(&buf[off]))
			if ev.Type == evKey && w.secureAttentionKey(w.dev, ev.Code, ev.Value) {
				continue
			}
			w.handle(ev.Type, ev.Code, ev.Value)
		}
		if n < len(buf) {
			return
		}
	}
}

// handle applies one event.
func (w *buttonWatcher) handle(typ, code uint16, value int32) {
	switch typ {
	case evSyn:
		// The kernel dropped events: key-ups among them, possibly.
		if code == synDropped {
			w.forgetDevice(w.dev) // a modifier's release may be among them
		}
	case evSW:
		if code == swDOCK {
			w.mu.Lock()
			w.docked = value != 0
			w.mu.Unlock()
			return
		}
		if code != swLID {
			return
		}
		if value == 0 {
			// Lid opened. Not an action, but the machine is awake and
			// being used, so clear the holdoff.
			w.mu.Lock()
			w.holdoffUntil = time.Time{}
			w.mu.Unlock()
			w.noteLidState(false)
			return
		}
		w.noteLidState(true)
		w.lidClosed(true)
	case evKey:
		k, ok := w.keyFor(code)
		if !ok {
			return
		}
		switch value {
		case 1:
			w.keyDown(code, k)
		case 0:
			w.keyUp(code, k)
		}
		// 2 is auto-repeat: never an action.
	}
}

// Modifier bits for the Secure Attention Key, left and right apart (as
// systemd keeps them): releasing one Shift while the other is held keeps
// Shift held.
const (
	modLeftShift uint8 = 1 << iota
	modRightShift
	modLeftCtrl
	modRightCtrl
	modLeftAlt
	modRightAlt

	modShift = modLeftShift | modRightShift
	modCtrl  = modLeftCtrl | modRightCtrl
	modAlt   = modLeftAlt | modRightAlt
)

var modifierKeys = []uint16{keyLeftShift, keyRightShift, keyLeftCtrl, keyRightCtrl, keyLeftAlt, keyRightAlt}

func modifierOf(code uint16) uint8 {
	switch code {
	case keyLeftShift:
		return modLeftShift
	case keyRightShift:
		return modRightShift
	case keyLeftCtrl:
		return modLeftCtrl
	case keyRightCtrl:
		return modRightCtrl
	case keyLeftAlt:
		return modLeftAlt
	case keyRightAlt:
		return modRightAlt
	}
	return 0
}

// secureAttentionKey follows the modifiers held on device dev and acts
// on Esc pressed with Ctrl, Alt and Shift, as systemd 257's logind does
// (HandleSecureAttentionKey=, which no block lock holds back). It reports
// whether it took the event.
func (w *buttonWatcher) secureAttentionKey(dev int, code uint16, value int32) bool {
	if w.cfg.SecureAttentionKey == actionIgnore {
		return false
	}
	if w.mods == nil {
		w.mods = map[int]uint8{}
	}
	if bit := modifierOf(code); bit != 0 {
		switch value {
		case 1:
			w.mods[dev] |= bit
		case 0:
			w.mods[dev] &^= bit
		}
		return true
	}
	if m := w.mods[dev]; code == keyEsc && value == 1 && m&modShift != 0 && m&modCtrl != 0 && m&modAlt != 0 {
		w.act(w.cfg.SecureAttentionKey, w.seat, "", "secure attention key", true, true)
		return true
	}
	return code == keyEsc
}

// readModifiers notes the modifiers already held down on a device as it is
// opened, at start-up, on a reload or when it is plugged in: their press is
// not reported again, and the Secure Attention Key went unnoticed until
// they were let go and pressed once more. Only then: the kernel drops the
// queued key events of a descriptor that asks.
func (w *buttonWatcher) readModifiers(f *os.File) {
	if w.cfg.SecureAttentionKey == actionIgnore {
		return
	}
	down := keysDown(f)
	if down == nil {
		return
	}
	dev := int(f.Fd())
	for _, code := range modifierKeys {
		if bitSet(down, code) {
			w.secureAttentionKey(dev, code, 1)
		}
	}
}

// keyBinding is what one key does, pressed and held.
type keyBinding struct {
	short, long     buttonAction
	inhibitClass    string
	name            string
	ignoreInhibited bool
}

func (w *buttonWatcher) keyFor(code uint16) (keyBinding, bool) {
	switch code {
	case keyPower, keyPower2:
		return keyBinding{w.cfg.PowerKey, w.cfg.PowerKeyLongPress, "handle-power-key", "power key", w.cfg.PowerKeyIgnoreInhibited}, true
	case keySleep:
		return keyBinding{w.cfg.SuspendKey, w.cfg.SuspendKeyLongPress, "handle-suspend-key", "sleep key", w.cfg.SuspendKeyIgnoreInhibited}, true
	case keySuspend:
		return keyBinding{w.cfg.HibernateKey, w.cfg.HibernateKeyLongPress, "handle-hibernate-key", "suspend key", w.cfg.HibernateKeyIgnoreInhibited}, true
	case keyRestart:
		return keyBinding{w.cfg.RebootKey, w.cfg.RebootKeyLongPress, "handle-reboot-key", "reboot key", w.cfg.RebootKeyIgnoreInhibited}, true
	}
	return keyBinding{}, false
}

// longPressDuration is systemd's LONG_PRESS_DURATION. A var for tests.
var longPressDuration = 5 * time.Second

// keyDown acts at once, as before, when the key has no long-press
// action: there is nothing to wait for. With one, the short action waits
// for the release, and holding the key for longPressDuration runs the
// long action instead — systemd's order, so a five-second hold of the
// power key does not first suspend the machine it then powers off.
func (w *buttonWatcher) keyDown(code uint16, k keyBinding) {
	// No long action, or the same one as the short (systemd skips the
	// timer then too): act now.
	if k.long == actionIgnore || k.long == k.short {
		w.act(k.short, w.seat, k.inhibitClass, k.name, k.ignoreInhibited, true)
		return
	}
	key, seat := heldKey{w.dev, code}, w.seat
	w.mu.Lock()
	if w.pressed == nil {
		w.pressed = map[heldKey]*time.Timer{}
	}
	if t := w.pressed[key]; t != nil {
		t.Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(longPressDuration, func() {
		w.mu.Lock()
		held := w.pressed[key] == t
		if held {
			w.pressed[key] = nil // consumed: the release does nothing
		}
		w.mu.Unlock()
		if held && !w.stopped() {
			w.act(k.long, seat, k.inhibitClass, k.name+" (long press)", k.ignoreInhibited, true)
		}
	})
	w.pressed[key] = t
	w.mu.Unlock()
}

// keyUp runs the short action of a key with a long-press action, when
// the hold was short.
//
// A release racing the timer at the five-second mark goes to the timer:
// once it has fired, the entry is left for its callback, which runs the
// long action. Deleting it here made neither action run.
func (w *buttonWatcher) keyUp(code uint16, k keyBinding) {
	if k.long == actionIgnore || k.long == k.short {
		return
	}
	key := heldKey{w.dev, code}
	w.mu.Lock()
	t := w.pressed[key]
	if t == nil || !t.Stop() {
		w.mu.Unlock()
		return // no press seen, or the long action has it
	}
	delete(w.pressed, key)
	w.mu.Unlock()
	w.act(k.short, w.seat, k.inhibitClass, k.name, k.ignoreInhibited, true)
}

// forgetPresses drops every key held down without acting on it: the
// watcher is stopping.
func (w *buttonWatcher) forgetPresses() {
	w.forgetPressesOf(func(int) bool { return true })
}

func (w *buttonWatcher) forgetPressesOf(match func(dev int) bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for key, t := range w.pressed {
		if !match(key.dev) {
			continue
		}
		if t != nil {
			t.Stop()
		}
		delete(w.pressed, key)
	}
}

// forgetDevice drops the keys held down on one device, modifiers
// included, without acting on them: their releases may never come (it
// went away, or the kernel dropped events), and a press left pending
// would run its long action. Another device's keys are kept.
func (w *buttonWatcher) forgetDevice(dev int) {
	w.forgetPressesOf(func(d int) bool { return d == dev })
	delete(w.mods, dev)
}

// dropDevice stops following one device.
func (w *buttonWatcher) dropDevice(f *os.File) {
	w.forgetDevice(int(f.Fd()))
	for p, h := range w.held {
		if h == f {
			delete(w.held, p)
		}
	}
	_ = f.Close()
}

// lidClosed resolves which lid setting applies and acts on it. edge is
// the closing event itself; otherwise this is a re-check of a lid that
// stays closed (recheckLid).
func (w *buttonWatcher) lidClosed(edge bool) {
	if w.inHoldoff() {
		if edge && w.m != nil && w.m.debug.Load() {
			fmt.Fprintf(os.Stderr, "slinit-logind: lid closed inside the holdoff window; acting when it ends\n")
		}
		return
	}
	// A re-check runs every second for as long as the lid stays shut:
	// what stops it quietly is asked before "docked", which reads sysfs.
	if !edge && w.m != nil && (w.m.busy() || w.m.handleInhibitedBy("handle-lid-switch") != nil) {
		return
	}
	w.mu.Lock()
	docked := w.docked
	w.mu.Unlock()
	action := w.cfg.lidAction(docked || displaysDocked(), onExternalPower())
	what := "lid close"
	if !edge {
		what = "lid closed (re-check)"
	}
	w.act(action, w.seat, "handle-lid-switch", what, w.cfg.LidSwitchIgnoreInhibited, edge)
}

// noteLidState records the lid's state as a device reports it, and
// announces a change on LidClosed, as systemd does.
func (w *buttonWatcher) noteLidState(closed bool) {
	w.mu.Lock()
	changed := !w.lidKnown || w.lidShut != closed
	w.lidShut, w.lidKnown = closed, true
	w.mu.Unlock()
	if changed && w.m != nil && w.m.conn != nil {
		_ = w.m.emit(dbus.ObjectPath(objPath), "org.freedesktop.DBus.Properties.PropertiesChanged", iface,
			map[string]dbus.Variant{"LidClosed": dbus.MakeVariant(closed)}, []string{})
	}
}

// lidState is the lid's state, and whether any lid has reported one.
func (w *buttonWatcher) lidState() (closed, known bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lidShut, w.lidKnown
}

// recheckLid is systemd's button_recheck: while the lid stays closed its
// action is checked again, so a close that came inside the holdoff
// window, while a lock held it back, or while docked is acted on once
// that has passed — after the holdoff that follows start-up and every
// resume, when the lock goes, when a display or dock goes. Only the
// closing event ran it before, and a laptop shut inside the holdoff
// stayed awake with its lid closed. Actions that make sense only on the
// event (lock, secure-attention-key) are not repeated (act).
//
// The switch is read before acting, not only remembered: a wake by
// opening the lid leaves the opening event queued, and with
// HoldoffTimeoutSec=0 a re-check trusting the last event read would put
// the machine back to sleep on every lid open.
func (w *buttonWatcher) recheckLid() {
	w.mu.Lock()
	shut := w.lidShut
	w.mu.Unlock()
	if !shut || !w.lidConfigured() {
		return
	}
	if closed, ok := w.readLid(); ok {
		w.noteLidState(closed)
		if !closed {
			return
		}
	}
	w.lidClosed(false)
}

// switchDocked reports whether any input device says the machine is
// docked, opening each: for the Docked property. The lid reads the
// watcher's own devices instead (docked).
func switchDocked() bool {
	paths, _ := filepath.Glob(inputDevGlob)
	for _, p := range paths {
		f, err := openInput(p)
		if err != nil {
			continue
		}
		state, ok := switchState(f, swDOCK)
		_ = f.Close()
		if ok && state {
			return true
		}
	}
	return false
}

// deviceSeatFunc is the seat an input device is on, from udev's database
// (ID_SEAT; seat0 when unset). A variable for the tests.
var deviceSeatFunc = func(f *os.File) string {
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil {
		return ""
	}
	return readDeviceDB(fmt.Sprintf("c%d:%d", unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev)))).seat
}

// act runs one action, after checking nothing has inhibited it. seat is
// the one the key or switch is on.
//
// Two kinds of lock count, as in systemd. The key's own (handle-power-key,
// handle-lid-switch, ...) does whenever its holder's session is in the
// foreground (handleInhibitedBy): whoever holds it handles the key
// themselves. A block lock on what the action does (shutdown, sleep)
// counts unless the key's *IgnoreInhibited= says otherwise — by default
// it does for the keys and not for the lid, since closing the lid is the
// user saying "sleep now" over whatever a video player asked for.
//
// edge is false for a re-check of a lid that stays closed, as systemd's
// is_edge: lock and secure-attention-key are not repeated, and what
// holds the action back is not logged each time (only with --debug). A
// failure is logged either way, as systemd logs it; a re-check does not
// repeat the line it logged last.
func (w *buttonWatcher) act(action buttonAction, seat, inhibitClass, what string, ignoreInhibited, edge bool) {
	if action == actionIgnore {
		return
	}
	if !edge && (action == actionLock || action == actionSecureAttentionKey) {
		return
	}
	// A sleep or shutdown already under way: systemd's re-check stops
	// at its delayed_action the same way, quietly.
	if !edge && w.m != nil && w.m.busy() {
		return
	}
	logf := func(format string, a ...any) {
		if edge || (w.m != nil && w.m.debug.Load()) {
			logindLogf(format, a...)
		}
	}
	if w.m != nil && w.m.inhibitors != nil {
		if in := w.m.handleInhibitedBy(inhibitClass); in != nil {
			logf("%s ignored — %s inhibited by %q: %s", what, inhibitClass, in.Who, util.EscapeLine(in.Why))
			return
		}
		if high := actionInhibitClass(action); high != "" && !ignoreInhibited {
			if in := w.m.inhibitors.blockedBy(high); in != nil {
				logf("%s ignored — %s inhibited by %q: %s", what, high, in.Who, util.EscapeLine(in.Why))
				return
			}
		}
	}

	failed := ""
	err, note := w.m.doActionNote(action, seat, ignoreInhibited)
	if err != nil {
		failed = fmt.Sprintf("%s action %s failed: %v", what, action, err)
	}
	if edge || failed == "" || failed != w.lastFailure {
		logindLogf("%s → %s", what, action)
		// The note goes with the failure it belongs to: a re-check that
		// fails the same way again says neither.
		if note != "" {
			logindLogf("%s", note)
		}
		if failed != "" {
			logindLogf("%s", failed)
		}
	}
	if !edge {
		w.lastFailure = failed
	}

	// Anything that put the machine to sleep has now returned, which
	// means it woke up. Re-arm the holdoff so a lid switch that still
	// reads closed does not send it straight back.
	switch action {
	case actionSuspend, actionHibernate, actionHybridSleep, actionSuspendThenHibernate, actionSleep:
		w.armHoldoff()
	}
}

// rescanDevices opens the input devices that appeared since the last
// scan and can report a lid switch or one of the power keys, lets go of
// those that went away, and returns the ones followed now.
//
// A device already held is kept, never closed and opened again: closing
// throws away what is queued on it, and a key release lost that way left
// a short press to run the long action. The modifiers held on it would
// be lost as well.
func (w *buttonWatcher) rescanDevices() []*os.File {
	paths, _ := filepath.Glob(inputDevGlob)
	for p, f := range w.held {
		if !slices.Contains(paths, p) {
			w.dropDevice(f)
		}
	}
	if w.held == nil {
		w.held = map[string]*os.File{}
	}
	var out []*os.File
	lid, sawLid := false, false
	docked := false
	w.lidFiles = nil
	for _, p := range paths {
		f := w.held[p]
		if f == nil {
			var err error
			if f, err = openInput(p); err != nil {
				continue
			}
			if !w.interesting(f) {
				_ = f.Close()
				continue
			}
			w.held[p] = f
			w.maskEvents(f)
			w.readModifiers(f)
		}
		out = append(out, f)
		// The lid's state now, as systemd's button_check_switches
		// reads it when a device is opened: a lid already closed at
		// start-up is acted on after the holdoff (recheckLid).
		if w.lidConfigured() && hasEventCode(f, evSW, swLID) {
			w.lidFiles = append(w.lidFiles, f)
			if closed, ok := switchState(f, swLID); ok {
				sawLid = true
				lid = lid || closed
			}
		}
		if w.lidConfigured() && hasEventCode(f, evSW, swDOCK) {
			if on, ok := switchState(f, swDOCK); ok && on {
				docked = true
			}
		}
	}
	if sawLid {
		w.noteLidState(lid)
	}
	w.mu.Lock()
	w.docked = docked
	w.mu.Unlock()
	return out
}

// interesting reports whether a device advertises any code this watcher
// acts on. Asking the device beats matching on names: "Lid Switch" is
// conventional, not guaranteed, and a USB keyboard's power key lives on
// a node called anything at all.
func (w *buttonWatcher) interesting(f *os.File) bool {
	keys, switches := w.watched()
	for _, code := range switches {
		if hasEventCode(f, evSW, code) {
			return true
		}
	}
	for _, code := range keys {
		if hasEventCode(f, evKey, code) {
			return true
		}
	}
	return false
}

// watched is the keys and switches that have an action.
func (w *buttonWatcher) watched() (keys, switches []uint16) {
	// A dock switch is held too, so the lid's notion of docked comes
	// from these devices' events rather than from opening every node.
	if w.lidConfigured() {
		switches = []uint16{swLID, swDOCK}
	}
	for _, code := range []uint16{keyPower, keyPower2, keySleep, keySuspend, keyRestart} {
		if k, _ := w.keyFor(code); k.short != actionIgnore || k.long != actionIgnore {
			keys = append(keys, code)
		}
	}
	if w.cfg.SecureAttentionKey != actionIgnore {
		keys = append(keys, keyEsc)
	}
	return keys, switches
}

// maskEvents has the kernel queue for this descriptor only the events that
// have an action, as systemd's button_set_mask does. A keyboard with a
// power or sleep key, as most have, otherwise woke the daemon at every
// key, and handed it everything typed. A kernel without the call sends all
// of it, and handle ignores the rest.
func (w *buttonWatcher) maskEvents(f *os.File) {
	keys, switches := w.watched()
	if w.cfg.SecureAttentionKey != actionIgnore {
		keys = append(keys, modifierKeys...)
	}
	for _, m := range []struct {
		typ   uint16
		codes []uint16
	}{
		{evSyn, []uint16{evKey, evSW}}, // the event types; SYN itself always comes
		{evKey, keys},
		{evSW, switches},
	} {
		if err := setEventMask(f, m.typ, m.codes); err != nil {
			if w.m != nil {
				w.m.dbgf("%s: no event mask (%v): reading every event", f.Name(), err)
			}
			return
		}
	}
}

// inputMask is struct input_mask.
type inputMask struct {
	typ       uint32
	codesSize uint32
	codesPtr  uint64
}

var eviocsmask = iocW('E', 0x93, unsafe.Sizeof(inputMask{}))

// eventBits is a bitmap of codes, in the longs the kernel has it in.
func eventBits(codes []uint16) []uint {
	set := make([]uint, evBitmapBytes/unsafe.Sizeof(uint(0)))
	for _, c := range codes {
		set[c/bits.UintSize] |= 1 << (c % bits.UintSize)
	}
	return set
}

// setEventMask limits the events of type typ that f gets to codes, via
// EVIOCSMASK (Linux 4.4). For evSyn the codes are event types. A variable
// for the tests, whose devices are FIFOs.
var setEventMask = func(f *os.File, typ uint16, codes []uint16) error {
	set := eventBits(codes)
	// The kernel follows the pointer in the struct: neither may move.
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(&set[0])
	mask := inputMask{uint32(typ), evBitmapBytes, uint64(uintptr(unsafe.Pointer(&set[0])))}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), eviocsmask,
		uintptr(unsafe.Pointer(&mask))); errno != 0 {
		return errno
	}
	return nil
}

func (w *buttonWatcher) lidConfigured() bool {
	return w.cfg.LidSwitch != actionIgnore ||
		w.cfg.LidSwitchExternalPower != actionIgnore ||
		w.cfg.LidSwitchDocked != actionIgnore
}

// hasEventCode asks the device whether it can emit `code` of `typ`,
// via EVIOCGBIT. A variable for the tests, whose devices are FIFOs.
var hasEventCode = func(f *os.File, typ, code uint16) bool {
	bitmap := make([]byte, evBitmapBytes)
	req := iocR('E', uintptr(0x20+typ), uintptr(len(bitmap)))
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), req,
		uintptr(unsafe.Pointer(&bitmap[0]))); errno != 0 {
		return false
	}
	return bitSet(bitmap, code)
}

// switchState reads the current value of a switch via EVIOCGSW. The
// second return reports whether the device could be asked at all, so a
// node that has no switches is not mistaken for one reporting "off".
func switchState(f *os.File, code uint16) (on bool, ok bool) {
	bitmap := make([]byte, evBitmapBytes)
	req := iocR('E', 0x1b, uintptr(len(bitmap)))
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), req,
		uintptr(unsafe.Pointer(&bitmap[0]))); errno != 0 {
		return false, false
	}
	return bitSet(bitmap, code), true
}

// keysDown is the keys held down on the device now, via EVIOCGKEY; nil
// when it cannot say. A variable for the tests.
var keysDown = func(f *os.File) []byte {
	bitmap := make([]byte, evBitmapBytes)
	req := iocR('E', 0x18, uintptr(len(bitmap)))
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), req,
		uintptr(unsafe.Pointer(&bitmap[0]))); errno != 0 {
		return nil
	}
	return bitmap
}

func bitSet(bitmap []byte, bit uint16) bool {
	idx := int(bit) / 8
	if idx >= len(bitmap) {
		return false
	}
	return bitmap[idx]&(1<<(bit%8)) != 0
}
