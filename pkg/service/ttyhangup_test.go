package service

import (
	"testing"
)

// tty-vhangup hangs the terminal up after the service stops as well as
// before it starts, as systemd does on the way to dead
// (exec_context_revert_tty from service_enter_dead): once per stop, and
// only with tty-vhangup and a tty-path.
func TestTTYVHangupAfterStop(t *testing.T) {
	var got []string
	old := ttyHangup
	ttyHangup = func(path string) error { got = append(got, path); return nil }
	defer func() { ttyHangup = old }()

	for _, c := range []struct {
		name   string
		path   string
		hangup bool
		want   int
	}{
		{"set", "/dev/tty9", true, 1},
		{"no-vhangup", "/dev/tty9", false, 0},
		{"no-path", "", true, 0},
	} {
		got = nil
		set, _ := newTestSet()
		svc := NewInternalService(set, "tty-"+c.name)
		svc.Record().SetTTYPath(c.path)
		svc.Record().SetTTYVHangup(c.hangup)
		set.AddService(svc)
		set.StartService(svc)
		if len(got) != 0 {
			t.Errorf("%s: hung up on start: %v", c.name, got)
		}
		set.StopService(svc)
		mustReachState(t, svc, StateStopped)
		if len(got) != c.want || (c.want > 0 && got[0] != c.path) {
			t.Errorf("%s: hangups after the stop %v, want %d of %q", c.name, got, c.want, c.path)
		}
	}
}
