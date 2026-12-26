package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func sockConvert(t *testing.T, dir, svcUnit string) (*ServiceDescription, []SystemdWarning) {
	t.Helper()
	p := writeUnit(t, dir, "foo.service", svcUnit)
	_, warns, err := ConvertSystemdUnitIn(p, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	desc, err := SystemdUnitToServiceDescription(p, "foo", dir)
	if err != nil {
		t.Fatal(err)
	}
	return desc, warns
}

func sockWarned(warns []SystemdWarning, sub string) bool {
	for _, w := range warns {
		if strings.Contains(w.Msg, sub) {
			return true
		}
	}
	return false
}

const sockSvc = "[Service]\nExecStart=/usr/bin/foo\n"

func TestSystemdSocketPairIsRead(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/foo/foo.sock\nListenStream=8080\n"+
		"ListenStream=127.0.0.1:9090\nListenDatagram=[::1]:53\nSocketMode=0660\nSocketUser=0\nSocketGroup=0\n"+
		"Backlog=128\nFileDescriptorName=foo\n[Install]\nWantedBy=sockets.target\n")
	desc, warns := sockConvert(t, dir, sockSvc)
	want := []string{"/run/foo/foo.sock", "tcp:[::]:8080", "tcp:127.0.0.1:9090", "udp:[::1]:53"}
	if !slices.Equal(desc.SocketPaths, want) {
		t.Errorf("socket-listen %q, want %q", desc.SocketPaths, want)
	}
	if sockMode(desc) != 0o660 || sockUID(desc) != 0 || sockGID(desc) != 0 {
		t.Errorf("perms %o uid %d gid %d", sockMode(desc), sockUID(desc), sockGID(desc))
	}
	if sockWarned(warns, "FileDescriptorName") || sockWarned(warns, "Backlog") {
		t.Errorf("notes: %v", warns)
	}
	if !slices.Equal(desc.SocketOpts.FDNames, []string{"foo"}) {
		t.Errorf("socket-fdname %q, want [foo]", desc.SocketOpts.FDNames)
	}
}

// 0.0.0.0 is the IPv4 wildcard alone, and BindIPv6Only=ipv6-only keeps an
// IPv6 listener off IPv4, wherever the line stands: rpcbind.socket has both
// addresses on one port, and slinit opens them.
func TestSystemdSocketAddressFamily(t *testing.T) {
	for _, tc := range []struct {
		name, socket string
		want         []string
		warn         string
	}{
		{name: "rpcbind", socket: "BindIPv6Only=ipv6-only\nListenStream=0.0.0.0:111\nListenDatagram=0.0.0.0:111\nListenStream=[::]:111\nListenDatagram=[::]:111\n",
			want: []string{"tcp4:0.0.0.0:111", "udp4:0.0.0.0:111", "tcp6:[::]:111", "udp6:[::]:111"}},
		{name: "after the listeners, port alone", socket: "ListenStream=80\nListenStream=127.0.0.1:81\nBindIPv6Only=yes\n",
			want: []string{"tcp6:[::]:80", "tcp:127.0.0.1:81"}},
		{name: "both", socket: "BindIPv6Only=ipv6-only\nListenStream=80\nBindIPv6Only=both\n", want: []string{"tcp:[::]:80"}},
		{name: "default", socket: "ListenStream=80\nBindIPv6Only=default\n", want: []string{"tcp:[::]:80"}},
		{name: "no value of it", socket: "ListenStream=80\nBindIPv6Only=ipv4\n", want: []string{"tcp:[::]:80"}, warn: "BindIPv6Only=ipv4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeUnit(t, dir, "foo.socket", "[Socket]\n"+tc.socket)
			desc, warns := sockConvert(t, dir, sockSvc)
			if !slices.Equal(desc.SocketPaths, tc.want) {
				t.Errorf("socket-listen %q, want %q", desc.SocketPaths, tc.want)
			}
			if got := sockWarned(warns, "BindIPv6Only"); got != (tc.warn != "") || !sockWarned(warns, tc.warn) {
				t.Errorf("warnings %v, want one with %q", warns, tc.warn)
			}
		})
	}
}

// FileDescriptorName= names every fd of its socket unit, and a unit
// without one names them after itself, as systemd does: two socket
// units of one service keep their own names, one per listener, in the
// order the listeners are passed.
func TestSystemdSocketFDNames(t *testing.T) {
	for _, tc := range []struct {
		name, socket, other, svc string
		want                     []string
		warn                     string
	}{
		{name: "default is the unit name", socket: "[Socket]\nListenStream=/run/a\nListenStream=/run/b\n", svc: sockSvc,
			want: []string{"foo.socket"}},
		{name: "explicit", socket: "[Socket]\nListenStream=/run/a\nFileDescriptorName=varlink\n", svc: sockSvc,
			want: []string{"varlink"}},
		{name: "empty resets to the unit name", socket: "[Socket]\nListenStream=/run/a\nFileDescriptorName=x\nFileDescriptorName=\n",
			svc: sockSvc, want: []string{"foo.socket"}},
		{name: "invalid is ignored", socket: "[Socket]\nListenStream=/run/a\nFileDescriptorName=a:b\n", svc: sockSvc,
			want: []string{"foo.socket"}, warn: "not a valid descriptor name"},
		{name: "specifier", socket: "[Socket]\nListenStream=/run/a\nFileDescriptorName=%N-ctl\n", svc: sockSvc,
			want: []string{"foo-ctl"}},
		// %n in a socket unit is the socket unit's name (it was the
		// service's, foo.service).
		{name: "%n is the socket unit", socket: "[Socket]\nListenStream=/run/a\nFileDescriptorName=%n\n", svc: sockSvc,
			want: []string{"foo.socket"}},
		{name: "two units, one name per listener",
			other:  "[Socket]\nListenStream=/run/o1\nListenStream=/run/o2\nFileDescriptorName=other\nService=foo.service\n",
			socket: "[Socket]\nListenStream=/run/a\n",
			svc:    "[Service]\nExecStart=/usr/bin/foo\nSockets=foo.socket other.socket\n",
			want:   []string{"foo.socket", "other", "other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeUnit(t, dir, "foo.socket", tc.socket)
			if tc.other != "" {
				writeUnit(t, dir, "other.socket", tc.other)
			}
			desc, warns := sockConvert(t, dir, tc.svc)
			if !slices.Equal(desc.SocketOpts.FDNames, tc.want) {
				t.Errorf("socket-fdname %q, want %q", desc.SocketOpts.FDNames, tc.want)
			}
			if tc.warn != "" && !sockWarned(warns, tc.warn) {
				t.Errorf("no %q in %v", tc.warn, warns)
			}
		})
	}
}

