package main

import (
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

func TestCheckReloadNotify(t *testing.T) {
	for _, c := range []struct {
		desc config.ServiceDescription
		want int
	}{
		{config.ServiceDescription{}, 0},
		{config.ServiceDescription{ReloadNotify: true}, 1},
		{config.ServiceDescription{ReloadNotify: true, ReloadSignal: syscall.SIGHUP}, 0},
		{config.ServiceDescription{ReloadNotify: true, ReloadCommand: []string{"/bin/kill", "-HUP"}}, 0},
	} {
		if got := checkReloadNotify(&c.desc, "t"); got != c.want {
			t.Errorf("%+v: %d warnings, want %d", c.desc.ReloadNotify, got, c.want)
		}
	}
}
