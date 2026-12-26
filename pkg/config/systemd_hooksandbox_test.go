package config

import "testing"

// A start or finish hook of a confined unit is confined too, but for one
// that systemd runs outside the sandbox. What slinit cannot confine it by is
// said.
func TestSystemdHooksConfined(t *testing.T) {
	for _, tc := range []struct {
		unit    string
		sandbox bool
		warn    string // of a hook not confined
	}{
		{"ExecStartPre=/bin/a\nProtectSystem=strict\n", true, ""},
		{"ExecStartPost=/bin/a\nNoNewPrivileges=yes\n", true, ""},
		{"ExecStopPost=/bin/a\nCapabilityBoundingSet=CAP_KILL\n", true, ""},
		{"ExecStartPre=/bin/a\nUser=nobody\n", false, ""},
		{"ExecStartPre=+/bin/a\nExecStopPost=+/bin/a\nPrivateTmp=yes\n", false, ""},
		{"ExecStartPre=+/bin/a\nExecStopPost=/bin/a\nPrivateTmp=yes\n", true, ""},
		{"ExecStartPre=!/bin/a\nPrivateTmp=yes\n", false, "ExecStartPre= not confined"},
		{"ExecStopPost=+/bin/a\nExecStopPost=!/bin/b\nPrivateTmp=yes\n", false, "ExecStopPost= not confined"},
		{"ExecStopPost=+/bin/a\nExecStopPost=+/bin/b\nPrivateTmp=yes\n", false, ""},
		{"ExecStop=/bin/a\nPrivateTmp=yes\n", false, ""},                   // confined
		{"Type=oneshot\nExecStartPre=/bin/a\nPrivateTmp=yes\n", false, ""}, // run from the command
		{"ExecStartPre=/bin/a\nIPAddressDeny=any\n", true, "ip-address-deny not applied"},
	} {
		desc, warns := sockConvert(t, t.TempDir(), "[Service]\nExecStart=/bin/x\n"+tc.unit)
		if desc.SandboxHooks != tc.sandbox {
			t.Errorf("%q: sandbox-hooks = %v, want %v", tc.unit, desc.SandboxHooks, tc.sandbox)
		}
		got := sockWarned(warns, "not confined") || sockWarned(warns, "not applied to it")
		if got != (tc.warn != "") || got && !sockWarned(warns, tc.warn) {
			t.Errorf("%q: want %q: %v", tc.unit, tc.warn, warns)
		}
	}
}

// Lines with and without "+" cannot share the one finish-command: the one
// not taken is named.
func TestSystemdStopPostMixedPlusWarned(t *testing.T) {
	_, warns := sockConvert(t, t.TempDir(), "[Service]\nExecStart=/bin/x\nExecStopPost=+/bin/b\nExecStopPost=/bin/c\n")
	if !sockWarned(warns, "/bin/c") || !sockWarned(warns, "multiple ExecStopPost=") {
		t.Errorf("%v", warns)
	}
}
