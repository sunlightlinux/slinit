package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Only a system with nothing of D-Bus is one where no bus can come.
func TestBusMayCome(t *testing.T) {
	oldDirs, oldSockets := busProgramDirs, busSystemSockets
	t.Cleanup(func() { busProgramDirs, busSystemSockets = oldDirs, oldSockets })
	for _, tc := range []struct {
		name, scope string
		file        string // made below the test's directory
		service     string // loaded
		env         string // D stands for the directory
		want        bool
	}{
		{name: "nothing", want: false},
		{name: "nothing, session", scope: "session", env: "XDG_RUNTIME_DIR=D/rt", want: false},
		{name: "daemon", file: "bin/dbus-daemon", want: true},
		{name: "broker, session", scope: "session", file: "bin/dbus-broker-launch", env: "XDG_RUNTIME_DIR=D/rt", want: true},
		{name: "dbus-send alone", file: "bin/dbus-send", want: true},
		{name: "daemon in PATH", file: "opt/dbus-daemon", env: "PATH=/nonexistent:D/opt", want: true},
		{name: "socket", file: "sock", want: true},
		{name: "system socket, session", scope: "session", file: "sock", env: "XDG_RUNTIME_DIR=D/rt", want: false},
		{name: "session socket", scope: "session", file: "rt/bus", env: "XDG_RUNTIME_DIR=D/rt", want: true},
		{name: "session socket, system", file: "rt/bus", env: "XDG_RUNTIME_DIR=D/rt", want: false},
		{name: "address", env: "DBUS_SYSTEM_BUS_ADDRESS=unix:path=/x", want: true},
		{name: "address of the other bus", env: "DBUS_SESSION_BUS_ADDRESS=unix:path=/x", want: false},
		{name: "service", service: "dbus", want: true},
		{name: "another service", service: "web", want: false},
	} {
		dir := t.TempDir()
		busProgramDirs, busSystemSockets = []string{filepath.Join(dir, "bin")}, []string{filepath.Join(dir, "sock")}
		if tc.file != "" {
			p := filepath.Join(dir, tc.file)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, nil, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		set := service.NewServiceSet(&testReloadLogger{})
		if tc.service != "" {
			set.AddService(service.NewInternalService(set, tc.service))
		}
		env := []string{strings.ReplaceAll(tc.env, "D/", dir+"/")}
		if got := busMayCome(set, tc.scope, env); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
