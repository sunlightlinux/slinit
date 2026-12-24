package config

import (
	"math"
	"testing"
	"time"
)

// The hooks have the time systemd gives them, not slinit's 5 s.
func TestSystemdHookTimeout(t *testing.T) {
	const forever = time.Duration(math.MaxInt64 / 2)
	for _, c := range []struct {
		unit string
		want time.Duration
	}{
		{"ExecStartPre=/bin/a\n", 90 * time.Second},
		{"ExecStartPost=/bin/a\nTimeoutStartSec=900\n", 900 * time.Second},
		{"ExecStartPre=/bin/a\nTimeoutSec=1500ms\n", 1500 * time.Millisecond},
		{"ExecStartPre=/bin/a\nTimeoutStartSec=infinity\n", forever},
		{"ExecStartPre=/bin/a\nTimeoutStartSec=0\n", forever},
		{"ExecStopPost=/bin/a\nTimeoutStopSec=20\n", 20 * time.Second},
		{"ExecStartPre=/bin/a\nExecStopPost=/bin/a\nTimeoutStartSec=30\nTimeoutStopSec=200\n", 200 * time.Second},
		{"Type=forking\nExecStartPre=/bin/a\n", 0}, // run from the command
		{"Type=oneshot\nRemainAfterExit=yes\nExecStopPost=/bin/a\n", 90 * time.Second},
		{"TimeoutStartSec=900\n", 0},
	} {
		unit := "[Service]\nExecStart=/bin/x\n" + c.unit
		direct, _ := loadSystemdDirect(t, unit)
		for name, d := range map[string]*ServiceDescription{"converted": parseEmitted(t, unit), "direct": direct} {
			if d.HookTimeout != c.want {
				t.Errorf("%q %s: hook-timeout %v, want %v", c.unit, name, d.HookTimeout, c.want)
			}
		}
	}
}
