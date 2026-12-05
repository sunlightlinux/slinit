package config

import (
	"strings"
	"testing"
)

// An ioprio the loader cannot read is warned about and left out. It used
// to load in silence: "be:9" ran at level 0, the highest of its class,
// and an unknown class set nothing. It is not an error, because such a
// file loaded before.
func TestIOPrioUnreadableIsWarnedAndLeftOut(t *testing.T) {
	old := OnIgnoredSetting
	t.Cleanup(func() { OnIgnoredSetting = old })
	var got []string
	OnIgnoredSetting = func(svc, setting, value, reason string) {
		got = append(got, svc+" "+setting+" "+value+": "+reason)
	}

	for _, v := range []string{"rt:9", "realtime:high", "be:-1", "fast", "5", "be:"} {
		got = nil
		desc, err := Parse(strings.NewReader("type = internal\nioprio = "+v+"\n"), "x", "x")
		if err != nil {
			t.Errorf("ioprio = %s: the description no longer loads: %v", v, err)
			continue
		}
		if desc.IOPrio != "" {
			class, level := parseIOPrio(desc.IOPrio)
			t.Errorf("ioprio = %s kept (the loader would apply class %d level %d)", v, class, level)
		}
		if len(got) != 1 || !strings.HasPrefix(got[0], "x ioprio "+v+": ") {
			t.Errorf("ioprio = %s: warnings %q, want one naming the service, setting and value", v, got)
		}
	}

	for _, v := range []string{"rt:0", "be:7", "idle", "best-effort:4", "2", "none", "BE:4", " be : 3 "} {
		got = nil
		desc, err := Parse(strings.NewReader("type = internal\nioprio = "+v+"\n"), "x", "x")
		if err != nil {
			t.Fatalf("ioprio = %s refused: %v", v, err)
		}
		if desc.IOPrio == "" || len(got) != 0 {
			t.Errorf("ioprio = %s: kept %q, warnings %q; want it kept with no warning", v, desc.IOPrio, got)
		}
	}

	// A bad value leaves an earlier good one alone, and warns with no
	// hook set without a crash.
	desc, err := Parse(strings.NewReader("type = internal\nioprio = idle\nioprio = be:9\n"), "x", "x")
	if err != nil || desc.IOPrio != "idle" {
		t.Errorf("good then bad: IOPrio %q, err %v; want idle", desc.IOPrio, err)
	}
	OnIgnoredSetting = nil
	if _, err := Parse(strings.NewReader("type = internal\nioprio = be:9\n"), "x", "x"); err != nil {
		t.Errorf("no hook: %v", err)
	}
}
