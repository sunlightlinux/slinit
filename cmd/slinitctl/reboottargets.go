package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// What the next boot should do, asked of login1 before a reboot, as
// systemctl reboot's --firmware-setup, --boot-loader-menu=,
// --boot-loader-entry= and its argument do. slinit-logind keeps the
// request (EFI variables, /run/systemd/reboot-param) and PID 1 reboots;
// one implementation, whichever door the reboot came through.
type rebootTargets struct {
	firmware  bool
	menu      time.Duration
	menuSet   bool
	entry     string
	argument  string
	argSet    bool
	listEntry bool // --boot-loader-entry=help
}

func (r rebootTargets) any() bool {
	return r.firmware || r.menuSet || r.entry != "" || r.argSet || r.listEntry
}

// parseRebootTarget takes one of the flags; ok is false for any other
// argument.
func (r *rebootTargets) parse(a string) (ok bool, err error) {
	switch {
	case a == "--firmware-setup":
		r.firmware = true
	case strings.HasPrefix(a, "--boot-loader-menu="):
		v := a[len("--boot-loader-menu="):]
		d, perr := time.ParseDuration(v)
		if n, nerr := strconv.ParseUint(v, 10, 32); nerr == nil {
			d, perr = time.Duration(n)*time.Second, nil
		}
		if perr != nil || d < 0 {
			return true, fmt.Errorf("--boot-loader-menu: %q is not a number of seconds", v)
		}
		r.menu, r.menuSet = d, true
	case strings.HasPrefix(a, "--boot-loader-entry="):
		v := a[len("--boot-loader-entry="):]
		if v == "help" {
			r.listEntry = true
		} else if v != "" {
			r.entry = v
		} else {
			return true, fmt.Errorf("--boot-loader-entry needs an entry name (help lists them)")
		}
	case strings.HasPrefix(a, "--reboot-argument="):
		r.argument, r.argSet = a[len("--reboot-argument="):], true
	default:
		return false, nil
	}
	return true, nil
}

// login1Object is the Manager on the system bus; a variable for tests.
var login1Object = func() (dbus.BusObject, error) {
	conn, err := dbus.SystemBus()
	if err != nil {
		return nil, fmt.Errorf("no system bus: %w", err)
	}
	return conn.Object("org.freedesktop.login1", "/org/freedesktop/login1"), nil
}

// applyRebootTargets makes the requests, stopping at the first refusal:
// a reboot that would not land where it was asked to should not happen.
func applyRebootTargets(r rebootTargets) error {
	obj, err := login1Object()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	call := func(method string, args ...any) error {
		if c := obj.CallWithContext(ctx, "org.freedesktop.login1.Manager."+method, 0, args...); c.Err != nil {
			return fmt.Errorf("%s: %w", method, c.Err)
		}
		return nil
	}
	if r.listEntry {
		v, err := obj.GetProperty("org.freedesktop.login1.Manager.BootLoaderEntries")
		if err != nil {
			return fmt.Errorf("BootLoaderEntries: %w", err)
		}
		entries, _ := v.Value().([]string)
		if len(entries) == 0 {
			fmt.Fprintln(&stdout, "No boot loader entries (systemd-boot publishes them; GRUB does not).")
		}
		for _, e := range entries {
			fmt.Fprintln(&stdout, e)
		}
		return nil
	}
	if r.firmware {
		if err := call("SetRebootToFirmwareSetup", true); err != nil {
			return err
		}
	}
	if r.menuSet {
		if err := call("SetRebootToBootLoaderMenu", uint64(r.menu/time.Microsecond)); err != nil {
			return err
		}
	}
	if r.entry != "" {
		if err := call("SetRebootToBootLoaderEntry", r.entry); err != nil {
			return err
		}
	}
	if r.argSet {
		if err := call("SetRebootParameter", r.argument); err != nil {
			return err
		}
	}
	return nil
}

// withdrawRebootTargets undoes what applyRebootTargets may have set, best
// effort: a reboot that did not happen must not leave the next one going
// into the firmware or another entry.
func withdrawRebootTargets(r rebootTargets) {
	obj, err := login1Object()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m := "org.freedesktop.login1.Manager."
	if r.firmware {
		obj.CallWithContext(ctx, m+"SetRebootToFirmwareSetup", 0, false)
	}
	if r.menuSet {
		obj.CallWithContext(ctx, m+"SetRebootToBootLoaderMenu", 0, ^uint64(0))
	}
	if r.entry != "" {
		obj.CallWithContext(ctx, m+"SetRebootToBootLoaderEntry", 0, "")
	}
	if r.argSet {
		obj.CallWithContext(ctx, m+"SetRebootParameter", 0, "")
	}
}

// listBootLoaderEntriesIfAsked handles --boot-loader-entry=help before
// any connection to slinit: a read-only listing needs neither root nor
// the control socket. done reports that it was asked.
func listBootLoaderEntriesIfAsked(args []string) (done bool, err error) {
	for _, a := range args {
		if a == "--boot-loader-entry=help" {
			return true, applyRebootTargets(rebootTargets{listEntry: true})
		}
	}
	return false, nil
}
