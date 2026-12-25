package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/platform"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// initdLoader is a loader over the init.d scripts given by name.
func initdLoader(t *testing.T, scripts map[string]string) (*DirLoader, string) {
	t.Helper()
	requireSh(t)
	dir := t.TempDir()
	for name, text := range scripts {
		writeScript(t, dir, name, text)
	}
	oldRC, oldConf, oldLevels := openrcRCConf, openrcConfDDir, openrcRunlevelDir
	t.Cleanup(func() { openrcRCConf, openrcConfDDir, openrcRunlevelDir = oldRC, oldConf, oldLevels })
	openrcRCConf, openrcConfDDir = filepath.Join(dir, "none"), filepath.Join(dir, "none")
	openrcRunlevelDir = filepath.Join(dir, "runlevels")
	l := NewDirLoader(service.NewServiceSet(&testReloadLogger{}), []string{t.TempDir()})
	l.SetInitDDirs([]string{dir})
	return l, dir
}

// depsOf loads name and gives its dependencies as "type name".
func depsOf(t *testing.T, l *DirLoader, name string) map[string]service.DependencyType {
	t.Helper()
	svc, err := l.LoadService(name)
	if err != nil {
		t.Fatalf("%s does not load: %v", name, err)
	}
	out := map[string]service.DependencyType{}
	for _, d := range svc.Record().Dependencies() {
		out[d.To.Name()] = d.DepType
	}
	return out
}

const orc = "#!/sbin/openrc-run\ncommand=/bin/true\n"

// nginx was refused as afc-client, which it "use"s, was not installed.
func TestInitDOptionalDependencyMissing(t *testing.T) {
	l, _ := initdLoader(t, map[string]string{
		"web": orc + "depend() { use afc-client dns; want other; }\n",
		"dns": orc,
		"lsb": "#!/bin/sh\n### BEGIN INIT INFO\n# Provides: lsb\n# Should-Start: nothere dns\n### END INIT INFO\n",
	})
	for _, name := range []string{"web", "lsb"} {
		deps := depsOf(t, l, name)
		if len(deps) != 1 || deps["dns"] != service.DepWaitsFor {
			t.Errorf("%s: %v, want waits-for dns only", name, deps)
		}
	}
}

// A state of the system no script here stands for ("need net",
// "$remote_fs") does not keep a daemon from loading; a daemon that is
// missing does.
func TestInitDFacilityMissing(t *testing.T) {
	l, _ := initdLoader(t, map[string]string{
		"web":    orc + "depend() { need net localmount; }\n",
		"broken": orc + "depend() { need net database; }\n",
		"lsb": "#!/bin/sh\n### BEGIN INIT INFO\n# Provides: lsb\n" +
			"# Required-Start: $remote_fs $syslog $time $named\n### END INIT INFO\n",
		"lsbbroken": "#!/bin/sh\n### BEGIN INIT INFO\n# Provides: lsbbroken\n" +
			"# Required-Start: $remote_fs database\n### END INIT INFO\n",
	})
	for _, name := range []string{"web", "lsb"} {
		if deps := depsOf(t, l, name); len(deps) != 0 {
			t.Errorf("%s: %v, want no dependencies", name, deps)
		}
	}
	for _, name := range []string{"broken", "lsbbroken"} {
		if _, err := l.LoadService(name); err == nil || !strings.Contains(err.Error(), "database") {
			t.Errorf("%s: error %v, want one that names database", name, err)
		}
	}
}

// "need logger" is met by the script that provides it: the one in a
// runlevel before the first by name.
func TestInitDNeedMetByProvider(t *testing.T) {
	scripts := map[string]string{
		"cron":   orc + "depend() { need logger; }\n",
		"alog":   orc + "depend() { provide logger; }\n",
		"syslog": orc + "depend() { provide logger; }\n",
		"notes":  orc + "# would provide logger if it could\n",
	}
	l, _ := initdLoader(t, scripts)
	if deps := depsOf(t, l, "cron"); len(deps) != 1 || deps["alog"] != service.DepRegular {
		t.Errorf("%v, want depends-on alog", deps)
	}
	l, dir := initdLoader(t, scripts)
	if err := os.MkdirAll(filepath.Join(dir, "runlevels", "boot"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "syslog"), filepath.Join(dir, "runlevels", "boot", "syslog")); err != nil {
		t.Fatal(err)
	}
	if deps := depsOf(t, l, "cron"); len(deps) != 1 || deps["syslog"] != service.DepRegular {
		t.Errorf("%v, want depends-on syslog, which is in a runlevel", deps)
	}
}

// OpenRC leaves a script that is not for this platform out of the tree;
// loading it failed the services that need it.
func TestInitDNeedNotForThisPlatform(t *testing.T) {
	l, _ := initdLoader(t, map[string]string{
		"web":        orc + "depend() { need localmount; use clock; }\n",
		"localmount": orc + "depend() { keyword -docker; }\n",
		"clock":      orc + "depend() { keyword -docker; }\n",
	})
	l.SetPlatform(platform.Docker)
	if deps := depsOf(t, l, "web"); len(deps) != 0 {
		t.Errorf("%v, want no dependencies", deps)
	}
}
