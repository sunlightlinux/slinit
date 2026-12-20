package main

import (
	"encoding/binary"
	"os"
	"testing"

	"github.com/godbus/dbus/v5"
)

// fakeLoader puts systemd-boot's variables in a test efivarfs: the
// features announced and the entries found.
func fakeLoader(t *testing.T, features uint64, entries ...string) {
	t.Helper()
	prev := efivarsDir
	efivarsDir = t.TempDir()
	t.Cleanup(func() { efivarsDir = prev })
	put := func(name string, data []byte) {
		b := append([]byte{7, 0, 0, 0}, data...)
		if err := os.WriteFile(loaderVarPath(name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := make([]byte, 8)
	binary.LittleEndian.PutUint64(f, features)
	put(loaderFeaturesVar, f)
	var list []byte
	for _, e := range entries {
		list = append(list, encodeUTF16(e)...)
	}
	put(loaderEntriesVar, list)
}

func TestBootLoaderEntry(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2})
	desk := w.caller(":1.desk", 1000, 10, "c2")
	ssh := w.caller(":1.ssh", 1001, 11, "")

	// GRUB: nothing announced, nothing offered.
	fakeLoader(t, 0, "arch.conf")
	if got, _ := w.m.CanRebootToBootLoaderEntry(desk); got != "na" {
		t.Errorf("no loader features: %q, want na", got)
	}

	fakeLoader(t, loaderFeatureEntryOnce|loaderFeatureTimeoutOnce, "sunlight-7.3.conf", "auto-windows")
	if got := bootLoaderEntries(); len(got) != 2 || got[1] != "auto-windows" {
		t.Errorf("entries %q", got)
	}
	if got, _ := w.m.CanRebootToBootLoaderEntry(desk); got != "yes" {
		t.Errorf("active user: %q", got)
	}
	for entry, why := range map[string]string{"nope.conf": "unknown", "../x": "invalid", "a b": "invalid"} {
		if err := w.m.SetRebootToBootLoaderEntry(desk, dbus.Message{}, entry); err == nil {
			t.Errorf("%s entry %q accepted", why, entry)
		}
	}
	if err := w.m.SetRebootToBootLoaderEntry(ssh, dbus.Message{}, "auto-windows"); !denied(err) {
		t.Errorf("ssh user: %v", err)
	}
	if err := w.m.SetRebootToBootLoaderEntry(desk, dbus.Message{}, "auto-windows"); err != nil {
		t.Fatal(err)
	}
	if got := rebootToBootLoaderEntry(); got != "auto-windows" {
		t.Errorf("RebootToBootLoaderEntry = %q", got)
	}
	if err := w.m.SetRebootToBootLoaderEntry(desk, dbus.Message{}, ""); err != nil {
		t.Fatal(err)
	}
	if got := rebootToBootLoaderEntry(); got != "" {
		t.Errorf("after clearing: %q", got)
	}
}

func TestBootLoaderMenu(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2})
	desk := w.caller(":1.desk", 1000, 10, "c2")
	fakeLoader(t, loaderFeatureTimeoutOnce)

	if rebootToBootLoaderMenu() != infinity {
		t.Error("a menu requested before anything asked")
	}
	// 1.5 s rounds up to 2, as systemd.
	if err := w.m.SetRebootToBootLoaderMenu(desk, dbus.Message{}, 1_500_000); err != nil {
		t.Fatal(err)
	}
	b, _ := readLoaderVar(loaderTimeoutOneShotVar)
	if s := utf16Strings(b); len(s) != 1 || s[0] != "2" {
		t.Errorf("variable holds %q, want \"2\"", s)
	}
	if got := rebootToBootLoaderMenu(); got != 2_000_000 {
		t.Errorf("RebootToBootLoaderMenu = %d", got)
	}
	if err := w.m.SetRebootToBootLoaderMenu(desk, dbus.Message{}, infinity); err != nil {
		t.Fatal(err)
	}
	if rebootToBootLoaderMenu() != infinity {
		t.Error("UINT64_MAX did not withdraw the request")
	}
}
