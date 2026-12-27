package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// A user who is not root cannot open slinit's control socket. systemd's
// reboot, poweroff, halt and shutdown ask the login manager in that case
// (halt_main: "Try logind if we are a normal user and no special mode
// applies. Maybe polkit allows us to shut down the machine"), and so do
// these: org.freedesktop.login1 decides by its polkit actions, which allow
// the user of an active local session and ask anyone else for an
// administrator's password, and it is the login manager, as root, that
// asks slinit. Root keeps talking to slinit itself.

const (
	login1Dest    = "org.freedesktop.login1"
	login1Path    = dbus.ObjectPath("/org/freedesktop/login1")
	login1Manager = "org.freedesktop.login1.Manager"

	// SD_LOGIND_REBOOT_VIA_KEXEC, for RebootWithFlags.
	sdLogindRebootViaKexec uint64 = 1 << 1
)

// logindCaller is one method call on the login manager. The tests stand
// in for the bus with it.
type logindCaller interface {
	Call(method string, args ...any) ([]any, error)
}

// geteuid and connectLogind are variables for the tests.
var (
	geteuid       = os.Geteuid
	connectLogind = connectSystemBus
)

type busLogind struct{ conn *dbus.Conn }

// logindConnectTimeout bounds the wait for a bus daemon that takes the
// connection and says nothing.
const logindConnectTimeout = 10 * time.Second

func connectSystemBus() (logindCaller, func(), error) {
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
		return busLogind{r.conn}, func() { r.conn.Close() }, nil
	case <-time.After(logindConnectTimeout):
		return nil, nil, fmt.Errorf("the bus daemon did not answer within %v", logindConnectTimeout)
	}
}

// Call lets polkit ask for a password through the user's agent. It has no
// bound of its own: the answer waits for that password.
func (b busLogind) Call(method string, args ...any) ([]any, error) {
	call := dbusservice.CallMayPrompt(context.Background(), b.conn, login1Dest, login1Path, login1Manager, method, args...)
	return call.Body, call.Err
}

// logindMethod is the login manager's method for a shutdown type, its
// ScheduleShutdown word and the flags of the WithFlags form; ok is false
// for a type the login manager has no call for (a soft reboot).
func logindMethod(st service.ShutdownType) (method, word string, flags uint64, ok bool) {
	switch st {
	case service.ShutdownPoweroff:
		return "PowerOff", "poweroff", 0, true
	case service.ShutdownReboot:
		return "Reboot", "reboot", 0, true
	case service.ShutdownHalt:
		return "Halt", "halt", 0, true
	case service.ShutdownKexec:
		return "Reboot", "kexec", sdLogindRebootViaKexec, true
	}
	return "", "", 0, false
}

// asksLogind says whether this call goes to the login manager first: the
// caller is not root, and nothing on the command line names another way
// (the minimal and the direct shutdown are root's, a passed socket is the
// caller's own way to slinit).
func asksLogind(o options) bool {
	if geteuid() == 0 || o.forceMode || o.sysShutdown || o.useCFD || o.warnOnly {
		return false
	}
	_, _, _, ok := logindMethod(o.shutdownType)
	return ok
}

// logindAbsent says that err is no answer of the login manager: there is
// no bus, or no login manager on it. The caller then goes on to slinit's
// socket, as before. Any other error is the login manager's own refusal
// and is final.
func logindAbsent(err error) bool {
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

// logindError is a refusal for the terminal: the login manager's words
// without the error's bus name.
func logindError(err error) error {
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
func setWall(b logindCaller, message string, noWall bool) {
	if message == "" && !noWall {
		return
	}
	_, _ = b.Call("SetWallMessage", message, !noWall)
}

// shutdownViaLogind asks the login manager for an immediate shutdown.
// handled is false when there is no login manager to ask.
func shutdownViaLogind(o options, message string) (handled bool, err error) {
	method, _, flags, _ := logindMethod(o.shutdownType)
	b, closeBus, err := connectLogind()
	if err != nil {
		return false, nil
	}
	defer closeBus()
	setWall(b, message, o.noWall)
	_, err = b.Call(method+"WithFlags", flags)
	if unknownMethod(err) && flags == 0 {
		// A login manager from before the WithFlags calls.
		_, err = b.Call(method, true)
	}
	switch {
	case err == nil:
		return true, nil
	case logindAbsent(err):
		return false, nil
	}
	return true, logindError(err)
}

// scheduleViaLogind asks the login manager to schedule a shutdown at
// now+delay, or with cancel to cancel the pending one.
func scheduleViaLogind(o options, delay time.Duration, message string, cancel bool, now time.Time) (handled bool, err error) {
	_, word, _, _ := logindMethod(o.shutdownType)
	b, closeBus, err := connectLogind()
	if err != nil {
		return false, nil
	}
	defer closeBus()
	if cancel {
		res, err := b.Call("CancelScheduledShutdown")
		switch {
		case err == nil:
			if len(res) > 0 {
				if was, _ := res[0].(bool); !was {
					fmt.Println("No shutdown is scheduled.")
					return true, nil
				}
			}
			fmt.Println("Scheduled shutdown cancelled.")
			return true, nil
		case logindAbsent(err):
			return false, nil
		}
		return true, logindError(err)
	}
	setWall(b, message, o.noWall)
	at := now.Add(delay)
	_, err = b.Call("ScheduleShutdown", word, uint64(at.UnixMicro()))
	switch {
	case err == nil:
		fmt.Printf("Shutdown (%s) scheduled for %s; use 'shutdown -c' to cancel.\n",
			shutdownVerb(o.shutdownType), at.Format("Mon 2006-01-02 15:04"))
		return true, nil
	case logindAbsent(err):
		return false, nil
	}
	return true, logindError(err)
}
