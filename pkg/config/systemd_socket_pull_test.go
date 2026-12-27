package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A socket unit of another name that the service Requires=, BindsTo= or
// Wants= and that says Service= for it is read with the service.
func TestSystemdSocketPulledByName(t *testing.T) {
	for _, key := range []string{"Requires", "BindsTo", "Wants"} {
		dir := t.TempDir()
		writeUnit(t, dir, "foo-extra.socket", "[Socket]\nService=foo.service\nListenStream=/run/foo-extra.sock\nFileDescriptorName=extra\n")
		desc, warns := sockConvert(t, dir, "[Unit]\n"+key+"=foo-extra.socket\n[Service]\nExecStart=/usr/bin/foo\n")
		if !slices.Equal(desc.SocketPaths, []string{"/run/foo-extra.sock"}) {
			t.Errorf("%s=: socket-listen %q", key, desc.SocketPaths)
		}
		for _, d := range append(append(desc.DependsOn, desc.WaitsFor...), desc.After...) {
			if d == "foo-extra" {
				t.Errorf("%s=: dependency on the nonexistent service foo-extra kept", key)
			}
		}
		if sockWarned(warns, "WITHOUT") {
			t.Errorf("%s=: warned of a socket that is read: %v", key, warns)
		}
	}
}

// The same for an instance: systemd's own systemd-journald@.service requires
// systemd-journald-varlink@%i.socket, whose Service= is the instance. It was
// a dependency on a service nobody has, and the unit did not load.
func TestSystemdSocketPulledInstance(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "jd@.socket", "[Socket]\nListenStream=/run/jd.%i/stdout\n")
	writeUnit(t, dir, "jd-varlink@.socket", "[Socket]\nService=jd@%i.service\nListenStream=/run/jd.%i/%p\n")
	p := writeUnit(t, dir, "jd@.service", "[Unit]\nRequires=jd@%i.socket jd-varlink@%i.socket\nAfter=jd@%i.socket jd-varlink@%i.socket\n"+
		"[Service]\nExecStart=/usr/bin/jd %i\n")
	cfg, _, err := ConvertSystemdInstanceFor(nil, p, "jd@ns", []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.depends)+len(cfg.after) != 0 {
		t.Errorf("depends-on %v, after %v", cfg.depends, cfg.after)
	}
	var got []string
	for _, kv := range cfg.mapped {
		if strings.HasPrefix(kv.key, "socket-listen") {
			got = append(got, kv.value)
		}
	}
	if !slices.Equal(got, []string{"/run/jd.ns/stdout", "/run/jd.ns/jd-varlink"}) {
		t.Errorf("listeners %q", got)
	}
	// Another instance's socket is that one's, and a socket's specifiers are
	// about the socket.
	writeUnit(t, dir, "one.service", "[Unit]\nWants=jd-varlink@x.socket ctl@7.socket\n[Service]\nExecStart=/usr/bin/one\n")
	writeUnit(t, dir, "ctl@.socket", "[Socket]\nService=one.service\nListenStream=/run/%N.%i.%I\n")
	cfg, _, err = ConvertSystemdUnitIn(dir+"/one.service", []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := cfg.hasMapped("socket-listen"); v != "/run/ctl@7.7.7" || len(cfg.waitsFor) != 0 {
		t.Errorf("socket-listen %q, waits-for %v", v, cfg.waitsFor)
	}
}

// Not read: a socket of another name that is for another service, one
// that says nothing (its namesake's), one named only by After= or Also=.
func TestSystemdSocketPulledNotRead(t *testing.T) {
	for name, tc := range map[string]struct{ sock, svc string }{
		"other service": {"[Socket]\nService=bar.service\nListenStream=/run/x\n", "[Unit]\nWants=foo-extra.socket\n[Service]\nExecStart=/usr/bin/foo\n"},
		"no Service=":   {"[Socket]\nListenStream=/run/x\n", "[Unit]\nWants=foo-extra.socket\n[Service]\nExecStart=/usr/bin/foo\n"},
		"After only":    {"[Socket]\nService=foo.service\nListenStream=/run/x\n", "[Unit]\nAfter=foo-extra.socket\n[Service]\nExecStart=/usr/bin/foo\n"},
		"Also only":     {"[Socket]\nService=foo.service\nListenStream=/run/x\n", "[Service]\nExecStart=/usr/bin/foo\n[Install]\nAlso=foo-extra.socket\n"},
	} {
		dir := t.TempDir()
		writeUnit(t, dir, "foo-extra.socket", tc.sock)
		desc, _ := sockConvert(t, dir, tc.svc)
		if len(desc.SocketPaths) != 0 {
			t.Errorf("%s: sockets %q opened", name, desc.SocketPaths)
		}
	}
}

