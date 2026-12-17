package config

import "testing"

// Lines systemd ignores in a trigger unit leave what was set before them.
func TestSystemdTimerBadLines(t *testing.T) {
	for _, c := range []struct {
		timer      string
		on         bool
		delay      string
		persistent bool
		warn       string
	}{
		{"OnCalendar=daily\nUnit=\n", true, "0s", false, "Unit= names no unit"},
		{"OnCalendar=daily\nUnit=junk\n", true, "0s", false, "Unit=junk names no unit"},
		{"OnCalendar=daily\nUnit=%p.service\n", true, "0s", false, ""},
		{"OnCalendar=daily\nUnit=%n\n", false, "0s", false, "foo.timer, not this service"},
		{"OnCalendar=daily\nUnit=x.target\n", false, "0s", false, "x.target, not this service"},
		{"OnCalendar=daily\nRandomizedDelaySec=1h\nRandomizedDelaySec=junk\n", true, "1h0m0s", false, "RandomizedDelaySec=junk"},
		{"OnCalendar=daily\nRandomizedDelaySec=1h\nRandomizedDelaySec=0\n", true, "0s", false, ""},
		{"OnCalendar=daily\nPersistent=yes\nPersistent=\n", true, "0s", true, "Persistent="},
		{"OnCalendar=daily\nPersistent=yes\nPersistent=no\n", true, "0s", false, ""},
		{"OnCalendar=daily\nOnBootSec=1m\nOnBootSec=2m\n", true, "0s", false, "slinit keeps the earliest"},
	} {
		dir := t.TempDir()
		writeUnit(t, dir, "foo.timer", "[Timer]\n"+c.timer)
		desc, warns := sockConvert(t, dir, sockSvc)
		if (desc.StartOnCalendar != "") != c.on || desc.StartOnCalendarRandomizedDelay.String() != c.delay || desc.StartOnCalendarPersistent != c.persistent {
			t.Errorf("%q: calendar %q, delay %v, persistent %v", c.timer, desc.StartOnCalendar, desc.StartOnCalendarRandomizedDelay, desc.StartOnCalendarPersistent)
		}
		if c.warn != "" && !sockWarned(warns, c.warn) {
			t.Errorf("%q: no warning with %q: %v", c.timer, c.warn, warns)
		}
	}
}

func TestSystemdSocketBadLines(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/a\nReusePort=yes\nReusePort=x\nService=\nService=foo\n")
	desc, warns := sockConvert(t, dir, sockSvc)
	if len(desc.SocketPaths) != 1 || !desc.SocketReusePort {
		t.Errorf("sockets %q, reuse-port %v: %v", desc.SocketPaths, desc.SocketReusePort, warns)
	}
	if !sockWarned(warns, "ReusePort=x is no boolean") || !sockWarned(warns, "Service=foo names no unit") {
		t.Errorf("warnings: %v", warns)
	}

	writeUnit(t, dir, "lpd.socket", "[Socket]\nListenStream=515\nAccept=yes\nAccept=junk\n")
	writeUnit(t, dir, "lpd@.service", "[Service]\nExecStart=/bin/lpd\n")
	if tmpl, accept, err := SystemdAcceptTemplate(nil, []string{dir}, "lpd"); !accept || err != nil {
		t.Errorf("Accept=junk took back Accept=yes: %q, %v", tmpl, err)
	}
	_, dl, _ := cycleLoader(t, t.TempDir())
	dl.SetSystemdDirs([]string{dir})
	if d, _, err := dl.findAndParse("lpd"); err != nil || !d.SocketAccept {
		t.Errorf("lpd: %v", err)
	}
}

func TestSystemdPathBadLines(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.path", "[Path]\nPathExists=/run/x\nUnit=\nMakeDirectory=yes\nMakeDirectory=x\n")
	desc, warns := sockConvert(t, dir, sockSvc)
	if !desc.ManualStart || !sockWarned(warns, "MakeDirectory=x is no boolean") || !sockWarned(warns, "Unit= names no unit") {
		t.Errorf("foo.path not read: %v", warns)
	}
}
