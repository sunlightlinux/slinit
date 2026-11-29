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
	if n := externalDisplays(); n != 0 {
		t.Fatalf("laptop panel only: %d external displays", n)
	}
	conn("card0-DP-1", "enabled", "connected")
	conn("card1-HDMI-A-2", "enabled", "unknown") // not "disconnected": counts
	if n := externalDisplays(); n != 2 {
		t.Errorf("%d external displays, want 2", n)
	}
	if !dockedOrExternalDisplays() {
		t.Error("an external display connected, but not docked")
	}
}
