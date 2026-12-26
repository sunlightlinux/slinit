package config

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// The .path units below are written after real ones (cups.path,
// ca-certificates.path, lvm-devices-import.path,
// systemd-ask-password-wall.path, btrfsmaintenance-refresh.path), the
// keys and shapes kept, the text our own.
func TestSystemdPathRead(t *testing.T) {
	for _, tc := range []struct {
		name, svc, path, dropin string
		trigger                 int
		watch                   string
		more                    []service.StartOnPathSpec // paths after the first
		manual                  bool
		mkdir                   uint32 // start-on-path-make-directory's mode, 0 for none
		warn                    []string
		noWarn                  []string
	}{
		{
			name:    "cups: PathExists, service installed",
			svc:     sockSvc + "\n[Install]\nWantedBy=multi-user.target\n",
			path:    "[Unit]\nDescription=scheduler\nPartOf=foo.service\n[Path]\nPathExists=/var/cache/cups/org.cups.cupsd\n[Install]\nWantedBy=multi-user.target\n",
			trigger: 1, watch: "/var/cache/cups/org.cups.cupsd",
			warn: []string{"at boot when enabled"},
		},
		{
			// Every path carried; it kept the first and warned about
			// the rest.
			name: "ca-certificates: several paths, all carried",
			path: "[Unit]\nAfter=local-fs.target\n[Path]\nUnit=foo.service\nPathExists=/etc/pki/trust/.updated\n" +
				"PathChanged=/etc/pki/trust\nPathChanged=/etc/pki/trust/anchors\nPathExists=/var/lib/ca-certificates/.dirty\n" +
				"[Install]\nWantedBy=default.target\n",
			trigger: 1, watch: "/etc/pki/trust/.updated", manual: true,
			more: []service.StartOnPathSpec{{Path: "/etc/pki/trust", Trigger: 2}, {Path: "/etc/pki/trust/anchors", Trigger: 2},
				{Path: "/var/lib/ca-certificates/.dirty", Trigger: 1}},
			warn:   []string{"manual = yes", "PathChanged=/etc/pki/trust or PathChanged=/etc/pki/trust/anchors"},
			noWarn: []string{"not carried", "one path"},
		},
		{
			name:    "MakeDirectory creates every path but a PathExists= one",
			path:    "[Path]\nPathExists=/run/e\nDirectoryNotEmpty=/run/q\nPathChanged=/run/c\nMakeDirectory=yes\n",
			trigger: 1, watch: "/run/e", manual: true, mkdir: 0o755,
			more:   []service.StartOnPathSpec{{Path: "/run/q", Trigger: 4}, {Path: "/run/c", Trigger: 2}},
			noWarn: []string{"MakeDirectory= not carried"},
		},
		{
			name:    "MakeDirectory with only PathExists= creates nothing",
			path:    "[Path]\nPathExists=/run/e\nMakeDirectory=yes\nDirectoryMode=0700\n",
			trigger: 1, watch: "/run/e", manual: true,
		},
		{
			name: "DirectoryMode without MakeDirectory", path: "[Path]\nPathChanged=/run/c\nDirectoryMode=0700\n",
			trigger: 2, watch: "/run/c", manual: true,
		},
		{
			name: "MakeDirectory=no after yes", path: "[Path]\nPathChanged=/run/c\nMakeDirectory=yes\nMakeDirectory=no\n",
			trigger: 2, watch: "/run/c", manual: true,
		},
		{
			// systemd makes them with mode 0000; slinit's
			// start-on-path-make-directory = 0000 is "make none", so no
			// line is written and the warning says so.
			name: "DirectoryMode=0000", path: "[Path]\nPathChanged=/run/c\nMakeDirectory=yes\nDirectoryMode=0000\n",
			trigger: 2, watch: "/run/c", manual: true, warn: []string{"DirectoryMode=0000", "not created"},
		},
		{
			name: "a DirectoryMode that is no mode", path: "[Path]\nPathChanged=/run/c\nMakeDirectory=yes\nDirectoryMode=rwx\n",
			trigger: 2, watch: "/run/c", manual: true, mkdir: 0o755, warn: []string{"DirectoryMode=rwx is no octal mode"},
		},
		{
			name:    "btrfsmaintenance-refresh: PathChanged",
			path:    "[Path]\nPathChanged=/etc/sysconfig/btrfsmaintenance\n",
			trigger: 2, watch: "/etc/sysconfig/btrfsmaintenance", manual: true,
		},
		{
			name: "PathModified", path: "[Path]\nPathModified=/etc/foo.conf\n",
			trigger: 3, watch: "/etc/foo.conf", manual: true,
		},
		{
			name:    "ask-password: DirectoryNotEmpty with MakeDirectory",
			path:    "[Unit]\nDefaultDependencies=no\n[Path]\nDirectoryNotEmpty=/run/systemd/ask-password\nMakeDirectory=yes\nDirectoryMode=0700\n",
			trigger: 4, watch: "/run/systemd/ask-password", manual: true, mkdir: 0o700,
			noWarn: []string{"MakeDirectory= not carried"},
		},
		{
			name: "specifier and an untidy path", path: "[Path]\nDirectoryNotEmpty=%t//foo/./spool/\n",
			trigger: 4, watch: "/run/foo/spool", manual: true,
		},
		{
			name: "glob without a pattern is PathExists", path: "[Path]\nPathExistsGlob=/run/foo.ready\n",
			trigger: 1, watch: "/run/foo.ready", manual: true,
		},
		{
			name: "glob", path: "[Path]\nPathExistsGlob=/run/foo/*.req\n",
			trigger: 5, watch: "/run/foo/*.req", manual: true, noWarn: []string{"not carried"},
		},
		{
			name: "globs with a path, and no directory made", path: "[Path]\nPathExistsGlob=%t/foo/{a,b}\nPathExists=/run/bar\n" +
				"PathExistsGlob=/run/foo/[!.]*\nMakeDirectory=yes\n",
			trigger: 5, watch: "/run/foo/{a,b}", manual: true,
			more: []service.StartOnPathSpec{{Path: "/run/bar", Trigger: 1}, {Path: "/run/foo/[!.]*", Trigger: 5}},
		},
		{
			name: "relative path", path: "[Path]\nPathExists=run/foo\n",
			warn: []string{"not an absolute path"},
		},
		{
			name: "%n is the path unit", path: "[Path]\nPathExists=/run/%n\n",
			warn: []string{"%n names the path unit"},
		},
		{
			name: "for another unit", path: "[Path]\nPathExists=/run/x\nUnit=other.service\n",
			warn: []string{"not this service"},
		},
		{
			name: "drop-in resets and sets", path: "[Path]\nPathExists=/run/a\n", dropin: "[Path]\nPathExists=\nPathChanged=/etc/b\n",
			trigger: 2, watch: "/etc/b", manual: true,
		},
		{
			name: "trigger limit at the default is silent", path: "[Path]\nPathExists=/run/a\nTriggerLimitIntervalSec=2s\nTriggerLimitBurst=200\n",
			trigger: 1, watch: "/run/a", manual: true,
		},
		{
			name: "trigger limit elsewhere", path: "[Path]\nPathExists=/run/a\nTriggerLimitBurst=5\n",
			trigger: 1, watch: "/run/a", manual: true,
		},
		{
			name: "a pattern of too many", path: "[Path]\nPathExists=/run/a\nPathExistsGlob=/run/{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}{a,b}\n",
			trigger: 1, watch: "/run/a", manual: true, warn: []string{"make more than 64 patterns"},
		},
		{
			name: "unknown key", path: "[Path]\nPathExists=/run/a\nPathFrobs=/x\n",
			trigger: 1, watch: "/run/a", manual: true, warn: []string{"PathFrobs= is unknown"},
		},
		{
			name: "nothing to watch", path: "[Path]\nMakeDirectory=yes\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeUnit(t, dir, "foo.path", tc.path)
			if tc.dropin != "" {
				os.MkdirAll(filepath.Join(dir, "foo.path.d"), 0o755)
				os.WriteFile(filepath.Join(dir, "foo.path.d", "x.conf"), []byte(tc.dropin), 0o644)
			}
			svc := tc.svc
			if svc == "" {
				svc = sockSvc
			}
			desc, warns := sockConvert(t, dir, svc)
			var want []service.StartOnPathSpec
			if tc.watch != "" {
				want = append([]service.StartOnPathSpec{{Path: tc.watch, Trigger: tc.trigger}}, tc.more...)
			}
			if !slices.Equal(desc.StartOnPaths, want) || desc.ManualStart != tc.manual {
				t.Errorf("paths %v manual %v, want %v %v (warns %v)",
					desc.StartOnPaths, desc.ManualStart, want, tc.manual, warns)
			}
			if desc.StartOnPathMkdir != tc.mkdir {
				t.Errorf("start-on-path-make-directory %o, want %o", desc.StartOnPathMkdir, tc.mkdir)
			}
			for _, w := range tc.warn {
				if !sockWarned(warns, w) {
					t.Errorf("no warning containing %q: %v", w, warns)
				}
			}
			for _, w := range tc.noWarn {
				if sockWarned(warns, w) {
					t.Errorf("a warning contains %q: %v", w, warns)
				}
			}
		})
	}
}

