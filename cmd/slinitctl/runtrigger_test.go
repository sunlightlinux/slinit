package main

import (
	"io"
	"slices"
	"strings"
	"testing"
)

// parseTriggers gives args to take as cmdRun does.
func parseTriggers(args ...string) (r runTriggers, err error) {
	for i := 0; i < len(args); i++ {
		ok, err := r.take(args[i], func(flag string) (string, error) {
			if i++; i >= len(args) {
				return "", usagef("run: %s requires a value", flag)
			}
			return args[i], nil
		})
		if err != nil {
			return r, err
		}
		if !ok {
			return r, usagef("not taken: %s", args[i])
		}
	}
	return r, nil
}

// systemd-run's timer and path options become the settings the loader makes
// of a .timer and a .path unit with the same lines.
func TestRunTriggerLines(t *testing.T) {
	for _, tc := range []struct {
		args     []string
		calendar string
		scripted bool
		want     []string
	}{
		{args: []string{"--on-boot=5min", "--on-unit-active", "1h"},
			want: []string{"start-on-boot-sec = 5m0s", "start-on-unit-active-sec = 1h0m0s", "manual = yes"}},
		{args: []string{"--on-startup", "10", "--on-unit-inactive=30s", "--on-clock-change", "--on-timezone-change"},
			want: []string{"start-on-boot-sec = 10s", "start-on-unit-inactive-sec = 30s", "start-on-clock-change = yes",
				"start-on-timezone-change = yes", "manual = yes"}},
		{args: []string{"--timer-property=RandomizedDelaySec=10min", "--timer-property", "Persistent=yes", "--timer-property=AccuracySec=1s"},
			calendar: "daily",
			want:     []string{"start-on-calendar = daily", "start-on-calendar-persistent = yes", "start-on-calendar-randomized-delay = 10m0s", "manual = yes"}},
		{args: []string{"--path-property=PathChanged=/etc/foo", "--path-property=PathChanged=/etc/bar", "--path-property=PathExistsGlob=/run/x*"},
			want: []string{"start-on-path-changed = /etc/foo", "start-on-path-changed += /etc/bar", "start-on-path-exists-glob = /run/x*", "manual = yes"}},
		// A job that a changed path is to run each time.
		{args: []string{"--path-property=PathModified=/etc/foo"}, scripted: true,
			want: []string{"start-on-path-modified = /etc/foo", "start-on-path-rerun = yes", "manual = yes"}},
		{args: []string{"--path-property=PathExists=/run/go", "--on-boot=1h"},
			want: []string{"start-on-boot-sec = 1h0m0s", "start-on-path-exists = /run/go", "manual = yes"}},
	} {
		r, err := parseTriggers(tc.args...)
		if err != nil {
			t.Errorf("%q: %v", tc.args, err)
			continue
		}
		got, err := r.lines(tc.scripted, tc.calendar, "", false, io.Discard)
		slices.Sort(got)
		slices.Sort(tc.want)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%q:\n%q, %v\nwant\n%q", tc.args, got, err, tc.want)
		}
	}
}

func TestRunTriggerRefusals(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		active string
		wait   bool
		want   string
	}{
		{args: []string{"--on-boot"}, want: "requires a value"},
		{args: []string{"--on-boot="}, want: "needs a time span"},
		{args: []string{"--on-boot=soon"}, want: "no time span"},
		{args: []string{"--on-boot=5\nUnit=x"}, want: "line break"},
		{args: []string{"--timer-property=OnBootSex=5"}, want: "unknown"},
		{args: []string{"--timer-property=RandomizedDelaySec=5"}, want: "no time"},
		{args: []string{"--timer-property=Persistent"}, want: "NAME=VALUE"},
		{args: []string{"--timer-property=Unit=x.service"}, want: "the one that is run"},
		{args: []string{"--path-property=PathChanged=etc"}, want: "not an absolute path"},
		{args: []string{"--path-property=MakeDirectory=yes"}, want: "no time, and no path"},
		{args: []string{"--on-boot=5", "--path-property=MakeDirectory=yes"}, want: "no time, and no path"},
		{args: []string{"--on-boot=5"}, wait: true, want: "nothing to wait for"},
		{args: []string{"--on-boot=5"}, active: "5", want: "OnActiveSec"},
	} {
		r, err := parseTriggers(tc.args...)
		if err == nil {
			_, err = r.lines(false, "", tc.active, tc.wait, io.Discard)
		}
		if _, ok := err.(usageError); !ok || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: %v, want a usage error with %q", tc.args, err, tc.want)
		}
	}
}
