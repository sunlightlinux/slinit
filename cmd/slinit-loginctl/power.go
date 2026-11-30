package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// Power verbs, as elogind's loginctl has them (an elogind system has no
// systemctl, so desktop configurations and scripts call `loginctl
// suspend` and `loginctl poweroff`): poweroff, reboot, halt, kexec,
// suspend, hibernate, hybrid-sleep, suspend-then-hibernate and sleep, with
// systemctl's options for them. They go through the *WithFlags calls.

// powerOptions are the options the power verbs read.
type powerOptions struct {
	ignoreInhibitors bool   // -i: SD_LOGIND_SKIP_INHIBITORS
	checkInhibitors  string // --check-inhibitors: yes, no or auto
	dryRun           bool   // print what would be done
	noWall           bool   // no wall message
	when             string // --when: a time, "cancel" or "show"
	firmwareSetup    bool
	bootLoaderMenu   string // a time span
	bootLoaderEntry  string // an entry name, or "help"
	rebootArgument   string
}

const (
	sdLogindRootCheckInhibitors uint64 = 1 << 0
	sdLogindRebootViaKexec      uint64 = 1 << 1
	sdLogindSkipInhibitors      uint64 = 1 << 4
	sdLogindInteractive         uint64 = 1 << 63
)

// powerVerbs maps a verb to its login1 method and, for the shutdown
// verbs, the ScheduleShutdown type.
var powerVerbs = map[string]struct{ method, schedule string }{
	"poweroff":               {"PowerOff", "poweroff"},
	"reboot":                 {"Reboot", "reboot"},
	"halt":                   {"Halt", "halt"},
	"kexec":                  {"Reboot", "kexec"},
	"suspend":                {"Suspend", ""},
	"hibernate":              {"Hibernate", ""},
	"hybrid-sleep":           {"HybridSleep", ""},
	"suspend-then-hibernate": {"SuspendThenHibernate", ""},
	"sleep":                  {"Sleep", ""},
}

func isPowerVerb(cmd string) bool {
	_, ok := powerVerbs[cmd]
	return ok
}

