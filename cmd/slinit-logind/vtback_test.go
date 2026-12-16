package main

import (
	"os"
	"testing"
)

// fakeTTY is a file in a VT's place, and what it was chowned to.
func fakeTTY(t *testing.T) (*os.File, *[]uint32) {
	t.Helper()
	f, err := os.Create(t.TempDir() + "/tty4")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	var to []uint32
	prev := chownVT
	chownVT = func(_ *os.File, uid uint32) error { to = append(to, uid); return nil }
	t.Cleanup(func() { chownVT = prev })
	return f, &to
}

// A compositor started from a text login and left again must not leave
// the login's terminal to root: the shell goes on, and what reopens its
// terminal (tmux, gpg's pinentry) was refused. The session's end, and a
// terminal that was not the login's, still give it to root.
func TestVTGoesBackToItsTextLogin(t *testing.T) {
	for _, c := range []struct {
		name string
		back uint32
		drop func()
		want uint32
	}{
		{"ReleaseControl", 1000, func() { releaseControl("c1") }, 1000},
		{"the compositor exits", 1000, func() { dropController(":1.10") }, 1000},
		{"the session ends", 1000, func() { endControl("c1") }, 0},
		{"a display manager's VT", 0, func() { releaseControl("c1") }, 0},
	} {
		me := uint32(os.Getuid())
		t.Run(c.name, func(t *testing.T) {
			resetDevices()
			t.Cleanup(resetDevices)
			f, to := fakeTTY(t)
			devicesMu.Lock()
			devices["c1"] = &sessionDevices{controlled: true, controller: ":1.10", vtnr: 4, vt: heldVT{f, me, c.back}, files: map[devKey]*os.File{}}
			devicesMu.Unlock()
			c.drop()
			if len(*to) != 1 || (*to)[0] != c.want {
				t.Errorf("tty4 went to %v, want %d", *to, c.want)
			}
		})
	}
}

// endSession takes the session's end, not a controller's leaving.
func TestEndedSessionsVTGoesToRoot(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "tty", VTNr: 4})
	resetDevices()
	t.Cleanup(resetDevices)
	me := uint32(os.Getuid())
	f, to := fakeTTY(t)
	devicesMu.Lock()
	devices["c1"] = &sessionDevices{controlled: true, controller: ":1.10", vtnr: 4, vt: heldVT{f, me, 1000}, files: map[devKey]*os.File{}}
	devicesMu.Unlock()
	if err := m.endSession("c1", false); err != nil {
		t.Fatal(err)
	}
	if len(*to) != 1 || (*to)[0] != 0 {
		t.Errorf("tty4 went to %v, want root", *to)
	}
}

// Only a text login's terminal, and only its own user's, is the login's.
func TestWhoseVT(t *testing.T) {
	f, _ := fakeTTY(t)
	me := uint32(os.Getuid())
	for _, c := range []struct {
		name string
		rec  SessionRecord
		want bool
	}{
		{"text login", SessionRecord{Type: "tty", UserID: me}, true},
		{"text login whose compositor set the type", SessionRecord{Type: "wayland", TypeChanged: true, OriginalType: "tty", UserID: me}, true},
		{"graphical login", SessionRecord{Type: "wayland", UserID: me}, false},
		{"graphical login set to tty", SessionRecord{Type: "tty", TypeChanged: true, OriginalType: "wayland", UserID: me}, false},
		{"another user's terminal", SessionRecord{Type: "tty", UserID: me + 1}, false},
	} {
		if got := vtIsLogins(f, c.rec); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
