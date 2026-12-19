//go:build linux

package main

import "testing"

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
	w := &buttonWatcher{m: &manager{inhibitors: newInhibitRegistry()}, cfg: cfg}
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
	w := &buttonWatcher{m: &manager{inhibitors: newInhibitRegistry()}, cfg: cfg}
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
