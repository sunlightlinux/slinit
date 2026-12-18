package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

func boottimeEvent(bts int64) *journal.Event {
	return &journal.Event{
		Ts: 1766003600000000000, Mts: 5_123_456_000, Bts: bts,
		Msg: "m", SyslogIdentifier: "svc", Pid: 7, Hostname: "h",
		Prio: journal.PriorityInfo, Transport: journal.TransportStdout,
	}
}

// short-monotonic stops counting while the machine is suspended;
// short-boottime keeps counting.
func TestShortBoottimeShowsSuspend(t *testing.T) {
	e := boottimeEvent(3_605_123_456_000) // an hour suspended
	var mono, boot bytes.Buffer
	if err := render(&mono, fmtShortMonotonic, e, renderOpts{utc: true}); err != nil {
		t.Fatal(err)
	}
	if err := render(&boot, fmtShortBoottime, e, renderOpts{utc: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(mono.String(), "[    5.123456]") {
		t.Fatalf("short-monotonic: %q", mono.String())
	}
	if !strings.HasPrefix(boot.String(), "[ 3605.123456]") {
		t.Fatalf("short-boottime: %q", boot.String())
	}
}

// An entry without a boottime is not shown, and is not shown as 0.
func TestShortBoottimeSkipsUnknown(t *testing.T) {
	var buf bytes.Buffer
	if err := render(&buf, fmtShortBoottime, boottimeEvent(0), renderOpts{utc: true}); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("printed %q", buf.String())
	}
}

func TestBoottimeInExportJSONVerbose(t *testing.T) {
	for _, c := range []struct {
		f    outputFormat
		want string
	}{
		{fmtExport, "__BOOTTIME_TIMESTAMP=3605123456\n"},
		{fmtJSON, `"bts":3605123456000`},
		{fmtVerbose, "BTS_NSEC=3605123456000"},
	} {
		var with, without bytes.Buffer
		if err := render(&with, c.f, boottimeEvent(3_605_123_456_000), renderOpts{utc: true}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(with.String(), c.want) {
			t.Errorf("%s: %q lacks %q", c.f, with.String(), c.want)
		}
		if err := render(&without, c.f, boottimeEvent(0), renderOpts{utc: true}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(without.String()), "bts") || strings.Contains(without.String(), "BOOTTIME") {
			t.Errorf("%s: an entry without boottime prints one: %q", c.f, without.String())
		}
	}
}
