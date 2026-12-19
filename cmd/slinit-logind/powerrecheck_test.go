package main

import (
	"slices"
	"testing"
)

// polkitd may hold its answer for as long as its prompt is up. What it
// was asked about is judged again once it has answered, as systemd
// re-runs the method from the top on polkit's reply: a block lock taken
// meanwhile refuses the shutdown, one that only polkit can override asks
// its own action, and so does another user's login.
func TestPowerRecheckedAfterPolkit(t *testing.T) {
	const reboot = "org.freedesktop.login1.reboot"
	for _, c := range []struct {
		name      string
		meanwhile func(w *powerWorld)
		refuse    string // an action polkit refuses
		want      string // error name, "" for success
		asked     []string
	}{
		{"block lock", func(w *powerWorld) { addDirect(w.t, w.m.inhibitors, "shutdown", "block") },
			"", "org.freedesktop.login1.BlockedByInhibitorLock", []string{reboot}},
		{"other user, refused", func(w *powerWorld) {
			w.session(SessionRecord{ID: "c9", UserID: 1009, Class: "user"})
		}, reboot + "-multiple-sessions", "org.freedesktop.DBus.Error.AccessDenied",
			[]string{reboot, reboot + "-multiple-sessions"}},
		{"other user, allowed", func(w *powerWorld) {
			w.session(SessionRecord{ID: "c9", UserID: 1009, Class: "user"})
		}, "", "", []string{reboot, reboot + "-multiple-sessions"}},
		{"nothing", func(*powerWorld) {}, "", "", []string{reboot}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newPowerWorld(t, 2)
			w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, Class: "user"})
			desk := w.caller(":1.desk", 1000, 10, "c2")
			f := w.polkitd(nil)
			first := true
			f.answer = func(action string) (bool, bool, error) {
				if first {
					first = false
					c.meanwhile(w)
				}
				return action != c.refuse, false, nil
			}
			err := w.m.authorizePower(desk, "reboot", false, false)
			got := ""
			if err != nil {
				got = err.Name
			}
			if got != c.want {
				t.Errorf("changed while polkitd was asked: %q, want %q", got, c.want)
			}
			if !slices.Equal(f.asked, c.asked) {
				t.Errorf("polkitd asked %v, want %v", f.asked, c.asked)
			}
		})
	}
}
