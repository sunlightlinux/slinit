package main

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

func TestCheckStrictRun(t *testing.T) {
	for _, c := range []struct {
		desc config.ServiceDescription
		want int
	}{
		{config.ServiceDescription{ProtectSystem: "strict", PIDFile: "/run/foo.pid"}, 1},
		{config.ServiceDescription{ProtectSystem: "strict", PIDFile: "/var/run/foo.pid"}, 1},
		{config.ServiceDescription{ProtectSystem: "strict", PIDFile: "/run/foo/foo.pid", RuntimeDirs: []string{"foo"}}, 0},
		{config.ServiceDescription{ProtectSystem: "strict", PIDFile: "/run/foo.pid", ReadWritePaths: []string{"/run"}}, 0},
		{config.ServiceDescription{ProtectSystem: "full", PIDFile: "/run/foo.pid"}, 0},
		{config.ServiceDescription{ProtectSystem: "strict", PIDFile: "/var/lib/foo/pid"}, 0},
	} {
		if got := checkStrictRun(&c.desc, "t"); got != c.want {
			t.Errorf("%+v: %d warnings, want %d", c.desc.PIDFile, got, c.want)
		}
	}
}
