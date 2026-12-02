package main

import (
	"errors"
	"net"
	"path/filepath"
	"slices"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/control"
)

type call struct {
	key, value string
	unset      bool
}

func testManager(uid uint32) (*manager, *[]call) {
	var calls []call
	m := &manager{
		uid:       1000,
		callerUID: func(dbus.Sender) (uint32, error) { return uid, nil },
		setenv: func(k, v string, u bool) error {
			calls = append(calls, call{k, v, u})
			return nil
		},
	}
	return m, &calls
}

// Unsets first, then sets; nothing at all when one entry is invalid.
func TestUnsetAndSetEnvironment(t *testing.T) {
	m, calls := testManager(1000)
	if err := m.UnsetAndSetEnvironment(":1.5", []string{"OLD", "GONE=x"}, []string{"DISPLAY=:0", "EMPTY="}); err != nil {
		t.Fatal(err)
	}
	want := []call{{"OLD", "", true}, {"GONE", "", true}, {"DISPLAY", ":0", false}, {"EMPTY", "", false}}
	if !slices.Equal(*calls, want) {
		t.Errorf("calls %v, want %v", *calls, want)
	}
	for _, bad := range [][2][]string{
		{nil, {"DISPLAY=:0", "1BAD=x"}},
		{nil, {"NOEQUALS"}},
		{{"bad-name"}, nil},
	} {
		m, calls := testManager(1000)
		if err := m.UnsetAndSetEnvironment(":1.5", bad[0], bad[1]); err == nil || err.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
			t.Errorf("%v: %v, want InvalidArgs", bad, err)
		}
		if len(*calls) != 0 {
			t.Errorf("%v: changed %v before refusing", bad, *calls)
		}
	}
}

// Another user on the bus is refused.
func TestOtherUserRefused(t *testing.T) {
	m, calls := testManager(1001)
	if err := m.SetEnvironment(":1.7", []string{"A=1"}); err == nil || err.Name != "org.freedesktop.DBus.Error.AccessDenied" {
		t.Errorf("another uid: %v, want AccessDenied", err)
	}
	m.callerUID = func(dbus.Sender) (uint32, error) { return 0, errors.New("no such name") }
	if err := m.UnsetEnvironment(":1.7", []string{"A"}); err == nil {
		t.Error("an unidentifiable caller was admitted")
	}
	if len(*calls) != 0 {
		t.Errorf("changed %v", *calls)
	}
}

// controlSetenv speaks CmdSetEnv to the instance and skips info packets.
func TestControlSetenv(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "ctl")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan []byte, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		cmd, p, _ := control.ReadPacket(c)
		if cmd == control.CmdSetEnv {
			got <- p
		}
		control.WritePacket(c, control.InfoEnvEvent, []byte{0})
		control.WritePacket(c, control.RplyACK, nil)
	}()
	if err := controlSetenv(sock)("DISPLAY", ":0", false); err != nil {
		t.Fatal(err)
	}
	if p := <-got; !slices.Equal(p, control.EncodeSetEnv(0, "DISPLAY", ":0", false)) {
		t.Errorf("payload %v", p)
	}
}
