package main

import (
	"bytes"
	"regexp"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

func TestColorWanted(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want bool
	}{
		{map[string]string{"TERM": "linux"}, true},
		{map[string]string{"TERM": "dumb"}, false},
		{map[string]string{"TERM": ""}, false},
		{map[string]string{}, false},
		{map[string]string{"TERM": "linux", "NO_COLOR": ""}, false},
	} {
		if got := colorWanted(func(k string) (string, bool) { v, ok := c.env[k]; return v, ok }); got != c.want {
			t.Errorf("%v: %v", c.env, got)
		}
	}
}

func TestPaintMsg(t *testing.T) {
	re := regexp.MustCompile("disk")
	for _, c := range []struct {
		prio   journal.Priority
		re     *regexp.Regexp
		msg    string
		indent int
		want   string
	}{
		{journal.PriorityInfo, nil, "plain", 0, "plain"},
		{journal.PriorityEmergency, nil, "m", 0, colorErr + "m" + colorReset},
		{journal.PriorityWarning, nil, "m", 0, colorWarning + "m" + colorReset},
		{journal.PriorityNotice, nil, "", 0, ""},
		// Each line on its own, its indent and an empty one bare.
		{journal.PriorityDebug, nil, "a\n  b\n  ", 2, colorDebug + "a" + colorReset + "\n  " + colorDebug + "b" + colorReset + "\n  "},
		{journal.PriorityInfo, re, "a disk, disk", 0, "a " + colorErr + "disk" + colorReset + ", disk"},
		{journal.PriorityError, re, "a disk", 0, colorErr + "a " + colorReset + colorBold + "disk" + colorReset},
		{journal.PriorityInfo, regexp.MustCompile("x*"), "a", 0, "a"},
	} {
		if got := (renderOpts{color: true, grepRE: c.re}).paintMsg(c.prio, c.msg, c.indent); got != c.want {
			t.Errorf("%d %q: %q, want %q", c.prio, c.msg, got, c.want)
		}
	}
}

// Only the message is coloured, only when asked to, and never in a format
// a program reads.
func TestRenderColor(t *testing.T) {
	e := mkEvent()
	e.Prio, e.Msg = journal.PriorityError, "BOOM"
	for _, f := range validFormats {
		var plain, colored bytes.Buffer
		if err := render(&plain, f, e, buildRenderOpts(options{grep: "oo"})); err != nil {
			t.Fatal(err)
		}
		if err := render(&colored, f, e, buildRenderOpts(options{grep: "oo", color: true})); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(plain.Bytes(), []byte("\x1b")) {
			t.Errorf("%s: coloured unasked: %q", f, plain.String())
		}
		want := plain.String()
		switch f {
		case fmtJSON, fmtJSONPretty, fmtJSONSSE, fmtJSONSeq, fmtExport, fmtVerbose:
		default:
			want = string(bytes.Replace(plain.Bytes(), []byte("BOOM"),
				[]byte(colorErr+"B"+colorReset+colorBold+"OO"+colorReset+colorErr+"M"+colorReset), 1))
		}
		if colored.String() != want {
			t.Errorf("%s: %q, want %q", f, colored.String(), want)
		}
	}
}
