package config

import (
	"slices"
	"testing"
	"time"
)

// What systemd logs and skips in a line does not take the rest of the
// unit with it: RestartSec=x failed the whole unit, and a broken quote
// dropped the variables before it.
func TestSystemdBadValuesSkipped(t *testing.T) {
	desc, warns := convertWarns(t, `[Service]
ExecStart=/bin/true
Environment=A=1 "B=2 3" C="open
RestartSec=2
RestartSec=soon
RestartSec=
`)
	if want := []string{"A=1", "B=2 3"}; !slices.Equal(desc.Environment, want) {
		t.Errorf("environment %q, want %q", desc.Environment, want)
	}
	if desc.RestartDelay != 2*time.Second {
		t.Errorf("restart-delay %v, want 2s", desc.RestartDelay)
	}
	if !sockWarned(warns, "RestartSec=soon") || !sockWarned(warns, "Environment=") {
		t.Errorf("no warning: %v", warns)
	}
}
