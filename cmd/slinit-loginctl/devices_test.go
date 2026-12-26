package main

import (
	"os"
	"path/filepath"
	"testing"
)

// No test reads the host's devices.
func TestMain(m *testing.M) {
	sysRoot, udevRunDir = "/dev/null/sys", "/dev/null/udev"
	os.Exit(m.Run())
}

// seat-status ends with the seat's devices as loginctl draws them: the ones
// udev tags "seat" now, on this seat, below the device they hang off.
func TestSeatStatusDevices(t *testing.T) {
	origSys, origUdev := sysRoot, udevRunDir
	t.Cleanup(func() { sysRoot, udevRunDir = origSys, origUdev })
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sysRoot, udevRunDir = filepath.Join(dir, "sys"), filepath.Join(dir, "udev")
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(to, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, path); err != nil {
			t.Fatal(err)
		}
	}
	// device makes one: its path below devices/, how udev and sysfs name
	// it, its attributes, and its database entry.
	device := func(path, id, from, subsystem, attr, val, db string, tags ...string) {
		p := filepath.Join(sysRoot, "devices", path)
		write(filepath.Join(p, "uevent"), "")
		link("../class/"+subsystem, filepath.Join(p, "subsystem"))
		link(p, filepath.Join(sysRoot, from))
		if attr != "" {
			write(filepath.Join(p, attr), val+"\n")
		}
		write(filepath.Join(udevRunDir, "data", id), db)
		for _, tag := range tags {
			write(filepath.Join(udevRunDir, "tags", tag, id), "")
		}
	}
	device("pci0/card1", "c226:1", "dev/char/226:1", "drm", "", "", "I:1\nG:seat\nG:master-of-seat\nQ:seat\nQ:master-of-seat\n", "seat")
	device("pci0/card1/card1-DP-1", "+drm:card1-DP-1", "class/drm/card1-DP-1", "drm", "", "", "G:seat\nQ:seat\n", "seat")
	device("pci0/card1-x", "c226:2", "dev/char/226:2", "drm", "", "", "G:seat\n", "seat") // eudev
	device("usb1/input/input3", "+input:input3", "class/input/input3", "input", "name", "A\tKeyboard", "G:seat\nQ:seat\n", "seat")
	device("usb1/sound/card0", "+sound:card0", "bus/sound/devices/card0", "sound", "id", "PCH", "E:ID_SEAT=seat0\nQ:seat\n", "seat")
	device("block/cciss!c0", "b11:0", "dev/block/11:0", "block", "", "", "G:seat\nQ:seat\n", "seat")
	// Not seat0's: no longer tagged, and another seat's.
	device("usb1/old", "c1:1", "dev/char/1:1", "mem", "", "", "G:seat\nQ:uaccess\n", "seat")
	device("usb2/input/input9", "+input:input9", "class/input/input9", "input", "name", "Other", "E:ID_SEAT=seat1\nQ:seat\nQ:seat1\n", "seat", "seat1")
	write(filepath.Join(udevRunDir, "tags/seat/+input:gone"), "")
	write(filepath.Join(udevRunDir, "data/+input:gone"), "Q:seat\n")

	d := sysRoot + "/devices/"
	want := "seat0\nSessions: *c2 c5\n Devices:\n" +
		"          ├─" + d + "block/cciss!c0\n" +
		"          │ block:cciss/c0\n" +
		"          ├─" + d + "pci0/card1\n" +
		"          │ [MASTER] drm:card1\n" +
		"          │ └─" + d + "pci0/card1/card1-DP-1\n" +
		"          │   drm:card1-DP-1\n" +
		"          ├─" + d + "pci0/card1-x\n" +
		"          │ drm:card1-x\n" +
		"          ├─" + d + "usb1/input/input3\n" +
		"          │ input:input3 \"A\\x09Keyboard\"\n" +
		"          └─" + d + "usb1/sound/card0\n" +
		"            sound:card0 \"PCH\"\n"
	if got := run(t, newFakeBus(), "seat-status"); got != want {
		t.Errorf("seat-status:\n%s\nwant:\n%s", got, want)
	}
	if got := seatDevices("seat1"); len(got) != 1 || got[0].label != `input:input9 "Other"` {
		t.Errorf("seat1 has %q", got)
	}
}