// lvm-devices-import.path: the path unit's condition gates the only
// thing that starts the service, so it becomes the service's.
func TestSystemdPathConditions(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.path", "[Unit]\nConditionPathExists=!/etc/lvm/devices/system.devices\n[Path]\nPathExists=/run/lvm/lvm-devices-import\nUnit=foo.service\n")
	desc, _ := sockConvert(t, dir, sockSvc)
	if !strings.Contains(predParams(desc), "/etc/lvm/devices/system.devices") || !desc.ManualStart {
		t.Errorf("conditions %q manual %v", predParams(desc), desc.ManualStart)
	}
	dir = t.TempDir()
	writeUnit(t, dir, "foo.path", "[Unit]\nConditionPathExists=!/etc/x\n[Path]\nPathExists=/run/x\n")
	desc, warns := sockConvert(t, dir, sockSvc+"\n[Install]\nWantedBy=multi-user.target\n")
	if strings.Contains(predParams(desc), "/etc/x") || desc.ManualStart || !sockWarned(warns, "gates the path unit") {
		t.Errorf("installed: conditions %q manual %v warns %v", predParams(desc), desc.ManualStart, warns)
	}
}

// A masked path unit is not read.
func TestSystemdPathMasked(t *testing.T) {
	root := t.TempDir()
	etc, lib := filepath.Join(root, "etc"), filepath.Join(root, "lib")
	writeUnit(t, lib, "foo.path", "[Path]\nPathExists=/run/x\n")
	os.MkdirAll(etc, 0o755)
	os.Symlink("/dev/null", filepath.Join(etc, "foo.path"))
	p := writeUnit(t, lib, "foo.service", sockSvc)
	d, err := SystemdUnitToServiceDescription(p, "foo", etc, lib)
	if err != nil || len(d.StartOnPaths) != 0 || d.ManualStart {
		t.Errorf("masked path unit read: %v manual %v %v", d.StartOnPaths, d.ManualStart, err)
	}
}

