package config

import (
	"slices"
	"strings"
	"testing"
)

// systemd's read_line ends a line at \n, at \r (old MacOS files) and at \0,
// a \r\n or \n\r pair being one end: a unit with only \r between its lines
// was one long line here, and the unit converted to a service with no
// command and no warning.
func TestJoinSystemdLinesOtherLineEnds(t *testing.T) {
	cases := []struct {
		name, in string
		want     []string
	}{
		{"lone CR", "[Service]\rExecStart=/bin/a\rRestart=always\r", []string{"[Service]", "ExecStart=/bin/a", "Restart=always"}},
		{"CRLF", "[Service]\r\nExecStart=/bin/a\r\n", []string{"[Service]", "ExecStart=/bin/a"}},
		{"LFCR", "[Service]\n\rExecStart=/bin/a\n\r", []string{"[Service]", "ExecStart=/bin/a"}},
		{"NUL", "[Service]\x00ExecStart=/bin/a\x00", []string{"[Service]", "ExecStart=/bin/a"}},
		{"continued across CR", "ExecStart=/bin/a \\\r  -x\rRestart=no\r", []string{"ExecStart=/bin/a    -x", "Restart=no"}},
	}
	for _, c := range cases {
		var got []string
		for _, l := range joinSystemdLines(c.in) {
			if l != "" {
				got = append(got, l)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: joinSystemdLines(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
	desc, _ := loadSystemdDirect(t, "[Service]\rExecStart=/bin/true\rRestart=always\r")
	if !slices.Equal(desc.Command, []string{"/bin/true"}) {
		t.Errorf("command %q of a unit with CR line ends, want /bin/true", desc.Command)
	}
}

// Dependencies cannot be reset in systemd (systemd.unit(5), config_parse_unit_deps
// adds nothing for an empty value): a Wants= or Requires= with no value after
// one that names a socket unit leaves the socket pulled in.
func TestSystemdSocketPullSurvivesEmptyAssignment(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo-extra.socket", "[Socket]\nService=foo.service\nListenStream=/run/foo-extra.sock\n")
	desc, _ := sockConvert(t, dir, "[Unit]\nWants=foo-extra.socket\nWants=\n[Service]\nExecStart=/usr/bin/foo\n")
	if !slices.Equal(desc.SocketPaths, []string{"/run/foo-extra.sock"}) {
		t.Errorf("socket-listen %q after Wants=, want the socket Wants= named", desc.SocketPaths)
	}
}

// Sockets= has no reset either (config_parse_service_sockets), and a name that
// is no socket unit costs only itself.
func TestSystemdSocketsListEdges(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "other.socket", "[Socket]\nListenStream=/run/other\n")
	desc, _ := sockConvert(t, dir, "[Service]\nExecStart=/usr/bin/foo\nSockets=other.socket\nSockets=\n")
	if !slices.Equal(desc.SocketPaths, []string{"/run/other"}) {
		t.Errorf("socket-listen %q after an empty Sockets=, want /run/other", desc.SocketPaths)
	}
	dir = t.TempDir()
	writeUnit(t, dir, "other.socket", "[Socket]\nListenStream=/run/other\n")
	desc, warns := sockConvert(t, dir, "[Service]\nExecStart=/usr/bin/foo\nSockets=bar.service other.socket\n")
	if !slices.Equal(desc.SocketPaths, []string{"/run/other"}) {
		t.Errorf("socket-listen %q with a bad name before a good one, want /run/other", desc.SocketPaths)
	}
	if !sockWarned(warns, "not a .socket unit") {
		t.Errorf("no warning about bar.service in %v", warns)
	}
}

// A letter systemd has no specifier for fails specifier_printf there, and the
// setting is ignored: the note must not say that the specifier is one slinit
// lacks, which is what it says of %H and %m.
func TestSystemdUnknownSpecifierMessage(t *testing.T) {
	_, warns, err, _ := secConvertIn(t, "ExecStart=/bin/echo %z %H\n", "")
	if err != nil {
		t.Fatal(err)
	}
	var z, h string
	for _, w := range warns {
		switch {
		case strings.Contains(w.Msg, "%z"):
			z = w.Msg
		case strings.Contains(w.Msg, "%H"):
			h = w.Msg
		}
	}
	if !strings.Contains(z, "no specifier of systemd") || strings.Contains(z, "slinit has no equivalent") {
		t.Errorf("note for %%z: %q", z)
	}
	if !strings.Contains(h, "slinit has no equivalent") {
		t.Errorf("note for %%H: %q", h)
	}
}

// What the converter accepts the loader must load: a relative directory is
// simplified as systemd's path_simplify does (./a///./b/. is a/b), and a
// system call filter slinit cannot read refuses the unit at conversion, not
// at load.
func TestSystemdWhatConvertsLoads(t *testing.T) {
	runSecCases(t, []secCase{
		{name: "directory dots", service: "RuntimeDirectory=./a///./b/.\n", want: []string{"runtime-directory = a/b"}},
		{name: "directory dots with alias", service: "StateDirectory=./x/./y:z\n", want: []string{"state-directory = x/y:z"}, warn: "alias"},
		{name: "directory dotdot", service: "RuntimeDirectory=a/../b\n", absent: []string{"runtime-directory"}, warn: "normalized"},
		{name: "errno per syscall", service: "SystemCallFilter=~uname:EILSEQ\n", want: []string{"system-call-filter = ~uname:EILSEQ"}, quiet: true},
		{name: "no errno per syscall", service: "SystemCallFilter=~uname:EWHAT\n", refused: "SystemCallFilter"},
		{name: "errno per syscall, allow", service: "SystemCallFilter=@system-service\nSystemCallFilter=uname:EPERM\n",
			want: []string{"system-call-filter = @system-service"}, warn: "takes no error number"},
		{name: "chroot oneshot", service: "Type=oneshot\nRootDirectory=/srv/jail\n", refused: "RootDirectory=/srv/jail confines the service"},
		{name: "chroot forking", service: "Type=forking\nRootDirectory=/srv/jail\n", refused: "RootDirectory=/srv/jail confines the service"},
		{name: "chroot relative", service: "RootDirectory=srv/jail\n", refused: "RootDirectory=srv/jail: the path must be absolute"},
		{name: "chroot simple", service: "RootDirectory=/srv/jail\n", want: []string{"chroot = /srv/jail"}},
		{name: "arch known", service: "SystemCallArchitectures=native\n", want: []string{"system-call-architectures = native"}, quiet: true},
		{name: "arch one unknown", service: "SystemCallArchitectures=native s390x\n",
			want: []string{"system-call-architectures = native"}, warn: "s390x is no architecture slinit filters"},
		{name: "arch none known", service: "SystemCallArchitectures=s390x ppc64-le\n", refused: "SystemCallArchitectures=s390x ppc64-le confines"},
		{name: "arch none known, reset", service: "SystemCallArchitectures=s390x\nSystemCallArchitectures=\n", absent: []string{"system-call-architectures"}},
		{name: "errno in an added line", service: "SystemCallFilter=~mount swapon\nSystemCallFilter=swapon:EPERM\n",
			want: []string{"system-call-filter = ~mount swapon"}, warn: "swapon:EPERM: a call that is allowed takes no error number"},
		{name: "no errno in a taken away line", service: "SystemCallFilter=@system-service\nSystemCallFilter=~uname:EWHAT\n", refused: "SystemCallFilter"},
		{name: "filter is fine", service: "SystemCallFilter=@system-service\nSystemCallFilter=~@mount\n"},
	})
}

// Where the unit's output goes to the journal because the unit names no
// destination slinit has, StandardOutput=socket is not said to be
// discarded.
func TestSystemdOutputSocketMessage(t *testing.T) {
	for _, svc := range []string{"Type=oneshot\nStandardOutput=socket\n", "Type=oneshot\nStandardOutput=fd:foo\n",
		"StandardOutput=socket\n", "Type=forking\nStandardOutput=fd:foo\n"} {
		out, warns, err, _ := secConvertIn(t, svc, "")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "\nlog-type = journal\n") || !secWarned(warns, "NOTE", "goes to the journal (log-type = journal) instead") ||
			secWarned(warns, "NOTE", "is discarded") {
			t.Errorf("%q: warnings %+v\n%s", svc, warns, out)
		}
	}
}
