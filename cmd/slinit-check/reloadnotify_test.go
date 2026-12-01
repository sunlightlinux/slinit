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

func TestCheckReloadPost(t *testing.T) {
	post := []string{"/bin/true"}
	for _, c := range []struct {
		desc config.ServiceDescription
		want int
	}{
		{config.ServiceDescription{}, 0},
		{config.ServiceDescription{ReloadPostCommand: post}, 1},
		{config.ServiceDescription{ReloadPostCommand: post, ReloadSignal: syscall.SIGHUP}, 0},
		{config.ServiceDescription{ReloadPostCommand: post, ReloadCommand: []string{"/bin/r"}}, 0},
	} {
		if got := checkReloadPost(&c.desc, "t"); got != c.want {
			t.Errorf("%+v: %d warnings, want %d", c.desc, got, c.want)
		}
	}
}

func TestCheckDelegateSubgroup(t *testing.T) {
	for _, c := range []struct {
		desc config.ServiceDescription
		want int
	}{
		{config.ServiceDescription{}, 0},
		{config.ServiceDescription{DelegateSubgroup: "supervisor"}, 1},
		{config.ServiceDescription{DelegateSubgroup: "supervisor", Delegate: true}, 0},
	} {
		if got := checkDelegateSubgroup(&c.desc, "t"); got != c.want {
			t.Errorf("%+v: %d warnings, want %d", c.desc, got, c.want)
		}
	}
}