func TestSystemdSocketEdges(t *testing.T) {
	for _, tc := range []struct {
		name, socket, svc string
		dropin            string
		listens           []string
		warn              string
	}{
		{name: "no socket unit", svc: sockSvc},
		// Listen*= values take specifiers, as in systemd; %t/foo.sock
		// was refused as a relative path.
		{name: "specifiers in ListenStream", socket: "[Socket]\nListenStream=%t/%N.sock\n", svc: sockSvc,
			listens: []string{"/run/foo.sock"}},
		{name: "a reset", socket: "[Socket]\nListenStream=/run/a\nListenStream=\nListenStream=/run/b\n", svc: sockSvc,
			listens: []string{"/run/b"}},
		{name: "drop-in adds", socket: "[Socket]\nListenStream=/run/a\n", dropin: "[Socket]\nListenStream=/run/b\n", svc: sockSvc,
			listens: []string{"/run/a", "/run/b"}},
		{name: "unix datagram", socket: "[Socket]\nListenDatagram=/run/d\nListenStream=/run/s\n", svc: sockSvc,
			listens: []string{"unixgram:/run/d", "/run/s"}},
		{name: "abstract", socket: "[Socket]\nListenStream=@foo\n", svc: sockSvc, listens: []string{"unix:@foo"}},
		{name: "fifo", socket: "[Socket]\nListenFIFO=/run/f\n", svc: sockSvc, listens: []string{"fifo:/run/f"}},
		{name: "netlink", socket: "[Socket]\nListenNetlink=route 0\nListenStream=/run/s\n", svc: sockSvc,
			listens: []string{"netlink:route 0", "/run/s"}},
		{name: "special", socket: "[Socket]\nListenSpecial=/dev/rfkill\nListenStream=/run/s\n", svc: sockSvc,
			listens: []string{"special:/dev/rfkill", "/run/s"}},
		{name: "message queue", socket: "[Socket]\nListenMessageQueue=/q\nListenStream=/run/s\n", svc: sockSvc,
			listens: []string{"/run/s"}, warn: "ListenMessageQueue=/q left out"},
		{name: "accept", socket: "[Socket]\nListenStream=22\nAccept=yes\n", svc: sockSvc, warn: "Accept=yes"},
		{name: "for another service", socket: "[Socket]\nListenStream=/run/a\nService=bar.service\n", svc: sockSvc,
			warn: "is for bar.service"},
		{name: "Sockets= names another", svc: "[Service]\nExecStart=/usr/bin/foo\nSockets=other.socket\n",
			listens: []string{"/run/other"}},
		{name: "Sockets= missing", svc: "[Service]\nExecStart=/usr/bin/foo\nSockets=gone.socket\n", warn: "no such socket unit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.socket != "" {
				writeUnit(t, dir, "foo.socket", tc.socket)
			}
			writeUnit(t, dir, "other.socket", "[Socket]\nListenStream=/run/other\n")
			if tc.dropin != "" {
				os.MkdirAll(filepath.Join(dir, "foo.socket.d"), 0o755)
				os.WriteFile(filepath.Join(dir, "foo.socket.d", "x.conf"), []byte(tc.dropin), 0o644)
			}
			desc, warns := sockConvert(t, dir, tc.svc)
			if !slices.Equal(desc.SocketPaths, tc.listens) {
				t.Errorf("socket-listen %q, want %q", desc.SocketPaths, tc.listens)
			}
			if tc.warn != "" && !sockWarned(warns, tc.warn) {
				t.Errorf("no warning containing %q in %v", tc.warn, warns)
			}
		})
	}
}

// foo.socket with Accept=yes and the template foo@.service, no
// foo.service: loading foo is systemd's per-connection service, the
// template's command run once per connection (socket-accept).
func TestSystemdAcceptSocketWithTemplate(t *testing.T) {
	root := t.TempDir()
	units := filepath.Join(root, "units")
	writeUnit(t, units, "lpd.socket", "[Socket]\nListenStream=515\nAccept=yes\n")
	writeUnit(t, units, "lpd@.service", "[Unit]\nRequires=lpd.socket\n[Service]\nExecStart=-/usr/lib/cups/daemon/cups-lpd\nStandardInput=socket\n")
	_, dl, _ := cycleLoader(t, root)
	desc, path, err := dl.findAndParse("lpd")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "lpd@.service" || !desc.SocketAccept || !slices.Equal(desc.SocketPaths, []string{"tcp:[::]:515"}) {
		t.Errorf("path %s accept %v listen %q", path, desc.SocketAccept, desc.SocketPaths)
	}
	if !dl.descriptionExists("lpd") {
		t.Error("descriptionExists does not see the accept pair")
	}

	// Accept=no with only a template: nothing to load.
	writeUnit(t, units, "x.socket", "[Socket]\nListenStream=516\n")
	writeUnit(t, units, "x@.service", "[Service]\nExecStart=/bin/x\n")
	if _, _, err := dl.findAndParse("x"); err == nil {
		t.Error("a template behind an Accept=no socket loaded as x")
	}
	// The converter reads it the same way.
	cfg, warns, err := ConvertSystemdAcceptUnitIn(filepath.Join(units, "lpd@.service"), "lpd", []string{units})
	if err != nil || cfg.svcName != "lpd" {
		t.Fatalf("%v %v", cfg, err)
	}
	if sockWarned(warns, "StandardInput") {
		t.Errorf("StandardInput=socket noted as a gap under socket-accept: %v", warns)
	}
}