func power(w io.Writer, b login1, o options) error {
	v := powerVerbs[o.cmd]
	p := o.power
	// --check-inhibitors is checked before anything is called: a bad
	// value must not leave a firmware or boot-loader request behind.
	switch p.checkInhibitors {
	case "", "auto", "yes", "true", "1", "on", "no", "false", "0", "off":
	default:
		return fmt.Errorf("--check-inhibitors must be yes, no or auto, not %q", p.checkInhibitors)
	}
	shutdown := v.schedule != ""
	rebootish := o.cmd == "reboot" || o.cmd == "kexec"
	if !rebootish && (p.firmwareSetup || p.bootLoaderMenu != "" || p.bootLoaderEntry != "" || p.rebootArgument != "") {
		return fmt.Errorf("--firmware-setup, --boot-loader-menu, --boot-loader-entry and --reboot-argument apply to reboot only")
	}
	if p.when != "" && !shutdown {
		return fmt.Errorf("--when applies to poweroff, reboot, halt and kexec only")
	}
	args := o.args
	if o.cmd == "reboot" && len(args) > 0 && p.rebootArgument == "" {
		// elogind's loginctl reboot ARG: the reboot parameter.
		p.rebootArgument, args = args[0], args[1:]
	}
	if len(args) > 0 && !shutdown {
		return fmt.Errorf("%s takes no arguments", o.cmd)
	}
	wall := strings.Join(args, " ")

	if p.bootLoaderEntry == "help" {
		props, err := b.GetAll(login1Path, managerIface)
		if err != nil {
			return err
		}
		entries, _ := props["BootLoaderEntries"].Value().([]string)
		if len(entries) == 0 {
			return fmt.Errorf("the boot loader announced no entries")
		}
		for _, e := range entries {
			fmt.Fprintln(w, e)
		}
		return nil
	}

	switch p.when {
	case "show":
		return showScheduled(w, b)
	case "cancel":
		if p.dryRun {
			fmt.Fprintln(w, "Would cancel the scheduled shutdown.")
			return nil
		}
		res, err := b.Call(login1Path, managerIface, "CancelScheduledShutdown")
		if err != nil {
			return err
		}
		if len(res) > 0 {
			if ok, _ := res[0].(bool); !ok {
				fmt.Fprintln(w, "No scheduled shutdown to cancel.")
			}
		}
		return nil
	}

	var at time.Time
	if p.when != "" {
		t, err := parseWhen(p.when, time.Now())
		if err != nil {
			return err
		}
		at = t
	}

	call := func(method string, args ...any) error {
		if p.dryRun {
			fmt.Fprintf(w, "Would call %s%v.\n", method, args)
			return nil
		}
		_, err := b.Call(login1Path, managerIface, method, args...)
		if err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		return nil
	}
	if shutdown && (p.noWall || wall != "") {
		// SetWallMessage is root's; for anyone else its refusal is a
		// warning and the shutdown goes on, as systemctl has it.
		if err := call("SetWallMessage", wall, !p.noWall); err != nil {
			fmt.Fprintf(os.Stderr, "loginctl: warning: %v\n", err)
		}
	}
	if p.firmwareSetup {
		if err := call("SetRebootToFirmwareSetup", true); err != nil {
			return err
		}
	}
	if p.bootLoaderMenu != "" {
		d, ok := config.SystemdTimespan(p.bootLoaderMenu)
		if !ok {
			return fmt.Errorf("--boot-loader-menu: cannot parse %q", p.bootLoaderMenu)
		}
		if err := call("SetRebootToBootLoaderMenu", uint64(d/time.Microsecond)); err != nil {
			return err
		}
	}
	if p.bootLoaderEntry != "" {
		if err := call("SetRebootToBootLoaderEntry", p.bootLoaderEntry); err != nil {
			return err
		}
	}
	if p.rebootArgument != "" {
		if err := call("SetRebootParameter", p.rebootArgument); err != nil {
			return err
		}
	}
	if !at.IsZero() {
		return call("ScheduleShutdown", v.schedule, uint64(at.UnixMicro()))
	}
	var flags uint64
	if p.ignoreInhibitors {
		flags |= sdLogindSkipInhibitors
	}
	// systemctl's --check-inhibitors: yes asks logind to hold root to
	// block-weak locks too, no skips the locks (as -i).
	switch p.checkInhibitors {
	case "yes", "true", "1", "on":
		flags |= sdLogindRootCheckInhibitors
	case "no", "false", "0", "off":
		flags |= sdLogindSkipInhibitors
	}
	if o.cmd == "kexec" {
		flags |= sdLogindRebootViaKexec
	}
	if !o.noAskPassword {
		// SD_LOGIND_INTERACTIVE: slinit-logind reads it from the flags
		// (godbus gives a method no message header).
		flags |= sdLogindInteractive
	}
	return call(v.method+"WithFlags", flags)
}

// showScheduled prints the ScheduledShutdown property.
func showScheduled(w io.Writer, b login1) error {
	props, err := b.GetAll(login1Path, managerIface)
	if err != nil {
		return err
	}
	var st struct {
		Type string
		USec uint64
	}
	if v, ok := props["ScheduledShutdown"]; ok {
		_ = v.Store(&st)
	}
	if st.Type == "" || st.USec == 0 {
		fmt.Fprintln(w, "No shutdown scheduled.")
		return nil
	}
	fmt.Fprintf(w, "%s scheduled for %s\n", st.Type, time.UnixMicro(int64(st.USec)).Format("Mon 2006-01-02 15:04:05 MST"))
	return nil
}

// parseWhen reads --when: "now", "+SPAN" (a systemd time span from now),
// "@SECONDS" since the epoch, "HH:MM[:SS]" (today, or tomorrow if that
// has passed, as shutdown(8) reads it), or a date with a time.
func parseWhen(s string, now time.Time) (time.Time, error) {
	switch {
	case s == "now":
		return now, nil
	case strings.HasPrefix(s, "+"):
		if d, ok := config.SystemdTimespan(s[1:]); ok {
			return now.Add(d), nil
		}
	case strings.HasPrefix(s, "@"):
		if n, err := strconv.ParseInt(s[1:], 10, 64); err == nil {
			return time.Unix(n, 0), nil
		}
	}
	for _, layout := range []string{"15:04", "15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			at := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), t.Second(), 0, now.Location())
			if !at.After(now) {
				at = at.AddDate(0, 0, 1)
			}
			return at, nil
		}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("--when: cannot parse %q", s)
}
