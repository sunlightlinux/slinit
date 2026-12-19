package service

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// tty-reset, tty-vhangup and tty-vt-disallocate act on the terminal after
// the service stops as well as before it starts, as systemd does on the way
// to dead (exec_context_revert_tty from service_enter_dead): once per stop,
// each only where it is set, and only with a tty-path.
func TestTTYRevertAfterStop(t *testing.T) {
	type call struct {
		path string
		r    process.TTYRevert
	}
	var got []call
	old := ttyRevert
	ttyRevert = func(path string, r process.TTYRevert) error { got = append(got, call{path, r}); return nil }
	defer func() { ttyRevert = old }()

	for _, c := range []struct {
		name string
		path string
		r    process.TTYRevert
		want int
	}{
		{"hangup", "/dev/tty9", process.TTYRevert{Hangup: true}, 1},
		{"reset", "/dev/tty9", process.TTYRevert{Reset: true}, 1},
		{"disallocate", "/dev/tty9", process.TTYRevert{VTDisallocate: true}, 1},
		{"none", "/dev/tty9", process.TTYRevert{}, 0},
		{"no-path", "", process.TTYRevert{Reset: true, Hangup: true, VTDisallocate: true}, 0},
	} {
		got = nil
		set, _ := newTestSet()
		svc := NewInternalService(set, "tty-"+c.name)
		svc.Record().SetTTYPath(c.path)
		svc.Record().SetTTYReset(c.r.Reset)
		svc.Record().SetTTYVHangup(c.r.Hangup)
		svc.Record().SetTTYVTDisallocate(c.r.VTDisallocate)
		set.AddService(svc)
		set.StartService(svc)
		if len(got) != 0 {
			t.Errorf("%s: the terminal was reverted on start: %v", c.name, got)
		}
		set.StopService(svc)
		mustReachState(t, svc, StateStopped)
		if len(got) != c.want || (c.want > 0 && got[0] != call{c.path, c.r}) {
			t.Errorf("%s: calls after the stop %v, want %d with %v", c.name, got, c.want, c.r)
		}
	}
}