// No SocketMode=: systemd's 0666, not slinit's 0600, or clients that
// are not root are turned away.
func TestSystemdSocketDefaultMode(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/foo.sock\n")
	desc, _ := sockConvert(t, dir, sockSvc)
	if sockMode(desc) != 0o666 {
		t.Errorf("socket-permissions %o, want 0666", sockMode(desc))
	}
}

// A template behind an Accept=yes socket with no listener slinit can
// open is not loaded as a service with no socket.
func TestSystemdAcceptWithoutListenerIsNotLoaded(t *testing.T) {
	root := t.TempDir()
	units := filepath.Join(root, "units")
	writeUnit(t, units, "cd.socket", "[Socket]\nListenNetlink=route 0\nAccept=yes\n")
	writeUnit(t, units, "cd@.service", "[Service]\nExecStart=/bin/cd\n")
	_, dl, _ := cycleLoader(t, root)
	if _, _, err := dl.findAndParse("cd"); err == nil || !strings.Contains(err.Error(), "no listener") {
		t.Errorf("err %v, want refused for having no listener", err)
	}
}

// The pair loads by either spelling of the name, honours a mask in a
// higher directory (a symlink to /dev/null, systemctl mask's form) on
// either unit, and an Accept=yes set in a drop-in.
func TestSystemdAcceptPairEdges(t *testing.T) {
	setup := func(t *testing.T) (string, string, string) {
		root := t.TempDir()
		etc, lib := filepath.Join(root, "etc"), filepath.Join(root, "lib")
		writeUnit(t, lib, "lpd.socket", "[Socket]\nListenStream=515\nAccept=yes\n")
		writeUnit(t, lib, "lpd@.service", "[Service]\nExecStart=/bin/lpd\n")
		os.MkdirAll(etc, 0o755)
		return root, etc, lib
	}
	loader := func(etc, lib string) *DirLoader {
		ss := service.NewServiceSet(&testConsumerLogger{})
		dl := NewDirLoader(ss, []string{t.TempDir()})
		dl.SetSystemdDirs([]string{etc, lib})
		return dl
	}
	_, etc, lib := setup(t)
	if d, _, err := loader(etc, lib).findAndParse("lpd"); err != nil || !d.SocketAccept {
		t.Errorf("lpd: %v", err)
	}
	// lpd.service is the same service (TestDirLoaderServiceSuffixIsTheSameService).
	if svc, err := loader(etc, lib).LoadService("lpd.service"); err != nil || svc.Name() != "lpd" {
		t.Errorf("lpd.service: %v, %v", svc, err)
	}
	for _, masked := range []string{"lpd@.service", "lpd.socket"} {
		_, etc, lib := setup(t)
		os.Symlink("/dev/null", filepath.Join(etc, masked))
		dl := loader(etc, lib)
		if _, _, err := dl.findAndParse("lpd"); err == nil {
			t.Errorf("%s masked, yet lpd loaded", masked)
		}
		if dl.descriptionExists("lpd") {
			t.Errorf("%s masked, yet descriptionExists", masked)
		}
	}
	root := t.TempDir()
	units := filepath.Join(root, "u")
	writeUnit(t, units, "lpd.socket", "[Socket]\nListenStream=515\n")
	writeUnit(t, units, "lpd@.service", "[Service]\nExecStart=/bin/lpd\n")
	os.MkdirAll(filepath.Join(units, "lpd.socket.d"), 0o755)
	os.WriteFile(filepath.Join(units, "lpd.socket.d", "a.conf"), []byte("[Socket]\nAccept=yes\n"), 0o644)
	if d, _, err := loader(units, units).findAndParse("lpd"); err != nil || !d.SocketAccept {
		t.Errorf("Accept=yes from a drop-in: %v", err)
	}
}

// reload-command needs a process to reload.
func TestReloadCommandTypes(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "slinit.d")
	os.MkdirAll(dir, 0o755)
	writeServiceFile(t, dir, "s", "type = internal\nreload-command = /bin/true\n")
	writeServiceFile(t, dir, "b", "type = bgprocess\ncommand = /bin/true\npid-file = /run/b.pid\nreload-command = /bin/true\n")
	_, dl, _ := cycleLoader(t, root)
	if _, err := dl.LoadService("s"); err == nil || !strings.Contains(err.Error(), "reload-command") {
		t.Errorf("internal with reload-command: %v, want refused", err)
	}
	if _, err := dl.LoadService("b"); err != nil {
		t.Errorf("bgprocess with reload-command: %v", err)
	}
	p := writeUnit(t, t.TempDir(), "o.service", "[Service]\nType=oneshot\nExecStart=/bin/true\nExecReload=/bin/r\n")
	cfg, warns, err := ConvertSystemdUnit(p)
	if err != nil {
		t.Fatal(err)
	}
	// A oneshot (scripted) reloads by its command while started
	// (nftables, apparmor).
	if v, ok := cfg.hasMapped("reload-command"); !ok || v != "/bin/r" {
		t.Errorf("oneshot ExecReload=: %q %v %v", v, ok, warns)
	}
	writeServiceFile(t, dir, "sp", "type = internal\nreload-post-command = /bin/true\n")
	if _, err := dl.LoadService("sp"); err == nil || !strings.Contains(err.Error(), "reload-post-command") {
		t.Errorf("internal with reload-post-command: %v, want refused", err)
	}
}