// A service with a timer and a path unit gets both: the calendar and
// the path start it.
func TestSystemdPathAndTimer(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.path", "[Path]\nPathChanged=/etc/foo.conf\n")
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\n")
	desc, _ := sockConvert(t, dir, sockSvc)
	want := []service.StartOnPathSpec{{Path: "/etc/foo.conf", Trigger: 2}}
	if desc.StartOnCalendar != "daily" || !slices.Equal(desc.StartOnPaths, want) || !desc.ManualStart {
		t.Errorf("calendar %q paths %v manual %v", desc.StartOnCalendar, desc.StartOnPaths, desc.ManualStart)
	}
}

// TestEveryTriggerDirectiveIsClassified: every key systemd defines for
// [Timer] and [Path] (testdata/systemd-trigger-directives.txt, from
// tools/systemddirectives) has a case in the reader, so none falls to
// the "unknown" warning; and one the reader does not know does.
func TestEveryTriggerDirectiveIsClassified(t *testing.T) {
	f, err := os.Open("testdata/systemd-trigger-directives.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sec, key, _ := strings.Cut(line, " ")
		n++
		var known bool
		switch sec {
		case "Timer":
			known = sdTimerRead[key] || sdTimerNotCarried[key] || sdTimerMonotonic[key]
		case "Path":
			_, spec := sdPathSpecs[key]
			known = spec || sdPathOther[key]
		default:
			t.Errorf("unexpected section in %q", line)
			continue
		}
		if !known {
			t.Errorf("[%s] %s= has no case in the %s reader", sec, key, strings.ToLower(sec))
			continue
		}
		// And reading it does not say it is unknown.
		dir := t.TempDir()
		ext, first := ".timer", "OnCalendar=daily"
		if sec == "Path" {
			ext, first = ".path", "PathExists=/run/x"
		}
		val := "yes"
		switch {
		case strings.HasSuffix(key, "Sec"):
			val = "5"
		case strings.HasPrefix(key, "Path") || key == "DirectoryNotEmpty":
			val = "/run/y"
		case key == "Unit":
			val = "foo.service"
		case key == "DirectoryMode" || key == "TriggerLimitBurst":
			val = "0755"
		}
		writeUnit(t, dir, "foo"+ext, "["+sec+"]\n"+first+"\n"+key+"="+val+"\n")
		_, warns := sockConvert(t, dir, sockSvc)
		if sockWarned(warns, "is unknown") {
			t.Errorf("[%s] %s=%s: %v", sec, key, val, warns)
		}
	}
	if n < 20 {
		t.Fatalf("only %d directives in testdata/systemd-trigger-directives.txt — regenerate it", n)
	}
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\nOnFullMoon=yes\n")
	if _, warns := sockConvert(t, dir, sockSvc); !sockWarned(warns, "OnFullMoon= is unknown") {
		t.Errorf("an unknown [Timer] key is not reported: %v", warns)
	}
}

