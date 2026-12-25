package config

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Interfaces named beside a network namespace of the service's own are warned
// about, but for lo, whose number is the same there; the service loads.
func TestInterfacesBesideNamespaceNetTold(t *testing.T) {
	for body, want := range map[string][]string{
		"namespace-net = yes\nrestrict-network-interfaces = lo\nbind-network-interface = lo": nil,
		"restrict-network-interfaces = eth0\nbind-network-interface = eth0":                  nil,
		"namespace-net = yes\nrestrict-network-interfaces = lo eth0\nrestrict-network-interfaces += eth1": {
			"restrict-network-interfaces = eth0 eth1 beside"},
		"namespace-net = yes\nrestrict-network-interfaces = ~eth0": {"restrict-network-interfaces = eth0 beside"},
		"namespace-net = yes\nbind-network-interface = eth0":       {"bind-network-interface = eth0 beside"},
	} {
		dir := t.TempDir()
		writeServiceFile(t, dir, "svc", "type = process\ncommand = /bin/true\nslice = a.slice\n"+body+"\n")
		var got []string
		old := OnServiceWarning
		OnServiceWarning = func(_, msg string) {
			if strings.Contains(msg, "beside namespace-net") {
				got = append(got, msg)
			}
		}
		ss := service.NewServiceSet(&testReloadLogger{})
		loader := NewDirLoader(ss, []string{dir})
		ss.SetLoader(loader)
		_, err := loader.LoadService("svc")
		OnServiceWarning = old
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if len(got) != len(want) {
			t.Errorf("%q: told %q, want %q", body, got, want)
			continue
		}
		for i := range want {
			if !strings.HasPrefix(got[i], want[i]) {
				t.Errorf("%q: told %q, want %q", body, got[i], want[i])
			}
		}
	}

	_, _, desc := lcConvert(t, "PrivateNetwork=yes\nRestrictNetworkInterfaces=eth0")
	if !desc.NamespaceNet || len(desc.RestrictNetworkInterfaces) != 1 {
		t.Errorf("a unit with PrivateNetwork=: %v %q", desc.NamespaceNet, desc.RestrictNetworkInterfaces)
	}
}