func TestSystemdTimerRead(t *testing.T) {
	for _, tc := range []struct {
		name, timer, dropin string
		cal                 string
		manual              bool
		warn                string
	}{
		{name: "daily", timer: "[Timer]\nOnCalendar=daily\nAccuracySec=1h\n", cal: "daily", manual: true},
		{name: "drop-in resets and sets", timer: "[Timer]\nOnCalendar=daily\n", dropin: "[Timer]\nOnCalendar=\nOnCalendar=Mon 04:00\n", cal: "Mon 04:00", manual: true},
		{name: "two expressions", timer: "[Timer]\nOnCalendar=daily\nOnCalendar=weekly\n", cal: "daily", manual: true},
		{name: "for another unit", timer: "[Timer]\nOnCalendar=daily\nUnit=other.service\n", warn: "not this service"},
		{name: "bad expression", timer: "[Timer]\nOnCalendar=Funday\n", warn: "no calendar expression"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeUnit(t, dir, "foo.timer", tc.timer)
			if tc.dropin != "" {
				os.MkdirAll(filepath.Join(dir, "foo.timer.d"), 0o755)
				os.WriteFile(filepath.Join(dir, "foo.timer.d", "x.conf"), []byte(tc.dropin), 0o644)
			}
			desc, warns := sockConvert(t, dir, sockSvc)
			if desc.StartOnCalendar != tc.cal || desc.ManualStart != tc.manual {
				t.Errorf("start-on-calendar %q manual %v, want %q %v", desc.StartOnCalendar, desc.ManualStart, tc.cal, tc.manual)
			}
			if tc.warn != "" && !sockWarned(warns, tc.warn) {
				t.Errorf("no warning containing %q: %v", tc.warn, warns)
			}
		})
	}
	// A masked timer is not read.
	root := t.TempDir()
	etc, lib := filepath.Join(root, "etc"), filepath.Join(root, "lib")
	writeUnit(t, lib, "foo.timer", "[Timer]\nOnCalendar=daily\n")
	os.MkdirAll(etc, 0o755)
	os.Symlink("/dev/null", filepath.Join(etc, "foo.timer"))
	p := writeUnit(t, lib, "foo.service", sockSvc)
	d, err := SystemdUnitToServiceDescription(p, "foo", etc, lib)
	if err != nil || d.StartOnCalendar != "" {
		t.Errorf("masked timer read: %q %v", d.StartOnCalendar, err)
	}
}

func TestSystemdTimerPersistent(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\nPersistent=true\n")
	desc, _ := sockConvert(t, dir, sockSvc)
	if !desc.StartOnCalendarPersistent {
		t.Error("Persistent=true not carried")
	}
}

// A service its [Install] has wanted by a target is started at boot as
// well in systemd: no manual = yes.
func TestSystemdTimerInstalledServiceNotManual(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\n")
	desc, warns := sockConvert(t, dir, sockSvc+"\n[Install]\nWantedBy=multi-user.target\n")
	if desc.StartOnCalendar != "daily" || desc.ManualStart || !sockWarned(warns, "at boot when enabled") {
		t.Errorf("calendar %q manual %v warns %v", desc.StartOnCalendar, desc.ManualStart, warns)
	}
}

// The timer's conditions become the service's when only the calendar
// starts it (fstrim.timer: ConditionVirtualization=!container).
func TestSystemdTimerConditions(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Unit]\nConditionVirtualization=!container\nConditionPathExists=|/x\n[Timer]\nOnCalendar=weekly\n")
	desc, warns := sockConvert(t, dir, "[Unit]\nConditionPathExists=/etc/foo\nConditionVirtualization=!container\n"+sockSvc)
	got := predParams(desc)
	if n := strings.Count(got, "container"); n != 1 {
		t.Errorf("the check the timer and the service share is there %d times: %q", n, got)
	}
	if !strings.Contains(got, "container") || !strings.Contains(got, "/etc/foo") || strings.Contains(got, "/x") ||
		!sockWarned(warns, "triggering") {
		t.Errorf("conditions %q warns %v", got, warns)
	}
	dir = t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Unit]\nConditionVirtualization=!container\n[Timer]\nOnCalendar=weekly\n")
	desc, warns = sockConvert(t, dir, sockSvc+"\n[Install]\nWantedBy=multi-user.target\n")
	if strings.Contains(predParams(desc), "container") || !sockWarned(warns, "also starts at boot") {
		t.Errorf("installed: conditions %q warns %v", predParams(desc), warns)
	}
}

func predParams(d *ServiceDescription) string {
	var s []string
	for _, p := range d.Predicates {
		s = append(s, p.Param)
	}
	return strings.Join(s, "|")
}

func TestSystemdTimerRandomizedDelay(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\nRandomizedDelaySec=100min\n")
	desc, _ := sockConvert(t, dir, sockSvc)
	if desc.StartOnCalendarRandomizedDelay != 100*time.Minute {
		t.Errorf("delay %v", desc.StartOnCalendarRandomizedDelay)
	}
}

// An empty Condition in the timer's drop-in empties the timer's list.
func TestSystemdTimerConditionReset(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Unit]\nConditionVirtualization=!container\nAssertPathExists=/etc/a\n[Timer]\nOnCalendar=weekly\n")
	os.MkdirAll(filepath.Join(dir, "foo.timer.d"), 0o755)
	os.WriteFile(filepath.Join(dir, "foo.timer.d", "o.conf"), []byte("[Unit]\nConditionVirtualization=\n"), 0o644)
	desc, _ := sockConvert(t, dir, sockSvc)
	if got := predParams(desc); strings.Contains(got, "container") || !strings.Contains(got, "/etc/a") {
		t.Errorf("after the drop-in's reset: %q", got)
	}
}

