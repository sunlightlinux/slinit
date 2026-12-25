// slinit-systemd1-env answers the environment methods of
// org.freedesktop.systemd1.Manager on a user's session bus for a slinit
// user instance: SetEnvironment, UnsetEnvironment and
// UnsetAndSetEnvironment, which dbus-update-activation-environment
// --systemd, gnome-session and plasma call to hand the session's
// variables (DISPLAY, WAYLAND_DISPLAY, XDG_CURRENT_DESKTOP ...) to the
// services the user manager starts. Each call becomes
// `slinitctl --user setenv-global` / `unsetenv-global` on the instance.
//
// It is not systemd: every other method of the interface is unknown, as
// it would be with no owner of the name at all. It is opt-in - started
// as a user service, never by D-Bus activation - because owning
// org.freedesktop.systemd1 tells a program that looks for the name that
// a manager answers there. It refuses to start when the name is owned
// (a real systemd --user).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

var version = "dev"

const (
	busName = "org.freedesktop.systemd1"
	objPath = dbus.ObjectPath("/org/freedesktop/systemd1")
	iface   = "org.freedesktop.systemd1.Manager"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-systemd1-env version %s\n", version)
		return
	}
	sock := flag.String("p", "", "the user instance's control socket (default: $XDG_RUNTIME_DIR/slinitctl, else ~/.slinitctl)")
	flag.Parse()
	if *sock == "" {
		*sock = defaultSocket()
	}
	if err := run(*sock); err != nil {
		fmt.Fprintf(os.Stderr, "slinit-systemd1-env: %v\n", err)
		os.Exit(1)
	}
}

// defaultSocket is the user instance's control socket, as slinitctl
// --user finds it.
func defaultSocket() string {
	if p := os.Getenv("SLINIT_SOCKET_PATH"); p != "" {
		return p
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		return xdg + "/slinitctl"
	}
	home, _ := os.UserHomeDir()
	return home + "/.slinitctl"
}

func run(sock string) error {
	conn, err := dbus.ConnectSessionBus(dbusservice.CloseReceivedFDs()...)
	if err != nil {
		return fmt.Errorf("connect to the session bus: %w", err)
	}
	defer conn.Close()
	m := &manager{bus: conn, setenv: controlSetenv(sock), uid: uint32(os.Getuid())}
	if err := dbusservice.Export(conn, m, objPath, iface); err != nil {
		return err
	}
	if err := dbusservice.Export(conn, introspect.Introspectable(introspection), objPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		return err
	}
	reply, err := conn.RequestName(busName, dbus.NameFlagDoNotQueue)
	if err != nil {
		return fmt.Errorf("request %s: %w", busName, err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		return fmt.Errorf("%s is already owned (a systemd --user?)", busName)
	}
	// dbus-update-activation-environment --systemd decides that a
	// systemd --user runs by $XDG_RUNTIME_DIR/systemd, which that manager
	// creates, and otherwise ignores --systemd: make it, empty (it is
	// also the root of $XDG_RUNTIME_DIR/systemd/user, a directory of the
	// user unit search path). Not removed on exit: it may hold units.
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" {
		if err := os.MkdirAll(rt+"/systemd", 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-systemd1-env: %v (dbus-update-activation-environment --systemd will not call it)\n", err)
		}
	}
	<-conn.Context().Done()
	return errors.New("lost the session bus")
}

// manager is the exported object.
type manager struct {
	bus interface {
		BusObject() dbus.BusObject
	}
	setenv func(key, value string, unset bool) error
	uid    uint32
	// callerUID, when set, replaces the bus lookup (tests).
	callerUID func(dbus.Sender) (uint32, error)
}

func (m *manager) SetEnvironment(sender dbus.Sender, assignments []string) *dbus.Error {
	return m.UnsetAndSetEnvironment(sender, nil, assignments)
}

func (m *manager) UnsetEnvironment(sender dbus.Sender, names []string) *dbus.Error {
	return m.UnsetAndSetEnvironment(sender, names, nil)
}

