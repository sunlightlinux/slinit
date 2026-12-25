package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// busProgramDirs is where a program of D-Bus is looked for besides PATH. A
// variable for the tests.
var busProgramDirs = []string{"/usr/bin", "/bin", "/usr/local/bin", "/usr/sbin", "/sbin", "/usr/local/sbin"}

// busSystemSockets are the usual sockets of the system bus. A variable for
// the tests.
var busSystemSockets = []string{"/run/dbus/system_bus_socket", "/var/run/dbus/system_bus_socket"}

// busMayCome reports whether a service with a bus-name and the environment
// env can expect a bus: one is there, or something is that can bring it.
// Without any, on a system that has no D-Bus at all, waiting only delays the
// boot until the start-timeout fails the service. In doubt it is true, so
// that a bus that comes late is waited for. It asks when the service starts,
// when the file systems are mounted, and is only a few stats.
//
// dbus-send counts although it brings no bus: where it was installed the
// name was waited for before slinitctl did it.
func busMayCome(set *service.ServiceSet, scope string, env []string) bool {
	addrVar := "DBUS_SYSTEM_BUS_ADDRESS"
	if scope == "session" {
		addrVar = "DBUS_SESSION_BUS_ADDRESS"
	}
	if lastEnv(env, addrVar) != "" {
		return true
	}
	for _, name := range []string{"dbus", "dbus-daemon", "dbus-broker", "messagebus"} {
		if set.FindService(name, false) != nil {
			return true
		}
	}
	dirs := append(slices.Clone(busProgramDirs), filepath.SplitList(lastEnv(env, "PATH"))...)
	for _, dir := range dirs {
		for _, prog := range []string{"dbus-daemon", "dbus-broker", "dbus-broker-launch", "dbus-send"} {
			if dir != "" && pathThere(filepath.Join(dir, prog)) {
				return true
			}
		}
	}
	if scope != "session" {
		return slices.ContainsFunc(busSystemSockets, pathThere)
	}
	if dir := lastEnv(env, "XDG_RUNTIME_DIR"); dir != "" {
		return pathThere(filepath.Join(dir, "bus"))
	}
	buses, _ := filepath.Glob("/run/user/*/bus")
	return len(buses) > 0
}

// pathThere is false only for a path that is known not to exist.
func pathThere(path string) bool {
	_, err := os.Lstat(path)
	return !os.IsNotExist(err)
}

// lastEnv is the value env gives name, "" for none; the last one counts.
func lastEnv(env []string, name string) string {
	for _, kv := range slices.Backward(env) {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v
		}
	}
	return ""
}