// OnBootSec= / OnStartupSec= / OnUnitActiveSec= are the monotonic
// timers; several of one kind keep the earliest; an empty one resets
// the timer's list, calendar times included.
func TestSystemdTimerMonotonic(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnBootSec=15min\nOnStartupSec=10min\nOnUnitActiveSec=1d\n")
	desc, warns := sockConvert(t, dir, sockSvc)
	if desc.StartOnBootSec != 10*time.Minute || desc.StartOnUnitActiveSec != 24*time.Hour || !desc.ManualStart ||
		desc.StartOnCalendar != "" || !sockWarned(warns, "start-on-unit-active-sec") {
		t.Errorf("boot %v active %v manual %v calendar %q warns %v", desc.StartOnBootSec, desc.StartOnUnitActiveSec,
			desc.ManualStart, desc.StartOnCalendar, warns)
	}
	dir = t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\nOnBootSec=15min\nOnBootSec=\nOnUnitActiveSec=2h\n")
	desc, _ = sockConvert(t, dir, sockSvc)
	if desc.StartOnCalendar != "" || desc.StartOnBootSec != 0 || desc.StartOnUnitActiveSec != 2*time.Hour {
		t.Errorf("after the reset: calendar %q boot %v active %v", desc.StartOnCalendar, desc.StartOnBootSec, desc.StartOnUnitActiveSec)
	}
}

// Several OnCalendar= lines are all carried: the first as start-on-calendar
// and the rest added to it; the earliest next time of them counts.
func TestSystemdTimerSeveralCalendars(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\nOnCalendar=Sat 09:00\nOnCalendar=*:0/15\n")
	desc, warns := sockConvert(t, dir, sockSvc)
	if desc.StartOnCalendar != "daily" || strings.Join(desc.StartOnCalendarMore, "|") != "Sat 09:00|*:0/15" || !desc.ManualStart {
		t.Errorf("calendar %q more %q manual %v", desc.StartOnCalendar, desc.StartOnCalendarMore, desc.ManualStart)
	}
	if sockWarned(warns, "takes one expression") || sockWarned(warns, "not carried") {
		t.Errorf("warned about a calendar carried whole: %v", warns)
	}
	// One that slinit cannot read is dropped with the rest kept.
	dir = t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\nOnCalendar=Funday\nOnCalendar=weekly\n")
	desc, warns = sockConvert(t, dir, sockSvc)
	if desc.StartOnCalendar != "daily" || strings.Join(desc.StartOnCalendarMore, "|") != "weekly" || !sockWarned(warns, "Funday") {
		t.Errorf("calendar %q more %q warns %v", desc.StartOnCalendar, desc.StartOnCalendarMore, warns)
	}
}

// OnActiveSec= (from when the timer was armed) and OnUnitInactiveSec=
// (from the service's last stop) are carried, the earliest of several
// each; an empty one resets them with the rest.
func TestSystemdTimerActiveAndInactive(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnBootSec=10min\nOnActiveSec=1h\nOnActiveSec=5min\nOnUnitInactiveSec=1h\n")
	desc, warns := sockConvert(t, dir, sockSvc)
	if desc.StartOnActiveSec != 5*time.Minute || desc.StartOnUnitInactiveSec != time.Hour || desc.StartOnBootSec != 10*time.Minute ||
		!desc.ManualStart {
		t.Errorf("active %v inactive %v boot %v manual %v", desc.StartOnActiveSec, desc.StartOnUnitInactiveSec, desc.StartOnBootSec, desc.ManualStart)
	}
	if sockWarned(warns, "not carried") || sockWarned(warns, "count from the boot") {
		t.Errorf("warned about what is carried: %v", warns)
	}
	if !sockWarned(warns, "start-on-active-sec = 5m0s") || !sockWarned(warns, "start-on-unit-inactive-sec = 1h0m0s") {
		t.Errorf("the note does not name them: %v", warns)
	}
	dir = t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnActiveSec=5min\nOnUnitInactiveSec=1h\nOnActiveSec=\n")
	desc, _ = sockConvert(t, dir, sockSvc)
	if desc.StartOnActiveSec != 0 || desc.StartOnUnitInactiveSec != 0 || desc.ManualStart {
		t.Errorf("after the reset: active %v inactive %v manual %v", desc.StartOnActiveSec, desc.StartOnUnitInactiveSec, desc.ManualStart)
	}
}

// OnBootSec=0 elapses at once, rather than read as unset; and it stays
// the earliest when a later one is larger.
func TestSystemdTimerZero(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnBootSec=0\nOnBootSec=5min\n")
	desc, _ := sockConvert(t, dir, sockSvc)
	if desc.StartOnBootSec != time.Millisecond {
		t.Errorf("boot %v", desc.StartOnBootSec)
	}
}

// SocketProtocol=mptcp and mptcp-auto carry over; sctp has no slinit
// equivalent and says so.
func TestSystemdSocketProtocol(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=8080\nSocketProtocol=mptcp-auto\n")
	desc, _ := sockConvert(t, dir, sockSvc)
	if desc.SocketProtocol != "mptcp-auto" {
		t.Errorf("socket-protocol %q, want mptcp-auto", desc.SocketProtocol)
	}
	dir2 := t.TempDir()
	writeUnit(t, dir2, "foo.socket", "[Socket]\nListenStream=8080\nSocketProtocol=sctp\n")
	desc2, warns := sockConvert(t, dir2, sockSvc)
	if desc2.SocketProtocol != "" || !sockWarned(warns, "SocketProtocol=sctp has no slinit equivalent") {
		t.Errorf("sctp: %q, notes %v", desc2.SocketProtocol, warns)
	}
	if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nsocket-protocol = udplite\n"), "x", "x"); err == nil {
		t.Error("socket-protocol = udplite accepted")
	}
	d, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nsocket-protocol = mptcp\n"), "x", "x")
	if err != nil || d.SocketProtocol != "mptcp" {
		t.Errorf("socket-protocol = mptcp: %v %q", err, d.SocketProtocol)
	}
}

