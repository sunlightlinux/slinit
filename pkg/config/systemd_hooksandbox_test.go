package config

import "testing"

// A hook of a confined unit runs outside the sandbox: that is said.
func TestSystemdHooksUnconfinedWarned(t *testing.T) {
	for unit, want := range map[string]string{
		"ExecStartPre=/bin/a\nProtectSystem=strict\n":                                "ExecStartPre= not confined",
		"ExecStartPost=/bin/a\nNoNewPrivileges=yes\n":                                "ExecStartPost= not confined",
		"ExecStartPre=/bin/a\nExecStopPost=/bin/a\nCapabilityBoundingSet=CAP_KILL\n": "ExecStartPre= and ExecStopPost= not confined",
		"ExecStartPre=/bin/a\nUser=nobody\n":                                         "",
		"ExecStartPre=+/bin/a\nExecStopPost=+/bin/a\nPrivateTmp=yes\n":               "",
		"ExecStop=/bin/a\nPrivateTmp=yes\n":                                          "", // confined
		"Type=oneshot\nExecStartPre=/bin/a\nPrivateTmp=yes\n":                        "", // run from the command
	} {
		_, warns := sockConvert(t, t.TempDir(), "[Service]\nExecStart=/bin/x\n"+unit)
		if got := sockWarned(warns, "not confined: slinit runs"); got != (want != "") || got && !sockWarned(warns, want) {
			t.Errorf("%q: want %q: %v", unit, want, warns)
		}
	}
}
