package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/control"
)

const alsoInstall = presetInstall + "Also="

// captureStderr is what f writes to the standard error.
func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	out := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		out <- string(b)
	}()
	func() {
		defer func() { os.Stderr = old; w.Close() }()
		f()
	}()
	return <-out
}

// Which services go with one, by Also= of its unit and of those it names.
func TestAlsoServices(t *testing.T) {
	r := newPresetRoot(t, map[string]string{
		"a.service":      alsoInstall + "b.service a.socket\nAlso=c.service missing.service\nAlso=\n",
		"a.socket":       "[Socket]\nListenStream=/x\n[Install]\nWantedBy=sockets.target\nAlso=s.service\n",
		"b.service":      alsoInstall + "a.service d.service\n", // a loop
		"c.service":      presetInstall,
		"d.service":      presetInstall,
		"s.service":      presetInstall,
		"masked.service": "",

		"nm.service":       alsoInstall + "disp.service online.service bye.service masked.service x.target\n",
		"disp.service":     presetUnit + "[Install]\nAlias=dbus-disp.service\nAlso=c.service\n",
		"online.service":   presetUnit + "[Install]\nWantedBy=network-online.target\n",
		"bye.service":      presetUnit + "[Install]\nWantedBy=reboot.target\n",
		"tools.service":    alsoInstall + "auth.service part.service\n",
		"auth.service":     presetUnit + "[Install]\nRequiredBy=part.service\n",
		"part.service":     presetUnit + "[Install]\nRequiredBy=tools.service\n",
		"timed.service":    alsoInstall + "night.timer full.timer other.socket srv-x.mount timed.timer\n",
		"timed.timer":      "[Timer]\nOnCalendar=daily\n[Install]\nWantedBy=timers.target\n",
		"night.service":    presetUnit,
		"night.timer":      "[Timer]\nOnCalendar=daily\n[Install]\nWantedBy=timers.target\n",
		"full.service":     presetInstall,
		"full.timer":       "[Timer]\nOnCalendar=daily\n[Install]\nWantedBy=timers.target\n",
		"other.service":    presetInstall,
		"other.socket":     "[Socket]\nListenStream=/x\n[Install]\nWantedBy=sockets.target\n",
		"srv-x.mount":      "[Mount]\nWhat=tmpfs\n[Install]\nWantedBy=local-fs.target\n",
		"inst@.service":    alsoInstall + "log@%i.service tty@.service bare@.service\n",
		"log@.service":     presetInstall,
		"bare@.service":    presetInstall,
		"tty@.service":     presetInstall + "DefaultInstance=tty1\n",
		"native.service":   alsoInstall + "c.service\n",
		"reset.service":    alsoInstall + "gone.service\n",
		"gone.service":     presetInstall + "WantedBy=\n",
		"aliased.service":  alsoInstall + "nick.service c.service\n",
		"no-also.service":  presetInstall,
		"to-masked.socket": "",
	}, nil)
	if err := os.Symlink("c.service", filepath.Join(r.unitDirs[0], "nick.service")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.svc, "native"), []byte("type = internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		svc      string
		enable   []string
		disable  []string
		warnings []string // of the enable, a line each
	}{
		{"a", []string{"b", "c", "d", "s"}, []string{"b", "c", "d", "s"}, []string{"missing.service goes with a.service (Also=), and is not enabled: there is no such unit"}},
		{"nm", []string{"c"}, []string{"disp", "online", "bye", "c"}, []string{"masked.service", "x.target",
			"online.service goes with nm.service (Also=), and is not enabled: network-online.target wants it", "bye.service"}},
		{"tools", []string{"part", "auth"}, []string{"auth", "part"}, nil},
		{"timed", []string{"night", "srv-x.mount"}, []string{"night", "srv-x.mount"}, []string{"full.timer", "other.socket"}},
		{"inst@one", []string{"log@one", "tty@tty1"}, []string{"log@one", "tty@tty1"}, []string{"bare@.service"}},
		{"native", nil, nil, nil},
		{"reset", nil, []string{"gone"}, nil},
		{"aliased", []string{"c"}, []string{"c"}, nil},
		{"no-also", nil, nil, nil},
		{"none", nil, nil, nil},
	} {
		var on, off []string
		said := captureStderr(t, func() { on = r.also(tc.svc, true) })
		if quietly := captureStderr(t, func() { off = r.also(tc.svc, false) }); quietly != "" {
			t.Errorf("%s: the disable says %q", tc.svc, quietly)
		}
		if !slices.Equal(on, tc.enable) || !slices.Equal(off, tc.disable) {
			t.Errorf("%s: enable %q, disable %q, want %q and %q", tc.svc, on, off, tc.enable, tc.disable)
		}
		if strings.Count(said, "\n") != len(tc.warnings) {
			t.Errorf("%s: %d lines wanted, said:\n%s", tc.svc, len(tc.warnings), said)
		}
		for _, w := range tc.warnings {
			if !strings.Contains(said, "Warning: "+w) {
				t.Errorf("%s: no warning of %s in:\n%s", tc.svc, w, said)
			}
		}
	}
}

