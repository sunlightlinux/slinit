package main

import (
	"errors"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// errnoError is the D-Bus error systemd-logind's sd-bus sends for a
// method that fails with err's errno (bus-error.c,
// errno_to_bus_error_const, else System.Error.<ERRNO>, else Failed).
// systemd has no named login1 error for these failures, and an sd-bus
// client turns the name back into the errno with sd_bus_error_get_errno:
// a name of slinit's own reads back as EIO. what says what failed.
func errnoError(err error, what string) *dbus.Error {
	msg := []any{what + ": " + err.Error()}
	var errno unix.Errno
	if !errors.As(err, &errno) {
		return dbus.NewError("org.freedesktop.DBus.Error.Failed", msg)
	}
	switch errno {
	case unix.ENOMEM:
		return dbus.NewError("org.freedesktop.DBus.Error.NoMemory", msg)
	case unix.EPERM, unix.EACCES:
		return dbus.NewError("org.freedesktop.DBus.Error.AccessDenied", msg)
	case unix.EINVAL:
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", msg)
	case unix.ESRCH:
		return dbus.NewError("org.freedesktop.DBus.Error.UnixProcessIdUnknown", msg)
	case unix.ENOENT:
		return dbus.NewError("org.freedesktop.DBus.Error.FileNotFound", msg)
	case unix.EEXIST:
		return dbus.NewError("org.freedesktop.DBus.Error.FileExists", msg)
	case unix.ETIMEDOUT, unix.ETIME:
		return dbus.NewError("org.freedesktop.DBus.Error.Timeout", msg)
	case unix.EIO:
		return dbus.NewError("org.freedesktop.DBus.Error.IOError", msg)
	case unix.ENETRESET, unix.ECONNABORTED, unix.ECONNRESET:
		return dbus.NewError("org.freedesktop.DBus.Error.Disconnected", msg)
	case unix.EOPNOTSUPP:
		return dbus.NewError("org.freedesktop.DBus.Error.NotSupported", msg)
	case unix.EADDRNOTAVAIL:
		return dbus.NewError("org.freedesktop.DBus.Error.BadAddress", msg)
	case unix.ENOBUFS:
		return dbus.NewError("org.freedesktop.DBus.Error.LimitsExceeded", msg)
	case unix.EADDRINUSE:
		return dbus.NewError("org.freedesktop.DBus.Error.AddressInUse", msg)
	case unix.EBADMSG:
		return dbus.NewError("org.freedesktop.DBus.Error.InconsistentMessage", msg)
	}
	if name := unix.ErrnoName(errno); name != "" {
		return dbus.NewError("System.Error."+name, msg)
	}
	return dbus.NewError("org.freedesktop.DBus.Error.Failed", msg)
}

// cgroupSetupFailed starts the message of a session whose cgroup could
// not be made, the failure systemd's Varlink CreateSession answers with
// UnitAllocationFailed (it cannot start the scope unit).
const cgroupSetupFailed = "Failed to set up the session's cgroup, "

func cgroupSetupError(what string, err error) *dbus.Error {
	return errnoError(err, cgroupSetupFailed+what)
}
