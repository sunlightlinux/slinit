package main

import (
	"testing"
	"time"
)

func TestRebootTargetsParse(t *testing.T) {
	var r rebootTargets
	for _, a := range []string{"--firmware-setup", "--boot-loader-menu=10", "--boot-loader-entry=auto-windows", "--reboot-argument=recovery"} {
		if ok, err := r.parse(a); !ok || err != nil {
			t.Fatalf("%s: %v %v", a, ok, err)
		}
	}
	if !r.firmware || r.menu != 10*time.Second || r.entry != "auto-windows" || !r.argSet || r.argument != "recovery" {
		t.Errorf("parsed %+v", r)
	}
	var d rebootTargets
	if _, err := d.parse("--boot-loader-menu=1m30s"); err != nil || d.menu != 90*time.Second {
		t.Errorf("duration form: %v %v", d.menu, err)
	}
	for _, bad := range []string{"--boot-loader-menu=soon", "--boot-loader-entry="} {
		if ok, err := new(rebootTargets).parse(bad); !ok || err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if ok, _ := new(rebootTargets).parse("--fast"); ok {
		t.Error("an unrelated flag was taken")
	}
	var h rebootTargets
	h.parse("--boot-loader-entry=help")
	if !h.listEntry || h.entry != "" {
		t.Errorf("help: %+v", h)
	}
}
