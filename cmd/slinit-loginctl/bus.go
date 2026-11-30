package main

import (
	"github.com/godbus/dbus/v5"
)

const (
	login1Dest    = "org.freedesktop.login1"
	login1Path    = dbus.ObjectPath("/org/freedesktop/login1")
	managerIface  = "org.freedesktop.login1.Manager"
	sessionIface  = "org.freedesktop.login1.Session"
	userIface     = "org.freedesktop.login1.User"
	seatIface     = "org.freedesktop.login1.Seat"
	propertiesGet = "org.freedesktop.DBus.Properties.GetAll"
)

// login1 is what the commands need from org.freedesktop.login1: a method
// call and a property dump. The tests stand in for the bus with it.
type login1 interface {
	Call(path dbus.ObjectPath, iface, method string, args ...any) ([]any, error)
	GetAll(path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error)
}

type systemBus struct {
	conn        *dbus.Conn
	interactive bool // let polkit ask for a password (not --no-ask-password)
}

func connect() (*systemBus, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	return &systemBus{conn: conn}, nil
}

func (b *systemBus) Call(path dbus.ObjectPath, iface, method string, args ...any) ([]any, error) {
	var flags dbus.Flags
	if b.interactive {
		flags = dbus.FlagAllowInteractiveAuthorization
	}
	call := b.conn.Object(login1Dest, path).Call(iface+"."+method, flags, args...)
	return call.Body, call.Err
}

func (b *systemBus) GetAll(path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
	var out map[string]dbus.Variant
	err := b.conn.Object(login1Dest, path).Call(propertiesGet, 0, iface).Store(&out)
	return out, err
}
