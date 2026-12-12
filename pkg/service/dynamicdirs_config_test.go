package service

import (
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A dynamic-user service owns nothing in its configuration directory, and
// its stop does nothing to it: a running service that names the same
// directory, or one inside it, is no reason to keep the UID reserved.
// A state directory shared the same way still is (the control).
func TestDynamicStopDoesNotReserveForAConfigurationDirectory(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	for _, c := range []struct {
		kind     string
		inside   bool
		reserved bool
	}{
		{"configuration", false, false},
		{"configuration", true, false},
		{"state", false, true},
	} {
		base := t.TempDir()
		d := process.ServiceDir{Path: filepath.Join(base, "app"), Base: base, Mode: 0o755, Kind: c.kind}
		shared := d.Path
		if c.inside {
			shared = filepath.Join(d.Path, "data")
		}
		set, svc, _, uid := dynFixture(t, []process.ServiceDir{d}, shared)
		set.StopService(svc)
		if got := set.UIDPool().InUse(uid); got != c.reserved {
			t.Errorf("%s directory (inside %v) named by a running service: UID in use after the stop = %v, want %v",
				c.kind, c.inside, got, c.reserved)
		}
	}
}
