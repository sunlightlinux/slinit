package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// The pid that a line of /dev/kmsg names is shown by each format that shows
// one, and the kernel's own knowledge of the pid goes before it.
func TestSyslogPIDShown(t *testing.T) {
	for _, f := range []outputFormat{fmtShort, fmtShortISO, fmtWithUnit} {
		e := &journal.Event{Ts: 1e18, Unit: "kernel", Transport: journal.TransportKernel, SyslogIdentifier: "udevd",
			Msg: "m", Fields: map[string]string{journal.SyslogPIDField: "312"}}
		for pid, want := range map[int]string{0: "udevd[312]: m", 77: "udevd[77]: m"} {
			e.Pid = pid
			var out bytes.Buffer
			if err := render(&out, f, e, renderOpts{}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s, pid %d: %q, want %q", f, pid, out.String(), want)
			}
		}
	}
}