// The [Socket] options slinit has a socket-* form for are carried; a
// value slinit would refuse is left out with a warning rather than
// making the converted service fail to load.
func TestSystemdSocketOptions(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/a\nPassCredentials=yes\nPassSecurity=on\n"+
		"PassPacketInfo=true\nKeepAlive=yes\nReceiveBuffer=8M\nSendBuffer=16K\nBacklog=64\n"+
		"DirectoryMode=0700\nPriority=6\nTimestamping=usec\n")
	desc, warns := sockConvert(t, dir, sockSvc)
	want := service.SocketOptions{FDNames: []string{"foo.socket"}, PassCredentials: true, PassSecurity: true,
		PassPacketInfo: true, KeepAlive: true, ReceiveBuffer: 8 << 20, SendBuffer: 16 << 10, Backlog: 64,
		Modes: []uint32{0o666}, DirectoryModes: []uint32{0o700}, Priority: 7, Timestamping: "us"}
	if !reflect.DeepEqual(desc.SocketOpts, want) {
		t.Errorf("options %+v,\nwant %+v", desc.SocketOpts, want)
	}
	for _, k := range []string{"PassCredentials", "PassSecurity", "PassPacketInfo", "KeepAlive", "ReceiveBuffer", "SendBuffer", "Backlog", "DirectoryMode", "Priority", "Timestamping"} {
		if sockWarned(warns, k) {
			t.Errorf("%s noted: %v", k, warns)
		}
	}

	dir = t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/a\nReceiveBuffer=3G\nBacklog=0\nKeepAlive=perhaps\n"+
		"PassCredentials=yes\nPassCredentials=\nDirectoryMode=0999\nPriority=high\nTimestamping=ms\n"+
		"BindToDevice=a/b\n")
	desc, warns = sockConvert(t, dir, sockSvc)
	if desc.SocketOpts.ReceiveBuffer != 0 || desc.SocketOpts.Backlog != 0 || desc.SocketOpts.KeepAlive ||
		desc.SocketOpts.PassCredentials || desc.SocketOpts.DirectoryModes != nil || desc.SocketOpts.Priority != 0 ||
		desc.SocketOpts.Timestamping != "" {
		t.Errorf("refused or reset values carried: %+v", desc.SocketOpts)
	}
	for _, w := range []string{"ReceiveBuffer=3G left out", "Backlog=0 left out", "KeepAlive=perhaps left out",
		"DirectoryMode=0999 left out", "Priority=high left out", "Timestamping=ms left out",
		"BindToDevice=a/b ignored"} {
		if !sockWarned(warns, w) {
			t.Errorf("no %q in %v", w, warns)
		}
	}
}

// The TCP and IP options of [Socket], and the values systemd reads as unset.
func TestSystemdSocketInetOptions(t *testing.T) {
	const base = "[Socket]\nListenStream=192.0.2.1:80\n"
	for _, tc := range []struct {
		set  string
		want service.SocketOptions
		warn string
	}{
		{set: "FreeBind=yes", want: service.SocketOptions{FreeBind: true}},
		{set: "Transparent=on\nBroadcast=1\nNoDelay=true", want: service.SocketOptions{Transparent: true, Broadcast: true, NoDelay: true}},
		{set: "NoDelay=yes\nNoDelay="},
		{set: "PassPIDFD=yes\nAcceptFileDescriptors=no", want: service.SocketOptions{PassPIDFD: true, RefuseFDs: true}},
		{set: "AcceptFileDescriptors=no\nAcceptFileDescriptors=yes"},
		{set: "KeepAliveTimeSec=2min\nKeepAliveIntervalSec=1500ms\nKeepAliveProbes=5\nDeferAcceptSec=7",
			want: service.SocketOptions{KeepAliveTime: 120, KeepAliveInterval: 1, KeepAliveProbes: 5, DeferAccept: 7}},
		{set: "BindToDevice=eth0", want: service.SocketOptions{BindToDevice: "eth0"}},
		{set: "BindToDevice=eth-%p", want: service.SocketOptions{BindToDevice: "eth-foo"}},
		{set: "BindToDevice=eth0\nBindToDevice=*"},
		{set: "BindToDevice=eth0\nBindToDevice=a/b", want: service.SocketOptions{BindToDevice: "eth0"}, warn: "BindToDevice=a/b ignored"},
		{set: "KeepAliveTimeSec=1day", warn: "KeepAliveTimeSec=1day left out"},
		{set: "DeferAcceptSec=10ms"},
		{set: "IPTOS=throughput\nIPTTL=0x10\nMark=0x2a", want: service.SocketOptions{IPTOS: 9, IPTTL: 17, Mark: 43}},
		{set: "IPTOS=fast", warn: "IPTOS=fast left out"},
		{set: "IPTTL=300", warn: "IPTTL=300 left out"},
		{set: "TCPCongestion=bbr\nPipeSize=1M", want: service.SocketOptions{TCPCongestion: "bbr", PipeSize: 1 << 20}},
	} {
		dir := t.TempDir()
		writeUnit(t, dir, "foo.socket", base+tc.set+"\n")
		desc, warns := sockConvert(t, dir, sockSvc)
		tc.want.FDNames, tc.want.Modes = []string{"foo.socket"}, []uint32{0o666}
		if !reflect.DeepEqual(desc.SocketOpts, tc.want) {
			t.Errorf("%q: options %+v,\nwant %+v", tc.set, desc.SocketOpts, tc.want)
		}
		for _, w := range warns {
			if tc.warn == "" && strings.Contains(w.Msg, "not carried") {
				t.Errorf("%q: %v", tc.set, w)
			}
		}
		if tc.warn != "" && !sockWarned(warns, tc.warn) {
			t.Errorf("%q: no %q in %v", tc.set, tc.warn, warns)
		}
	}
}

// A handler of the socket unit's failure is not run by slinit, which has no
// socket unit: that is said.
func TestSystemdSocketOnFailureWarns(t *testing.T) {
	for set, want := range map[string]bool{"OnFailure=alert.service": true, "OnFailure=": false, "After=a.service": false} {
		dir := t.TempDir()
		writeUnit(t, dir, "foo.socket", "[Unit]\n"+set+"\n[Socket]\nListenStream=/run/a\n")
		_, warns := sockConvert(t, dir, sockSvc)
		if got := sockWarned(warns, "foo.socket: OnFailure=alert.service not carried"); got != want {
			t.Errorf("%s: warned %v, want %v: %v", set, got, want, warns)
		}
	}
}

