package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A service's .timer unit.
//
// systemd starts foo.service at the times foo.timer names. slinit has
// that as an activation directive on the service, start-on-calendar
// (a oneshot finished since the last time is run again), so the loader
// reads foo.timer with foo.service, as it reads foo.socket
// (systemd_socket.go): OnCalendar= becomes start-on-calendar, and the
// service gets manual = yes, so that being loaded as a dependency (from
// an enable) starts nothing and the calendar alone runs it, as the
// timer alone runs a timer-activated unit; not when its [Install] has
// it wanted by a target, as systemd then starts it at boot as well. What slinit's calendar does
// not do (more than one OnCalendar=, Persistent=, RandomizedDelaySec=,
// the monotonic OnBootSec=/OnUnitActiveSec= family) is reported.

var sdTimerNotCarried = map[string]bool{
	"FixedRandomDelay": true, "AccuracySec": true,
	"WakeSystem": true, "RemainAfterElapse": true, "OnClockChange": true, "OnTimezoneChange": true,
	"RandomizedOffsetSec": true, "DeferReactivation": true,
}

// sdTimerWhy says, for the keys of sdTimerNotCarried that have a
// reason worth giving, why leaving them out changes less than it seems.
var sdTimerWhy = map[string]string{
	"AccuracySec": "slinit starts the service at the time itself, where systemd may start it up to AccuracySec= later " +
		"to coalesce wake-ups",
	"OnClockChange": "slinit arms its calendar again when the wall clock is set, as systemd does, " +
		"but does not start the service then",
	"OnTimezoneChange": "slinit arms its calendar again when the time zone changes, as systemd does, " +
		"but does not start the service then",
}

// sdTimerOffByDefault are the booleans of sdTimerNotCarried whose
// default is off: set to no, nothing is left out.
var sdTimerOffByDefault = map[string]bool{
	"OnClockChange": true, "OnTimezoneChange": true, "WakeSystem": true,
	"FixedRandomDelay": true, "DeferReactivation": true,
}

var sdTimerMonotonic = map[string]bool{
	"OnActiveSec": true, "OnBootSec": true, "OnStartupSec": true, "OnUnitActiveSec": true, "OnUnitInactiveSec": true,
}

// sdTimerRead are the [Timer] keys applySystemdTimer carries or reports
// by a case of its own. With sdTimerNotCarried and sdTimerMonotonic they
// are every key systemd's [Timer] has (TestEveryTriggerDirectiveIsClassified).
var sdTimerRead = map[string]bool{
	"OnCalendar": true, "Persistent": true, "RandomizedDelaySec": true, "Unit": true,
}

// applySystemdTimer maps the service's foo.timer onto start-on-calendar.
func applySystemdTimer(cfg *SystemdConfig, unitDirs []string) []SystemdWarning {
	tu, ok, warns := readTriggerUnit(cfg, unitDirs, ".timer", "Timer")
	if !ok {
		return warns
	}
	name := tu.name
	var cals []string
	persistent := false
	delay := ""
	var bootSec, activeSec time.Duration
	for _, kv := range tu.keys {
		key, val := kv[0], kv[1]
		switch {
		case (key == "OnCalendar" || sdTimerMonotonic[key]) && val == "":
			// An empty one resets the timer's list, calendar and
			// monotonic times alike.
			cals, bootSec, activeSec = nil, 0, 0
		case key == "OnCalendar":
			cals = append(cals, val)
		case key == "OnBootSec" || key == "OnStartupSec" || key == "OnUnitActiveSec":
			// OnStartupSec= counts from the manager's start, which
			// for PID 1 is the boot: start-on-boot-sec.
			us, ok := sdTimespanUsec(val)
			if !ok {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s is no time span; ignored", name, key, val)})
				break
			}
			d := &bootSec
			if key == "OnUnitActiveSec" {
				d = &activeSec
			}
			// Several: the earliest elapses first; slinit keeps one.
			// 0 elapses at once: a millisecond for the boot time, as 0
			// means unset in slinit. An interval after each start
			// below a second would rerun a job without pause: a
			// second at least.
			v := max(time.Duration(us)*time.Microsecond, time.Millisecond)
			if key == "OnUnitActiveSec" {
				v = max(v, time.Second)
			}
			if *d == 0 || v < *d {
				*d = v
			}
		case key == "Persistent":
			persistent = truthy(val)
		case key == "RandomizedDelaySec":
			delay = ""
			if us, ok := sdTimespanUsec(val); ok && us > 0 {
				delay = (time.Duration(us) * time.Microsecond).String()
			} else if !ok {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: RandomizedDelaySec=%s is no time span; ignored", name, val)})
			}
		case key == "Unit":
			if strings.TrimSuffix(val, ".service") != cfg.svcName {
				return []SystemdWarning{{"NOTE", fmt.Sprintf("%s starts %s, not this service: not read", name, val)}}
			}
		case sdTimerMonotonic[key]:
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
				"%s: %s=%s not carried: slinit's timers count from the boot and from the service's last start only", name, key, val)})
		case sdTimerNotCarried[key]:
			if sdTimerOffByDefault[key] && !truthy(val) {
				break // off, as without it
			}
			if val != "" {
				msg := fmt.Sprintf("%s: %s=%s not carried", name, key, val)
				if why := sdTimerWhy[key]; why != "" {
					msg += ": " + why
				}
				warns = append(warns, SystemdWarning{"NOTE", msg})
			}
		default:
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: [Timer] %s= is unknown; ignored", name, key)})
		}
	}
	if len(cals) > 0 {
		if _, err := service.ParseCalendar(cals[0]); err != nil {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
				"%s: OnCalendar=%s is no calendar expression slinit reads (%v) — not carried", name, cals[0], err)})
			cals = nil
		}
	}
	if len(cals) == 0 && bootSec == 0 && activeSec == 0 {
		return warns
	}
	var what []string
	if len(cals) > 0 {
		if len(cals) > 1 {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
				"%s: slinit's start-on-calendar takes one expression, so OnCalendar=%s is kept and %s not carried",
				name, cals[0], strings.Join(cals[1:], ", "))})
		}
		cfg.setMapped("start-on-calendar", cals[0])
		if persistent {
			cfg.setMapped("start-on-calendar-persistent", "yes")
		}
		what = append(what, "OnCalendar="+cals[0])
	}
	if bootSec > 0 {
		cfg.setMapped("start-on-boot-sec", bootSec.String())
		what = append(what, "start-on-boot-sec = "+bootSec.String())
	}
	if activeSec > 0 {
		cfg.setMapped("start-on-unit-active-sec", activeSec.String())
		what = append(what, "start-on-unit-active-sec = "+activeSec.String())
	}
	if delay != "" {
		cfg.setMapped("start-on-calendar-randomized-delay", delay)
	}
	return append(warns, finishTriggerUnit(cfg, tu, "at "+strings.Join(what, ", "))...)
}
