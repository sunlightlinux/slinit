package main

import (
	"errors"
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
	prev, prevUdev := sysClassRoot, udevRunDir
	sysClassRoot, udevRunDir = filepath.Join(root, "class"), filepath.Join(root, "udev")
	t.Cleanup(func() { sysClassRoot, udevRunDir = prev, prevUdev })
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

	if err := front.SetBrightness(":1.alice", dbus.Message{}, "backlight", "panel", 30); err != nil {
		t.Fatal(err)
	}
	if got := brightnessNow(t, dev); got != "30" {
		t.Errorf("brightness = %s, want 30", got)
	}
	// Past max_brightness: clamped.
	if err := front.SetBrightness(":1.alice", dbus.Message{}, "backlight", "panel", 5000); err != nil {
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
		if err := (&sessionObject{m: m, id: c.session}).SetBrightness(c.sender, dbus.Message{}, c.sub, c.dev, 7); err == nil {
			t.Errorf("%s: allowed", c.name)
		}
	}
	for _, c := range []struct{ sub, dev, want string }{
		{"power_supply", "panel", "org.freedesktop.DBus.Error.NotSupported"},
		{"backlight", "absent", "System.Error.ENODEV"},
		{"backlight", "evil", "System.Error.ENODEV"},
	} {
		if err := front.SetBrightness(":1.alice", dbus.Message{}, c.sub, c.dev, 7); err == nil || err.Name != c.want {
			t.Errorf("%s %s: %v, want %s", c.sub, c.dev, err, c.want)
		}
	}
	if got := brightnessNow(t, dev); got != "100" {
		t.Errorf("a refused call changed the brightness to %s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(filepath.Dir(sysClassRoot), "elsewhere", "brightness")); string(b) != "1" {
		t.Errorf("a non-device class entry was written: %q", b)
	}
	const notYours = "org.freedesktop.login1.NotYourDevice"
	for _, id := range []string{"c3", "c9"} {
		if err := (&sessionObject{m: m, id: id}).SetBrightness(":1.alice", dbus.Message{}, "backlight", "panel", 7); err == nil || err.Name != notYours {
			t.Errorf("from %s: %v, want %s", id, err, notYours)
		}
	}
	// Root may set it on the user's foreground session too.
	if err := front.SetBrightness(":1.root", dbus.Message{}, "backlight", "panel", 10); err != nil {
		t.Errorf("root: %v", err)
	}
}

// A backlight that udev puts on another seat is that seat's.
func TestSetBrightnessOfAnotherSeat(t *testing.T) {
	dev := fakeSysfs(t)
	idleWorld(t)
	fakeBus(t, map[dbus.Sender]uint32{":1.alice": 1000})
	prevVT := currentVT.Load()
	currentVT.Store(2)
	t.Cleanup(func() { currentVT.Store(prevVT) })
	putSession(t, SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, Type: "wayland"})
	front := &sessionObject{m: &manager{inhibitors: newInhibitRegistry()}, id: "c2"}

	db := filepath.Join(udevRunDir, "data")
	if err := os.MkdirAll(db, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		seat    string
		allowed bool
	}{{"seat1", false}, {"seat0", true}} {
		if err := os.WriteFile(filepath.Join(db, "+backlight:panel"), []byte("E:ID_SEAT="+c.seat+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := front.SetBrightness(":1.alice", dbus.Message{}, "backlight", "panel", 7)
		if c.allowed && err != nil {
			t.Errorf("a backlight of %s: %v", c.seat, err)
		}
		if !c.allowed && (err == nil || err.Name != "org.freedesktop.login1.NotYourDevice") {
			t.Errorf("a backlight of %s: %v, want NotYourDevice", c.seat, err)
		}
		if got, want := brightnessNow(t, dev), map[bool]string{false: "50", true: "7"}[c.allowed]; got != want {
			t.Errorf("a backlight of %s: brightness %s, want %s", c.seat, got, want)
		}
	}
}

// slowPanel has every write wait for a word on proceed, after telling its value
// on writing.
func slowPanel(t *testing.T) (w *brightnessWriter, writing chan uint32, proceed chan error) {
	t.Helper()
	writing, proceed = make(chan uint32), make(chan error)
	prev := writeBrightness
	writeBrightness = func(_ string, v uint32) error {
		writing <- v
		return <-proceed
	}
	t.Cleanup(func() { writeBrightness = prev })
	return &brightnessWriter{dir: "panel"}, writing, proceed
}

func answered(bw *brightnessWrite) bool {
	select {
	case <-bw.done:
		return true
	default:
		return false
	}
}

// What a slider sends while the panel is still busy with a value comes down
// to one more write, of the newest.
func TestBrightnessNewestValueWins(t *testing.T) {
	w, writing, proceed := slowPanel(t)
	first := w.request(":1.a", 1, 10)
	if got := <-writing; got != 10 {
		t.Fatalf("writing %d first", got)
	}
	var later []*brightnessWrite
	for i := uint32(2); i <= 9; i++ {
		later = append(later, w.request(":1.a", i, i*10))
	}
	if answered(first) || answered(later[0]) {
		t.Error("answered before anything was written")
	}
	proceed <- errors.New("no")
	if got := <-writing; got != 90 {
		t.Errorf("writing %d next, want the newest, 90", got)
	}
	<-first.done
	if first.err == nil {
		t.Error("the first call was not told of its failure")
	}
	for i, bw := range later {
		if answered(bw) {
			t.Errorf("call %d was answered before its write ended", i+2)
		}
	}
	proceed <- nil
	for i, bw := range later {
		if <-bw.done; bw.err != nil {
			t.Errorf("call %d: %v", i+2, bw.err)
		}
	}
	// Idle again: the next value is written at once.
	next := w.request(":1.a", 10, 5)
	if got := <-writing; got != 5 {
		t.Errorf("writing %d, want 5", got)
	}
	proceed <- nil
	<-next.done
}

// Two calls of one client handled in the other order leave the value it
// sent last; another client's serials say nothing about it.
func TestBrightnessKeepsAClientsOrder(t *testing.T) {
	w, writing, proceed := slowPanel(t)
	second := w.request(":1.a", 8, 80)
	if got := <-writing; got != 80 {
		t.Fatalf("writing %d", got)
	}
	if late := w.request(":1.a", 7, 70); late != second {
		t.Fatal("an older call, handled during the newer one's write, does not share its answer")
	}
	proceed <- nil
	<-second.done
	if late := w.request(":1.a", 6, 60); !answered(late) {
		t.Errorf("an older call had %d written after the newer one", <-writing)
		proceed <- nil
	}
	other := w.request(":1.b", 3, 30)
	if got := <-writing; got != 30 {
		t.Errorf("writing %d, want the other client's 30", got)
	}
	pend := w.request(":1.b", 5, 50)
	if late := w.request(":1.b", 4, 40); late != pend || pend.value != 50 {
		t.Errorf("an older call replaced the waiting value: %d", pend.value)
	}
	proceed <- nil
	<-other.done
	if got := <-writing; got != 50 {
		t.Errorf("writing %d, want 50", got)
	}
	proceed <- nil
	<-pend.done
	// The serial wraps around.
	w.sender, w.serial = ":1.c", ^uint32(0)
	wrapped := w.request(":1.c", 1, 20)
	if got := <-writing; got != 20 {
		t.Errorf("writing %d after the serial wrapped, want 20", got)
	}
	proceed <- nil
	<-wrapped.done
}
