package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/godbus/dbus/v5"
)

// Reload re-reads logind.conf and sleep.conf; it used to answer success
// and re-read nothing.
func TestReloadRereadsConfig(t *testing.T) {
	dir := t.TempDir()
	login := filepath.Join(dir, "logind.conf")
	sleep := filepath.Join(dir, "sleep.conf")
	pb, ps := buttonConfigPaths, sleepConfigPaths
	buttonConfigPaths, sleepConfigPaths = []string{login}, []string{sleep}
	t.Cleanup(func() { buttonConfigPaths, sleepConfigPaths = pb, ps })
	fakeBus(t, map[dbus.Sender]uint32{":1.root": 0, ":1.user": 1000})

	m := &manager{inhibitors: newInhibitRegistry()}
	m.buttons = loadButtonConfig()
	if m.buttonCfg().HoldoffTimeout.Seconds() != 30 {
		t.Fatalf("defaults: %v", m.buttonCfg().HoldoffTimeout)
	}
	os.WriteFile(login, []byte("[Login]\nHoldoffTimeoutSec=7\n"), 0o644)
	os.WriteFile(sleep, []byte("[Sleep]\nAllowHibernation=no\n"), 0o644)

	if err := m.Reload(":1.user"); err == nil {
		t.Error("a user reloaded the configuration")
	}
	if err := m.Reload(":1.root"); err != nil {
		t.Fatal(err)
	}
	defer m.stopWatchers()
	if got := m.buttonCfg().HoldoffTimeout.Seconds(); got != 7 {
		t.Errorf("HoldoffTimeoutSec after reload: %v", got)
	}
	if m.sleepConf().AllowHibernation {
		t.Error("sleep.conf not re-read")
	}
}
