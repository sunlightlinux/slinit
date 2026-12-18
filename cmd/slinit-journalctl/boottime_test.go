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

func kernelEvent(mts, bts int64, fields map[string]string) *journal.Event {
	e := boottimeEvent(bts)
	e.Mts, e.Ts = mts, 1766003600000000000
	e.Transport, e.Fields = journal.TransportKernel, fields
	return e
}

// The boot's backlog is read at start-up: its entries carry that time,
// and the kernel's own timestamp tells when each was logged.
func TestKernelBacklogShownWhenLogged(t *testing.T) {
	const s = int64(1e9)
	e := kernelEvent(40*s, 40*s, map[string]string{
		journal.SourceMonotonicField: "5140900", journal.SourceBoottimeField: "5140900",
	})
	var buf bytes.Buffer
	if err := render(&buf, fmtShortMonotonic, e, renderOpts{utc: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(buf.String(), "[    5.140900]") {
		t.Fatalf("short-monotonic: %q", buf.String())
	}
	buf.Reset()
	if err := render(&buf, fmtShortUnix, e, renderOpts{utc: true}); err != nil {
		t.Fatal(err)
	}
	// 40 s - 5.1409 s before the read: 1766003600 - 34.859100
	if !strings.HasPrefix(buf.String(), "1766003565.140900 ") {
		t.Fatalf("short-unix: %q", buf.String())
	}
	if e.Mts != 40*s {
		t.Fatal("the stored event was changed")
	}
}

// After a suspend the kernel's clock is in one of the two clocks; the
// other is the entry's own, moved by the difference in the known one.
func TestKernelSourceMappedAfterSuspend(t *testing.T) {
	const s = int64(1e9)
	// read at mono 10000 s, boot 13600 s; logged 10 s before.
	e := kernelEvent(10000*s, 13600*s, map[string]string{journal.SourceBoottimeField: "13590000000"})
	d := displayEvent(e)
	if d.Bts != 13590*s || d.Mts != 9990*s || d.Ts != e.Ts-10*s {
		t.Fatalf("boot-clock source: Ts %d Mts %d Bts %d", e.Ts-d.Ts, d.Mts, d.Bts)
	}
	e = kernelEvent(10000*s, 13600*s, map[string]string{journal.SourceMonotonicField: "9990000000"})
	d = displayEvent(e)
	if d.Mts != 9990*s || d.Bts != 13590*s || d.Ts != e.Ts-10*s {
		t.Fatalf("mono-clock source: Ts %d Mts %d Bts %d", e.Ts-d.Ts, d.Mts, d.Bts)
	}
}

// What a sender sets itself is not the kernel's word, and an entry
// without a boottime predates the field.
func TestDisplayEventIgnoresOtherEntries(t *testing.T) {
	f := map[string]string{journal.SourceMonotonicField: "1000000"}
	e := kernelEvent(40e9, 40e9, f)
	e.Transport = journal.TransportNative
	if displayEvent(e) != e {
		t.Fatal("a native entry's field was honoured")
	}
	e = kernelEvent(40e9, 0, f)
	if displayEvent(e) != e {
		t.Fatal("an entry without boottime was changed")
	}
	// Out of range: later than it was read, or before the clock began.
	e = kernelEvent(40e9, 40e9, map[string]string{journal.SourceBoottimeField: "99000000000"})
	if d := displayEvent(e); d.Ts != e.Ts || d.Mts != e.Mts {
		t.Fatalf("a source later than the read was used: %+v", d)
	}
}