// What a timer key slinit leaves out changes, where it is less than
// "not carried" says; a boolean set to the value slinit behaves as is no
// loss; AccuracySec= and DeferReactivation=yes are met as they are.
func TestSystemdTimerNotCarriedReasons(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\nAccuracySec=1h\nRemainAfterElapse=no\n"+
		"DeferReactivation=yes\n")
	_, warns := sockConvert(t, dir, sockSvc)
	for _, w := range []string{"RemainAfterElapse=no not carried: slinit has no timer unit to unload"} {
		if !sockWarned(warns, w) {
			t.Errorf("no warning containing %q: %v", w, warns)
		}
	}
	if sockWarned(warns, "AccuracySec") || sockWarned(warns, "DeferReactivation") {
		t.Errorf("a key met as it is is reported: %v", warns)
	}
	dir = t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\nWakeSystem=false\nRemainAfterElapse=yes\nAccuracySec=1us\n")
	if _, warns := sockConvert(t, dir, sockSvc); sockWarned(warns, "WakeSystem") || sockWarned(warns, "RemainAfterElapse") ||
		sockWarned(warns, "AccuracySec") {
		t.Errorf("a boolean left at slinit's way is reported: %v", warns)
	}
	dir = t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\nAccuracySec=soon\n")
	if _, warns := sockConvert(t, dir, sockSvc); !sockWarned(warns, "AccuracySec=soon is no time span") {
		t.Errorf("a bad AccuracySec= is not reported: %v", warns)
	}
}

// FixedRandomDelay=, RandomizedOffsetSec=, OnClockChange= and
// OnTimezoneChange= are carried; a timer with only the last two is read.
func TestSystemdTimerStableAndChangeKeys(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=weekly\nRandomizedDelaySec=1h\nFixedRandomDelay=yes\n"+
		"RandomizedOffsetSec=6d\nOnClockChange=yes\nOnTimezoneChange=true\n")
	desc, warns := sockConvert(t, dir, sockSvc)
	if desc.StartOnCalendar != "weekly" || desc.StartOnCalendarRandomizedDelay != time.Hour ||
		!desc.StartOnCalendarFixedRandomDelay || desc.StartOnCalendarRandomizedOffset != 6*24*time.Hour ||
		!desc.StartOnClockChange || !desc.StartOnTimezoneChange {
		t.Errorf("%+v %v", desc, warns)
	}
	if sockWarned(warns, "not carried") {
		t.Errorf("reported: %v", warns)
	}
	// FixedRandomDelay= without a delay has nothing to fix.
	dir = t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=weekly\nFixedRandomDelay=yes\n")
	if desc, _ := sockConvert(t, dir, sockSvc); desc.StartOnCalendarFixedRandomDelay {
		t.Error("FixedRandomDelay= carried with no delay")
	}
	// Only the change triggers: read, manual, no calendar.
	dir = t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnTimezoneChange=yes\n")
	desc, warns = sockConvert(t, dir, sockSvc)
	if desc.StartOnCalendar != "" || !desc.StartOnTimezoneChange || desc.StartOnClockChange || !desc.ManualStart ||
		!sockWarned(warns, "a time zone change") {
		t.Errorf("zone only: %+v %v", desc, warns)
	}
	// An offset with no calendar moves nothing, and says so.
	dir = t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnBootSec=5min\nRandomizedOffsetSec=1h\n")
	desc, warns = sockConvert(t, dir, sockSvc)
	if desc.StartOnCalendarRandomizedOffset != 0 || !sockWarned(warns, "moves calendar times only") {
		t.Errorf("offset without calendar: %v %v", desc.StartOnCalendarRandomizedOffset, warns)
	}
	// Off is off.
	dir = t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\nOnClockChange=no\n")
	if desc, _ := sockConvert(t, dir, sockSvc); desc.StartOnClockChange {
		t.Error("OnClockChange=no carried as yes")
	}
}