// UnsetAndSetEnvironment checks every name and assignment before it
// changes anything, as systemd does, then unsets, then sets.
func (m *manager) UnsetAndSetEnvironment(sender dbus.Sender, names, assignments []string) *dbus.Error {
	if err := m.authorize(sender); err != nil {
		return err
	}
	for _, n := range names {
		// systemd's UnsetEnvironment takes NAME or NAME=VALUE (unset
		// only while it has that value); the value is not checked here.
		if k, _, _ := strings.Cut(n, "="); !validName(k) {
			return invalidArgs(fmt.Sprintf("invalid environment variable name %q", n))
		}
	}
	for _, a := range assignments {
		k, _, ok := strings.Cut(a, "=")
		if !ok || !validName(k) {
			return invalidArgs(fmt.Sprintf("invalid environment assignment %q", a))
		}
	}
	for _, n := range names {
		k, _, _ := strings.Cut(n, "=")
		if err := m.setenv(k, "", true); err != nil {
			return dbus.MakeFailedError(err)
		}
	}
	for _, a := range assignments {
		k, v, _ := strings.Cut(a, "=")
		if err := m.setenv(k, v, false); err != nil {
			return dbus.MakeFailedError(err)
		}
	}
	return nil
}

// busTimeout bounds the question authorize asks the bus daemon; without an
// answer the caller is refused. A variable for the tests.
var busTimeout = 10 * time.Second

// authorize admits the user the instance runs as: the session bus is
// the user's, but a bus may be shared (a remote one, a misconfigured
// policy), and another user must not set this manager's environment.
func (m *manager) authorize(sender dbus.Sender) *dbus.Error {
	lookup := m.callerUID
	if lookup == nil {
		lookup = func(s dbus.Sender) (uint32, error) {
			ctx, cancel := context.WithTimeout(context.Background(), busTimeout)
			defer cancel()
			var uid uint32
			err := m.bus.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixUser", 0, string(s)).Store(&uid)
			return uid, err
		}
	}
	uid, err := lookup(sender)
	if err != nil || uid != m.uid {
		return dbus.NewError("org.freedesktop.DBus.Error.AccessDenied",
			[]any{"only the user the slinit instance runs as may change its environment"})
	}
	return nil
}

func invalidArgs(msg string) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{msg})
}

// validName is systemd's env_name_is_valid: a letter or underscore, then
// letters, digits and underscores.
func validName(s string) bool {
	if s == "" || len(s) > 4096 {
		return false
	}
	for i, c := range s {
		switch {
		case c == '_', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
		case i > 0 && c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

// controlSetenv sets or unsets a global variable of the instance at sock,
// one control connection per call, bounded in time.
func controlSetenv(sock string) func(key, value string, unset bool) error {
	return func(key, value string, unset bool) error {
		c, err := net.DialTimeout("unix", sock, 5*time.Second)
		if err != nil {
			return fmt.Errorf("the slinit user instance (%s): %w", sock, err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		if err := control.WritePacket(c, control.CmdSetEnv, control.EncodeSetEnv(0, key, value, unset)); err != nil {
			return err
		}
		for {
			rply, _, err := control.ReadPacket(c)
			if err != nil {
				return err
			}
			if rply >= 100 { // an info packet (service or env event): not the reply
				continue
			}
			if rply != control.RplyACK {
				return fmt.Errorf("the slinit user instance refused %s (reply %s)", key, control.ReplyWord(rply))
			}
			return nil
		}
	}
}

const introspection = `<node>
 <interface name="org.freedesktop.systemd1.Manager">
  <method name="SetEnvironment"><arg type="as" direction="in"/></method>
  <method name="UnsetEnvironment"><arg type="as" direction="in"/></method>
  <method name="UnsetAndSetEnvironment"><arg type="as" direction="in"/><arg type="as" direction="in"/></method>
 </interface>
 <interface name="org.freedesktop.DBus.Introspectable">
  <method name="Introspect"><arg type="s" direction="out"/></method>
 </interface>
</node>`
