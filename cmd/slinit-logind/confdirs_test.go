package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

// fakeConfRoot points every configuration path at a fresh temporary
// directory with an empty etc/slinit, so no test reads the real /etc.
func fakeConfRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc/slinit"), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := confRoot
	confRoot = root
	t.Cleanup(func() { confRoot = prev })
	return root
}

// writeConfFile writes rel under root, making its directories.
func writeConfFile(t *testing.T, root, rel, body string) string {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// relPaths strips root from the paths read, for comparing.
func relPaths(root string, files []confFile) []string {
	out := []string{}
	for _, f := range files {
		r, _ := filepath.Rel(root, f.Path)
		out = append(out, r)
	}
	return out
}

// The main file comes first, then the drop-ins from every directory in
// file-name order, whichever directory each is in.
func TestConfDropinOrder(t *testing.T) {
	root := fakeConfRoot(t)
	writeConfFile(t, root, "etc/slinit/logind.conf", "main")
	writeConfFile(t, root, "usr/lib/slinit/logind.conf.d/10-vendor.conf", "a")
	writeConfFile(t, root, "etc/slinit/logind.conf.d/50-admin.conf", "b")
	writeConfFile(t, root, "run/elogind/logind.conf.d/30-runtime.conf", "c")
	writeConfFile(t, root, "usr/local/lib/slinit/logind.conf.d/20-local.conf", "d")

	files, warns := readConfFiles(confLayoutFor("logind.conf"))
	if len(warns) != 0 {
		t.Errorf("warnings: %v", warns)
	}
	want := []string{
		"etc/slinit/logind.conf",
		"usr/lib/slinit/logind.conf.d/10-vendor.conf",
		"usr/local/lib/slinit/logind.conf.d/20-local.conf",
		"run/elogind/logind.conf.d/30-runtime.conf",
		"etc/slinit/logind.conf.d/50-admin.conf",
	}
	if got := relPaths(root, files); !reflect.DeepEqual(got, want) {
		t.Errorf("read %v\nwant %v", got, want)
	}
}

// A drop-in hides the same name in every lower-priority directory:
// /etc over /run over /usr/local/lib over /usr/lib, and within one
// location slinit's directory over elogind's.
func TestConfDropinOverridesByName(t *testing.T) {
	root := fakeConfRoot(t)
	writeConfFile(t, root, "usr/lib/slinit/logind.conf.d/50-x.conf", "vendor")
	writeConfFile(t, root, "etc/elogind/logind.conf.d/50-x.conf", "etc-elogind")
	writeConfFile(t, root, "run/slinit/logind.conf.d/50-x.conf", "run")
	writeConfFile(t, root, "etc/elogind/logind.conf.d/60-y.conf", "elogind")
	writeConfFile(t, root, "etc/slinit/logind.conf.d/60-y.conf", "slinit")

	files, _ := readConfFiles(confLayoutFor("logind.conf"))
	if len(files) != 2 || files[0].Data != "etc-elogind" || files[1].Data != "slinit" {
		t.Errorf("read %v", files)
	}
}

// A symlink to /dev/null masks the name: nothing of it is read from any
// directory below. An empty file overrides with nothing, too.
func TestConfDropinMask(t *testing.T) {
	if _, err := os.Stat("/dev/null"); err != nil {
		t.Skip("no /dev/null")
	}
	root := fakeConfRoot(t)
	writeConfFile(t, root, "usr/lib/slinit/logind.conf.d/50-lid.conf", "[Login]\nHandleLidSwitch=poweroff\n")
	writeConfFile(t, root, "usr/lib/slinit/logind.conf.d/60-kill.conf", "[Login]\nKillUserProcesses=yes\n")
	if err := os.MkdirAll(filepath.Join(root, "etc/slinit/logind.conf.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(root, "etc/slinit/logind.conf.d/50-lid.conf")); err != nil {
		t.Fatal(err)
	}
	writeConfFile(t, root, "etc/slinit/logind.conf.d/60-kill.conf", "")

	files, warns := readConfFiles(confLayoutFor("logind.conf"))
	if len(warns) != 0 {
		t.Errorf("warnings: %v", warns)
	}
	if got := relPaths(root, files); !reflect.DeepEqual(got, []string{"etc/slinit/logind.conf.d/60-kill.conf"}) {
		t.Errorf("read %v", got)
	}
	cfg := loadButtonConfig()
	if cfg.LidSwitch != actionIgnore || cfg.KillUserProcesses {
		t.Errorf("masked drop-ins applied: lid %q kill %v", cfg.LidSwitch, cfg.KillUserProcesses)
	}
}

// Only *.conf files count; hidden files, other suffixes, directories
// and dangling symlinks are not drop-ins.
func TestConfDropinIgnoresNonConf(t *testing.T) {
	root := fakeConfRoot(t)
	d := "etc/slinit/logind.conf.d/"
	writeConfFile(t, root, d+"10-a.conf", "ok")
	writeConfFile(t, root, d+"20-b.conf.rpmnew", "no")
	writeConfFile(t, root, d+"README", "no")
	writeConfFile(t, root, d+".30-hidden.conf", "no")
	writeConfFile(t, root, d+"40-dir.conf/inner.conf", "no")
	if err := os.Symlink("absent", filepath.Join(root, d, "50-dangling.conf")); err != nil {
		t.Fatal(err)
	}

	files, warns := readConfFiles(confLayoutFor("logind.conf"))
	if len(warns) != 0 {
		t.Errorf("warnings: %v", warns)
	}
	if got := relPaths(root, files); !reflect.DeepEqual(got, []string{d + "10-a.conf"}) {
		t.Errorf("read %v", got)
	}
}

// What exists and cannot be read is reported, not skipped silently: a
// drop-in not applied is a setting not in force.
func TestConfDropinUnreadableWarns(t *testing.T) {
	root := fakeConfRoot(t)
	// A drop-in directory that is a file cannot be listed.
	writeConfFile(t, root, "run/slinit/logind.conf.d", "not a directory")
	// An oversized file is refused, whoever runs the test.
	writeConfFile(t, root, "etc/slinit/logind.conf.d/10-big.conf",
		strings.Repeat("#", confFileMaxBytes+1))
	writeConfFile(t, root, "etc/slinit/logind.conf.d/20-ok.conf", "[Login]\nHandlePowerKey=poweroff\n")
	if os.Geteuid() != 0 {
		p := writeConfFile(t, root, "etc/slinit/logind.conf.d/30-secret.conf", "[Login]\n")
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
	}

	cfg := loadButtonConfig()
	all := strings.Join(cfg.Warnings, "\n")
	for _, want := range []string{"run/slinit/logind.conf.d: cannot list", "10-big.conf: larger than"} {
		if !strings.Contains(all, want) {
			t.Errorf("no warning %q in:\n%s", want, all)
		}
	}
	if os.Geteuid() != 0 && !strings.Contains(all, "30-secret.conf") {
		t.Errorf("unreadable drop-in not reported:\n%s", all)
	}
	if cfg.PowerKey != actionPoweroff {
		t.Error("one bad drop-in stopped the others from applying")
	}
}

// A main file that is one of the drop-ins (a symlink) is read once.
func TestConfMainSameAsDropin(t *testing.T) {
	root := fakeConfRoot(t)
	p := writeConfFile(t, root, "etc/slinit/logind.conf.d/50-all.conf", "x")
	if err := os.Symlink(p, filepath.Join(root, "etc/slinit/logind.conf")); err != nil {
		t.Fatal(err)
	}
	files, _ := readConfFiles(confLayoutFor("logind.conf"))
	if got := relPaths(root, files); !reflect.DeepEqual(got, []string{"etc/slinit/logind.conf.d/50-all.conf"}) {
		t.Errorf("read %v", got)
	}
}

// The drop-ins reach the settings: the policy keys an override is
// written for, later files over earlier ones, and the external-power
// rule judged on the configuration as a whole.
func TestLoadButtonConfigDropins(t *testing.T) {
	root := fakeConfRoot(t)
	writeConfFile(t, root, "etc/slinit/logind.conf", "[Login]\nHandleLidSwitch=suspend\nKillUserProcesses=no\n")
	writeConfFile(t, root, "usr/lib/elogind/logind.conf.d/10-vendor.conf", "[Login]\nKillUserProcesses=yes\nHandlePowerKey=poweroff\n")
	writeConfFile(t, root, "etc/slinit/logind.conf.d/20-lid.conf", "[Login]\nHandleLidSwitch=hibernate\n")

	cfg := loadButtonConfig()
	if cfg.LidSwitch != actionHibernate || !cfg.KillUserProcesses || cfg.PowerKey != actionPoweroff {
		t.Errorf("drop-ins not applied: %+v", cfg)
	}
	// HandleLidSwitchExternalPower unset anywhere follows the final
	// HandleLidSwitch, not the main file's.
	if cfg.LidSwitchExternalPower != actionHibernate {
		t.Errorf("LidSwitchExternalPower = %q, want hibernate", cfg.LidSwitchExternalPower)
	}
	if len(cfg.Sources) != 3 {
		t.Errorf("sources %v", cfg.Sources)
	}

	// Set explicitly in a drop-in, it stays as written.
	writeConfFile(t, root, "etc/slinit/logind.conf.d/30-ac.conf", "[Login]\nHandleLidSwitchExternalPower=ignore\n")
	if got := loadButtonConfig().LidSwitchExternalPower; got != actionIgnore {
		t.Errorf("explicit HandleLidSwitchExternalPower=ignore overridden: %q", got)
	}
}

// With no main file at all the drop-ins still apply, as in systemd.
func TestDropinsWithoutMainFile(t *testing.T) {
	root := fakeConfRoot(t)
	writeConfFile(t, root, "etc/slinit/sleep.conf.d/50-nohib.conf", "[Sleep]\nAllowHibernation=no\n")
	writeConfFile(t, root, "etc/elogind/logind.conf.d/50-power.conf", "[Login]\nHandlePowerKey=reboot\n")
	if loadSleepConfig().AllowHibernation {
		t.Error("sleep.conf.d drop-in ignored")
	}
	if got := loadButtonConfig().PowerKey; got != actionReboot {
		t.Errorf("elogind's logind.conf.d drop-in ignored: %q", got)
	}
}

// Reload (and SIGHUP, which calls the same) picks up a drop-in added
// after start.
func TestReloadPicksUpDropins(t *testing.T) {
	root := fakeConfRoot(t)
	fakeBus(t, map[dbus.Sender]uint32{":1.root": 0})
	m := &manager{inhibitors: newInhibitRegistry()}
	m.buttons = loadButtonConfig()
	writeConfFile(t, root, "etc/slinit/logind.conf.d/50-x.conf", "[Login]\nHoldoffTimeoutSec=3\n")
	writeConfFile(t, root, "run/slinit/sleep.conf.d/50-x.conf", "[Sleep]\nAllowSuspend=no\n")
	if err := m.Reload(":1.root"); err != nil {
		t.Fatal(err)
	}
	defer m.stopWatchers()
	if got := m.buttonCfg().HoldoffTimeout.Seconds(); got != 3 {
		t.Errorf("HoldoffTimeoutSec after reload: %v", got)
	}
	if m.sleepConf().AllowSuspend {
		t.Error("sleep.conf.d drop-in not re-read")
	}
}
