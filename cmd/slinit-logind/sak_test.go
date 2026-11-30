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
