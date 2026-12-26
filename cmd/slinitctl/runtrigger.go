package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// runTriggers are run's flags that start the command later: systemd-run's
// other timer options and its --timer-property and --path-property, kept as
// the [Timer] and [Path] lines they are there.
type runTriggers struct{ timer, path []string }

// runTimerFlags are the ones that take a time span, with the [Timer] key.
var runTimerFlags = map[string]string{
	"--on-boot": "OnBootSec", "--on-startup": "OnStartupSec",
	"--on-unit-active": "OnUnitActiveSec", "--on-unit-inactive": "OnUnitInactiveSec",
}

// runTimerSwitches are the ones without a value.
var runTimerSwitches = map[string]string{
	"--on-clock-change": "OnClockChange=yes", "--on-timezone-change": "OnTimezoneChange=yes",
}

// take reads the flag arg, whose value next gives when it is not in arg
// itself; false when it is none of these.
func (r *runTriggers) take(arg string, next func(string) (string, error)) (bool, error) {
	if line, ok := runTimerSwitches[arg]; ok {
		r.timer = append(r.timer, line)
		return true, nil
	}
	flag, val, given := strings.Cut(arg, "=")
	key := runTimerFlags[flag]
	if key == "" && flag != "--timer-property" && flag != "--path-property" {
		return false, nil
	}
	if !given {
		var err error
		if val, err = next(flag); err != nil {
			return true, err
		}
	}
	if strings.ContainsAny(val, "\n\r\x00") {
		return true, usagef("run: %s must not contain a line break or NUL", flag)
	}
	if key != "" {
		if val == "" {
			return true, usagef("run: %s needs a time span", flag)
		}
		r.timer = append(r.timer, key+"="+val)
		return true, nil
	}
	if k, _, ok := strings.Cut(val, "="); !ok || k == "" {
		return true, usagef("run: %s must be NAME=VALUE, got %q", flag, val)
	} else if k == "Unit" {
		return true, usagef("run: %s: the unit is the one that is run", flag)
	}
	if flag == "--path-property" {
		r.path = append(r.path, val)
	} else {
		r.timer = append(r.timer, val)
	}
	return true, nil
}

func (r *runTriggers) given() bool { return len(r.timer) > 0 || len(r.path) > 0 }

// lines are the settings the flags become, read as the loader reads a
// service's .timer and .path units, the notes printed to w. calendar is
// --on-calendar, which the timer's properties apply to.
func (r *runTriggers) lines(scripted bool, calendar, onActive string, wait bool, w io.Writer) ([]string, error) {
	switch {
	case onActive != "":
		return nil, usagef("run: --on-active cannot be combined with another timer or path option; " +
			"use --timer-property=OnActiveSec=DURATION")
	case wait:
		return nil, usagef("run: a timer or path option starts nothing now, so --wait and --collect have nothing to wait for")
	}
	timer := r.timer
	if calendar != "" {
		timer = append([]string{"OnCalendar=" + calendar}, timer...)
	}
	lines, warns, err := config.SystemdTriggerProperties(scripted, timer, r.path)
	if err != nil {
		return nil, usagef("run: %v", err)
	}
	for _, wn := range warns {
		fmt.Fprintf(w, "slinitctl: %s: %s\n", wn.Level, wn.Msg)
	}
	return lines, nil
}
