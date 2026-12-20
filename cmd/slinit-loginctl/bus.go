package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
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
	type result struct {
		conn *dbus.Conn
		err  error
	}
	// godbus has no bound of its own for a bus daemon that takes the
	// connection and says nothing. One given up on ends with the command.
	done := make(chan result, 1)
	go func() {
		conn, err := dbus.ConnectSystemBus()
		done <- result{conn, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, r.err
		}
		return &systemBus{conn: r.conn}, nil
	case <-time.After(queryTimeout):
		return nil, fmt.Errorf("the bus daemon did not answer within %v", queryTimeout)
	}
}

// queryTimeout bounds a question to the login manager, as sd-bus bounds
// every call of loginctl's: one that has hung would otherwise hang the
// command and whatever script runs it. A variable for the tests.
var queryTimeout = 25 * time.Second

// queryCtx is the context of a call to method. Only questions (Get*, List*)
// have the bound: anything else may rightly take longer, waiting for a polkit
// password or, for a sleep, until the machine is awake again.
func queryCtx(method string) (context.Context, context.CancelFunc) {
	if strings.HasPrefix(method, "Get") || strings.HasPrefix(method, "List") {
		return context.WithTimeout(context.Background(), queryTimeout)
	}
	return context.Background(), func() {}
}

func queryError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("the login manager did not answer within %v", queryTimeout)
	}
	return err
}

func (b *systemBus) Call(path dbus.ObjectPath, iface, method string, args ...any) ([]any, error) {
	ctx, cancel := queryCtx(method)
	defer cancel()
	var call *dbus.Call
	if b.interactive {
		call = dbusservice.CallMayPrompt(ctx, b.conn, login1Dest, path, iface, method, args...)
	} else {
		call = b.conn.Object(login1Dest, path).CallWithContext(ctx, iface+"."+method, 0, args...)
	}
	return call.Body, queryError(call.Err)
}

func (b *systemBus) GetAll(path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
	var out map[string]dbus.Variant
	ctx, cancel := queryCtx("GetAll")
	defer cancel()
	err := b.conn.Object(login1Dest, path).CallWithContext(ctx, propertiesGet, 0, iface).Store(&out)
	return out, queryError(err)
}
