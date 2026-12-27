package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestSystemdDeviceFilter(t *testing.T) {
	_, warns, desc := lcConvert(t, "DevicePolicy=closed\nDeviceAllow=/dev/fuse rw\nDeviceAllow=char-pts rw\nDeviceAllow=block-loop")
	if desc.DevicePolicy != "closed" || strings.Join(desc.DeviceAllow, "|") != "/dev/fuse rw|char-pts rw|block-loop" {
		t.Errorf("policy %q allow %q", desc.DevicePolicy, desc.DeviceAllow)
	}
	// A cgroup of its own, as systemd gives every service.
	if desc.Slice != "system.slice" || !lcWarned(warns, "NOTE", "slice = system.slice") {
		t.Errorf("slice %q warns %v", desc.Slice, warns)
	}
	// Slice= kept; an empty DeviceAllow= clears; auto is carried.
	_, _, desc = lcConvert(t, "Slice=foo.slice\nDevicePolicy=auto\nDeviceAllow=/dev/a\nDeviceAllow=\nDeviceAllow=/dev/b r")
	if desc.DevicePolicy != "auto" || strings.Join(desc.DeviceAllow, "|") != "/dev/b r" || desc.Slice != "foo.slice" {
		t.Errorf("policy %q allow %q slice %q", desc.DevicePolicy, desc.DeviceAllow, desc.Slice)
	}
	// A value slinit cannot take refuses the unit: it confines.
	for _, bad := range []string{"DeviceAllow=/dev/sda rx", "DevicePolicy=open", "DeviceAllow=sda"} {
		if _, err := lcConvertErr(t, bad); err == nil {
			t.Errorf("%s converted", bad)
		}
	}
}

// lcConvertErr loads a unit with the [Service] lines directly and
// returns the loader's error.
func lcConvertErr(t *testing.T, lines string) (*ServiceDescription, error) {
	t.Helper()
	p := writeUnit(t, t.TempDir(), "lc.service", "[Service]\nExecStart=/usr/bin/lc\n"+lines+"\n")
	return SystemdUnitToServiceDescription(p, "lc")
}

// Natively: device-allow lines add up, a bad one is a parse error, and
// the filter without a cgroup of the service's own is refused, as on
// the daemon's shared cgroup it would confine every service there.
func TestDeviceFilterSettings(t *testing.T) {
	desc, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\ndevice-policy = strict\n"+
		"device-allow = /dev/null rw\ndevice-allow += char-pts\n"), "x", "x")
	if err != nil || desc.DevicePolicy != "strict" || strings.Join(desc.DeviceAllow, "|") != "/dev/null rw|char-pts" {
		t.Fatalf("%v %q %q", err, desc.DevicePolicy, desc.DeviceAllow)
	}
	for _, bad := range []string{"device-policy = open", "device-allow = /dev/null x", "device-allow = null"} {
		if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+bad+"\n"), "x", "x"); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	for _, c := range []struct {
		extra string
		ok    bool
	}{{"", false}, {"slice = system.slice\n", true}, {"cgroup = /sys/fs/cgroup/x\n", true}} {
		dir := t.TempDir()
		writeNSServiceFile(t, dir, "d", "type = process\ncommand = /bin/true\ndevice-policy = closed\n"+c.extra)
		ss := service.NewServiceSet(&testServiceLogger{})
		loader := NewDirLoader(ss, []string{dir})
		ss.SetLoader(loader)
		_, err := loader.LoadService("d")
		if (err == nil) != c.ok || (err != nil && !strings.Contains(err.Error(), "cgroup of the service's own")) {
			t.Errorf("with %q: err %v", c.extra, err)
		}
	}
}

