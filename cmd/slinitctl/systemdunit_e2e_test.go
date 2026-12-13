package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// convertedUnit is the slinit description slinit-systemd-convert writes
// for a systemd unit, for a test that runs it.
func convertedUnit(t *testing.T, name, unit string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name+".service")
	if err := os.WriteFile(p, []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := config.ConvertSystemdUnit(p)
	if err != nil {
		t.Fatalf("convert %s: %v", name, err)
	}
	var buf bytes.Buffer
	config.EmitSlinitFile(&buf, cfg)
	return buf.String()
}

// RefuseManualStart=yes: systemd refuses a start asked for by hand and
// starts the unit as a dependency; RefuseManualStop=yes refuses the stop
// (systemd.unit(5)). The converted service does the same.
func TestConvertedRefuseManualE2E(t *testing.T) {
	ctl, _ := e2eDaemon(t, map[string]string{
		"boot":   "type = internal\nwaits-for.d = boot.d\n",
		"rs":     convertedUnit(t, "rs", "[Unit]\nRefuseManualStart=yes\n[Service]\nExecStart=/bin/sleep 1000\n"),
		"puller": "type = internal\ndepends-on: rs\n",
		"st":     convertedUnit(t, "st", "[Unit]\nRefuseManualStop=yes\n[Service]\nExecStart=/bin/sleep 1000\n"),
	})
	if rc, _, _ := ctl("start", "rs"); rc == 0 {
		t.Errorf("start rs by hand: exit 0, want a refusal")
	}
	if rc, out, _ := ctl("is-active", "rs"); rc == 0 {
		t.Errorf("rs is %s after a refused start", strings.TrimSpace(out))
	}
	if rc, _, stderr := ctl("start", "puller"); rc != 0 {
		t.Fatalf("start puller: exit %d: %s", rc, stderr)
	}
	if rc, out, _ := ctl("is-active", "rs"); rc != 0 {
		t.Errorf("rs is %s after its dependent started, want active", strings.TrimSpace(out))
	}
	if rc, _, stderr := ctl("start", "st"); rc != 0 {
		t.Fatalf("start st: exit %d: %s", rc, stderr)
	}
	if rc, _, _ := ctl("stop", "st"); rc == 0 {
		t.Errorf("stop st by hand: exit 0, want a refusal")
	}
	if rc, out, _ := ctl("is-active", "st"); rc != 0 {
		t.Errorf("st is %s after a refused stop, want active", strings.TrimSpace(out))
	}
}