// A socket unit's IP filter is on its own cgroup in systemd; slinit's does
// not see the sockets it opens itself, so leaving it out is a warning.
func TestSystemdSocketIPFilterWarns(t *testing.T) {
	for _, set := range []string{"IPAddressDeny=any", "IPIngressFilterPath=/sys/fs/bpf/x"} {
		dir := t.TempDir()
		writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=127.0.0.1:80\n"+set+"\n")
		_, warns := sockConvert(t, dir, sockSvc)
		found := false
		for _, w := range warns {
			found = found || w.Level == "WARN" && strings.Contains(w.Msg, set+" not carried")
		}
		if !found {
			t.Errorf("no warning about %s in %v", set, warns)
		}
	}
}

func TestSystemdSocketSymlinks(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/foo.sock\nListenStream=80\n"+
		"Symlinks=/dev/log %t/foo/alias\nSymlinks=relative\n")
	desc, warns := sockConvert(t, dir, sockSvc)
	if want := []string{"/dev/log", "/run/foo/alias"}; !slices.Equal(desc.SocketOpts.Symlinks, want) {
		t.Errorf("socket-symlinks %q, want %q", desc.SocketOpts.Symlinks, want)
	}
	if !sockWarned(warns, "Symlinks=relative left out") || sockWarned(warns, "Symlinks=/dev/log") {
		t.Errorf("warnings: %v", warns)
	}

	// systemd-initctl.socket: the one node is a FIFO.
	dir = t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenFIFO=/run/initctl\nSymlinks=/dev/initctl\n")
	desc, warns = sockConvert(t, dir, sockSvc)
	if want := []string{"/dev/initctl"}; !slices.Equal(desc.SocketOpts.Symlinks, want) {
		t.Errorf("symlinks to a FIFO: %q, want %q (%v)", desc.SocketOpts.Symlinks, want, warns)
	}

	dir = t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=80\nSymlinks=/run/x\n")
	desc, warns = sockConvert(t, dir, sockSvc)
	if len(desc.SocketOpts.Symlinks) != 0 || !sockWarned(warns, "need exactly one Unix socket") {
		t.Errorf("symlinks without a Unix socket: %q, %v", desc.SocketOpts.Symlinks, warns)
	}
}

// MaxConnections= and MaxConnectionsPerSource= become slinit-inetd's
// caps for an Accept=yes pair; an Accept=no socket drops them without a
// word, as they mean nothing to systemd there either.
func TestSystemdSocketMaxConnections(t *testing.T) {
	root := t.TempDir()
	units := filepath.Join(root, "units")
	writeUnit(t, units, "lpd.socket", "[Socket]\nListenStream=515\nAccept=yes\nMaxConnections=10\nMaxConnectionsPerSource=2\n")
	writeUnit(t, units, "lpd@.service", "[Service]\nExecStart=/usr/lib/cups/daemon/cups-lpd\n")
	writeUnit(t, units, "bad.socket", "[Socket]\nListenStream=516\nAccept=yes\nMaxConnections=0\nMaxConnectionsPerSource=0\n")
	writeUnit(t, units, "bad@.service", "[Service]\nExecStart=/bin/bad\n")
	_, dl, _ := cycleLoader(t, root)
	desc, _, err := dl.findAndParse("lpd")
	if err != nil {
		t.Fatal(err)
	}
	if desc.SocketOpts.MaxConnections != 10 || desc.SocketOpts.MaxConnectionsPerSource != 2 {
		t.Errorf("caps %+v", desc.SocketOpts)
	}
	desc, _, err = dl.findAndParse("bad")
	if err != nil {
		t.Fatal(err)
	}
	if desc.SocketOpts.MaxConnections != 0 || desc.SocketOpts.MaxConnectionsPerSource != 0 {
		t.Errorf("refused or zero caps carried: %+v", desc.SocketOpts)
	}
	_, warns, err := ConvertSystemdAcceptUnitIn(filepath.Join(units, "bad@.service"), "bad", []string{units})
	if err != nil {
		t.Fatal(err)
	}
	if !sockWarned(warns, "MaxConnections=0 left out") || sockWarned(warns, "MaxConnectionsPerSource") {
		t.Errorf("warnings: %v", warns)
	}

	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/a\nMaxConnections=5\n")
	desc, warns = sockConvert(t, dir, sockSvc)
	if desc.SocketOpts.MaxConnections != 0 || sockWarned(warns, "MaxConnections") {
		t.Errorf("Accept=no: caps %+v, warnings %v", desc.SocketOpts, warns)
	}
}

// dbus.socket and gcr-ssh-agent.socket publish their socket with
// ExecStartPost=-/usr/bin/systemctl --user set-environment NAME=%t/...;
// it becomes socket-set-environment. Another program is run, another use of
// systemctl keeps its note.
func TestSystemdSocketSetEnvironment(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/foo.sock\n"+
		"ExecStartPost=-/usr/bin/systemctl --user set-environment DBUS_SESSION_BUS_ADDRESS=unix:path=%t/bus\n"+
		"ExecStartPost=systemctl set-environment \"SSH_AUTH_SOCK=/run/x\" BAD-NAME=1\n"+
		"ExecStartPost=/usr/bin/touch /run/marker\n"+
		"ExecStartPost=/usr/bin/systemctl --user import-environment FOO\n")
	desc, warns := sockConvert(t, dir, sockSvc)
	want := []string{"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/bus", "SSH_AUTH_SOCK=/run/x"}
	if !slices.Equal(desc.SocketOpts.SetEnvironment, want) {
		t.Errorf("socket-set-environment %q, want %q", desc.SocketOpts.SetEnvironment, want)
	}
	if !sockWarned(warns, `"BAD-NAME=1"`) || !slices.Equal(desc.SocketOpts.PostStart, []string{"/usr/bin/touch", "/run/marker"}) ||
		!sockWarned(warns, "import-environment FOO has no slinit equivalent") {
		t.Errorf("warnings: %v", warns)
	}
}

