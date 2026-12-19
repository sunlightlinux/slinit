//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// onSeat0 makes seat0 the only seat there is.
func onSeat0(t *testing.T) {
	t.Helper()
	prev := seatKnown
	seatKnown = func(id string) bool { return id == "seat0" }
	t.Cleanup(func() { seatKnown = prev })
}

// Ctrl+Alt+Shift+Esc on one device emits SecureAttentionKey; Esc alone,
// or the modifiers spread over two devices, does not; nothing at all
// with HandleSecureAttentionKey=ignore (slinit's default).
func TestSecureAttentionKey(t *testing.T) {
	var seen []string
	sakHook = func(seat string) { seen = append(seen, seat) }
	t.Cleanup(func() { sakHook = nil })

	cfg := defaultButtonConfig()
	cfg.parse("[Login]\nHandleSecureAttentionKey=secure-attention-key\n", "t")
	if cfg.SecureAttentionKey != actionSecureAttentionKey {
		t.Fatalf("parsed %q", cfg.SecureAttentionKey)
	}
	onSeat0(t)
	w := &buttonWatcher{m: &manager{inhibitors: newInhibitRegistry()}, cfg: cfg, seat: "seat0"}
	press := func(dev int, code uint16, v int32) { w.secureAttentionKey(dev, code, v) }

	press(3, keyEsc, 1)
	press(3, keyEsc, 0)
	press(3, keyLeftCtrl, 1)
	press(3, keyLeftAlt, 1)
	press(4, keyRightShift, 1) // another keyboard
	press(3, keyEsc, 1)
	if len(seen) != 0 {
		t.Fatalf("emitted without the full chord on one device: %v", seen)
	}
	press(3, keyLeftShift, 1)
	press(3, keyEsc, 1)
	if len(seen) != 1 || seen[0] != "seat0" {
		t.Fatalf("emitted %v, want one on seat0", seen)
	}

	off := &buttonWatcher{m: w.m, cfg: defaultButtonConfig()}
	if off.secureAttentionKey(3, keyEsc, 1) || off.cfg.SecureAttentionKey != actionIgnore {
		t.Error("the default config took the key")
	}
}

// Left and right modifiers are apart: releasing the right Shift while the
// left is held keeps Shift held; dropped events forget them all.
func TestSecureAttentionKeyModifiers(t *testing.T) {
	var n int
	sakHook = func(string) { n++ }
	t.Cleanup(func() { sakHook = nil })
	cfg := defaultButtonConfig()
	cfg.SecureAttentionKey = actionSecureAttentionKey
	onSeat0(t)
	w := &buttonWatcher{m: &manager{inhibitors: newInhibitRegistry()}, cfg: cfg, seat: "seat0"}
	for _, k := range []uint16{keyLeftShift, keyRightShift, keyLeftCtrl, keyLeftAlt} {
		w.secureAttentionKey(5, k, 1)
	}
	w.secureAttentionKey(5, keyRightShift, 0)
	w.secureAttentionKey(5, keyEsc, 1)
	if n != 1 {
		t.Fatalf("emitted %d times, want 1 (left Shift still held)", n)
	}
	w.dev = 5 // the device whose events these are
	w.handle(evSyn, synDropped, 0)
	w.secureAttentionKey(5, keyEsc, 1)
	if n != 1 {
		t.Error("modifiers survived SYN_DROPPED")
	}
}

// HandleSecureAttentionKey= alone is reason enough to watch the devices;
// without another key or the lid configured the watcher never started.
func TestSecureAttentionKeyStartsTheWatcher(t *testing.T) {
	cfg := defaultButtonConfig()
	if newButtonWatcher(&manager{}, cfg).enabled() {
		t.Error("enabled with every handler on ignore")
	}
	cfg.SecureAttentionKey = actionSecureAttentionKey
	if !newButtonWatcher(&manager{}, cfg).enabled() {
		t.Error("not enabled with HandleSecureAttentionKey= set")
	}
}

// The signal names the seat of the keyboard, and only a seat there is, as
// systemd's: a display manager answers it on that seat. It named seat0
// whatever keyboard the keys were on.
func TestSecureAttentionKeySeat(t *testing.T) {
	w := newPowerWorld(t, 2)
	if err := os.MkdirAll(filepath.Join(stateRoot, "seats"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"seat0", "seat-two"} {
		if err := writeJSONAtomic(filepath.Join(stateRoot, "seats", s+".json"), Seat{ID: s}); err != nil {
			t.Fatal(err)
		}
	}
	in := newFakeInput(t, 3, keyPower, keyEsc)
	prev := deviceSeatFunc
	deviceSeatFunc = func(f *os.File) string {
		return map[string]string{"event0": "seat0", "event1": "seat-two", "event2": "seat-gone"}[filepath.Base(f.Name())]
	}
	t.Cleanup(func() { deviceSeatFunc = prev })
	seen := make(chan string, 8)
	sakHook = func(seat string) { seen <- seat }
	t.Cleanup(func() { sakHook = nil })

	cfg := defaultButtonConfig()
	cfg.SecureAttentionKey = actionSecureAttentionKey
	startWatcher(t, newButtonWatcher(w.m, cfg))
	// event2 first: had it been announced, it would come before the rest.
	for _, dev := range []int{2, 1, 0} {
		for _, k := range []uint16{keyLeftCtrl, keyLeftAlt, keyLeftShift, keyEsc} {
			in.key(t, dev, k, 1)
		}
		if dev == 2 {
			waitUntil(t, 10*time.Second, "the first keyboard to be read", func() bool { return in.drained(t, 2) })
			continue
		}
		want := map[int]string{0: "seat0", 1: "seat-two"}[dev]
		select {
		case got := <-seen:
			if got != want {
				t.Errorf("event%d: SecureAttentionKey on %q, want %q", dev, got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("event%d: no SecureAttentionKey", dev)
		}
	}
}