func TestSystemdIPFilter(t *testing.T) {
	_, warns, desc := lcConvert(t, "IPAddressDeny=any\nIPAddressAllow=localhost\nIPAddressAllow=10.0.0.0/8 ::1")
	if strings.Join(desc.IPAddressDeny, "|") != "any" || strings.Join(desc.IPAddressAllow, "|") != "localhost|10.0.0.0/8 ::1" {
		t.Errorf("deny %q allow %q", desc.IPAddressDeny, desc.IPAddressAllow)
	}
	if desc.Slice != "system.slice" || !lcWarned(warns, "NOTE", "slice = system.slice") {
		t.Errorf("slice %q", desc.Slice)
	}
	_, _, desc = lcConvert(t, "IPAddressDeny=any\nIPAddressDeny=")
	if len(desc.IPAddressDeny) != 0 {
		t.Errorf("an empty IPAddressDeny= left %q", desc.IPAddressDeny)
	}
	if _, err := lcConvertErr(t, "IPAddressDeny=10.0.0.0/33"); err == nil {
		t.Error("a bad prefix converted")
	}
	// Natively, and refused without a cgroup of its own.
	d, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nip-address-deny = any\nip-address-allow += localhost\n"), "x", "x")
	if err != nil || strings.Join(d.IPAddressDeny, "|") != "any" || strings.Join(d.IPAddressAllow, "|") != "localhost" {
		t.Fatalf("%v %q %q", err, d.IPAddressDeny, d.IPAddressAllow)
	}
	dir := t.TempDir()
	writeNSServiceFile(t, dir, "i", "type = process\ncommand = /bin/true\nip-address-deny = any\n")
	ss := service.NewServiceSet(&testServiceLogger{})
	loader := NewDirLoader(ss, []string{dir})
	ss.SetLoader(loader)
	if _, err := loader.LoadService("i"); err == nil || !strings.Contains(err.Error(), "cgroup of the service's own") {
		t.Errorf("no own cgroup: %v", err)
	}
}

// Review fixes: a later DevicePolicy=auto relaxes an earlier strict; an
// empty one is ignored, not a refusal; auto alone makes no filter and
// needs no cgroup; a filter on the cgroup root or a slice is refused.
func TestDeviceFilterEdges(t *testing.T) {
	_, _, desc := lcConvert(t, "DevicePolicy=strict\nDevicePolicy=auto")
	if desc.DevicePolicy != "auto" || desc.Slice != "" {
		t.Errorf("strict then auto: policy %q slice %q", desc.DevicePolicy, desc.Slice)
	}
	_, _, desc = lcConvert(t, "DevicePolicy=closed\nDevicePolicy=")
	if desc.DevicePolicy != "closed" {
		t.Errorf("an empty DevicePolicy= changed it to %q", desc.DevicePolicy)
	}
	for _, c := range []struct {
		body string
		ok   bool
	}{
		{"device-policy = auto\n", true},
		{"device-policy = closed\ncgroup = /sys/fs/cgroup\n", false},
		{"device-policy = closed\ncgroup = /sys/fs/cgroup/system.slice\n", false},
		{"ip-address-deny = any\ncgroup = /sys/fs/cgroup/\n", false},
		{"ip-address-deny = any\ncgroup = /sys/fs/cgroup/svc-x\n", true},
	} {
		dir := t.TempDir()
		writeNSServiceFile(t, dir, "e", "type = process\ncommand = /bin/true\n"+c.body)
		ss := service.NewServiceSet(&testServiceLogger{})
		loader := NewDirLoader(ss, []string{dir})
		ss.SetLoader(loader)
		if _, err := loader.LoadService("e"); (err == nil) != c.ok {
			t.Errorf("%q: err %v", c.body, err)
		}
	}
}

