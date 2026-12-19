// status.go — collect + render the "timedatectl status" output.
//
// Three output flavors:
//   - text (default) — systemd-style two-column table
//   - show           — `show` subcommand, KEY=VALUE dump
//   - json           — machine-readable, systemd-compatible field names
//
// Data sources (all on-disk, no D-Bus):
//   - Local / Universal time: time.Now() with the running Local
//   - RTC time: /dev/rtc via RTC_RD_TIME (rtc.go)
//   - Time zone: readlink(/etc/localtime) → suffix under zoneinfo
//   - RTC-in-local: /etc/adjtime line 3
//   - NTP service: detectNTPService() walks known service names

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/sunlightlinux/slinit/pkg/timedate"
)

type statusFields struct {
	Timezone                string    `json:"Timezone,omitempty"`
	LocalTime               time.Time `json:"LocalTime,omitempty"`
	UniversalTime           time.Time `json:"UniversalTime,omitempty"`
	RTCTime                 time.Time `json:"RTCTime,omitzero"`
	RTCTimeValid            bool      `json:"-"`
	RTCInLocalTZ            bool      `json:"RTCInLocalTZ"`
	NTP                     string    `json:"NTP,omitempty"`
	NTPService              string    `json:"NTPService,omitempty"`
	NTPServiceRunning       bool      `json:"-"`
	CanNTP                  bool      `json:"CanNTP"`
	SystemClockSynchronized bool      `json:"SystemClockSynchronized"`
	NTPSynchronized         bool      `json:"NTPSynchronized"` // the same, under the name "show" has
}

func runStatus(out io.Writer, opts options, mode string) error {
	s := collectStatus()
	if opts.jsonMode != "" && opts.jsonMode != "off" {
		return renderJSON(out, s, opts.jsonMode)
	}
	if mode == "show" {
		return renderShow(out, s, opts)
	}
	return renderText(out, s)
}

func collectStatus() statusFields {
	var s statusFields
	now := time.Now()
	s.LocalTime = now.In(time.Local)
	s.UniversalTime = now.UTC()
	s.Timezone = timedate.CurrentZone()
	s.RTCInLocalTZ = timedate.RTCInLocal()
	if rt, err := timedate.ReadRTC(s.RTCInLocalTZ); err == nil && rt != nil {
		s.RTCTime = *rt
		s.RTCTimeValid = true
	}
	svc, running, known := detectNTPService()
	if svc != "" {
		s.NTPService = svc
		s.NTPServiceRunning = running
		s.CanNTP = true
		switch {
		case !known:
			// A user without access to the control socket: saying
			// "inactive" for a chronyd that runs was wrong.
			s.NTP = "unknown"
		case running:
			s.NTP = "active"
		default:
			s.NTP = "inactive"
		}
	} else {
		s.NTP = "n/a"
	}
	// What the kernel says, as timedated's NTPSynchronized and
	// systemd's timedatectl report it. It used to be "the NTP daemon
	// runs", which read "no" for any user who could not ask slinit, and
	// "yes" for a daemon that had not synchronized yet.
	s.SystemClockSynchronized = ntpSynchronized()
	s.NTPSynchronized = s.SystemClockSynchronized
	return s
}

// renderText mirrors systemd's two-column layout. Field widths match
// what timedatectl(1) uses so aligned diff-based tests / dashboards
// aren't broken by cosmetic drift.
func renderText(out io.Writer, s statusFields) error {
	tf := func(t time.Time) string {
		return t.Format("Mon 2006-01-02 15:04:05 MST")
	}
	fmt.Fprintf(out, "%25s: %s\n", "Local time", tf(s.LocalTime))
	fmt.Fprintf(out, "%25s: %s\n", "Universal time", tf(s.UniversalTime.In(time.UTC)))
	if s.RTCTimeValid {
		fmt.Fprintf(out, "%25s: %s\n", "RTC time",
			s.RTCTime.Format("Mon 2006-01-02 15:04:05"))
	} else {
		fmt.Fprintf(out, "%25s: %s\n", "RTC time", "n/a")
	}
	if s.Timezone != "" {
		_, offset := s.LocalTime.Zone()
		hrs := offset / 3600
		mins := (offset % 3600) / 60
		if mins < 0 {
			mins = -mins
		}
		fmt.Fprintf(out, "%25s: %s (%s, %+03d%02d)\n", "Time zone",
			s.Timezone, s.LocalTime.Format("MST"), hrs, mins)
	} else {
		fmt.Fprintf(out, "%25s: %s\n", "Time zone", "n/a")
	}
	fmt.Fprintf(out, "%25s: %s\n", "System clock synchronized", yesNo(s.SystemClockSynchronized))
	if s.NTPService != "" {
		fmt.Fprintf(out, "%25s: %s (%s)\n", "NTP service", s.NTPService, s.NTP)
	} else {
		fmt.Fprintf(out, "%25s: %s\n", "NTP service", "n/a")
	}
	fmt.Fprintf(out, "%25s: %s\n", "RTC in local TZ", yesNo(s.RTCInLocalTZ))
	return nil
}

// renderShow implements the `show` subcommand: KEY=VALUE lines with
// booleans as `yes`/`no` and timestamps as microseconds-since-epoch,
// matching systemd's D-Bus property dump. --property keeps only the
// properties named, in the dump's order; --value prints the values alone.
func renderShow(out io.Writer, s statusFields, opts options) error {
	show := func(name, value string) {
		if len(opts.property) > 0 && !slices.Contains(opts.property, name) {
			return
		}
		if !opts.value {
			value = name + "=" + value
		}
		fmt.Fprintln(out, value)
	}
	show("Timezone", s.Timezone)
	show("LocalRTC", yesNo(s.RTCInLocalTZ))
	show("CanNTP", yesNo(s.CanNTP))
	show("NTP", yesNo(s.NTPServiceRunning))
	show("NTPSynchronized", yesNo(s.SystemClockSynchronized))
	show("TimeUSec", strconv.FormatInt(s.LocalTime.UnixMicro(), 10))
	if s.RTCTimeValid {
		show("RTCTimeUSec", strconv.FormatInt(s.RTCTime.UnixMicro(), 10))
	}
	if s.NTPService != "" {
		show("NTPService", s.NTPService)
	}
	return nil
}

func renderJSON(out io.Writer, s statusFields, mode string) error {
	enc := json.NewEncoder(out)
	if mode == "pretty" {
		enc.SetIndent("", "    ")
	}
	return enc.Encode(s)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// ntpSynchronized is timedate.NTPSynchronized; a variable for tests.
var ntpSynchronized = timedate.NTPSynchronized
