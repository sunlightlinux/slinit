package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
	"github.com/sunlightlinux/slinit/pkg/locale"
)

// vconsole.conf takes the layout and 00-keyboard.conf cannot be written:
// the call fails, and whoever shows X11Layout is told all the same.
func TestX11LayoutIsAnnouncedWhenHalfIsWritten(t *testing.T) {
	w := newWorld(t)
	conn, client := dbustest.Pair(t)
	w.s.svc.Conn = conn
	sigs := make(chan *dbus.Signal, 4)
	client.Signal(sigs)
	// A file where the directory should be stops root as well.
	if err := os.WriteFile(filepath.Dir(filepath.Dir(locale.X11KeyboardPath)), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := errName(w.s.SetX11Keyboard(":1.9", dbus.Message{}, "de", "", "", "", false, false)); got != "org.freedesktop.DBus.Error.Failed" {
		t.Errorf("error %q, want Failed", got)
	}
	if got := prop(t, w.s, "X11Layout"); got != "de" {
		t.Fatalf("X11Layout %q", got)
	}
	// A second change that is announced, so that there is an end to wait for.
	if err := w.s.SetLocale(":1.9", dbus.Message{}, []string{"ro_RO.UTF-8"}, false); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-sigs:
		if ch := s.Body[1].(map[string]dbus.Variant); ch["X11Layout"].Value() != "de" {
			t.Errorf("announced %v, want X11Layout", ch)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("nothing announced")
	}
}