// IP filter review fixes: systemd's localhost spellings, a bad word of
// IPAddressAllow= skipped (one of IPAddressDeny= still refuses), and a
// filter on a cgroup holding another service refused.
func TestIPFilterEdges(t *testing.T) {
	_, warns, desc := lcConvert(t, "IPAddressDeny=any\nIPAddressAllow=localhost.localdomain 10.0.0.300 ::1")
	if strings.Join(desc.IPAddressAllow, "|") != "localhost.localdomain ::1" || !lcWarned(warns, "WARN", "skipped") {
		t.Errorf("allow %q warns %v", desc.IPAddressAllow, warns)
	}
	if _, err := lcConvertErr(t, "IPAddressDeny=10.0.0.300"); err == nil {
		t.Error("a bad IPAddressDeny= word converted")
	}
	dir := t.TempDir()
	writeNSServiceFile(t, dir, "a", "type = process\ncommand = /bin/true\nslice = apps\n")
	writeNSServiceFile(t, dir, "b", "type = process\ncommand = /bin/true\ncgroup = /sys/fs/cgroup/apps\nip-address-deny = any\n")
	ss := service.NewServiceSet(&testServiceLogger{})
	loader := NewDirLoader(ss, []string{dir})
	ss.SetLoader(loader)
	if _, err := loader.LoadService("a"); err != nil {
		t.Fatal(err)
	}
	if _, err := loader.LoadService("b"); err == nil || !strings.Contains(err.Error(), "would confine service 'a'") {
		t.Errorf("b over a's slice: %v", err)
	}
	ss.SetDefaultCgroupPath("/sys/fs/cgroup/slinit")
	writeNSServiceFile(t, dir, "c", "type = process\ncommand = /bin/true\ncgroup = /sys/fs/cgroup/slinit\ndevice-allow = /dev/null\n")
	if _, err := loader.LoadService("c"); err == nil || !strings.Contains(err.Error(), "shared default") {
		t.Errorf("c on the default cgroup: %v", err)
	}
	ss.SetDefaultCgroupPath("/sys/fs/cgroup/top/slinit")
	writeNSServiceFile(t, dir, "d", "type = process\ncommand = /bin/true\ncgroup = /sys/fs/cgroup/top\ndevice-allow = /dev/null\n")
	if _, err := loader.LoadService("d"); err == nil || !strings.Contains(err.Error(), "shared default") {
		t.Errorf("d above the default cgroup: %v", err)
	}
}

func TestSystemdRequiresMountsFor(t *testing.T) {
	writeUnitBody := "[Unit]\nRequiresMountsFor=/var/lib/foo /srv/x\nRequiresMountsFor=/var/lib/foo\n[Service]\nExecStart=/usr/bin/lc\n"
	p := writeUnit(t, t.TempDir(), "lc.service", writeUnitBody)
	desc, err := SystemdUnitToServiceDescription(p, "lc")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, pr := range desc.Predicates {
		if pr.IsAssert && pr.Kind == service.PredMountsFor {
			got = append(got, pr.Param)
		}
	}
	if strings.Join(got, "|") != "/var/lib/foo|/srv/x" {
		t.Errorf("assert-mounts-for %q", got)
	}
	// A line whose every path is left out says so, and nothing about an
	// assert-mounts-for it did not write.
	p = writeUnit(t, t.TempDir(), "lc.service", "[Unit]\nRequiresMountsFor=relative/x\n[Service]\nExecStart=/usr/bin/lc\n")
	_, warns, err := ConvertSystemdUnit(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range warns {
		if strings.Contains(w.Msg, "→ assert-mounts-for") {
			t.Errorf("noted an assert-mounts-for that was not written: %v", w)
		}
	}
	p = writeUnit(t, t.TempDir(), "lc.service", "[Unit]\nRequiresMountsFor=/a\nRequiresMountsFor=\n[Service]\nExecStart=/usr/bin/lc\n")
	desc, _ = SystemdUnitToServiceDescription(p, "lc")
	if len(desc.Predicates) != 0 {
		t.Errorf("an empty RequiresMountsFor= left %v", desc.Predicates)
	}
}

// WantsMountsFor=, the weak form: wants-mounts-for, each assignment
// adding, an empty one clearing; no predicate, so nothing fails or
// skips the start.
func TestSystemdWantsMountsFor(t *testing.T) {
	desc, warns := sockConvert(t, t.TempDir(), "[Unit]\nWantsMountsFor=/var/lib/foo /srv/x\nWantsMountsFor=/var/lib/foo /data\n"+
		"WantsMountsFor=relative\n[Service]\nExecStart=/usr/bin/lc\n")
	if got := strings.Join(desc.WantsMountsFor, "|"); got != "/var/lib/foo|/srv/x|/data" {
		t.Errorf("wants-mounts-for %q", got)
	}
	if len(desc.Predicates) != 0 {
		t.Errorf("predicates %v: the weak form must not fail or skip the start", desc.Predicates)
	}
	if !sockWarned(warns, "→ wants-mounts-for") || !sockWarned(warns, `"relative" cannot be expressed`) ||
		sockWarned(warns, "no slinit equivalent") {
		t.Errorf("warns %v", warns)
	}
	desc, _ = sockConvert(t, t.TempDir(), "[Unit]\nWantsMountsFor=/a\nWantsMountsFor=\nWantsMountsFor=/b\n[Service]\nExecStart=/usr/bin/lc\n")
	if got := strings.Join(desc.WantsMountsFor, "|"); got != "/b" {
		t.Errorf("after an empty WantsMountsFor=: %q", got)
	}
}

// The native directive: absolute paths, each line adding, empty
// clearing, duplicates once.
func TestWantsMountsForDirective(t *testing.T) {
	d, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nwants-mounts-for = /srv/a /srv/b/\n"+
		"wants-mounts-for += /srv/a /home\n"), "x", "x")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(d.WantsMountsFor, "|"); got != "/srv/a|/srv/b|/home" {
		t.Errorf("%q", got)
	}
	d, err = Parse(strings.NewReader("type = process\ncommand = /bin/true\nwants-mounts-for = /srv/a\nwants-mounts-for =\n"), "x", "x")
	if err != nil || len(d.WantsMountsFor) != 0 {
		t.Errorf("empty did not clear: %v %v", d.WantsMountsFor, err)
	}
	if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nwants-mounts-for = srv\n"), "x", "x"); err == nil {
		t.Error("a relative path accepted")
	}
}

