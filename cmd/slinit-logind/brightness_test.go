package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

// fakeSysfs builds sys/class/backlight/panel -> sys/devices/pci/panel
// with max_brightness 100, plus a class entry that is not a device link.
func fakeSysfs(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dev := filepath.Join(root, "devices", "pci", "panel")
	class := filepath.Join(root, "class", "backlight")
	for _, d := range []string{dev, class} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for f, v := range map[string]string{"brightness": "50", "max_brightness": "100\n"} {
		if err := os.WriteFile(filepath.Join(dev, f), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(dev, filepath.Join(class, "panel")); err != nil {
		t.Fatal(err)
	}
	// A class entry pointing outside devices/: must not be written.
	outside := filepath.Join(root, "elsewhere")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "brightness"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(class, "evil")); err != nil {
		t.Fatal(err)
	}
	prev := sysClassRoot
	sysClassRoot = filepath.Join(root, "class")
	t.Cleanup(func() { sysClassRoot = prev })
	return dev
}

func brightnessNow(t *testing.T, dev string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dev, "brightness"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestSetBrightness(t *testing.T) {
	dev := fakeSysfs(t)
	idleWorld(t)
	fakeBus(t, map[dbus.Sender]uint32{":1.alice": 1000, ":1.bob": 1001, ":1.root": 0})
	prevVT := currentVT.Load()
	currentVT.Store(2)
	t.Cleanup(func() { currentVT.Store(prevVT) })

	putSession(t, SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, Type: "wayland"})
	putSession(t, SessionRecord{ID: "c3", UserID: 1000, SeatID: "seat0", VTNr: 3, Type: "wayland"})
	putSession(t, SessionRecord{ID: "c9", UserID: 1000, Remote: true, Type: "tty"})
	m := &manager{inhibitors: newInhibitRegistry()}
	front := &sessionObject{m: m, id: "c2"}

	if err := front.SetBrightness(":1.alice", "backlight", "panel", 30); err != nil {
		t.Fatal(err)
	}
	if got := brightnessNow(t, dev); got != "30" {
		t.Errorf("brightness = %s, want 30", got)
	}
	// Past max_brightness: clamped.
	if err := front.SetBrightness(":1.alice", "backlight", "panel", 5000); err != nil {
		t.Fatal(err)
	}
	if got := brightnessNow(t, dev); got != "100" {
		t.Errorf("brightness = %s, want the max, 100", got)
	}

	for _, c := range []struct {
		name, session, sub, dev string
		sender                  dbus.Sender
	}{
		{"another user", "c2", "backlight", "panel", ":1.bob"},
		{"background session", "c3", "backlight", "panel", ":1.alice"},
		{"remote session", "c9", "backlight", "panel", ":1.alice"},
		{"other subsystem", "c2", "power_supply", "panel", ":1.alice"},
		{"path in the name", "c2", "backlight", "../../devices/pci/panel", ":1.alice"},
		{"dot-dot", "c2", "backlight", "..", ":1.alice"},
		{"not a device", "c2", "backlight", "evil", ":1.alice"},
		{"no such device", "c2", "backlight", "absent", ":1.alice"},
	} {
		if err := (&sessionObject{m: m, id: c.session}).SetBrightness(c.sender, c.sub, c.dev, 7); err == nil {
			t.Errorf("%s: allowed", c.name)
		}
	}
	for _, c := range []struct{ sub, dev, want string }{
		{"power_supply", "panel", "org.freedesktop.DBus.Error.NotSupported"},
		{"backlight", "absent", "System.Error.ENODEV"},
	} {
		if err := front.SetBrightness(":1.alice", c.sub, c.dev, 7); err == nil || err.Name != c.want {
			t.Errorf("%s %s: %v, want %s", c.sub, c.dev, err, c.want)
		}
	}
	if got := brightnessNow(t, dev); got != "100" {
		t.Errorf("a refused call changed the brightness to %s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(filepath.Dir(sysClassRoot), "elsewhere", "brightness")); string(b) != "1" {
		t.Errorf("a non-device class entry was written: %q", b)
	}
	// Root may set it on the user's foreground session too.
	if err := front.SetBrightness(":1.root", "backlight", "panel", 10); err != nil {
		t.Errorf("root: %v", err)
	}
}
