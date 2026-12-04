package config

import (
	"testing"
	"time"
)

// A time span past what a time.Duration holds (292 years) is a valid
// systemd span (up to 584,542 years). It must not wrap around and come
// out as "elapse at once".
func TestTimerHugeSpanDoesNotWrap(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnBootSec=300y\n")
	desc, _ := sockConvert(t, dir, sockSvc)
	if d := desc.StartOnBootSec; d != 0 && d < time.Hour {
		t.Errorf("OnBootSec=300y became %v", d)
	}
}