// sshd.socket has Accept=yes and is for sshd@.service. sshd.service has no
// part in it in systemd either, and was told to set socket-accept, which a
// daemon that listens for itself cannot use. Only an enabled one is a loss.
func TestSystemdAcceptSocketOfTheTemplate(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=22\nAccept=yes\n[Install]\nWantedBy=sockets.target\n")
	writeUnit(t, dir, "foo@.service", "[Service]\nExecStart=-/usr/bin/foo -i\nStandardInput=socket\n")
	level := func(want string) {
		t.Helper()
		desc, warns := sockConvert(t, dir, sockSvc)
		if len(desc.SocketPaths) != 0 || desc.SocketAccept || sockWarned(warns, "set socket-accept on the service") {
			t.Errorf("sockets %q, warnings %v", desc.SocketPaths, warns)
		}
		for _, w := range warns {
			if strings.Contains(w.Msg, "it is for foo@.service") {
				if w.Level != want {
					t.Errorf("%s, want %s: %s", w.Level, want, w.Msg)
				}
				return
			}
		}
		t.Errorf("not told: %v", warns)
	}
	level("NOTE")
	if err := os.Mkdir(filepath.Join(dir, "sockets.target.wants"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../foo.socket", filepath.Join(dir, "sockets.target.wants", "foo.socket")); err != nil {
		t.Fatal(err)
	}
	level("WARN")
}

func TestParseSocketSetEnvironment(t *testing.T) {
	d, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nsocket-listen = /run/a.sock\n"+
		"socket-set-environment = A=unix:path=/run/a.sock\nsocket-set-environment += B=2\n"), "s", "/x")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d.SocketOpts.SetEnvironment, []string{"A=unix:path=/run/a.sock", "B=2"}) {
		t.Errorf("got %q", d.SocketOpts.SetEnvironment)
	}
	for _, bad := range []string{
		"socket-listen = /run/a.sock\nsocket-set-environment = NOEQUALS\n",
		"socket-listen = /run/a.sock\nsocket-set-environment = 1X=2\n",
	} {
		if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+bad), "s", "/x"); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	// Checked with the description, as the loader does: it needs a
	// socket slinit opens.
	for _, bad := range []string{
		"socket-set-environment = A=1\n",
		"socket-listen = /run/a.sock\nsocket-accept = yes\nsocket-set-environment = A=1\n",
	} {
		d, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+bad), "s", "/x")
		if err == nil {
			err = validateSocketOptions(d)
		}
		if err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// NonBlocking= of the service is for the listeners it is handed; an
// Accept=yes instance, which gets a connection, says that it is lost.
func TestSystemdNonBlocking(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/a\n")
	desc, warns := sockConvert(t, dir, sockSvc+"NonBlocking=true\n")
	if !desc.SocketOpts.NonBlocking || sockWarned(warns, "NonBlocking") {
		t.Errorf("non-blocking %v, warnings %v", desc.SocketOpts.NonBlocking, warns)
	}
	desc, warns = sockConvert(t, dir, sockSvc+"NonBlocking=true\nNonBlocking=perhaps\n")
	if !desc.SocketOpts.NonBlocking || !sockWarned(warns, "NonBlocking=perhaps") {
		t.Errorf("after a bad value: non-blocking %v, warnings %v", desc.SocketOpts.NonBlocking, warns)
	}

	dir = t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/a\nAccept=yes\n")
	p := writeUnit(t, dir, "foo@.service", sockSvc+"NonBlocking=yes\n")
	cfg, warns, err := ConvertSystemdAcceptUnitIn(p, "foo", []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := cfg.hasMapped("socket-non-blocking"); ok || !sockWarned(warns, "NonBlocking=yes not carried") {
		t.Errorf("Accept=yes: socket-non-blocking %q, warnings %v", v, warns)
	}
}

// One interface is for all the listeners of a service: a second socket
// unit's port was bound to the first one's, or to an interface it did not
// name.
func TestSystemdSocketBindToDeviceOfSeveralUnits(t *testing.T) {
	for _, tc := range []struct {
		name, first, second string
		device              string
		warn                bool
	}{
		{"the second has none", "ListenStream=10.0.0.1:8080\nBindToDevice=eth0\n", "ListenStream=22\n", "", true},
		{"the first has none", "ListenDatagram=53\n", "ListenStream=22\nBindToDevice=eth0\n", "", true},
		{"another", "ListenStream=8080\nBindToDevice=eth0\n", "ListenStream=22\nBindToDevice=eth1\n", "", true},
		{"the same", "ListenStream=8080\nBindToDevice=eth0\n", "ListenStream=22\nBindToDevice=eth0\n", "eth0", false},
		{"a Unix socket has no say", "ListenStream=8080\nBindToDevice=eth0\n", "ListenStream=/run/x\nListenFIFO=/run/f\n", "eth0", false},
		{"nor has its interface", "ListenStream=/run/x\nBindToDevice=eth1\n", "ListenStream=[::1]:80\nBindToDevice=eth0\n", "eth0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeUnit(t, dir, "foo.socket", "[Socket]\n"+tc.first)
			writeUnit(t, dir, "bar.socket", "[Socket]\nService=foo.service\n"+tc.second)
			desc, warns := sockConvert(t, dir, "[Service]\nExecStart=/bin/true\nSockets=foo.socket bar.socket\n")
			if desc.SocketOpts.BindToDevice != tc.device || len(desc.SocketPaths) < 2 {
				t.Errorf("device %q for %v, want %q", desc.SocketOpts.BindToDevice, desc.SocketPaths, tc.device)
			}
			if got := sockWarned(warns, "the port is open on every interface"); got != tc.warn {
				t.Errorf("warned %v, want %v: %v", got, tc.warn, warns)
			}
			if sockWarned(warns, "BindToDevice=eth0 applies to every listener") {
				t.Errorf("a note says otherwise: %v", warns)
			}
		})
	}
}