func TestStartOnUnitActiveSecFloor(t *testing.T) {
	if _, err := Parse(strings.NewReader("type = scripted\ncommand = /bin/true\nstart-on-unit-active-sec = 1ms\n"), "x", "x"); err == nil {
		t.Error("start-on-unit-active-sec = 1ms accepted")
	}
	if _, err := Parse(strings.NewReader("type = scripted\ncommand = /bin/true\nstart-on-unit-active-sec = 1s\n"), "x", "x"); err != nil {
		t.Error(err)
	}
}

// SocketBindAllow= / SocketBindDeny= map one rule per assignment, an
// empty one clears, a bad deny rule refuses the unit and a bad allow
// rule is skipped; natively the filter needs a cgroup of its own.
func TestSystemdSocketBind(t *testing.T) {
	_, warns, desc := lcConvert(t, "SocketBindAllow=ipv6:10000-65535\nSocketBindAllow=tcp:80\nSocketBindDeny=any")
	if strings.Join(desc.SocketBindAllow, "|") != "ipv6:10000-65535|tcp:80" || strings.Join(desc.SocketBindDeny, "|") != "any" {
		t.Errorf("allow %q deny %q", desc.SocketBindAllow, desc.SocketBindDeny)
	}
	if desc.Slice != "system.slice" || !lcWarned(warns, "NOTE", "slice = system.slice") {
		t.Errorf("slice %q", desc.Slice)
	}
	_, _, desc = lcConvert(t, "SocketBindDeny=any\nSocketBindDeny=")
	if len(desc.SocketBindDeny) != 0 {
		t.Errorf("an empty SocketBindDeny= left %q", desc.SocketBindDeny)
	}
	if _, err := lcConvertErr(t, "SocketBindDeny=sctp"); err == nil {
		t.Error("a bad deny rule converted")
	}
	_, warns, desc = lcConvert(t, "SocketBindAllow=sctp\nSocketBindAllow=udp")
	if strings.Join(desc.SocketBindAllow, "|") != "udp" || !lcWarned(warns, "WARN", "skipped") {
		t.Errorf("bad allow rule: %q %+v", desc.SocketBindAllow, warns)
	}
	d, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nsocket-bind-deny = any\nsocket-bind-allow += tcp:443\n"), "x", "x")
	if err != nil || strings.Join(d.SocketBindDeny, "|") != "any" || strings.Join(d.SocketBindAllow, "|") != "tcp:443" {
		t.Fatalf("%v %q %q", err, d.SocketBindDeny, d.SocketBindAllow)
	}
	if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nsocket-bind-deny = tcp:ipv4\n"), "x", "x"); err == nil {
		t.Error("a bad rule parsed")
	}
	dir := t.TempDir()
	writeNSServiceFile(t, dir, "b", "type = process\ncommand = /bin/true\nsocket-bind-deny = any\n")
	ss := service.NewServiceSet(&testServiceLogger{})
	loader := NewDirLoader(ss, []string{dir})
	ss.SetLoader(loader)
	if _, err := loader.LoadService("b"); err == nil || !strings.Contains(err.Error(), "cgroup of the service's own") {
		t.Errorf("no own cgroup: %v", err)
	}
}

