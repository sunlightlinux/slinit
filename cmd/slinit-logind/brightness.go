package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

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
// the panel.

// sysClassRoot is where the devices are found. A variable for the tests.
var sysClassRoot = "/sys/class"

func (s *sessionObject) SetBrightness(sender dbus.Sender, subsystem, name string, brightness uint32) *dbus.Error {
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
	if rec.SeatID == "" || rec.Remote || !sessionIsActive(rec) {
		return errAccessDenied("Session is not in the foreground of a local seat, refusing")
	}
	err := writeBrightness(subsystem, name, brightness)
	if errors.Is(err, fs.ErrNotExist) {
		return errnoError(unix.ENODEV, fmt.Sprintf("Failed to open device %s:%s", subsystem, name))
	}
	if err != nil {
		return dbus.NewError("org.freedesktop.DBus.Error.Failed",
			[]any{fmt.Sprintf("Failed to set brightness of %s:%s: %v", subsystem, name, err)})
	}
	return nil
}

// writeBrightness sets the device's brightness, capped at its
// max_brightness: a value past it is either refused by the driver or
// clamped by it, and only the clamp is useful to a slider.
//
// The device directory is resolved and must lie under /sys/devices (the
// test root's devices/ in tests), so a class entry that is not a device
// link cannot redirect the write.
func writeBrightness(subsystem, name string, brightness uint32) error {
	dir, err := filepath.EvalSymlinks(filepath.Join(sysClassRoot, subsystem, name))
	if err != nil {
		return err
	}
	devices := filepath.Join(filepath.Dir(sysClassRoot), "devices") + string(filepath.Separator)
	if !strings.HasPrefix(dir, devices) {
		return fmt.Errorf("%s is not a device", dir)
	}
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
