package main

import (
	"fmt"
	"os"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// org.freedesktop.LogControl1, the interface systemd's daemons and elogind
// have beside their own for the log level, on systemd-logind's connection
// too (bus_log_control_api_register), and the level of io.systemd.service
// over Varlink.
//
// It turns what --debug logs on and off in the running daemon. A restart
// with --debug, the only way before, is no way to look into a problem of
// the session one is sitting in front of.
//
// There are two levels here, "debug" and "info"; the others of syslog are
// refused rather than taken without effect. The log goes to stderr, which
// is where the service that runs the daemon sends it, or with --debug on the
// command line to /var/log/slinit-logind.log.

const (
	logControlPath  = "/org/freedesktop/LogControl1"
	logControlIface = "org.freedesktop.LogControl1"

	logTarget     = "console" // stderr, in systemd's words
	logIdentifier = "slinit-logind"
)

// The two levels by syslog's numbers.
const (
	logLevelInfo  = 6
	logLevelDebug = 7
)

// syslogLevels are the names of the levels, by number.
var syslogLevels = []string{"emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"}

// logLevel is the level in force.
func (m *manager) logLevel() int {
	if m.debug.Load() {
		return logLevelDebug
	}
	return logLevelInfo
}

// setLogLevel puts level in force; false for one that this daemon does not
// have. by is who asked, for the log.
func (m *manager) setLogLevel(level int, by string) bool {
	if level != logLevelInfo && level != logLevelDebug {
		return false
	}
	if on := level == logLevelDebug; m.debug.Swap(on) != on {
		fmt.Fprintf(os.Stderr, "slinit-logind: log level set to %s by %s\n", syslogLevels[level], by)
	}
	return true
}

// logControl serves the properties at logControlPath. Reading them is
// anyone's; changing them root's, as systemd's vtable has it (no
// SD_BUS_VTABLE_UNPRIVILEGED on the writable ones).
type logControl struct{ m *manager }

func (l *logControl) values() map[string]dbus.Variant {
	return map[string]dbus.Variant{
		"LogLevel":         dbus.MakeVariant(syslogLevels[l.m.logLevel()]),
		"LogTarget":        dbus.MakeVariant(logTarget),
		"SyslogIdentifier": dbus.MakeVariant(logIdentifier),
	}
}

func (l *logControl) Get(ifaceName, name string) (dbus.Variant, *dbus.Error) {
	if ifaceName != "" && ifaceName != logControlIface {
		return dbus.Variant{}, dbusservice.PropError(prop.ErrIfaceNotFound, ifaceName, name)
	}
	v, ok := l.values()[name]
	if !ok {
		return dbus.Variant{}, dbusservice.PropError(prop.ErrPropNotFound, ifaceName, name)
	}
	return v, nil
}

func (l *logControl) GetAll(ifaceName string) (map[string]dbus.Variant, *dbus.Error) {
	if ifaceName != "" && ifaceName != logControlIface {
		return nil, dbusservice.PropError(prop.ErrIfaceNotFound, ifaceName, "")
	}
	return l.values(), nil
}

func (l *logControl) Set(sender dbus.Sender, ifaceName, name string, v dbus.Variant) *dbus.Error {
	if ifaceName != "" && ifaceName != logControlIface {
		return dbusservice.PropError(prop.ErrIfaceNotFound, ifaceName, name)
	}
	if err := l.m.authorize(sender, noGoodUser, "Set "+name); err != nil {
		return err
	}
	if _, ok := l.values()[name]; !ok {
		return dbusservice.PropError(prop.ErrPropNotFound, ifaceName, name)
	}
	if name == "SyslogIdentifier" {
		return dbusservice.PropError(prop.ErrReadOnly, ifaceName, name)
	}
	s, ok := v.Value().(string)
	if !ok {
		return dbusservice.PropError(prop.ErrInvalidArg, ifaceName, name)
	}
	if name == "LogTarget" {
		if s != logTarget {
			return errLogNotSupported("Log target '%s' not supported, only '%s'.", s, logTarget)
		}
		return nil
	}
	for level, known := range syslogLevels {
		if s == known {
			if !l.m.setLogLevel(level, string(sender)) {
				return errLogNotSupported("Log level '%s' not supported, only 'info' and 'debug'.", s)
			}
			return nil
		}
	}
	return dbusservice.InvalidArgs("Invalid log level '%s'", s)
}

func errLogNotSupported(format string, args ...any) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.NotSupported", []any{fmt.Sprintf(format, args...)})
}

// registerLogControl exports the object.
func (m *manager) registerLogControl() {
	property := func(name, access string) introspect.Property {
		return introspect.Property{Name: name, Type: "s", Access: access,
			Annotations: []introspect.Annotation{{
				Name:  "org.freedesktop.DBus.Property.EmitsChangedSignal",
				Value: "false",
			}}}
	}
	node := &introspect.Node{
		Name: logControlPath,
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name: logControlIface,
				Properties: []introspect.Property{
					property("LogLevel", "readwrite"),
					property("LogTarget", "readwrite"),
					property("SyslogIdentifier", "read"),
				},
			},
		},
	}
	_ = dbusservice.Export(m.conn, &logControl{m}, logControlPath, "org.freedesktop.DBus.Properties")
	_ = dbusservice.Export(m.conn, introspect.NewIntrospectable(node), logControlPath, "org.freedesktop.DBus.Introspectable")
}

// getLogLevel is io.systemd.service.GetLogLevel, anyone's as systemd's.
func (s *varlinkServer) getLogLevel(c *varlinkCall) (map[string]any, *varlinkError) {
	if verr := noParams(c); verr != nil {
		return nil, verr
	}
	return map[string]any{"level": s.m.logLevel()}, nil
}

// setLogLevel is io.systemd.service.SetLogLevel, root's.
func (s *varlinkServer) setLogLevel(c *varlinkCall) (map[string]any, *varlinkError) {
	for k := range c.Params {
		if k != "level" {
			return nil, vlInvalidParameter(k)
		}
	}
	level, err := jsonUint(c.Params["level"], logLevelDebug)
	if err != nil {
		return nil, vlInvalidParameter("level")
	}
	if !varlinkPeerPrivileged(c.peer) {
		return nil, vlError(vlErrPermissionDenied)
	}
	if !s.m.setLogLevel(int(level), fmt.Sprintf("uid %d pid %d over Varlink", c.peer.uid, c.peer.pid)) {
		return nil, vlError(vlErrNotSupported)
	}
	return nil, nil
}
