package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExternalDisplays(t *testing.T) {
	root := t.TempDir()
	prev := drmClassDir
	drmClassDir = root
	t.Cleanup(func() { drmClassDir = prev })
	conn := func(name, enabled, status string) {
		d := filepath.Join(root, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if enabled != "" {
			_ = os.WriteFile(filepath.Join(d, "enabled"), []byte(enabled+"\n"), 0o644)
		}
		_ = os.WriteFile(filepath.Join(d, "status"), []byte(status+"\n"), 0o644)
	}
	conn("card0", "", "")
	conn("card0-eDP-1", "enabled", "connected") // the panel: internal
	conn("card0-HDMI-A-1", "disabled", "connected")
	conn("card0-DP-2", "enabled", "disconnected")
	if a, _ := externalDisplays(); a != 0 {
		t.Fatalf("laptop panel only: %d external displays", a)
	}
	conn("card0-DP-1", "enabled", "connected")
	conn("card1-HDMI-A-2", "enabled", "unknown") // not "disconnected": counts
	if a, att := externalDisplays(); a != 2 || att != 2 {
		t.Errorf("%d active, %d attached; want 2 and 2 (HDMI-A-1 disabled but connected)", a, att)
	}
	if !dockedOrExternalDisplays() {
		t.Error("an external display connected, but not docked")
	}
}

// A display asleep (connected, not enabled) counts as docked only with
// an external keyboard, as systemd 263 decides.
func TestDockedSleepingDisplayNeedsKeyboard(t *testing.T) {
	drm, input, udev := t.TempDir(), t.TempDir(), t.TempDir()
	for v, p := range map[*string]string{&drmClassDir: drm, &inputClassDir: input, &udevDataDir: udev} {
		prev := *v
		*v = p
		t.Cleanup(func() { *v = prev })
	}
	put := func(path, v string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(v+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(drm, "card0-DP-1", "enabled"), "disabled")
	put(filepath.Join(drm, "card0-DP-1", "status"), "connected")
	const kbd = "402000007 ff803078f800d001 feffffdfffcfffff fffffffffffffffe"
	// The built-in keyboard (i8042): not external.
	put(filepath.Join(input, "input0", "capabilities", "key"), kbd)
	put(filepath.Join(input, "input0", "id", "bustype"), "0011")
	if dockedOrExternalDisplays() {
		t.Error("a sleeping display alone counted as docked")
	}
	// A USB mouse: not a keyboard.
	put(filepath.Join(input, "input1", "capabilities", "key"), "1f0000 0 0 0 0")
	put(filepath.Join(input, "input1", "id", "bustype"), "0003")
	if dockedOrExternalDisplays() {
		t.Error("a USB mouse corroborated a sleeping display")
	}
	// A USB keyboard that udev says is built in: not external either.
	put(filepath.Join(input, "input2", "capabilities", "key"), kbd)
	put(filepath.Join(input, "input2", "id", "bustype"), "0003")
	put(filepath.Join(udev, "+input:input2"), "E:ID_INTEGRATION=internal")
	if dockedOrExternalDisplays() {
		t.Error("udev's ID_INTEGRATION=internal was ignored")
	}
	put(filepath.Join(input, "input3", "capabilities", "key"), kbd)
	put(filepath.Join(input, "input3", "id", "bustype"), "0005")
	if !dockedOrExternalDisplays() {
		t.Error("a sleeping display and a Bluetooth keyboard: not docked")
	}
}

// A USB keyboard on a port marked fixed (a laptop's own) is internal.
func TestUSBFixedKeyboardIsInternal(t *testing.T) {
	input, udev := t.TempDir(), t.TempDir()
	for v, p := range map[*string]string{&inputClassDir: input, &udevDataDir: udev} {
		prev := *v
		*v = p
		t.Cleanup(func() { *v = prev })
	}
	usb := filepath.Join(t.TempDir(), "usb1", "1-1")
	iface := filepath.Join(usb, "1-1:1.0", "0003:1234:5678.0001")
	if err := os.MkdirAll(iface, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(usb, "removable"), []byte("fixed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dev := filepath.Join(input, "input7")
	if err := os.MkdirAll(filepath.Join(dev, "capabilities"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dev, "id"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dev, "capabilities", "key"), []byte("402000007 ff803078f800d001 feffffdfffcfffff fffffffffffffffe\n"), 0o644)
	os.WriteFile(filepath.Join(dev, "id", "bustype"), []byte("0003\n"), 0o644)
	if err := os.Symlink(iface, filepath.Join(dev, "device")); err != nil {
		t.Fatal(err)
	}
	if externalKeyboard() {
		t.Error("a keyboard on a fixed USB port counted as external")
	}
	os.WriteFile(filepath.Join(usb, "removable"), []byte("removable\n"), 0o644)
	if !externalKeyboard() {
		t.Error("a keyboard on a removable USB port did not count")
	}
}

// A device udev tagged "docked" is a dock with nothing plugged into it,
// for as long as udev lists it with that tag.
func TestDockedByUdevTag(t *testing.T) {
	udev := t.TempDir()
	for v, p := range map[*string]string{&udevRunDir: udev, &drmClassDir: t.TempDir(), &inputClassDir: t.TempDir()} {
		prev := *v
		*v = p
		t.Cleanup(func() { *v = prev })
	}
	if displaysDocked() {
		t.Fatal("docked with no udev database")
	}
	for _, d := range []string{"tags/docked", "data"} {
		if err := os.MkdirAll(filepath.Join(udev, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const id = "c189:5"
	if err := os.WriteFile(filepath.Join(udev, "tags/docked", id), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, data string
		want       bool
	}{
		{"not in the database", "", false},
		{"tagged, systemd-udevd", "I:1\nG:docked\nQ:docked\n", true},
		{"tagged once, not now", "I:1\nG:docked\nG:seat\nQ:seat\n", false},
		{"tagged, eudev", "I:1\nG:docked\n", true},
		{"only the index says so", "I:1\n", true},
	} {
		if c.data != "" {
			if err := os.WriteFile(filepath.Join(udev, "data", id), []byte(c.data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got := displaysDocked(); got != c.want {
			t.Errorf("%s: docked %v, want %v", c.name, got, c.want)
		}
	}
}
