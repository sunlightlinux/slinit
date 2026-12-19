package config

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// loadWarned loads name from native descriptions and units, and returns
// the settings reported as ignored and the unit warnings.
func loadWarned(t *testing.T, native, units, name string) (ignored, warned string) {
	t.Helper()
	ig, uw := OnIgnoredSetting, OnSystemdUnitWarning
	defer func() { OnIgnoredSetting, OnSystemdUnitWarning = ig, uw }()
	OnIgnoredSetting = func(_, setting, _, reason string) { ignored += setting + ": " + reason + "\n" }
	OnSystemdUnitWarning = func(_, _, level, msg string) {
		if level == "WARN" {
			warned += msg + "\n"
		}
	}
	set := service.NewServiceSet(logging.New(logging.LevelError))
	dl := NewDirLoader(set, []string{native})
	dl.SetSystemdDirs([]string{units, units + "-lower"})
	if _, err := dl.LoadService(name); err != nil {
		t.Fatal(err)
	}
	return ignored, warned
}

// Sockets are opened for type = process alone, which nothing said.
func TestSocketsOfAnotherTypeAreWarnedAbout(t *testing.T) {
	native, units := t.TempDir(), t.TempDir()
	for _, typ := range []string{"process", "scripted"} {
		writeUnit(t, native, typ, "type = "+typ+"\ncommand = /bin/true\nsocket-listen = /run/x.sock\n")
		ignored, _ := loadWarned(t, native, units, typ)
		if got := strings.Contains(ignored, "socket-listen"); got != (typ != "process") {
			t.Errorf("type = %s: ignored %q", typ, ignored)
		}
	}
	for _, typ := range []string{"simple", "oneshot"} {
		writeUnit(t, units, typ+".service", "[Service]\nType="+typ+"\nExecStart=/bin/true\n")
		writeUnit(t, units, typ+".socket", "[Socket]\nListenStream=/run/x.sock\n")
		ignored, warned := loadWarned(t, native, units, typ)
		if got := strings.Contains(warned, typ+".socket are not opened"); got != (typ != "simple") {
			t.Errorf("Type=%s: warned %q", typ, warned)
		}
		if ignored != "" {
			t.Errorf("Type=%s: said twice: %q", typ, ignored)
		}
	}
}
