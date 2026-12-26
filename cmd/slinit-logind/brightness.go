package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// Session.SetBrightness: the user in front of the screen sets its
// backlight, without root.
//
// GNOME's settings-daemon (gsd-backlight) and other desktops change the
// panel brightness through this call rather than writing sysfs, which
// only root may. It was missing, so the brightness keys and slider of a
// GNOME session on slinit did nothing unless a setuid helper was
// installed.
//
// The rules are systemd's (method_set_brightness), tightened in one
// place: the subsystem is "backlight" or "leds", the name a plain sysfs
// device name, the caller the session's owner or root, and the session
// the foreground one of its seat. systemd counts a session without a seat
// as active, so an ssh login may dim the console; here the session must
// be local and have a seat — brightness belongs to whoever is looking at
// the panel. What is refused is refused with systemd's errors:
// NotYourDevice for the wrong session or a device of another seat.

// sysClassRoot is where the devices are found. A variable for the tests.
var sysClassRoot = "/sys/class"

func errNotYourDevice(format string, args ...any) *dbus.Error {
	return dbus.NewError("org.freedesktop.login1.NotYourDevice", []any{fmt.Sprintf(format, args...)})
}

func (s *sessionObject) SetBrightness(sender dbus.Sender, msg dbus.Message, subsystem, name string, brightness uint32) *dbus.Error {
	if subsystem != "backlight" && subsystem != "leds" {
		return dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
			[]any{fmt.Sprintf("Subsystem type %s not supported, must be one of 'backlight' or 'leds'.", subsystem)})
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
			[]any{fmt.Sprintf("Invalid device name %q", name)})
	}
	if err := s.m.authorizeSessionOwner(sender, s.id, "SetBrightness"); err != nil {
		return err
	}
	var rec SessionRecord
	if !readJSON(sessionFile(s.id), &rec) {
		return errNoSuchSession(s.id)
	}
	switch {
	case rec.SeatID == "":
		return errNotYourDevice("Your session has no seat, refusing.")
	case rec.Remote:
		return errNotYourDevice("Your session is remote, refusing.")
	case !sessionIsActive(rec):
		return errNotYourDevice("Session is not in foreground, refusing.")
	}
	dir, err := brightnessDevice(subsystem, name)
	if err != nil {
		return errnoError(unix.ENODEV, fmt.Sprintf("Failed to open device %s:%s", subsystem, name))
	}
	// A device without ID_SEAT is seat0's, as everywhere.
	if readDeviceDB("+"+subsystem+":"+name).seat != rec.SeatID {
		return errNotYourDevice("Device %s:%s does not belong to your seat %s, refusing.", subsystem, name, rec.SeatID)
	}
	if err := brightnessWriterOf(dir).set(sender, msg.Serial(), brightness); err != nil {
		return dbus.NewError("System.Error.EPROTO",
			[]any{fmt.Sprintf("Failed to write to brightness device %s:%s: %v", subsystem, name, err)})
	}
	return nil
}

// brightnessDevice is the device's directory in sysfs. The class entry is
// resolved and must lie under /sys/devices (the test root's devices/ in
// tests), so one that is not a device link cannot redirect the write.
func brightnessDevice(subsystem, name string) (string, error) {
	dir, err := filepath.EvalSymlinks(filepath.Join(sysClassRoot, subsystem, name))
	if err != nil {
		return "", err
	}
	devices := filepath.Join(filepath.Dir(sysClassRoot), "devices") + string(filepath.Separator)
	if !strings.HasPrefix(dir, devices) {
		return "", fmt.Errorf("%s is not a device", dir)
	}
	return dir, nil
}

// brightnessWriter writes one device's brightness, one value at a time.
//
// Some panels take tens of milliseconds or more for a write (a monitor
// over DDC, some firmware), and a slider sends values faster than that.
// So, as in systemd's logind-brightness.c, a value that comes while one
// is being written waits, a newer one takes its place, and every call is
// answered when its value, or the one that replaced it, has been written.
//
// Calls are handled each in a goroutine of its own, so two of one client
// can get here in the other order. The message's serial says which the
// client sent last; the earlier one changes nothing.
type brightnessWriter struct {
	dir string

	mu               sync.Mutex
	current, pending *brightnessWrite // being written; to be written next
	last             *brightnessWrite // the last one finished
	sender           dbus.Sender      // who asked for the newest value,
	serial           uint32           // and in which message
}

type brightnessWrite struct {
	value uint32
	done  chan struct{} // closed once written, err set
	err   error
}

// brightnessWriters has the writer of each device by its directory: one for
// each backlight and LED there is, at the most.
var brightnessWriters struct {
	sync.Mutex
	m map[string]*brightnessWriter
}

func brightnessWriterOf(dir string) *brightnessWriter {
	brightnessWriters.Lock()
	defer brightnessWriters.Unlock()
	w := brightnessWriters.m[dir]
	if w == nil {
		if brightnessWriters.m == nil {
			brightnessWriters.m = map[string]*brightnessWriter{}
		}
		w = &brightnessWriter{dir: dir}
		brightnessWriters.m[dir] = w
	}
	return w
}

// set has value written, unless a newer one is, and waits for it.
func (w *brightnessWriter) set(sender dbus.Sender, serial, value uint32) error {
	bw := w.request(sender, serial, value)
	<-bw.done
	return bw.err
}

// request arranges for value to be written and returns the write that
// answers the call.
func (w *brightnessWriter) request(sender dbus.Sender, serial, value uint32) *brightnessWrite {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Serials wrap around.
	if sender == w.sender && serial != 0 && int32(serial-w.serial) < 0 {
		switch {
		case w.pending != nil:
			return w.pending
		case w.current != nil:
			return w.current
		}
		return w.last
	}
	w.sender, w.serial = sender, serial
	if w.pending != nil {
		w.pending.value = value
		return w.pending
	}
	bw := &brightnessWrite{value: value, done: make(chan struct{})}
	if w.current != nil {
		w.pending = bw
		return bw
	}
	w.current = bw
	go w.run(bw)
	return bw
}

// run writes bw, and then what was asked for meanwhile.
func (w *brightnessWriter) run(bw *brightnessWrite) {
	for bw != nil {
		bw.err = writeBrightness(w.dir, bw.value)
		close(bw.done)
		w.mu.Lock()
		w.last = bw
		w.current, w.pending = w.pending, nil
		bw = w.current
		w.mu.Unlock()
	}
}

// writeBrightness sets the brightness of the device at dir, capped at its
// max_brightness: a value past it is either refused by the driver or
// clamped by it, and only the clamp is useful to a slider. A variable for
// the tests.
var writeBrightness = func(dir string, brightness uint32) error {
	if b, err := os.ReadFile(filepath.Join(dir, "max_brightness")); err == nil {
		if maxB, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 32); err == nil && uint64(brightness) > maxB {
			brightness = uint32(maxB)
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, "brightness"), os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(strconv.FormatUint(uint64(brightness), 10))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}