// The device word of DeviceAllow= takes specifiers, as in systemd:
// DeviceAllow=/dev/%N was passed on as the literal path /dev/%N, which
// allowed no device at all.
func TestSystemdDeviceAllowSpecifiers(t *testing.T) {
	_, _, desc := lcConvert(t, "DevicePolicy=closed\nDeviceAllow=/dev/%N rw\nDeviceAllow=/dev/%%x\tr")
	if got := strings.Join(desc.DeviceAllow, "|"); got != "/dev/lc rw|/dev/%x\tr" {
		t.Errorf("device-allow = %q", got)
	}
	// An unknown specifier is not a device: the unit is refused, as
	// before, rather than loaded with a rule that matches nothing.
	if _, err := lcConvertErr(t, "DeviceAllow=%Q rw"); err == nil {
		t.Error("DeviceAllow=%Q converted")
	}
}

// RestrictNetworkInterfaces= and BindNetworkInterface=: applied, with a
// cgroup of the service's own to put the filter on; what would leave the
// service less confined than the unit asks refuses it.
func TestSystemdNetworkInterfaces(t *testing.T) {
	_, warns, desc := lcConvert(t, "RestrictNetworkInterfaces=eth0,eth1\nRestrictNetworkInterfaces=\"lo\"\nRestrictNetworkInterfaces=~eth1\nBindNetworkInterface=vrf-%j")
	if strings.Join(desc.RestrictNetworkInterfaces, "|") != "eth0 eth1|lo|~eth1" || !strings.HasPrefix(desc.BindNetworkInterface, "vrf-") ||
		strings.Contains(desc.BindNetworkInterface, "%") {
		t.Errorf("restrict %q bind %q", desc.RestrictNetworkInterfaces, desc.BindNetworkInterface)
	}
	if desc.Slice != "system.slice" || lcWarned(warns, "WARN", "") {
		t.Errorf("slice %q, warnings %+v", desc.Slice, warns)
	}
	_, _, desc = lcConvert(t, "RestrictNetworkInterfaces=eth0\nRestrictNetworkInterfaces=\nBindNetworkInterface=eth0\nBindNetworkInterface=")
	if len(desc.RestrictNetworkInterfaces) != 0 || desc.BindNetworkInterface != "" || desc.Slice != "" {
		t.Errorf("empty assignments left %q %q %q", desc.RestrictNetworkInterfaces, desc.BindNetworkInterface, desc.Slice)
	}
	// Only an empty value resets the list: "" in quotes is one name too few.
	_, _, desc = lcConvert(t, "RestrictNetworkInterfaces=eth0\nRestrictNetworkInterfaces=\"\"")
	if strings.Join(desc.RestrictNetworkInterfaces, "|") != "eth0" {
		t.Errorf("an empty name in quotes: %q", desc.RestrictNetworkInterfaces)
	}
	_, warns, desc = lcConvert(t, "RestrictNetworkInterfaces=eth0 a/b")
	if strings.Join(desc.RestrictNetworkInterfaces, "|") != "eth0" || !lcWarned(warns, "WARN", "skipped") {
		t.Errorf("a bad name in an allow-list: %q %+v", desc.RestrictNetworkInterfaces, warns)
	}
	for _, bad := range []string{"RestrictNetworkInterfaces=~eth0 a/b", "RestrictNetworkInterfaces=a/b",
		`RestrictNetworkInterfaces=~"a,b"`, "BindNetworkInterface=all"} {
		if _, err := lcConvertErr(t, bad); err == nil {
			t.Errorf("%s: loaded", bad)
		}
	}
	// A later line takes the refusal back.
	_, _, desc = lcConvert(t, "RestrictNetworkInterfaces=a/b\nRestrictNetworkInterfaces=\nBindNetworkInterface=all\nBindNetworkInterface=eth0")
	if len(desc.RestrictNetworkInterfaces) != 0 || desc.BindNetworkInterface != "eth0" {
		t.Errorf("after a reset: %q %q", desc.RestrictNetworkInterfaces, desc.BindNetworkInterface)
	}
}

