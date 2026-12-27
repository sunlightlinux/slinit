// Package logindpower asks the login manager (org.freedesktop.login1) to
// shut the machine down, for a caller who is not root.
//
// Such a user cannot open slinit's control socket. systemd's reboot,
// poweroff, halt, shutdown and systemctl ask the login manager in that
// case (halt_main: "Try logind if we are a normal user and no special
// mode applies. Maybe polkit allows us to shut down the machine"), and
// so do slinit-shutdown and slinitctl: the login manager decides by its
// polkit actions, which allow the user of an active local session and ask
// anyone else for an administrator's password, and it is the login
// manager, as root, that asks slinit.
package logindpower

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
	"github.com/sunlightlinux/slinit/pkg/service"
)

const (
	dest    = "org.freedesktop.login1"
	path    = dbus.ObjectPath("/org/freedesktop/login1")
	manager = "org.freedesktop.login1.Manager"

	// SD_LOGIND_REBOOT_VIA_KEXEC, for RebootWithFlags.
	rebootViaKexec uint64 = 1 << 1
)

// Caller is one method call on the login manager. The tests stand in for
// the bus with it.
type Caller interface {
	Call(method string, args ...any) ([]any, error)
	// Get reads a property of the login manager.
	Get(property string) (any, error)
}

// Connect opens the way to the login manager. It is a variable for the
// tests: a test binary of a command that uses this package must replace
// it before anything runs, or a test that runs the command as a user asks
// the machine's own login manager for a reboot.
var Connect = connectSystemBus

type busCaller struct{ conn *dbus.Conn }

// connectTimeout bounds the wait for a bus daemon that takes the
// connection and says nothing.
const connectTimeout = 10 * time.Second

func connectSystemBus() (Caller, func(), error) {
	type result struct {
		conn *dbus.Conn
		err  error
	}
	done := make(chan result, 1)
	go func() {
		conn, err := dbus.ConnectSystemBus()
		done <- result{conn, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, nil, r.err
		}
		return busCaller{r.conn}, func() { r.conn.Close() }, nil
	case <-time.After(connectTimeout):
		return nil, nil, fmt.Errorf("the bus daemon did not answer within %v", connectTimeout)
	}
}

// Call lets polkit ask for a password through the user's agent. It has no
// bound of its own: the answer waits for that password.
func (b busCaller) Call(method string, args ...any) ([]any, error) {
	call := dbusservice.CallMayPrompt(context.Background(), b.conn, dest, path, manager, method, args...)
	return call.Body, call.Err
}

// Get has a bound: no property waits for a password.
func (b busCaller) Get(property string) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer cancel()
	var v dbus.Variant
	err := b.conn.Object(dest, path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, manager, property).Store(&v)
	if err != nil {
		return nil, err
	}
	return v.Value(), nil
}

// Method is the login manager's method for a shutdown type, its
// ScheduleShutdown word and the flags of the WithFlags form; ok is false
// for a type the login manager has no call for (a soft reboot).
func Method(st service.ShutdownType) (method, word string, flags uint64, ok bool) {
	switch st {
	case service.ShutdownPoweroff:
		return "PowerOff", "poweroff", 0, true
	case service.ShutdownReboot:
		return "Reboot", "reboot", 0, true
	case service.ShutdownHalt:
		return "Halt", "halt", 0, true
	case service.ShutdownKexec:
		return "Reboot", "kexec", rebootViaKexec, true
	}
	return "", "", 0, false
}

// Handles says whether the login manager has a call for st.
func Handles(st service.ShutdownType) bool {
	_, _, _, ok := Method(st)
	return ok
}

// absent says that err is no answer of the login manager: there is no
// bus, or no login manager on it. The caller then goes on to slinit's
// socket, as before. Any other error is the login manager's own refusal
// and is final.
func absent(err error) bool {
	var de dbus.Error
	if !errors.As(err, &de) {
		return true // no bus connection, or it broke
	}
	switch de.Name {
	case "org.freedesktop.DBus.Error.ServiceUnknown",
		"org.freedesktop.DBus.Error.NameHasNoOwner",
		"org.freedesktop.DBus.Error.Spawn.ChildExited",
		"org.freedesktop.DBus.Error.Spawn.ExecFailed",
		"org.freedesktop.DBus.Error.Spawn.ServiceNotFound",
		"org.freedesktop.DBus.Error.NoReply",
		"org.freedesktop.DBus.Error.Disconnected":
		return true
	}
	return false
}

