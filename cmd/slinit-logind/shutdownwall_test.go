package main

import (
	"testing"
	"time"
)

// The WallMessage a client set goes out with an immediate shutdown too,
// as systemd walls it: "loginctl reboot MESSAGE" reached nobody, only a
// scheduled shutdown carried it. PID 1 walls the shutdown itself.
func TestImmediateShutdownWallsTheMessage(t *testing.T) {
	for _, c := range []struct {
		message string
		enable  bool
		want    []string
	}{
		{"new kernel", true, []string{"new kernel"}},
		{"new kernel", false, nil},
		{"", true, nil},
	} {
		srv, _ := fakeInit(t)
		log := stubShutdown(t, 0)
		type notice struct {
			text  string
			early bool // before the hand-over
		}
		walled := make(chan notice, 4)
		srv.WallNoticeFunc = func(msg string) { walled <- notice{msg, readArgs(log) == ""} }
		m := &manager{inhibitors: newInhibitRegistry(), wallMessage: c.message, enableWallMessages: c.enable}
		if err := m.shutdown("reboot"); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 10*time.Second, "slinit-shutdown to run", func() bool { return readArgs(log) != "" })
		if len(walled) != len(c.want) {
			t.Errorf("message %q, enabled %v: %d notices, want %v", c.message, c.enable, len(walled), c.want)
			continue
		}
		for _, want := range c.want {
			if got := <-walled; got.text != want || !got.early {
				t.Errorf("walled %q (before the hand-over: %v), want %q before it", got.text, got.early, want)
			}
		}
	}
}