// preset enables what goes with a unit it enables, whatever the rules say of
// that and in whichever order the two come; its disable is the unit's alone.
func TestPresetAlso(t *testing.T) {
	units := map[string]string{
		"b-main.service": alsoInstall + "a-part.service z-part.service absent.service\n",
		"a-part.service": presetInstall, "z-part.service": presetInstall,
		"off.service": alsoInstall + "stay.service\n", "stay.service": presetInstall,
	}
	r := newPresetRoot(t, units, map[string]string{"usr-preset/a.preset": "enable b-main.service\nenable stay.service\ndisable *\n"})
	r.enable("off", "a-part")
	r.want("all", r.run(nil, true, r.presets), 0, "a-part", "b-main", "stay", "z-part")

	r = newPresetRoot(t, units, map[string]string{"usr-preset/a.preset": "enable b-main.service\ndisable *\n"})
	r.enable("off", "stay")
	r.want("a disable", r.run([]string{"off"}, false, r.presets), 0, "stay")
	r.want("one name", r.run([]string{"b-main", "stay"}, false, r.presets), 0, "a-part", "b-main", "z-part")
	r.mode = "disable-only"
	r.want("disable-only", r.run([]string{"a-part", "b-main"}, false, r.presets), 0, "b-main", "z-part")
}

// Another name of a unit stands for the unit, as with enable: no link of that
// name, which would be a second service.
func TestPresetAliasName(t *testing.T) {
	r := newPresetRoot(t, map[string]string{
		"a.service": alsoInstall + "b.service\n", "b.service": alsoInstall + "a.service\n",
	}, map[string]string{"usr-preset/a.preset": "enable a.service\ndisable *\n"})
	if err := os.Symlink("a.service", filepath.Join(r.unitDirs[0], "nick.service")); err != nil {
		t.Fatal(err)
	}
	r.want("enable", r.run([]string{"nick"}, false, r.presets), 0, "a", "b")

	off := newPresetRoot(t, map[string]string{"a.service": presetInstall}, map[string]string{"usr-preset/a.preset": "disable *\n"})
	if err := os.Symlink("a.service", filepath.Join(off.unitDirs[0], "nick.service")); err != nil {
		t.Fatal(err)
	}
	off.enable("a", "nick")
	off.want("disable", off.run([]string{"nick.service"}, false, off.presets), 0)
}

// /etc may have each of two units' names lead to the other's file.
func TestPresetCrossedAliases(t *testing.T) {
	r := newPresetRoot(t, map[string]string{"x.service": presetInstall, "y.service": presetInstall},
		map[string]string{"usr-preset/a.preset": "enable y.service\ndisable *\n"})
	etc := t.TempDir()
	for from, to := range map[string]string{"x.service": "y.service", "y.service": "x.service"} {
		if err := os.Symlink(filepath.Join(r.unitDirs[0], to), filepath.Join(etc, from)); err != nil {
			t.Fatal(err)
		}
	}
	r.unitDirs = append([]string{etc}, r.unitDirs...)
	r.want("x is y", r.run([]string{"x"}, false, r.presets), 0, "y")
	// The rule for x: disabled, and the link of the name given with it.
	r.want("y is x", r.run([]string{"y"}, false, r.presets), 0)
}

// What the targets that sysinit.target and multi-user.target want in turn
// want starts at boot.
func TestAlsoBootTargets(t *testing.T) {
	for target, boot := range map[string]bool{
		"cryptsetup.target": true, "veritysetup.target": true, "integritysetup.target": true, "remote-cryptsetup.target": true,
		"remote-veritysetup.target": true, "remote-integritysetup.target": true, "graphical-session.target": false,
		"clonesetup.target": true, "imports.target": true, "machines.target": true,
	} {
		r := newPresetRoot(t, map[string]string{
			"a.service": alsoInstall + "b.service\n", "b.service": presetUnit + "[Install]\nWantedBy=" + target + "\n",
		}, nil)
		var got []string
		captureStderr(t, func() { got = r.also("a", true) })
		if slices.Contains(got, "b") != boot {
			t.Errorf("%s: %q, want b %v", target, got, boot)
		}
	}
}

// enable and disable against the daemon, --now and a name given twice over
// included: what goes with a unit follows it, and a part of it that cannot
// be enabled fails nothing.
func TestEnableDisableAlso(t *testing.T) {
	r := newPresetRoot(t, map[string]string{
		"main.service": alsoInstall + "part.service gone.service bad.service\n",
		"part.service": presetInstall,
		"bad.service":  "[Service]\nExecStart=/bin/true\nRootDirectory=relative\n[Install]\nWantedBy=multi-user.target\n",
	}, nil)
	set, conn := editTestDaemon(t)
	dl := config.NewDirLoader(set, r.svcDirs)
	dl.SetSystemdDirs(r.unitDirs)
	set.SetLoader(dl)
	if _, err := dl.LoadService("boot"); err != nil {
		t.Fatal(err)
	}
	set.SetBootServiceName("boot")
	oldUnits, oldDirs, oldVersion := isEnabledUnitDirs, maskSearchDirs, peerCPVersion
	isEnabledUnitDirs, maskSearchDirs, peerCPVersion = func() []string { return r.unitDirs }, r.svcDirs, control.CPVersion
	t.Cleanup(func() { isEnabledUnitDirs, maskSearchDirs, peerCPVersion = oldUnits, oldDirs, oldVersion })

	rc := func(enable bool, names ...string) (rc int, said string) {
		said = captureStderr(t, func() {
			if err := enableDisableEach(conn, enable, names, false, enableOpts{noWait: true}); err != nil {
				rc = 1
			}
		})
		return rc, said
	}
	got, said := rc(true, "main.service")
	r.want("enable", got, 0, "main", "part")
	if !strings.Contains(said, "gone.service goes with main.service") || !strings.Contains(said, "bad goes with main (Also=)") {
		t.Errorf("said %q", said)
	}
	got, _ = rc(false, "main")
	r.want("disable", got, 0)
	got, _ = rc(true, "main", "part")
	r.want("both named", got, 0, "main", "part")
	got, said = rc(false, "part")
	r.want("the part alone", got, 0, "main")
	if said != "" {
		t.Errorf("a plain disable says %q", said)
	}
}
