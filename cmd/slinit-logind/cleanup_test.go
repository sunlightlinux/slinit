package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestShallKill(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  buttonConfig
		user string
		want bool
	}{
		{"default", buttonConfig{}, "alice", false},
		{"KillUserProcesses", buttonConfig{KillUserProcesses: true}, "alice", true},
		{"root excluded by default", buttonConfig{KillUserProcesses: true}, "root", false},
		{"excluded", buttonConfig{KillUserProcesses: true, KillExcludeUsers: []string{"alice"}}, "alice", false},
		{"only-users wins over the flag", buttonConfig{KillOnlyUsers: []string{"bob"}}, "bob", true},
		{"not in only-users", buttonConfig{KillUserProcesses: true, KillOnlyUsers: []string{"bob"}}, "alice", false},
		{"exclude beats only", buttonConfig{KillOnlyUsers: []string{"bob"}, KillExcludeUsers: []string{"bob"}}, "bob", false},
	} {
		if got := c.cfg.shallKill(c.user); got != c.want {
			t.Errorf("%s: shallKill(%s) = %v, want %v", c.name, c.user, got, c.want)
		}
	}
}

func TestCleanupConfig(t *testing.T) {
	c := defaultButtonConfig()
	c.parse("[Login]\nKillUserProcesses=yes\nRemoveIPC=on\nKillOnlyUsers=a b\nKillOnlyUsers=c\n"+
		"KillExcludeUsers=bob\nKillExcludeUsers=\n", "t")
	if !c.KillUserProcesses || !c.RemoveIPC {
		t.Errorf("parsed %+v", c)
	}
	// Repeats append, as systemd's string lists do.
	if len(c.KillOnlyUsers) != 3 {
		t.Errorf("KillOnlyUsers = %v, want a b c", c.KillOnlyUsers)
	}
	// Emptied on purpose spares nobody, not even root, who is spared
	// when the key is not there at all.
	c.KillOnlyUsers = nil
	if !c.shallKill("root") || !c.shallKill("bob") {
		t.Errorf("KillExcludeUsers= then %#v: root or bob spared", c.KillExcludeUsers)
	}
	if got := managerPropGet(t, &manager{buttons: c}, "KillExcludeUsers"); len(got.([]string)) != 0 {
		t.Errorf("the property says %v, want nobody", got)
	}
	unset := defaultButtonConfig()
	unset.parse("[Login]\nKillUserProcesses=yes\n", "t")
	if unset.shallKill("root") {
		t.Error("root is not spared with KillExcludeUsers= unset")
	}
	c = defaultButtonConfig()
	c.parse("[Login]\nRemoveIPC=perhaps\n", "t")
	if c.RemoveIPC || len(c.Warnings) != 1 {
		t.Errorf("bad boolean: RemoveIPC=%v warnings=%v", c.RemoveIPC, c.Warnings)
	}
}

// Linger is kept as systemd keeps it, elogind's files count, and
// disabling removes both.
func TestSetUserLinger(t *testing.T) {
	dirs := []string{filepath.Join(t.TempDir(), "systemd"), filepath.Join(t.TempDir(), "elogind")}
	prev := lingerDirs
	lingerDirs = dirs
	t.Cleanup(func() { lingerDirs = prev })
	passwd := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(passwd, []byte("alice:x:1000:1000::/home/alice:/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prevPW := passwdPath
	passwdPath = passwd
	t.Cleanup(func() { passwdPath = prevPW })
	fakeBus(t, map[dbus.Sender]uint32{":1.root": 0, ":1.alice": 1000})
	m := &manager{inhibitors: newInhibitRegistry()}
	t.Cleanup(func() { m.userMgrs.inflight.Wait() }) // enable-linger's start

	if err := m.SetUserLinger(":1.alice", dbus.Message{}, 1000, true, false); err == nil {
		t.Error("a user enabled linger (root's alone)")
	}
	if err := m.SetUserLinger(":1.root", dbus.Message{}, 1000, true, false); err != nil {
		t.Fatal(err)
	}
	if !userLingers("alice") {
		t.Fatal("not lingering after enable-linger")
	}
	if _, err := os.Stat(filepath.Join(dirs[0], "alice")); err != nil {
		t.Errorf("not written to systemd's directory: %v", err)
	}
	// An elogind-era file counts, and disable removes it too.
	if err := os.MkdirAll(dirs[1], 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirs[1], "alice"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.SetUserLinger(":1.root", dbus.Message{}, 1000, false, false); err != nil {
		t.Fatal(err)
	}
	if userLingers("alice") {
		t.Error("still lingering after disable-linger")
	}
	if err := m.SetUserLinger(":1.root", dbus.Message{}, 4242, true, false); err == nil || err.Name != "org.freedesktop.login1.NoSuchUser" {
		t.Errorf("unknown uid: %v, want NoSuchUser", err)
	}
	if userLingers("../etc") || userLingers("") {
		t.Error("a name with a path lingers")
	}
}

// WallMessages= defaults to yes, as systemd, and sets EnableWallMessages.
func TestWallMessagesKey(t *testing.T) {
	c := defaultButtonConfig()
	if !c.WallMessages {
		t.Error("WallMessages defaults to no")
	}
	c.parse("[Login]\nWallMessages=no\n", "t")
	if c.WallMessages {
		t.Error("WallMessages=no not applied")
	}
}
