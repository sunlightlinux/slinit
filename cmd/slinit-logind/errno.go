package main

import (
	"errors"
	"strings"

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
	for _, e := range errnoNames {
		if e.errno == errno {
			return dbus.NewError(e.name, msg)
		}
	}
	if name := unix.ErrnoName(errno); name != "" {
		return dbus.NewError(systemErrorPrefix+name, msg)
	}
	return dbus.NewError("org.freedesktop.DBus.Error.Failed", msg)
}

const systemErrorPrefix = "System.Error."

// errnoNames are the errnos with a D-Bus name of their own. Where two share
// one, the first is what the name reads back as.
var errnoNames = []struct {
	errno unix.Errno
	name  string
}{
	{unix.ENOMEM, "org.freedesktop.DBus.Error.NoMemory"},
	{unix.EACCES, "org.freedesktop.DBus.Error.AccessDenied"},
	{unix.EPERM, "org.freedesktop.DBus.Error.AccessDenied"},
	{unix.EINVAL, "org.freedesktop.DBus.Error.InvalidArgs"},
	{unix.ESRCH, "org.freedesktop.DBus.Error.UnixProcessIdUnknown"},
	{unix.ENOENT, "org.freedesktop.DBus.Error.FileNotFound"},
	{unix.EEXIST, "org.freedesktop.DBus.Error.FileExists"},
	{unix.ETIMEDOUT, "org.freedesktop.DBus.Error.Timeout"},
	{unix.ETIME, "org.freedesktop.DBus.Error.Timeout"},
	{unix.EIO, "org.freedesktop.DBus.Error.IOError"},
	{unix.ECONNRESET, "org.freedesktop.DBus.Error.Disconnected"},
	{unix.ENETRESET, "org.freedesktop.DBus.Error.Disconnected"},
	{unix.ECONNABORTED, "org.freedesktop.DBus.Error.Disconnected"},
	{unix.EOPNOTSUPP, "org.freedesktop.DBus.Error.NotSupported"},
	{unix.EADDRNOTAVAIL, "org.freedesktop.DBus.Error.BadAddress"},
	{unix.ENOBUFS, "org.freedesktop.DBus.Error.LimitsExceeded"},
	{unix.EADDRINUSE, "org.freedesktop.DBus.Error.AddressInUse"},
	{unix.EBADMSG, "org.freedesktop.DBus.Error.InconsistentMessage"},
}

// errnoOf is the errno that errnoError named, as sd_bus_error_get_errno
// reads it, for a reply that carries the number: EIO for any other error.
func errnoOf(e *dbus.Error) unix.Errno {
	for _, n := range errnoNames {
		if n.name == e.Name {
			return n.errno
		}
	}
	if name, ok := strings.CutPrefix(e.Name, systemErrorPrefix); ok {
		for errno := unix.Errno(1); errno < 256; errno++ {
			if unix.ErrnoName(errno) == name {
				return errno
			}
		}
	}
	return unix.EIO
}

// cgroupSetupFailed starts the message of a session whose cgroup could
// not be made, the failure systemd's Varlink CreateSession answers with
// UnitAllocationFailed (it cannot start the scope unit).
const cgroupSetupFailed = "Failed to set up the session's cgroup, "

func cgroupSetupError(what string, err error) *dbus.Error {
	return errnoError(err, cgroupSetupFailed+what)
}
