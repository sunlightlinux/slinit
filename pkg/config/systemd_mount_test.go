package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// mountLoader loads from the units given, in a unit directory of the test's,
// and the slinit descriptions given, with no fstab.
func mountLoader(t *testing.T, units, native map[string]string) (*DirLoader, string) {
	t.Helper()
	unitDir, svcDir := t.TempDir(), t.TempDir()
	for dir, files := range map[string]map[string]string{unitDir: units, svcDir: native} {
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	oldPath, oldTab, oldAdmin := slinitMountPath, sdFstabPath, sdAdminDirs
	slinitMountPath, sdFstabPath = func() string { return "/usr/bin/slinit-mount" }, filepath.Join(unitDir, "fstab")
	sdAdminDirs = []string{unitDir} // stands for /etc/systemd/system
	t.Cleanup(func() { slinitMountPath, sdFstabPath, sdAdminDirs = oldPath, oldTab, oldAdmin })
	dl := NewDirLoader(service.NewServiceSet(&testConsumerLogger{}), []string{svcDir})
	dl.SetSystemdDirs([]string{unitDir})
	return dl, unitDir
}

func mountDesc(t *testing.T, dl *DirLoader, name string) *ServiceDescription {
	t.Helper()
	desc, _, err := dl.Description(name)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return desc
}

func TestMountUnit(t *testing.T) {
	dl, _ := mountLoader(t, map[string]string{
		`srv-my\x2ddata.mount`: "[Unit]\nDescription=Data\n[Mount]\nWhat=/dev/disk/by-label/data\nWhere=/srv/my-data/\n" +
			"Type=ext4\nOptions=noatime,x=$a\nSloppyOptions=yes\nReadWriteOnly=yes\nLazyUnmount=yes\nForceUnmount=1\n" +
			"DirectoryMode=0700\nTimeoutSec=2min\n[Install]\nWantedBy=local-fs.target\n",
		"tmp.mount": "[Mount]\nWhat=tmpfs\nType=tmpfs\nOptions=mode=1777,size=50%%\n",
	}, nil)

	d := mountDesc(t, dl, `srv-my\x2ddata.mount`)
	if d.Type != service.TypeScripted || d.Description != "Data" {
		t.Errorf("type %v, description %q", d.Type, d.Description)
	}
	args := []string{"-s", "-w", "-t", "ext4", "-o", "noatime,x=$a", "-m", "0700", "--device-timeout", "90",
		"--", "/dev/disk/by-label/data", "/srv/my-data"}
	if want := append([]string{"/usr/bin/slinit-mount", "mount"}, args...); !slices.Equal(d.Command, want) {
		t.Errorf("command\n %q, want\n %q", d.Command, want)
	}
	if want := append([]string{"/usr/bin/slinit-mount", "mount", "--remount"}, args...); !slices.Equal(d.ReloadCommand, want) {
		t.Errorf("reload-command\n %q, want\n %q", d.ReloadCommand, want)
	}
	if want := []string{"/usr/bin/slinit-mount", "umount", "-l", "-f", "--", "/srv/my-data"}; !slices.Equal(d.StopCommand, want) {
		t.Errorf("stop-command %q, want %q", d.StopCommand, want)
	}
	// The device has its 90 s, and mount(8) its TimeoutSec= after them.
	if d.StartTimeout.Seconds() != 210 || d.StopTimeout.Seconds() != 120 {
		t.Errorf("start-timeout %v, stop-timeout %v", d.StartTimeout, d.StopTimeout)
	}

	// Where= comes from the name; %% is %; there is no device to wait for.
	d = mountDesc(t, dl, "tmp.mount")
	if want := []string{"/usr/bin/slinit-mount", "mount", "-t", "tmpfs", "-o", "mode=1777,size=50%", "--", "tmpfs", "/tmp"}; !slices.Equal(d.Command, want) {
		t.Errorf("command %q, want %q", d.Command, want)
	}
	if d.Description != "/tmp" || d.StartTimeout.Seconds() != 90 || d.StopTimeout.Seconds() != 60 {
		t.Errorf("description %q, start-timeout %v, stop-timeout %v", d.Description, d.StartTimeout, d.StopTimeout)
	}
	if _, err := dl.LoadService(`srv-my\x2ddata.mount`); err != nil {
		t.Error(err)
	}
}

// What systemd refuses is refused, with the reason.
func TestMountUnitRefused(t *testing.T) {
	units := map[string]string{
		"srv-data.mount":        "[Mount]\nWhat=tmpfs\nWhere=/srv/other\n",
		"srv-my-data.mount":     "[Mount]\nWhat=tmpfs\nWhere=/srv/my-data\n",
		"srv-nowhat.mount":      "[Mount]\nType=tmpfs\n",
		"dev-shm.mount":         "[Mount]\nWhat=tmpfs\nWhere=/dev/shm\n",
		"-.mount":               "[Mount]\nWhat=/dev/sda1\nWhere=/\n",
		"dev-sdb2.swap":         "[Swap]\nWhat=/dev/sdb3\n",
		"srv-lonely.automount":  "[Automount]\nWhere=/srv/lonely\n",
		"srv-data.automount":    "[Automount]\nWhere=/srv/data\n",
		"srv-options.automount": "[Automount]\nExtraOptions=direct\n",
		"srv-options.mount":     "[Mount]\nWhat=tmpfs\n",
	}
	dl, _ := mountLoader(t, units, nil)
	for name, want := range map[string]string{
		"srv-data.mount":        "would be srv-other.mount",
		"srv-my-data.mount":     `would be srv-my\x2ddata.mount`,
		"srv-nowhat.mount":      "What= is missing",
		"dev-shm.mount":         "API filesystem",
		"-.mount":               "root filesystem",
		"dev-sdb2.swap":         "would be dev-sdb3.swap",
		"srv-lonely.automount":  "no srv-lonely.mount",
		"srv-data.automount":    "srv-data.mount: Where=/srv/other",
		"srv-options.automount": "may not contain direct",
	} {
		if _, _, err := dl.Description(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
}

func TestSwapUnit(t *testing.T) {
	dl, _ := mountLoader(t, map[string]string{
		`dev-disk-by\x2duuid-12ab.swap`: "[Swap]\nWhat=UUID=12ab\nPriority=5\nOptions=discard\n",
		"var-swapfile.swap":             "[Swap]\nWhat=/var/swapfile\nOptions=pri=7\nPriority=5\nTimeoutSec=10\n",
	}, map[string]string{"local-fs": "type = internal\n"})
	d := mountDesc(t, dl, `dev-disk-by\x2duuid-12ab.swap`)
	if want := []string{"/usr/bin/slinit-mount", "swapon", "-o", "discard,pri=5", "--device-timeout", "90", "--", "UUID=12ab"}; !slices.Equal(d.Command, want) {
		t.Errorf("command %q, want %q", d.Command, want)
	}
	if want := []string{"/usr/bin/slinit-mount", "swapoff", "--", "UUID=12ab"}; !slices.Equal(d.StopCommand, want) {
		t.Errorf("stop-command %q, want %q", d.StopCommand, want)
	}
	if len(d.After) != 0 {
		t.Errorf("a swap on a device is after %q", d.After)
	}
	// The priority in Options= is the one that counts; a swap file needs
	// its filesystem writable.
	d = mountDesc(t, dl, "var-swapfile.swap")
	if want := []string{"/usr/bin/slinit-mount", "swapon", "-o", "pri=7", "--", "/var/swapfile"}; !slices.Equal(d.Command, want) {
		t.Errorf("command %q, want %q", d.Command, want)
	}
	if !slices.Equal(d.After, []string{"local-fs"}) || d.StartTimeout.Seconds() != 10 {
		t.Errorf("after %q, start-timeout %v", d.After, d.StartTimeout)
	}
}

func TestAutomountUnit(t *testing.T) {
	dl, _ := mountLoader(t, map[string]string{
		"srv-nfs.automount": "[Automount]\nWhere=/srv/nfs\nTimeoutIdleSec=5min\nDirectoryMode=0750\n",
		"srv-nfs.mount":     "[Mount]\nWhat=server:/x\nWhere=/srv/nfs\nType=nfs\nOptions=ro\n",
	}, map[string]string{"network": "type = internal\n", "filesystems": "type = internal\n"})
	d := mountDesc(t, dl, "srv-nfs.automount")
	want := []string{"/usr/bin/slinit-mount", "automount", "-t", "nfs", "-o", "ro", "-m", "0750", "--idle", "300",
		"--mount-timeout", "90", "--ready-fd", "3", "--", "server:/x", "/srv/nfs"}
	if !slices.Equal(d.Command, want) {
		t.Errorf("command\n %q, want\n %q", d.Command, want)
	}
	if d.Type != service.TypeProcess || d.ReadyNotifyFD != 3 {
		t.Errorf("type %v, ready fd %d", d.Type, d.ReadyNotifyFD)
	}
	if !slices.Equal(d.WaitsFor, []string{"network"}) || !slices.Equal(d.After, []string{"filesystems", "network"}) {
		t.Errorf("waits-for %q, after %q", d.WaitsFor, d.After)
	}
}

// The order systemd gives a mount by itself, by the names of the services
// there are; DefaultDependencies=no gives none.
func TestMountUnitOrder(t *testing.T) {
	const share = "[Mount]\nWhat=//s/x\nType=cifs\n"
	units := map[string]string{
		"srv-local.mount": "[Unit]\nAfter=other.service absent.service srv-net.mount\n[Mount]\nWhat=tmpfs\n",
		"srv-net.mount":   share,
		"srv-bare.mount":  "[Unit]\nDefaultDependencies=no\n" + share,
		"srv-late.mount":  "[Mount]\nWhat=/dev/nbd0\nOptions=_netdev\n",
	}
	dl, _ := mountLoader(t, units, map[string]string{
		"system-mounts": "type = internal\n", "network": "type = internal\n", "other": "type = internal\n",
		"network-online": "type = internal\n",
	})
	for name, want := range map[string][2][]string{
		"srv-local.mount": {nil, {"srv-net.mount", "other", "system-mounts"}},
		"srv-net.mount":   {{"network-online"}, {"system-mounts", "network-online"}},
		"srv-bare.mount":  {nil, nil},
		"srv-late.mount":  {{"network-online"}, {"system-mounts", "network-online"}},
	} {
		d := mountDesc(t, dl, name)
		if !slices.Equal(d.WaitsFor, want[0]) || !slices.Equal(d.After, want[1]) {
			t.Errorf("%s: waits-for %q, after %q, want %q", name, d.WaitsFor, d.After, want)
		}
	}
}

// RequiresMountsFor= and WantsMountsFor= of any unit, and what a mount unit
// is on, pull in the mount units on the way.
func TestMountUnitsOnTheWay(t *testing.T) {
	units := map[string]string{
		"srv.mount":     "[Mount]\nWhat=tmpfs\n",
		"srv-a-b.mount": "[Mount]\nWhat=/img/x\nOptions=bind\n",
		"img.mount":     "[Mount]\nWhat=tmpfs\n",
		"broken.mount":  "[Mount]\nWhat=tmpfs\nWhere=/elsewhere\n",
		"masked.mount":  "",
		"native.mount":  "[Mount]\nWhat=tmpfs\n",
		"needs.service": "[Unit]\nRequiresMountsFor=/srv/a/b/c /broken/x /masked /native/x\n[Service]\nExecStart=/bin/true\n",
		"wants.service": "[Unit]\nWantsMountsFor=/srv/a\n[Service]\nExecStart=/bin/true\n",
		"reset.service": "[Unit]\nRequiresMountsFor=/srv\nRequiresMountsFor=\n[Service]\nExecStart=/bin/true\n",
	}
	dl, _ := mountLoader(t, units, map[string]string{"native.mount": "type = internal\n"})
	for name, want := range map[string]struct{ depends, waits []string }{
		"needs":         {depends: []string{"srv-a-b.mount", "srv.mount"}},
		"wants":         {waits: []string{"srv.mount"}},
		"reset":         {},
		"srv-a-b.mount": {depends: []string{"srv.mount", "img.mount"}},
		"srv.mount":     {},
	} {
		d := mountDesc(t, dl, name)
		if !slices.Equal(d.DependsOn, want.depends) || !slices.Equal(d.WaitsFor, want.waits) {
			t.Errorf("%s: depends-on %q, waits-for %q, want %+v", name, d.DependsOn, d.WaitsFor, want)
		}
	}
	svc, err := dl.LoadService("needs")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(svc.Record().Dependencies()); n != 2 {
		t.Errorf("%d dependencies loaded", n)
	}
}

// A package's mount unit is started by nothing that has a path on it, only
// noted; one for a mount point of /etc/fstab not even that.
func TestPackagedMountUnitsOnTheWay(t *testing.T) {
	dl, dir := mountLoader(t, map[string]string{
		"srv.mount":     "[Mount]\nWhat=tmpfs\n",
		"needs.service": "[Unit]\nRequiresMountsFor=/tmp/x /srv/x /tab /over\nWantsMountsFor=/var/tmp\n[Service]\nExecStart=/bin/true\n",
		"over.mount":    "[Mount]\nWhat=tmpfs\n",
		"tmp-in.mount":  "[Mount]\nWhat=tmpfs\n",
		"fstab":         "/dev/sda3 /tab ext4 defaults 0 0\n",
	}, nil)
	vendor := t.TempDir()
	for _, n := range []string{"tmp", "tab", "var-tmp", "over"} {
		writeUnit(t, vendor, n+".mount", "[Mount]\nWhat=tmpfs\nType=tmpfs\n")
	}
	dl.SetSystemdDirs([]string{dir, vendor})
	d := mountDesc(t, dl, "needs")
	if want := []string{"srv.mount", "over.mount"}; !slices.Equal(d.DependsOn, want) || len(d.WaitsFor) != 0 {
		t.Errorf("depends-on %q, waits-for %q, want %q and none", d.DependsOn, d.WaitsFor, want)
	}
	// Started by something else, they come first.
	if want := []string{"tmp.mount", "var-tmp.mount"}; !slices.Equal(d.After, want) {
		t.Errorf("after %q, want %q", d.After, want)
	}
	// So does the packaged parent of an administrator's mount.
	if d := mountDesc(t, dl, "tmp-in.mount"); !slices.Equal(d.After, []string{"tmp.mount"}) || len(d.DependsOn)+len(d.WaitsFor) != 0 {
		t.Errorf("tmp-in.mount: after %q, depends-on %q, waits-for %q, want tmp.mount in the first alone", d.After, d.DependsOn, d.WaitsFor)
	}
	if _, err := dl.LoadService("needs"); err != nil {
		t.Error(err)
	}
	if d := mountDesc(t, dl, "tmp.mount"); d.Type != service.TypeScripted {
		t.Errorf("tmp.mount by its name: %v", d.Type)
	}
	_, warns, err := ConvertSystemdUnitIn(filepath.Join(dir, "needs.service"), []string{dir, vendor})
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	for _, w := range warns {
		if strings.Contains(w.Msg, "a package's unit") {
			notes = append(notes, w.Level+" "+w.Msg)
		}
	}
	if len(notes) != 2 || !strings.HasPrefix(notes[0], "NOTE RequiresMountsFor=/tmp/x: tmp.mount,") || !strings.Contains(notes[0], "`depends-on: tmp.mount`") ||
		!strings.HasPrefix(notes[1], "NOTE WantsMountsFor=/var/tmp: var-tmp.mount,") {
		t.Errorf("notes %q", notes)
	}
}

// A service may name mount, automount and swap units in its dependencies.
// A package's is ordered but not started, and a name that no unit loads for
// is left out.
func TestServiceNamesMountUnits(t *testing.T) {
	const svc = "[Service]\nExecStart=/bin/true\n"
	dl, dir := mountLoader(t, map[string]string{
		"srv.mount":      "[Mount]\nWhat=tmpfs\n",
		"auto.mount":     "[Mount]\nWhat=tmpfs\n",
		"auto.automount": "[Automount]\n",
		"lone.automount": "[Automount]\n",
		"swapfile.swap":  "[Swap]\nWhat=/swapfile\n",
		"broken.mount":   "[Mount]\nWhat=tmpfs\nWhere=/elsewhere\n",
		"-.mount":        "[Mount]\nWhat=/dev/sda1\nWhere=/\n",
		"native.mount":   "[Mount]\nWhat=tmpfs\n",
		"after.service":  "[Unit]\nAfter=srv.mount auto.automount swapfile.swap tmp.mount\nBefore=auto.mount\n" + svc,
		"req.service":    "[Unit]\nRequires=srv.mount auto.automount\nAfter=srv.mount\nWants=swapfile.swap\n" + svc,
		"binds.service":  "[Unit]\nBindsTo=srv.mount\nPartOf=auto.mount tmp.mount\n" + svc,
		"vendor.service": "[Unit]\nRequires=tmp.mount\nWants=var-tmp.mount tab.mount\nBindsTo=tmp.mount\n" + svc,
		"first.service":  "[Unit]\nRequires=tmp.mount\nBefore=tmp.mount\n" + svc,
		"inst@.service":  "[Unit]\nBindsTo=%i.mount\nAfter=%i.mount\n" + svc,
		"srv-in.mount":   "[Unit]\nRequires=tmp.mount srv.mount\n[Mount]\nWhat=tmpfs\n",
		"dropped.service": "[Unit]\nRequires=none.mount -.mount broken.mount masked.mount lone.automount native.mount dev-sda1.device\n" +
			"After=none.mount -.mount none.swap dev-sda1.device\n" + svc,
		"fstab": "/dev/sda3 /tab ext4 defaults 0 0\n",
	}, map[string]string{"native.mount": "type = internal\n"})
	vendor := t.TempDir()
	for _, n := range []string{"tmp", "var-tmp", "tab"} {
		writeUnit(t, vendor, n+".mount", "[Mount]\nWhat=tmpfs\nType=tmpfs\n")
	}
	if err := os.Symlink("/dev/null", filepath.Join(dir, "masked.mount")); err != nil {
		t.Fatal(err)
	}
	dl.SetSystemdDirs([]string{dir, vendor})
	type deps struct{ depends, waits, after, before, partOf []string }
	for name, want := range map[string]deps{
		"after":        {after: []string{"srv.mount", "auto.automount", "swapfile.swap", "tmp.mount"}, before: []string{"auto.mount"}},
		"req":          {depends: []string{"srv.mount", "auto.automount"}, waits: []string{"swapfile.swap"}},
		"binds":        {depends: []string{"srv.mount"}, partOf: []string{"auto.mount", "tmp.mount"}},
		"vendor":       {after: []string{"tmp.mount", "var-tmp.mount", "tab.mount"}},
		"first":        {before: []string{"tmp.mount"}},
		"inst@srv":     {depends: []string{"srv.mount"}},
		"srv-in.mount": {depends: []string{"srv.mount"}, after: []string{"tmp.mount"}},
		"dropped":      {},
	} {
		d := mountDesc(t, dl, name)
		got := deps{d.DependsOn, d.WaitsFor, d.After, d.Before, d.PartOf}
		if !slices.Equal(got.depends, want.depends) || !slices.Equal(got.waits, want.waits) || !slices.Equal(got.after, want.after) ||
			!slices.Equal(got.before, want.before) || !slices.Equal(got.partOf, want.partOf) {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
		if _, err := dl.LoadService(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	notes := func(unit, text string) (n int) {
		_, warns, err := ConvertSystemdUnitIn(filepath.Join(dir, unit), []string{dir, vendor})
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range warns {
			if strings.Contains(w.Msg, text) {
				n++
			}
		}
		return n
	}
	// Not for tab.mount, which /etc/fstab's services mount.
	if notes("vendor.service", "a package's unit, comes before it but is not started") != 2 ||
		notes("vendor.service", "Requires=tmp.mount: tmp.mount, a package's unit") != 1 {
		t.Error("vendor.service: want a note for tmp.mount and one for var-tmp.mount")
	}
	if notes("dropped.service", "Requires=none.mount -.mount broken.mount masked.mount lone.automount") != 1 {
		t.Error("dropped.service: the names left out are not told")
	}
}

// What refuses a mount unit does not refuse the service that names it: it is
// left out, as one that is not there.
func TestUnloadableMountUnitsNamed(t *testing.T) {
	const tmpfs = "[Mount]\nWhat=tmpfs\n"
	const needs = "[Unit]\nRequires=gone.service\n" + tmpfs
	for _, tc := range []struct {
		name, unit    string
		admin, vendor map[string]string
		after         []string // of the description
	}{
		{name: "a name slinit cannot have", unit: "After=srv-a:b.mount\nRequires=srv-a:b.mount\n", admin: map[string]string{"srv-a:b.mount": tmpfs}},
		{name: "the same on the way to a path", unit: "RequiresMountsFor=/srv/a:b\n", admin: map[string]string{"srv-a:b.mount": tmpfs}},
		{name: "the same of a package", unit: "RequiresMountsFor=/srv/a:b\n", vendor: map[string]string{"srv-a:b.mount": tmpfs}},
		{name: "ExtraOptions=", unit: "After=srv-q.automount\nRequires=srv-q.automount\n",
			admin: map[string]string{"srv-q.mount": tmpfs, "srv-q.automount": "[Automount]\nExtraOptions=fd=3\n"}},
		{name: "a [Unit] setting", unit: "Requires=srv-q.mount\nRequiresMountsFor=/srv/q\n",
			admin: map[string]string{"srv-q.mount": "[Unit]\nAssertSecurity=nosuch\n" + tmpfs}},
		{name: "After= of one with a missing service", unit: "After=opt-x.mount\n", vendor: map[string]string{"opt-x.mount": needs}, after: []string{"opt-x.mount"}},
		{name: "BindsTo= in it", unit: "After=opt-x.mount\n",
			vendor: map[string]string{"opt-x.mount": "[Unit]\nBindsTo=gone.service\n" + tmpfs}, after: []string{"opt-x.mount"}},
		{name: "a package's in Requires=", unit: "Requires=opt-x.mount\n", vendor: map[string]string{"opt-x.mount": needs}, after: []string{"opt-x.mount"}},
		{name: "a package's on the way", unit: "RequiresMountsFor=/opt/x\n", vendor: map[string]string{"opt-x.mount": needs}, after: []string{"opt-x.mount"}},
		{name: "Wants=", unit: "Wants=opt-x.mount\n", admin: map[string]string{"opt-x.mount": needs}},
		{name: "Before=", unit: "Before=opt-x.mount\n", admin: map[string]string{"opt-x.mount": needs}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dl, dir := mountLoader(t, tc.admin, nil)
			vendor := t.TempDir()
			for n, text := range tc.vendor {
				writeUnit(t, vendor, n, text)
			}
			writeUnit(t, vendor, "s.service", "[Unit]\n"+tc.unit+"[Service]\nExecStart=/bin/true\n")
			dl.SetSystemdDirs([]string{dir, vendor})
			svc, err := dl.LoadService("s")
			if err != nil {
				t.Fatalf("the service is refused: %v", err)
			}
			if n := len(svc.Record().Dependencies()); n != 0 {
				t.Errorf("%d dependencies on a unit that does not load", n)
			}
			if d := mountDesc(t, dl, "s"); !slices.Equal(d.After, tc.after) || len(d.DependsOn) != 0 {
				t.Errorf("after %q, depends-on %q, want %q and none", d.After, d.DependsOn, tc.after)
			}
		})
	}
}

// Nor is a service refused that requires such a mount unit, and boot, which
// waits for that service, least of all: PID 1 came up in the rescue menu,
// where systemd fails the one start and boots.
func TestBootWithUnloadableMountUnit(t *testing.T) {
	for _, dep := range []string{"Requires=opt-x.mount", "BindsTo=opt-x.mount", "RequiresMountsFor=/opt/x/y"} {
		for _, boot := range []string{"waits-for.d: b.d", "waits-for: s", "waits-for: w", "depends-on: s"} {
			t.Run(dep+" "+boot, func(t *testing.T) {
				_, dir := mountLoader(t, map[string]string{
					"opt-x.mount": "[Unit]\nRequires=gone.service\n[Mount]\nWhat=tmpfs\n",
					"s.service":   "[Unit]\n" + dep + "\n[Service]\nExecStart=/bin/true\n",
					"w.service":   "[Unit]\nWants=s.service\n[Service]\nExecStart=/bin/true\n",
				}, nil)
				svcs := t.TempDir()
				if err := os.Mkdir(filepath.Join(svcs, "b.d"), 0o755); err != nil {
					t.Fatal(err)
				}
				writeUnit(t, filepath.Join(svcs, "b.d"), "s", "")
				writeUnit(t, svcs, "boot", "type = internal\n"+boot+"\n")
				set := service.NewServiceSet(&testConsumerLogger{})
				dl := NewDirLoader(set, []string{svcs})
				dl.SetSystemdDirs([]string{dir})
				var err error
				said := stderrOf(t, func() { _, err = dl.LoadService("boot") })
				if err != nil {
					t.Fatalf("boot is refused: %v", err)
				}
				if set.FindService("s", false) == nil {
					t.Error("s is not loaded")
				}
				for _, w := range []string{"service 's'", "'opt-x.mount' left out", "gone"} {
					if !strings.Contains(said, w) {
						t.Errorf("said %q, want %q in it", said, w)
					}
				}
			})
		}
	}
}

// Two mount units that name each other are looked at once each.
func TestMountUnitsNameEachOther(t *testing.T) {
	dl, _ := mountLoader(t, map[string]string{
		"a.mount":   "[Unit]\nAfter=b.mount\nRequiresMountsFor=/b\n[Mount]\nWhat=tmpfs\n",
		"b.mount":   "[Unit]\nBefore=a.mount\nWants=a.mount\n[Mount]\nWhat=tmpfs\n",
		"s.service": "[Unit]\nRequires=a.mount\n[Service]\nExecStart=/bin/true\n",
	}, nil)
	if d := mountDesc(t, dl, "s"); !slices.Equal(d.DependsOn, []string{"a.mount"}) {
		t.Errorf("depends-on %q", d.DependsOn)
	}
	if d := mountDesc(t, dl, "a.mount"); !slices.Equal(d.DependsOn, []string{"b.mount"}) {
		t.Errorf("a.mount: depends-on %q", d.DependsOn)
	}
}

// A service that pulls in a mount unit which waits for the service: the
// service goes first, as it does with a service in the mount's place.
func TestMountUnitAfterItsPuller(t *testing.T) {
	dl, dir := mountLoader(t, map[string]string{
		"srv.mount":      "[Unit]\nAfter=agent.service\n[Mount]\nWhat=tmpfs\n",
		"agent.service":  "[Unit]\nRequires=srv.mount\n[Service]\nExecStart=/bin/true\n",
		"img.mount":      "[Unit]\nRequires=helper.service\n[Mount]\nWhat=tmpfs\n",
		"helper.service": "[Unit]\nAfter=img.mount\n[Service]\nExecStart=/bin/true\n",
	}, nil)
	for name, pulled := range map[string]string{"agent": "srv.mount", "img.mount": "helper"} {
		d := mountDesc(t, dl, name)
		if len(d.DependsOn) != 0 || !slices.Equal(d.Wants, []string{pulled}) || !slices.Equal(d.PartOf, []string{pulled}) {
			t.Errorf("%s: depends-on %q, wants %q, part-of %q, want the last two of %s", name, d.DependsOn, d.Wants, d.PartOf, pulled)
		}
		if _, err := dl.LoadService(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		unit := unitOfService(name)
		if cfg, _, err := ConvertSystemdUnitIn(filepath.Join(dir, unit), []string{dir}); err != nil || !slices.Equal(cfg.wants, []string{pulled}) {
			t.Errorf("%s converted: %v, wants %+v", unit, err, cfg)
		}
	}
}

// What pulled a unit in lets go of it: the mount stays. A unit may ask for
// the other.
func TestMountUnitStaysWhenReleased(t *testing.T) {
	dl, _ := mountLoader(t, map[string]string{
		"srv-a.mount":     "[Mount]\nWhat=tmpfs\n",
		"srv-a.automount": "[Automount]\n",
		"srv-b.mount":     "[Unit]\nStopWhenUnneeded=no\n[Mount]\nWhat=tmpfs\n",
		"srv-c.mount":     "[Unit]\nStopWhenUnneeded=yes\n[Mount]\nWhat=tmpfs\n",
		"srv-s.swap":      "[Swap]\nWhat=/srv/s\n",
		"u.service":       "[Unit]\nRequiresMountsFor=/srv/a\n[Service]\nExecStart=/bin/true\n",
	}, nil)
	for name, want := range map[string]bool{"srv-a.mount": true, "srv-a.automount": true, "srv-b.mount": true, "srv-c.mount": false, "srv-s.swap": true, "u": false} {
		if d := mountDesc(t, dl, name); d.NeverUnneeded != want || d.StopWhenUnneeded != (name == "srv-c.mount") {
			t.Errorf("%s: never %v, stop-when-unneeded %v", name, d.NeverUnneeded, d.StopWhenUnneeded)
		}
	}
}

// The setting reaches the service: let go of, it stays up.
func TestNeverUnneededLoaded(t *testing.T) {
	const internal = "type = internal\n"
	dl, _ := mountLoader(t, nil, map[string]string{
		"app": internal + "depends-on: kept\ndepends-on: other\n", "kept": internal + "stop-when-unneeded = never\n", "other": internal})
	app, err := dl.LoadService("app")
	if err != nil {
		t.Fatal(err)
	}
	set := dl.set
	set.StartService(app)
	set.StopService(app)
	for name, want := range map[string]service.ServiceState{"kept": service.StateStarted, "other": service.StateStopped} {
		if svc, err := dl.LoadService(name); err != nil || svc.State() != want {
			t.Errorf("%s: %v (%v), want %v", name, svc.State(), err, want)
		}
	}
}

// A slinit description, a mask and a .service of the very name keep
// their places.
func TestMountUnitNames(t *testing.T) {
	dl, dir := mountLoader(t, map[string]string{
		"srv-a.mount": "[Mount]\nWhat=tmpfs\n", "srv-b.mount": "[Mount]\nWhat=tmpfs\n", "srv-c.mount.service": "[Service]\nExecStart=/bin/true\n",
	}, map[string]string{"srv-a.mount": "type = internal\n"})
	if d := mountDesc(t, dl, "srv-a.mount"); d.Type != service.TypeInternal {
		t.Errorf("the unit was read for the slinit description: %v", d.Type)
	}
	if d := mountDesc(t, dl, "srv-c.mount"); d.Type != service.TypeProcess {
		t.Errorf("srv-c.mount.service is type %v", d.Type)
	}
	if err := os.Remove(filepath.Join(dir, "srv-b.mount")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(dir, "srv-b.mount")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dl.Description("srv-b.mount"); err == nil || !strings.Contains(err.Error(), "masked") {
		t.Errorf("a masked unit: %v", err)
	}
	for name, ok := range map[string]bool{
		`a\x2db.mount`: true, `a\x2db.swap`: true, `a\x2db.automount`: true,
		`a\x2db`: false, `a\x2.mount`: false, `a\b.mount`: false, `a\X2D.mount`: false,
	} {
		if err := ValidateServiceName(name); (err == nil) != ok {
			t.Errorf("ValidateServiceName(%q) = %v", name, err)
		}
	}
}

// Drop-ins, a [Mount] key slinit has nothing for, a foreign section and the
// empty value.
func TestMountUnitSettings(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "srv-x.mount", "[Mount]\nWhat=tmpfs\nType=tmpfs\nOptions=ro\nLimitNOFILE=5\nDirectoryMode=9\n[Service]\nExecStart=/bin/false\n")
	if err := os.Mkdir(filepath.Join(dir, "srv-x.mount.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeUnit(t, dir, "srv-x.mount.d/a.conf", "[Mount]\nOptions=\nTimeoutSec=0\n")
	cfg, warns, err := ConvertSystemdUnitIn(filepath.Join(dir, "srv-x.mount"), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	EmitSlinitFile(&b, cfg)
	for _, want := range []string{"mount -t tmpfs -- tmpfs /srv/x\n", "start-timeout = 0\n", "stop-timeout = 0\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("no %q in\n%s", want, b.String())
		}
	}
	for _, want := range []string{"LimitNOFILE=5 not carried", "DirectoryMode=9 ignored", "[Service] ExecStart= ignored", "add `after:`"} {
		if !slices.ContainsFunc(warns, func(w SystemdWarning) bool { return strings.Contains(w.Msg, want) }) {
			t.Errorf("no %q in %v", want, warns)
		}
	}
	if _, err := Parse(strings.NewReader(b.String()), "srv-x.mount", "srv-x.mount"); err != nil {
		t.Error(err)
	}
}

// stderrOf is what f prints there.
func stderrOf(t *testing.T, f func()) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	old := os.Stderr
	os.Stderr = file
	defer func() { os.Stderr = old }()
	f()
	b, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