// A socket that is only enabled (WantedBy=sockets.target) and not named
// by the service stays unopened, and the warning says it is the owner's.
func TestSystemdSocketEnableOnlyWarns(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo-extra.socket", "[Socket]\nService=foo.service\nListenStream=/run/x\n[Install]\nWantedBy=sockets.target\n")
	desc, warns := sockConvert(t, dir, sockSvc)
	if len(desc.SocketPaths) != 0 || !sockWarned(warns, "owner's decision") {
		t.Errorf("sockets %q, warnings %v", desc.SocketPaths, warns)
	}
}

// systemd counts the nodes of each socket unit on its own: the Symlinks=
// of journald's dev-log socket belong to its one node, whatever else the
// service has. They were left out where it has more nodes.
func TestSystemdSocketSymlinksPerUnit(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/foo/stdout\nListenDatagram=/run/foo/socket\n")
	writeUnit(t, dir, "foo-dev-log.socket", "[Socket]\nListenDatagram=/run/foo/dev-log\nSymlinks=/dev/log\n")
	desc, warns := sockConvert(t, dir, "[Unit]\nWants=foo-dev-log.socket\n[Service]\nExecStart=/usr/bin/foo\nSockets=foo.socket foo-dev-log.socket\n")
	if want := []string{"/dev/log=/run/foo/dev-log"}; !slices.Equal(desc.SocketOpts.Symlinks, want) || sockWarned(warns, "Symlinks") {
		t.Errorf("symlinks %q, want %q; warnings: %v", desc.SocketOpts.Symlinks, want, warns)
	}
	if err := validateSocketOptions(desc); err != nil {
		t.Error(err)
	}
	// Links of a unit without a node are not pointed at another unit's.
	dir = t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/foo/sock\n")
	writeUnit(t, dir, "foo-net.socket", "[Socket]\nListenStream=80\nSymlinks=/run/alias\n")
	desc, warns = sockConvert(t, dir, "[Service]\nExecStart=/usr/bin/foo\nSockets=foo.socket foo-net.socket\n")
	if len(desc.SocketOpts.Symlinks) != 0 || !sockWarned(warns, "foo-net.socket: Symlinks=/run/alias left out") {
		t.Errorf("symlinks %q, warnings %v", desc.SocketOpts.Symlinks, warns)
	}
}

// XAttr* of a socket unit set user.* attributes slinit does not set:
// said, with the value, never dropped silently.
func TestSystemdSocketXAttrWarns(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/foo.sock\nXAttrEntryPoint=user.entry=1\nXAttrListen=user.l=x\nXAttrAccept=user.a=y\n")
	_, warns := sockConvert(t, dir, sockSvc)
	for _, k := range []string{"XAttrEntryPoint=user.entry=1 not carried", "XAttrListen=user.l=x not carried", "XAttrAccept=user.a=y not carried"} {
		if !sockWarned(warns, k) {
			t.Errorf("no %q in %v", k, warns)
		}
	}
}

// A quoted name in a unit list is no unit name to systemd either; it is
// dropped with a note that says so, not one about unit types.
func TestSystemdQuotedUnitListNames(t *testing.T) {
	dir := t.TempDir()
	p := writeUnit(t, dir, "foo.service", "[Unit]\nAfter=\"bar.service\" \"baz.service\"\n[Service]\nExecStart=/bin/true\n")
	c, warns, err := ConvertSystemdUnitIn(p, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.after) != 0 || !sockWarned(warns, "a quoted name is no unit name") || sockWarned(warns, "only .service and .socket") {
		t.Errorf("after %v, warnings %v", c.after, warns)
	}
}

