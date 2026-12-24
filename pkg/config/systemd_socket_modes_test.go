package config

import (
	"strings"
	"testing"
)

// Each socket unit's SocketMode=, SocketUser=, SocketGroup= and
// DirectoryMode= are for its own listeners, a unit's default included. The
// first unit's went for all of them.
func TestSystemdSocketModePerUnit(t *testing.T) {
	for _, c := range []struct{ name, a, b, want string }{
		{"one mode", "ListenStream=/run/a\nSocketMode=0600\n", "ListenStream=/run/b\nSocketMode=0600\n", "[600] [] [] []"},
		{"the second stricter", "ListenStream=/run/a\nListenDatagram=/run/a2\nSocketMode=0666\n", "ListenStream=/run/b\nSocketMode=0600\n", "[666 666 600] [] [] []"},
		{"the second has the default", "ListenStream=/run/a\nSocketMode=0600\n", "ListenFIFO=/run/b\n", "[600 666] [] [] []"},
		{"owners", "ListenStream=/run/a\n", "ListenStream=/run/b\nSocketUser=5\nSocketGroup=6\n", "[666] [-1 5] [-1 6] []"},
		{"directories", "ListenStream=/run/a/s\n", "ListenStream=/run/b/s\nDirectoryMode=0700\n", "[666] [] [] [755 700]"},
		{"a listener without a file", "ListenStream=80\nSocketMode=0644\nDirectoryMode=0711\n", "ListenStream=/run/b\nSocketMode=0600\nSocketUser=5\n", "[600] [5] [] []"},
		{"none with a file", "ListenStream=80\nSocketMode=0600\n", "ListenStream=81\n", "[600] [] [] []"},
		{"no mode systemd takes", "ListenStream=/run/a\nSocketMode=0600\nSocketMode=17777\n", "ListenStream=/run/b\nSocketMode=0600\n", "[600] [] [] []"},
	} {
		dir := t.TempDir()
		writeUnit(t, dir, "a.socket", "[Socket]\nService=foo.service\n"+c.a)
		writeUnit(t, dir, "b.socket", "[Socket]\nService=foo.service\n"+c.b)
		desc, warns := sockConvert(t, dir, strings.Replace(sockSvc, "[Service]\n", "[Service]\nSockets=a.socket b.socket\n", 1))
		if got := sockAttrs(desc); got != c.want {
			t.Errorf("%s: %s, want %s: %v", c.name, got, c.want, warns)
		}
		if sockWarned(warns, "differs") || sockWarned(warns, "applies to every listener") {
			t.Errorf("%s: %v", c.name, warns)
		}
		if err := validateSocketOptions(desc); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// SocketMode=0000 is a mode, for root alone, and socket-permissions = 0 is
// none.
func TestSystemdSocketModeZero(t *testing.T) {
	for unit, want := range map[string]string{
		"ListenStream=/run/a\nSocketMode=0000\n":           "[1000] [] [] []",
		"ListenStream=/run/a\nSocketMode=0\nSocketMode=\n": "[666] [] [] []",
	} {
		dir := t.TempDir()
		writeUnit(t, dir, "foo.socket", "[Socket]\n"+unit)
		desc, warns := sockConvert(t, dir, sockSvc)
		if got := sockAttrs(desc); got != want || validateSocketOptions(desc) != nil {
			t.Errorf("%q: %s, want %s: %v", unit, got, want, warns)
		}
	}
}
