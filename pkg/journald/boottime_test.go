package journald

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// An unprivileged sender's timestamps are replaced with the daemon's,
// the boottime among them: a forged one would put an entry at any point
// of the machine's life in short-boottime.
func TestStampUntrustedReplacesBoottime(t *testing.T) {
	evt := &journal.Event{Ts: 1, Mts: 1 << 60, Bts: 1 << 61, Msg: "m"}
	stampUntrusted(evt)
	if evt.Mts >= 1<<60 || evt.Bts >= 1<<61 || evt.Bts < evt.Mts {
		t.Fatalf("Mts %d Bts %d were not replaced", evt.Mts, evt.Bts)
	}
}