// A unit without ExecStart= whose start would fail here must not run a
// failure action or start on-failure services by that failure.
func TestSystemdNoCommandActions(t *testing.T) {
	dir := t.TempDir()
	p := writeUnit(t, dir, "foo.service", "[Unit]\nSuccessAction=reboot-force\nFailureAction=poweroff\nOnFailure=bar.service\n[Service]\nRemainAfterExit=yes\n")
	c, warns, err := ConvertSystemdUnitIn(p, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	EmitSlinitFile(&out, c)
	text := out.String()
	if strings.Contains(text, "failure-action") || strings.Contains(text, "on-failure") {
		t.Errorf("a failing start would run an action:\n%s", text)
	}
	for _, w := range []string{"FailureAction=poweroff left out", "OnFailure=bar left out", "SuccessAction=reboot will not run"} {
		if !sockWarned(warns, w) {
			t.Errorf("no %q in %v", w, warns)
		}
	}
	// With a command, as before.
	p = writeUnit(t, dir, "baz.service", "[Unit]\nFailureAction=poweroff\n[Service]\nExecStart=/bin/true\n")
	c, _, err = ConvertSystemdUnitIn(p, []string{dir})
	out.Reset()
	EmitSlinitFile(&out, c)
	if err != nil || !strings.Contains(out.String(), "failure-action = poweroff") {
		t.Errorf("%v\n%s", err, out.String())
	}
}

// A masked socket unit stays closed: its mask hides the unit in a later
// directory, and an instance's mask the template.
func TestSystemdSocketMasked(t *testing.T) {
	for name, tc := range map[string]struct{ mask, sock, unit, svc string }{
		"own":               {"app.socket", "app.socket", "app.service", ""},
		"own instance":      {"app@x.socket", "app@.socket", "app@x.service", ""},
		"own template":      {"app@.socket", "app@.socket", "app@x.service", ""},
		"Sockets=":          {"ctl.socket", "ctl.socket", "app.service", "Sockets=ctl.socket\n"},
		"Sockets= instance": {"ctl@m.socket", "ctl@.socket", "app.service", "Sockets=ctl@m.socket\n"},
		"pulled":            {"ctl.socket", "ctl.socket", "app.service", "[Unit]\nWants=ctl.socket\n"},
		"pulled instance":   {"ctl@m.socket", "ctl@.socket", "app.service", "[Unit]\nWants=ctl@m.socket\n"},
	} {
		for how, mask := range map[string]func(string) error{
			"":           nil,
			"/dev/null":  func(p string) error { return os.Symlink("/dev/null", p) },
			"empty file": func(p string) error { return os.WriteFile(p, nil, 0o644) },
		} {
			etc, lib := t.TempDir(), t.TempDir()
			if mask != nil {
				if err := mask(filepath.Join(etc, tc.mask)); err != nil {
					t.Fatal(err)
				}
			}
			writeUnit(t, lib, tc.sock, "[Socket]\nService="+tc.unit+"\nListenStream=/run/x\n")
			p := writeUnit(t, lib, tc.unit, "[Service]\nExecStart=/bin/true\n"+tc.svc)
			cfg, _, err := ConvertSystemdUnitIn(p, []string{etc, lib})
			if err != nil {
				t.Fatalf("%s, %s: %v", name, how, err)
			}
			if v, open := cfg.hasMapped("socket-listen"); open != (mask == nil) {
				t.Errorf("%s, mask %q: socket opened %v %q", name, how, open, v)
			}
		}
	}
}

// What pulled the masked socket in: Wants= goes on without it, Requires=
// fails, as in systemd.
func TestSystemdMaskedSocketPull(t *testing.T) {
	for key, loads := range map[string]bool{"Wants": true, "Requires": false} {
		for _, sock := range []string{"ctl.socket", "ctl@m.socket"} {
			etc, lib := t.TempDir(), t.TempDir()
			if err := os.Symlink("/dev/null", filepath.Join(etc, sock)); err != nil {
				t.Fatal(err)
			}
			writeUnit(t, lib, strings.Replace(sock, "@m", "@", 1), "[Socket]\nService=app.service\nListenStream=/run/x\n")
			writeUnit(t, lib, "app.service", "[Unit]\n"+key+"="+sock+"\n[Service]\nExecStart=/bin/true\n")
			if _, err := instanceLoader(t, etc, lib).LoadService("app"); (err == nil) != loads {
				t.Errorf("%s=%s: %v", key, sock, err)
			}
		}
	}
}

// The conditions of a socket unit, and what it requires, decide in systemd
// whether its sockets are opened. slinit opens them with the service, and
// said nothing. What the service's own unit has as well is not lost.
func TestSystemdSocketUnitGatesReported(t *testing.T) {
	const listen = "[Socket]\nListenStream=/run/foo.sock\n"
	for _, tc := range []struct {
		name, socket, service string
		want, level           string // of the one warning, "" for none
	}{
		{name: "condition", socket: "ConditionUser=!root", level: "WARN", want: "foo.socket: ConditionUser=!root not carried"},
		{name: "assertion", socket: "AssertPathExists=/x", level: "WARN", want: "AssertPathExists=/x not carried"},
		{name: "two, one said", socket: "ConditionPathExists=/x\nConditionPathExists=/y", service: "ConditionPathExists=/x",
			level: "WARN", want: "foo.socket: ConditionPathExists=/y not carried"},
		{name: "the service has it", socket: "ConditionPathExists=!/x", service: "ConditionPathExists=!/x"},
		{name: "taken back", socket: "ConditionPathExists=/x\nConditionPathExists="},
		{name: "triggering", socket: "ConditionPathExists=|/x\nConditionPathExists=|/y", service: "ConditionPathExists=|/x",
			level: "WARN", want: "ConditionPathExists=|/x and ConditionPathExists=|/y not carried"},
		{name: "triggering, the service has them", socket: "ConditionPathExists=|/x\nConditionPathExists=|/y",
			service: "ConditionPathExists=|/x\nConditionPathExists=|/y"},
		{name: "systemd ignores it too", socket: "ConditionPathExists=x"},
		{name: "always holds", socket: "ConditionControlGroupController=v2"},
		{name: "no check for it here", socket: "ConditionCPUPressure=20%", level: "WARN", want: "ConditionCPUPressure=20% not carried"},
		{name: "requires", socket: "Requires=group.service sysinit.target", level: "WARN", want: "does not start group;"},
		{name: "binds to", socket: "BindsTo=other.service", level: "WARN", want: "does not start other;"},
		{name: "wants", socket: "Wants=issue.service", level: "NOTE", want: "does not start issue;"},
		{name: "the service requires it", socket: "Requires=group.service", service: "Requires=group.service\nAfter=group.service"},
		{name: "its own service, a target", socket: "BindsTo=foo.service\nRequires=sysinit.target"},
	} {
		dir := t.TempDir()
		writeUnit(t, dir, "foo.socket", "[Unit]\n"+tc.socket+"\n"+listen)
		_, warns := sockConvert(t, dir, "[Unit]\n"+tc.service+"\n"+sockSvc)
		var got []SystemdWarning
		for _, w := range warns {
			if strings.HasPrefix(w.Msg, "foo.socket: ") && strings.Contains(w.Msg, " not carried: ") {
				got = append(got, w)
			}
		}
		if tc.level == "" {
			if len(got) != 0 {
				t.Errorf("%s: %v, want nothing", tc.name, got)
			}
		} else if len(got) != 1 || got[0].Level != tc.level || !strings.Contains(got[0].Msg, tc.want) {
			t.Errorf("%s: %v, want one %s with %q", tc.name, got, tc.level, tc.want)
		}
	}
	// Sockets that are not opened are gated by nothing.
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Unit]\nConditionUser=!root\n"+listen)
	if _, warns := sockConvert(t, dir, "[Service]\nType=oneshot\nExecStart=/bin/true\n"); sockWarned(warns, "ConditionUser") {
		t.Errorf("oneshot: %v", warns)
	}
}
