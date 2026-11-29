package config

import (
	"testing"
	"time"
)

func TestSystemdTimespan(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"30min": 30 * time.Minute, "1h 30s": time.Hour + 30*time.Second,
		"250ms": 250 * time.Millisecond, "90": 90 * time.Second,
	} {
		if got, ok := SystemdTimespan(in); !ok || got != want {
			t.Errorf("SystemdTimespan(%q) = %v, %v; want %v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "soon", "-5s", "18446744073709551615s"} {
		if got, ok := SystemdTimespan(in); ok {
			t.Errorf("SystemdTimespan(%q) = %v, want refused", in, got)
		}
	}
}
