package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// The names of unloaded systemd services are not kept for good; those of
// loaded ones are, one in the middle of its load too.
func TestSystemdNamesOfUnloadedServicesGo(t *testing.T) {
	units := t.TempDir()
	unit := func(name, body string) {
		if err := os.WriteFile(filepath.Join(units, name+".service"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	set := service.NewServiceSet(&testReloadLogger{})
	dl := NewDirLoader(set, []string{t.TempDir()})
	dl.SetSystemdDirs([]string{units})
	set.SetLoader(dl)
	load := func(name string) service.Service {
		s, err := dl.LoadService(name)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	unit("stays", "[Service]\nExecStart=/bin/true\n")
	load("stays")
	unit("dep", "[Service]\nExecStart=/bin/true\n")
	most := 0
	for i := range 1500 {
		name := fmt.Sprintf("u%d", i)
		unit(name, "[Unit]\nWants=dep.service\n[Service]\nExecStart=/bin/true\n")
		s := load(name)
		for _, n := range []string{"stays", "dep", name} {
			if !dl.systemdLoaded[n] {
				t.Fatalf("after %s: %s is not known as a systemd unit", name, n)
			}
		}
		most = max(most, len(dl.systemdLoaded))
		for _, s := range []service.Service{s, set.FindService("dep", false)} {
			if !set.UnloadServiceIfLone(s, func(service.Service) bool { return false }) {
				t.Fatalf("%s is not unloaded", s.Name())
			}
		}
		os.Remove(filepath.Join(units, name+".service"))
	}
	if most > 300 {
		t.Errorf("%d names are kept for 3 services", most)
	}
}
