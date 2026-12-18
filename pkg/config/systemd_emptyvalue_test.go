package config

import (
	"testing"
)

// What an empty value in a drop-in does to the one in the unit is up to
// the directive: some go back to the default, others systemd ignores with
// a warning, and the value before stays (src/core/load-fragment.c).
func TestSystemdEmptyValueAfterOne(t *testing.T) {
	none, _ := convertServiceLines(t, "")
	for _, tc := range []struct {
		key, val string
		resets   bool
	}{
		{"RebootArgument", "recovery", true},
		{"KillMode", "process", true},
		{"Restart", "always", false},
		{"Restart", "on-success", false},
		{"KeyringMode", "private", false},
		{"NotifyAccess", "all", false},
		{"OOMPolicy", "kill", false},
		{"TimeoutStartFailureMode", "abort", false},
	} {
		one, ok := convertServiceLines(t, tc.key+"="+tc.val+"\n")
		if !ok || one == none {
			t.Fatalf("%s=%s alone: %v\n%s", tc.key, tc.val, ok, one)
		}
		want := one
		if tc.resets {
			want = none
		}
		got, _ := convertServiceLines(t, tc.key+"="+tc.val+"\n"+tc.key+"=\n")
		if got != want {
			t.Errorf("%s=%s, then %s= with nothing:\n%s\nwant:\n%s", tc.key, tc.val, tc.key, got, want)
		}
		if tc.resets {
			continue
		}
		// On its own it changes nothing either, and is reported.
		desc, warns := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+tc.key+"=\n")
		if desc == nil || !lcWarned(warns, "WARN", tc.key+"=") {
			t.Errorf("%s= with nothing: no warning, %v", tc.key, warns)
		}
		if got, _ := convertServiceLines(t, tc.key+"=\n"); got != none {
			t.Errorf("%s= with nothing, alone:\n%s\nwant:\n%s", tc.key, got, none)
		}
	}
}

// A Restart= systemd does not know is ignored, not taken for on-failure.
func TestSystemdUnknownRestartIgnored(t *testing.T) {
	for lines, want := range map[string]string{
		"Restart=sometimes\n":                   "",
		"Restart=on-abort\nRestart=sometimes\n": "Restart=on-abort\n",
		"Restart=no\nRestart=sometimes\n":       "Restart=no\n",
	} {
		got, _ := convertServiceLines(t, lines)
		if w, _ := convertServiceLines(t, want); got != w {
			t.Errorf("%q gives:\n%s\nwant:\n%s", lines, got, w)
		}
	}
}

// BindPaths= and BindReadOnlyPaths= are one list to systemd, which either
// of them empties.
func TestSystemdEmptyBindPathsResetsBoth(t *testing.T) {
	none, _ := convertServiceLines(t, "")
	for _, key := range []string{"BindPaths", "BindReadOnlyPaths"} {
		got, _ := convertServiceLines(t, "BindPaths=/etc:/x\nBindReadOnlyPaths=/usr:/y\n"+key+"=\n")
		if got != none {
			t.Errorf("after an empty %s=:\n%s", key, got)
		}
	}
}