func unknownMethod(err error) bool {
	var de dbus.Error
	return errors.As(err, &de) && de.Name == "org.freedesktop.DBus.Error.UnknownMethod"
}

// refusal is an error for the terminal: the login manager's words
// without the error's bus name.
func refusal(err error) error {
	var de dbus.Error
	if errors.As(err, &de) && len(de.Body) > 0 {
		if msg, ok := de.Body[0].(string); ok && msg != "" {
			return errors.New(msg)
		}
	}
	return err
}

// setWall hands the wall message to the login manager, as systemd's
// tools do before the call. It is root's to set: a refusal is not an
// error of the shutdown.
func setWall(b Caller, message string, noWall bool) {
	if message == "" && !noWall {
		return
	}
	_, _ = b.Call("SetWallMessage", message, !noWall)
}

// answer sorts a call's error: done, nobody to ask, or a refusal.
func answer(err error) (handled bool, _ error) {
	switch {
	case err == nil:
		return true, nil
	case absent(err):
		return false, nil
	}
	return true, refusal(err)
}

// Now asks the login manager for an immediate shutdown of type st, which
// Handles must have accepted. handled is false when there is no login
// manager to ask; an error with handled is its refusal, and final.
func Now(st service.ShutdownType, message string, noWall bool) (handled bool, err error) {
	method, _, flags, _ := Method(st)
	b, closeBus, err := Connect()
	if err != nil {
		return false, nil
	}
	defer closeBus()
	setWall(b, message, noWall)
	_, err = b.Call(method+"WithFlags", flags)
	if unknownMethod(err) && flags == 0 {
		// A login manager from before the WithFlags calls.
		_, err = b.Call(method, true)
	}
	return answer(err)
}

// Schedule asks the login manager to shut down at the given time.
func Schedule(st service.ShutdownType, at time.Time, message string, noWall bool) (handled bool, err error) {
	_, word, _, _ := Method(st)
	b, closeBus, err := Connect()
	if err != nil {
		return false, nil
	}
	defer closeBus()
	setWall(b, message, noWall)
	_, err = b.Call("ScheduleShutdown", word, uint64(at.UnixMicro()))
	return answer(err)
}

// Cancel cancels the login manager's scheduled shutdown; was says
// whether there was one.
func Cancel() (handled, was bool, err error) {
	b, closeBus, err := Connect()
	if err != nil {
		return false, false, nil
	}
	defer closeBus()
	res, err := b.Call("CancelScheduledShutdown")
	if handled, err = answer(err); !handled || err != nil {
		return handled, false, err
	}
	was = true
	if len(res) > 0 {
		was, _ = res[0].(bool)
	}
	return true, was, nil
}

// Scheduled reads the shutdown the login manager has scheduled: its
// ScheduleShutdown word (reboot, poweroff, halt, kexec, or what another
// login manager names) and its time. handled is false when there is no
// login manager to ask; pending is false when it has none scheduled.
// Reading it needs no right: it is a property anyone may read.
func Scheduled() (handled, pending bool, word string, at time.Time, err error) {
	b, closeBus, err := Connect()
	if err != nil {
		return false, false, "", time.Time{}, nil
	}
	defer closeBus()
	v, err := b.Get("ScheduledShutdown")
	if handled, err = answer(err); !handled || err != nil {
		return handled, false, "", time.Time{}, err
	}
	fields, _ := v.([]any)
	if len(fields) != 2 {
		return true, false, "", time.Time{}, fmt.Errorf("the login manager's ScheduledShutdown is %v, not a type and a time", v)
	}
	word, _ = fields[0].(string)
	usec, _ := fields[1].(uint64)
	if word == "" || usec == 0 {
		return true, false, "", time.Time{}, nil
	}
	return true, true, word, time.UnixMicro(int64(usec)), nil
}
