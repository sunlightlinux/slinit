package main

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/godbus/dbus/v5"
)

// fakeEFI points efivarsDir at a directory holding OsIndicationsSupported
// with the given value, and OsIndications when ind is non-nil.
func fakeEFI(t *testing.T, supported uint64, ind *uint64) {
	t.Helper()
	prev := efivarsDir
	efivarsDir = t.TempDir()
	t.Cleanup(func() { efivarsDir = prev })
	put := func(name string, v uint64) {
		b := make([]byte, 12)
		binary.LittleEndian.PutUint32(b, 0x6)
		binary.LittleEndian.PutUint64(b[4:], v)
		if err := os.WriteFile(efiVarPath(name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("OsIndicationsSupported", supported)
	if ind != nil {
		put("OsIndications", *ind)
	}
}

func osIndications(t *testing.T) (attr uint32, v uint64) {
	t.Helper()
	b, err := os.ReadFile(efiVarPath("OsIndications"))
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != 12 {
		t.Fatalf("OsIndications is %d bytes", len(b))
	}
	return binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint64(b[4:])
}

// Setting the bit writes the whole variable — attributes and value in
// one go — and keeps the other bits; clearing takes only the bit away.
func TestSetRebootToFirmwareSetupKeepsOtherBits(t *testing.T) {
	other := uint64(0x40)
	fakeEFI(t, 0x1|0x40, &other)
	if rebootToFirmwareSetup() {
		t.Fatal("set before anything asked")
	}
	if err := setRebootToFirmwareSetup(true); err != nil {
		t.Fatal(err)
	}
	attr, v := osIndications(t)
	if v != 0x41 || attr != efiVariableNVBSRT {
		t.Errorf("after set: attr %#x value %#x, want %#x and 0x41", attr, v, efiVariableNVBSRT)
	}
	if !rebootToFirmwareSetup() {
		t.Error("RebootToFirmwareSetup reads false after the set")
	}
	if err := setRebootToFirmwareSetup(false); err != nil {
		t.Fatal(err)
	}
	if _, v := osIndications(t); v != 0x40 {
		t.Errorf("after clear: %#x, want 0x40", v)
	}
}

// No OsIndications yet: setting creates it; clearing writes nothing.
func TestSetRebootToFirmwareSetupCreates(t *testing.T) {
	fakeEFI(t, 0x1, nil)
	if err := setRebootToFirmwareSetup(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(efiVarPath("OsIndications")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("clearing an absent request created the variable")
	}
	if err := setRebootToFirmwareSetup(true); err != nil {
		t.Fatal(err)
	}
	if _, v := osIndications(t); v != 0x1 {
		t.Errorf("created with %#x, want 0x1", v)
	}
}

// A request already in place is not written again: every write wears the
// firmware's flash.
func TestSetRebootToFirmwareSetupNoRewrite(t *testing.T) {
	set := uint64(0x1)
	fakeEFI(t, 0x1, &set)
	p := efiVarPath("OsIndications")
	if err := os.Chmod(p, 0o444); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() == 0 {
		t.Skip("root writes a read-only file anyway")
	}
	if err := setRebootToFirmwareSetup(true); err != nil {
		t.Errorf("rewrote an unchanged variable: %v", err)
	}
}

// The Can* answer and the call follow the firmware's support first, and
// the caller's right second.
func TestRebootToFirmwareSetupCalls(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2})
	w.session(SessionRecord{ID: "c7", UserID: 1001, Remote: true})
	desk := w.caller(":1.desk", 1000, 10, "c2")
	ssh := w.caller(":1.ssh", 1001, 11, "c7")
	root := w.caller(":1.root", 0, 1, "")

	fakeEFI(t, 0, nil)
	if got, _ := w.m.CanRebootToFirmwareSetup(root); got != "na" {
		t.Errorf("unsupported firmware: %q, want na", got)
	}
	if err := w.m.SetRebootToFirmwareSetup(root, dbus.Message{}, true); err == nil {
		t.Error("set on firmware that does not support it")
	}

	fakeEFI(t, 0x1, nil)
	for who, want := range map[dbus.Sender]string{root: "yes", desk: "yes", ssh: "no"} {
		if got, _ := w.m.CanRebootToFirmwareSetup(who); got != want {
			t.Errorf("Can for %s (no polkitd): %q, want %q", who, got, want)
		}
	}
	if err := w.m.SetRebootToFirmwareSetup(ssh, dbus.Message{}, true); !denied(err) {
		t.Errorf("ssh user: %v, want AccessDenied", err)
	}
	if _, err := os.Stat(efiVarPath("OsIndications")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a refused call wrote the variable")
	}
	if err := w.m.SetRebootToFirmwareSetup(desk, dbus.Message{}, true); err != nil {
		t.Fatalf("active local user: %v", err)
	}
	if !rebootToFirmwareSetup() {
		t.Error("not set after an allowed call")
	}

	// polkitd decides when it answers: the action asked is systemd's.
	f := w.polkitd(func(string) (bool, bool, error) { return false, true, nil })
	if got, _ := w.m.CanRebootToFirmwareSetup(desk); got != "challenge" {
		t.Errorf("polkit challenge: %q", got)
	}
	if err := w.m.SetRebootToFirmwareSetup(desk, dbus.Message{}, false); err == nil ||
		err.Name != "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired" {
		t.Errorf("polkit challenge on set: %v", err)
	}
	if len(f.asked) == 0 || f.asked[0] != firmwareSetupAction {
		t.Errorf("asked %v, want %s", f.asked, firmwareSetupAction)
	}
}

func TestRebootParameter(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2})
	desk := w.caller(":1.desk", 1000, 10, "c2")
	root := w.caller(":1.root", 0, 1, "")
	prev := rebootParamPath
	rebootParamPath = filepath.Join(t.TempDir(), "systemd", "reboot-param")
	t.Cleanup(func() { rebootParamPath = prev })

	if err := w.m.SetRebootParameter(root, dbus.Message{}, "bad\nvalue"); err == nil {
		t.Error("a control character was accepted")
	}
	if err := w.m.SetRebootParameter(root, dbus.Message{}, "recovery"); err != nil {
		t.Fatal(err)
	}
	if got := rebootParameter(); got != "recovery" {
		t.Errorf("RebootParameter = %q", got)
	}
	// Without polkitd its default applies: auth_admin_keep, so root only.
	if got, _ := w.m.CanRebootParameter(desk); got != "no" {
		t.Errorf("Can for the desktop user without polkitd: %q, want no", got)
	}
	if err := w.m.SetRebootParameter(desk, dbus.Message{}, "x"); !denied(err) {
		t.Errorf("desktop user without polkitd: %v, want AccessDenied", err)
	}
	// polkitd's default is auth_admin_keep even for the active user.
	w.polkitd(func(string) (bool, bool, error) { return false, true, nil })
	if got, _ := w.m.CanRebootParameter(desk); got != "challenge" {
		t.Errorf("Can for the desktop user: %q, want challenge", got)
	}
	if err := w.m.SetRebootParameter(desk, dbus.Message{}, "x"); err == nil {
		t.Error("the desktop user set it while polkit asked for a password")
	}
	if err := w.m.SetRebootParameter(root, dbus.Message{}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(rebootParamPath); !errors.Is(err, os.ErrNotExist) {
		t.Error("an empty parameter did not clear the file")
	}
}