// systemd starts a path unit's oneshot at every change; one that stays
// active (RemainAfterExit=yes) once, and a daemon again when it has ended,
// which needs nothing said.
func TestSystemdPathOneshotRunsAgain(t *testing.T) {
	const path = "[Path]\nPathChanged=/etc/foo.conf\n"
	for _, tc := range []struct {
		svc  string
		want bool
	}{
		{"[Service]\nType=oneshot\nExecStart=/bin/true\n", true},
		{"[Service]\nType=oneshot\nRemainAfterExit=no\nExecStart=/bin/true\n", true},
		{"[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n", false},
		{"[Service]\nExecStart=/bin/true\n", false},
	} {
		dir := t.TempDir()
		writeUnit(t, dir, "foo.path", path)
		if desc, warns := sockConvert(t, dir, tc.svc); desc.StartOnPathRerun != tc.want {
			t.Errorf("%q: start-on-path-rerun %v, want %v (warns %v)", tc.svc, desc.StartOnPathRerun, tc.want, warns)
		}
	}
	// A path that is still there would start it over and over: said, not set.
	for _, p := range []string{"PathExists=/a", "DirectoryNotEmpty=/a", "PathChanged=/b\nPathExists=/a"} {
		dir := t.TempDir()
		writeUnit(t, dir, "foo.path", "[Path]\n"+p+"\n")
		desc, warns := sockConvert(t, dir, "[Service]\nType=oneshot\nExecStart=/bin/true\n")
		if desc.StartOnPathRerun || !sockWarned(warns, "with start-on-path-rerun = yes slinit does too") {
			t.Errorf("%q: start-on-path-rerun %v, warns %v", p, desc.StartOnPathRerun, warns)
		}
	}
	// Without a path unit it says nothing.
	if desc, _ := sockConvert(t, t.TempDir(), "[Service]\nType=oneshot\nExecStart=/bin/true\n"); desc.StartOnPathRerun {
		t.Error("start-on-path-rerun without a path unit")
	}
}

func TestSystemdPathTriggerLimit(t *testing.T) {
	for set, want := range map[string]service.PathLimit{
		"":                             {},
		"TriggerLimitBurst=5":          {Burst: 5, Interval: 2 * time.Second},
		"TriggerLimitIntervalSec=1min": {Burst: 200, Interval: time.Minute},
		"TriggerLimitIntervalSec=infinity\nTriggerLimitBurst=9": {Burst: 9, Interval: 2 * time.Second},
		"TriggerLimitBurst=0":                                     {Burst: -1},
		"TriggerLimitIntervalSec=0":                               {Burst: -1},
		"TriggerLimitBurst=5\nTriggerLimitBurst=":                 {},
		"TriggerLimitBurst=5\nTriggerLimitBurst=x":                {Burst: 5, Interval: 2 * time.Second},
		"TriggerLimitIntervalSec=7s\nTriggerLimitIntervalSec=bad": {Burst: 200, Interval: 7 * time.Second},
	} {
		dir := t.TempDir()
		writeUnit(t, dir, "foo.path", "[Path]\nPathExists=/run/a\n"+set+"\n")
		desc, warns := sockConvert(t, dir, sockSvc)
		if desc.StartOnPathLimit != want {
			t.Errorf("%q: %+v, want %+v", set, desc.StartOnPathLimit, want)
		}
		if bad := strings.Contains(set, "=x") || strings.Contains(set, "=bad"); sockWarned(warns, "; ignored") != bad {
			t.Errorf("%q: warnings %v", set, warns)
		}
	}
	for _, v := range []string{"5", "5/", "0/2s", "5/0s", "-1/2s", "yes", ""} {
		if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nstart-on-path-limit = "+v+"\n"), "x", "x"); err == nil {
			t.Errorf("start-on-path-limit = %q taken", v)
		}
	}
}
