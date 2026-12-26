package config

import (
	"fmt"
	"slices"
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
// not do (RemainAfterElapse=no) is reported; WakeSystem= is
// start-on-calendar-wake. Every
// OnCalendar= is carried (start-on-calendar, then += for the rest), and
// OnActiveSec= and OnUnitInactiveSec= are start-on-active-sec and
// start-on-unit-inactive-sec.
//
// AccuracySec= is read and has nothing to carry: systemd may start the
// service anywhere from the time named to AccuracySec= later, to
// coalesce wake-ups; slinit starts it at the time itself, which is in
// that window whatever its width. DeferReactivation=yes is what slinit
// does anyway: a time that comes while the job still runs is not
// started, and the next is the expression's next.

var sdTimerNotCarried = map[string]bool{
	"RemainAfterElapse": true,
}

// sdTimerWhy says, for the keys of sdTimerNotCarried, what is left out.
var sdTimerWhy = map[string]string{
	"RemainAfterElapse": "slinit has no timer unit to unload once its last time has passed; " +
		"its calendar stays with the service",
}

// sdTimerOnByDefault are the booleans of sdTimerNotCarried whose
// default is on, as slinit behaves: set to yes, nothing is left out.
var sdTimerOnByDefault = map[string]bool{"RemainAfterElapse": true}

var sdTimerMonotonic = map[string]bool{
	"OnActiveSec": true, "OnBootSec": true, "OnStartupSec": true, "OnUnitActiveSec": true, "OnUnitInactiveSec": true,
}

// sdTimerRead are the [Timer] keys applySystemdTimer carries or reports
// by a case of its own. With sdTimerNotCarried and sdTimerMonotonic they
// are every key systemd's [Timer] has (TestEveryTriggerDirectiveIsClassified).
var sdTimerRead = map[string]bool{
	"OnCalendar": true, "Persistent": true, "RandomizedDelaySec": true, "Unit": true,
	"FixedRandomDelay": true, "RandomizedOffsetSec": true, "OnClockChange": true, "OnTimezoneChange": true,
	"AccuracySec": true, "DeferReactivation": true, "WakeSystem": true,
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
	delay, offset := "", ""
	fixed, onClock, onZone, wake := false, false, false, false
	var activeSec, inactiveSec time.Duration
	var bootSec, onActiveSec []time.Duration
	// span is the setting after a line: cur when it is no time span.
	span := func(key, val, cur string) string {
		us, ok := sdTimespanUsec(val)
		switch {
		case !ok:
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s is no time span; ignored", name, key, val)})
			return cur
		case us == 0:
			return ""
		}
		return usecDuration(us).String()
	}
	flag := func(dst *bool, key, val string) { warns = append(warns, setBool(dst, name, key, val)...) }
	for _, kv := range tu.keys {
		key, val := kv[0], kv[1]
		switch {
		case (key == "OnCalendar" || sdTimerMonotonic[key]) && val == "":
			// An empty one resets the timer's list, calendar and
			// monotonic times alike.
			cals, bootSec, activeSec, onActiveSec, inactiveSec = nil, nil, 0, nil, 0
		case key == "OnCalendar":
			cals = append(cals, val)
		case key == "OnBootSec" || key == "OnStartupSec" || key == "OnUnitActiveSec" ||
			key == "OnActiveSec" || key == "OnUnitInactiveSec":
			// OnStartupSec= counts from the manager's start, which
			// for PID 1 is the boot: start-on-boot-sec.
			us, ok := sdTimespanUsec(val)
			if !ok {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s is no time span; ignored", name, key, val)})
				break
			}
			// Several OnBootSec= or OnActiveSec= elapse once each. Of
			// several intervals the shortest alone ever does: the start
			// it makes is what the others count from again.
			// 0 elapses at once: a millisecond for the boot time, as 0
			// means unset in slinit. An interval after each start
			// below a second would rerun a job without pause: a
			// second at least.
			v := max(usecDuration(us), time.Millisecond)
			switch key {
			case "OnUnitActiveSec", "OnUnitInactiveSec":
				d := &activeSec
				if key == "OnUnitInactiveSec" {
					d = &inactiveSec
				}
				if v = max(v, time.Second); *d == 0 || v < *d {
					*d = v
				}
			case "OnActiveSec":
				onActiveSec = append(onActiveSec, v)
			default:
				bootSec = append(bootSec, v)
			}
		case key == "Persistent":
			flag(&persistent, key, val)
		case key == "RandomizedDelaySec":
			delay = span(key, val, delay)
		case key == "RandomizedOffsetSec":
			offset = span(key, val, offset)
		case key == "AccuracySec":
			span(key, val, "") // checked; nothing to carry (above)
		case key == "FixedRandomDelay":
			flag(&fixed, key, val)
		case key == "OnClockChange":
			flag(&onClock, key, val)
		case key == "OnTimezoneChange":
			flag(&onZone, key, val)
		case key == "WakeSystem":
			flag(&wake, key, val)
		case key == "DeferReactivation":
			// yes is what slinit does (above); no, systemd's default,
			// starts at once a time that came while the job ran.
		case key == "Unit":
			other, w := cfg.triggersOther(name, key, val)
			if other != "" {
				return []SystemdWarning{{"WARN", notItsNamesake(name, other)}}
			}
			warns = append(warns, w...)
		case sdTimerNotCarried[key]:
			if sdTimerOnByDefault[key] && truthy(val) {
				break // on, as without it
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
	// One slinit cannot read is left out, with the others kept.
	readable := cals[:0:0]
	for _, c := range cals {
		if _, err := service.ParseCalendar(c); err != nil {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
				"%s: OnCalendar=%s is no calendar expression slinit reads (%v) — not carried", name, c, err)})
			continue
		}
		readable = append(readable, c)
	}
	cals = readable
	if len(cals) == 0 && len(bootSec) == 0 && activeSec == 0 && len(onActiveSec) == 0 && inactiveSec == 0 && !onClock && !onZone {
		return warns
	}
	var what []string
	if len(cals) > 0 {
		cfg.setMapped("start-on-calendar", cals[0])
		for _, c := range cals[1:] {
			cfg.mapped = append(cfg.mapped, kvPair{"start-on-calendar+", c})
		}
		if persistent {
			cfg.setMapped("start-on-calendar-persistent", "yes")
		}
		if wake {
			cfg.setMapped("start-on-calendar-wake", "yes")
		}
		what = append(what, "OnCalendar="+strings.Join(cals, ", OnCalendar="))
		if offset != "" {
			cfg.setMapped("start-on-calendar-randomized-offset", offset)
		}
	} else if offset != "" {
		warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf(
			"%s: RandomizedOffsetSec=%s moves calendar times only, and there is none", name, offset)})
	}
	times := func(setting string, all []time.Duration) {
		slices.Sort(all)
		for i, d := range slices.Compact(all) {
			if i == 0 {
				cfg.setMapped(setting, d.String())
				what = append(what, setting+" = "+d.String())
				continue
			}
			cfg.mapped = append(cfg.mapped, kvPair{setting + "+", d.String()})
			what = append(what, setting+" += "+d.String())
		}
	}
	times("start-on-boot-sec", bootSec)
	if activeSec > 0 {
		cfg.setMapped("start-on-unit-active-sec", activeSec.String())
		what = append(what, "start-on-unit-active-sec = "+activeSec.String())
	}
	times("start-on-active-sec", onActiveSec)
	if wake && len(bootSec)+len(onActiveSec) > 0 || wake && activeSec+inactiveSec > 0 {
		warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s: WakeSystem=yes wakes the machine for its OnCalendar= times alone: "+
			"slinit's other times stand still while it is suspended", name)})
	}
	if inactiveSec > 0 {
		cfg.setMapped("start-on-unit-inactive-sec", inactiveSec.String())
		what = append(what, "start-on-unit-inactive-sec = "+inactiveSec.String())
	}
	if onClock {
		cfg.setMapped("start-on-clock-change", "yes")
		what = append(what, "a clock change")
	}
	if onZone {
		cfg.setMapped("start-on-timezone-change", "yes")
		what = append(what, "a time zone change")
	}
	if delay != "" {
		cfg.setMapped("start-on-calendar-randomized-delay", delay)
		if fixed {
			cfg.setMapped("start-on-calendar-fixed-random-delay", "yes")
		}
	}
	if cfg.remainAfterExit && cfg.svcType == "scripted" {
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
			"%s: RemainAfterExit=yes with a timer: systemd does not start a unit that is still active, so it runs once per "+
				"activation; slinit's scripted service stays started after its command and every timer setting runs it again "+
				"at each elapse (a stop in between is not needed)", name)})
	}
	return append(warns, finishTriggerUnit(cfg, tu, "at "+strings.Join(what, ", "))...)
}

// usecDuration is us microseconds as a Duration, saturating where a
// Duration runs out (292 years) instead of wrapping to a negative one, so
// that a span of centuries is a long wait and not "at once".
func usecDuration(us uint64) time.Duration {
	if us > uint64(maxConfigDuration/time.Microsecond) {
		return maxConfigDuration
	}
	return time.Duration(us) * time.Microsecond
}
