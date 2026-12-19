package config

import (
	"slices"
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
