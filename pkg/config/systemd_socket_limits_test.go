package config

import (
	"strings"
	"testing"
)

// The rate limits, FlushPending=, RemoveOnStop= and DeferTrigger= of a
// socket unit were left out without a word. They are reported when they say
// something slinit does not do, and only then.
func TestSocketSettingsLeftOutAreReported(t *testing.T) {
	const accept = "Accept=yes\n"
	for _, tc := range []struct {
		name, socket string
		want         []string // one warning has each, in order; none for nil
		level        string
	}{
		{name: "none set", socket: ""},
		{name: "the defaults", socket: "TriggerLimitIntervalSec=2s\nTriggerLimitBurst=20\nPollLimitIntervalSec=2000ms\nPollLimitBurst=15\n" +
			"FlushPending=no\nRemoveOnStop=no\nDeferTrigger=no\n"},
		{name: "the defaults of Accept=yes", socket: accept + "TriggerLimitBurst=200\nPollLimitBurst=150\n"},
		{name: "reset", socket: "TriggerLimitBurst=5\nTriggerLimitBurst=\nFlushPending=yes\nFlushPending=no\n"},
		{name: "the limits, in one note", socket: "PollLimitBurst=0\nTriggerLimitBurst=5\nTriggerLimitIntervalSec=1min\n", level: "NOTE",
			want: []string{"TriggerLimitIntervalSec=1min TriggerLimitBurst=5 PollLimitBurst=0 not carried: the service is started with its sockets"}},
		{name: "the limits of Accept=yes", socket: accept + "TriggerLimitBurst=20\n", level: "NOTE",
			want: []string{"TriggerLimitBurst=20 not carried: slinit-inetd"}},
		{name: "no number", socket: "TriggerLimitBurst=many\nPollLimitIntervalSec=soon\n", level: "WARN",
			want: []string{"TriggerLimitBurst=many is no number", "PollLimitIntervalSec=soon is no time span"}},
		{name: "FlushPending", socket: "FlushPending=yes\n", level: "WARN", want: []string{"FlushPending=yes not carried"}},
		{name: "FlushPending with Accept=yes does nothing", socket: accept + "FlushPending=yes\n"},
		{name: "RemoveOnStop of a socket is what slinit does", socket: "RemoveOnStop=yes\n"},
		{name: "RemoveOnStop of a FIFO", socket: "ListenFIFO=/run/f\nRemoveOnStop=yes\n", level: "NOTE",
			want: []string{"RemoveOnStop=yes not carried for the FIFO /run/f"}},
		{name: "DeferTrigger", socket: "DeferTrigger=patient\nDeferTriggerMaxSec=5\n", level: "NOTE", want: []string{"DeferTrigger=patient not carried"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/a\n"+tc.socket)
			cfg := &SystemdConfig{svcName: "foo", acceptTmpl: strings.Contains(tc.socket, accept)}
			s, warns := readSystemdSocket(cfg, dir+"/foo.socket", "foo.socket", []string{dir})
			if s == nil {
				t.Fatalf("not read: %v", warns)
			}
			var got []SystemdWarning
			for _, w := range warns {
				if !strings.Contains(w.Msg, "read: the service is started with its sockets") {
					got = append(got, w)
				}
			}
			if len(got) != len(tc.want) {
				t.Fatalf("%v, want %d", got, len(tc.want))
			}
			for i, w := range got {
				if w.Level != tc.level || !strings.Contains(w.Msg, tc.want[i]) {
					t.Errorf("%v, want a %s with %q", w, tc.level, tc.want[i])
				}
			}
		})
	}
}
