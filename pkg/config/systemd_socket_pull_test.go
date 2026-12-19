package config

import (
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

// Not read: a socket of another name that is for another service, one
// that says nothing (its namesake's), one named only by After= or Also=.
func TestSystemdSocketPulledNotRead(t *testing.T) {
	for name, tc := range map[string]struct{ sock, svc string }{
		"other service": {"[Socket]\nService=bar.service\nListenStream=/run/x\n", "[Unit]\nWants=foo-extra.socket\n[Service]\nExecStart=/usr/bin/foo\n"},
		"no Service=":   {"[Socket]\nListenStream=/run/x\n", "[Unit]\nWants=foo-extra.socket\n[Service]\nExecStart=/usr/bin/foo\n"},
		"After only":    {"[Socket]\nService=foo.service\nListenStream=/run/x\n", "[Unit]\nAfter=foo-extra.socket\n[Service]\nExecStart=/usr/bin/foo\n"},
		"Also only":     {"[Socket]\nService=foo.service\nListenStream=/run/x\n", "[Service]\nExecStart=/usr/bin/foo\n[Install]\nAlso=foo-extra.socket\n"},
		"reset":         {"[Socket]\nService=foo.service\nListenStream=/run/x\n", "[Unit]\nWants=foo-extra.socket\nWants=\n[Service]\nExecStart=/usr/bin/foo\n"},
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
// service has. slinit has one target per service, so with more nodes the
// links are left out loudly, and name the node systemd would use.
func TestSystemdSocketSymlinksPerUnit(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/foo/stdout\nListenDatagram=/run/foo/socket\n")
	writeUnit(t, dir, "foo-dev-log.socket", "[Socket]\nListenDatagram=/run/foo/dev-log\nSymlinks=/dev/log\n")
	desc, warns := sockConvert(t, dir, "[Unit]\nWants=foo-dev-log.socket\n[Service]\nExecStart=/usr/bin/foo\nSockets=foo.socket foo-dev-log.socket\n")
	if len(desc.SocketOpts.Symlinks) != 0 {
		t.Errorf("symlinks %q made towards an ambiguous target", desc.SocketOpts.Symlinks)
	}
	if !sockWarned(warns, "foo-dev-log.socket: Symlinks=/dev/log left out") || !sockWarned(warns, "/run/foo/dev-log") {
		t.Errorf("warnings: %v", warns)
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