// The native settings need a cgroup of the service's own and the network
// namespace the interfaces are looked up in.
func TestNetworkInterfaceSettings(t *testing.T) {
	const svc = "type = process\ncommand = /bin/true\n"
	d, err := Parse(strings.NewReader(svc+"restrict-network-interfaces = eth0\nrestrict-network-interfaces += lo\nbind-network-interface = eth0\n"), "x", "x")
	if err != nil || strings.Join(d.RestrictNetworkInterfaces, "|") != "eth0|lo" || d.BindNetworkInterface != "eth0" {
		t.Fatalf("%v %+v", err, d)
	}
	for _, bad := range []string{"restrict-network-interfaces = ~", "restrict-network-interfaces = a/b", "bind-network-interface = a b"} {
		if _, err := Parse(strings.NewReader(svc+bad+"\n"), "x", "x"); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
	for settings, want := range map[string]string{
		"restrict-network-interfaces = lo\n":                                                    "restrict-network-interfaces / bind-network-interface need a cgroup",
		"bind-network-interface = lo\nslice = a.slice\nnetwork-namespace-path = /run/netns/x\n": "network-namespace-path",
		"bind-network-interface = lo\nslice = a.slice\n":                                        "",
	} {
		d, err := Parse(strings.NewReader(svc+settings), "x", "x")
		if err != nil {
			t.Fatal(err)
		}
		if got := cgroupFilterProblem(d); (got == "") != (want == "") || !strings.Contains(got, want) {
			t.Errorf("%q: %q, want %q", settings, got, want)
		}
	}
}

// systemd turns PrivateDevices=yes into DevicePolicy=closed as well, and
// slinit's private-devices has no device filter: said once, unless the unit
// has a filter, or no private /dev.
func TestSystemdPrivateDevicesUnfilteredWarned(t *testing.T) {
	const told = "not the device filter"
	for lines, want := range map[string]int{
		"PrivateDevices=yes":                                     1,
		"PrivateDevices=yes\nPrivateDevices=yes":                 1,
		"PrivateDevices=yes\nDevicePolicy=auto":                  1,
		"PrivateDevices=yes\nDevicePolicy=closed\nDevicePolicy=": 0, // an empty one is ignored
		"PrivateDevices=yes\nDevicePolicy=closed":                0,
		"DevicePolicy=strict\nPrivateDevices=yes":                0,
		"PrivateDevices=yes\nDeviceAllow=/dev/null rw":           0,
		"PrivateDevices=yes\nPrivateDevices=no":                  0,
		"PrivateDevices=no":                                      0,
		"PrivateDevices=yes\nUser=root":                          1,
		"PrivateDevices=yes\nUser=nobody":                        0,
		"PrivateDevices=yes\nDynamicUser=yes":                    0,
	} {
		_, warns, _ := lcConvert(t, lines)
		got := 0
		for _, w := range warns {
			if w.Level == "WARN" && strings.Contains(w.Msg, told) {
				got++
			}
		}
		if got != want {
			t.Errorf("%q: warned %d times, want %d: %v", lines, got, want, warns)
		}
	}
	_, warns, _ := lcConvert(t, "PrivateDevices=yes\nUser=nobody")
	if !slices.ContainsFunc(warns, func(w SystemdWarning) bool { return w.Level == "NOTE" && strings.Contains(w.Msg, told) }) {
		t.Errorf("User=nobody: no note: %v", warns)
	}
	// A user instance attaches no filter: the advice would keep the
	// service from starting.
	p := writeUnit(t, t.TempDir(), "u.service", "[Service]\nExecStart=/bin/true\nPrivateDevices=yes\n")
	_, warns, err := ConvertSystemdUnitFor(&ManagerScope{User: true}, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range warns {
		if strings.Contains(w.Msg, told) {
			t.Errorf("user instance: %v", w)
		}
	}
}

// systemd's ProtectClock=yes is DeviceAllow=char-rtc r as well: with a filter
// in the unit the clock can be read, and without one DevicePolicy=auto becomes
// closed, which slinit does not do and has to say.
func TestSystemdProtectClockDevices(t *testing.T) {
	for _, tc := range []struct {
		lines, level string // of the warning, "" for none
		allow        bool   // device-allow = char-rtc r
	}{
		{lines: "ProtectClock=yes", level: "WARN"},
		{lines: "ProtectClock=yes\nUser=root", level: "WARN"},
		{lines: "ProtectClock=yes\nDevicePolicy=auto", level: "WARN"},
		{lines: "ProtectClock=yes\nDeviceAllow=/dev/null\nDeviceAllow=", level: "WARN"},
		{lines: "ProtectClock=yes\nRootDirectory=/srv", level: "WARN"},
		{lines: "ProtectClock=yes\nUser=nobody", level: "NOTE"},
		{lines: "ProtectClock=yes\nDynamicUser=yes", level: "NOTE"},
		{lines: "ProtectClock=yes\nDevicePolicy=closed", allow: true},
		{lines: "DevicePolicy=strict\nProtectClock=yes", allow: true},
		{lines: "ProtectClock=yes\nDeviceAllow=char-tty rw", allow: true},
		{lines: "ProtectClock=yes\nPrivateDevices=yes\nDeviceAllow=char-tty rw", allow: true},
		{lines: "ProtectClock=yes\nPrivateDevices=yes"}, // one warning, PrivateDevices='s
		{lines: "ProtectClock=yes\nProtectClock=no\nDevicePolicy=closed"},
		{lines: "ProtectClock=no"},
	} {
		out, warns, desc := lcConvert(t, tc.lines)
		if got := slices.Contains(desc.DeviceAllow, "char-rtc r"); got != tc.allow {
			t.Errorf("%q: char-rtc allowed = %v, want %v:\n%s", tc.lines, got, tc.allow, out)
		}
		level, private := "", 0
		for _, w := range warns {
			if strings.HasPrefix(w.Msg, "ProtectClock=yes: slinit") {
				level += w.Level
			}
			if strings.HasPrefix(w.Msg, "PrivateDevices=yes: slinit") {
				private++
			}
		}
		if level != tc.level {
			t.Errorf("%q: level %q, want %q: %v", tc.lines, level, tc.level, warns)
		}
		if want := tc.lines == "ProtectClock=yes\nPrivateDevices=yes"; (private == 1) != want {
			t.Errorf("%q: %d PrivateDevices= warnings", tc.lines, private)
		}
	}
	p := writeUnit(t, t.TempDir(), "u.service", "[Service]\nExecStart=/bin/true\nProtectClock=yes\n")
	_, warns, err := ConvertSystemdUnitFor(&ManagerScope{User: true}, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range warns {
		if strings.Contains(w.Msg, "ProtectClock=") {
			t.Errorf("user instance: %v", w)
		}
	}
}
