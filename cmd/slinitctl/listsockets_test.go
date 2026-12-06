package main

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestSocketRowsFrom(t *testing.T) {
	one := socketRowsFrom("a", service.StateStarted, "Type=process\nSocketPath=/run/a.sock\n")
	if len(one) != 1 || one[0].listen != "/run/a.sock" || one[0].kind != "Stream (Unix)" || one[0].state != "started" {
		t.Errorf("single: %+v", one)
	}
	// SocketPaths, when present, lists them all.
	many := socketRowsFrom("b", service.StateStopped, "SocketPath=/run/b.sock\nSocketPaths=/run/b.sock tcp:0.0.0.0:80 udp6:[::]:53\n")
	if len(many) != 3 || many[1].kind != "Stream (TCP)" || many[2].kind != "Datagram (UDP)" {
		t.Errorf("multiple: %+v", many)
	}
	if none := socketRowsFrom("c", service.StateStarted, "Type=process\n"); len(none) != 0 {
		t.Errorf("no socket: %+v", none)
	}
	var b strings.Builder
	printSockets(&b, append(many, one...))
	out := b.String()
	if !strings.HasPrefix(out, "LISTEN") || !strings.Contains(out, "4 socket(s) listed.") {
		t.Errorf("table:\n%s", out)
	}
}

// The Unix kinds of socket-listen have a type of their own.
func TestSocketKindUnixForms(t *testing.T) {
	for in, want := range map[string]string{
		"/run/a": "Stream (Unix)", "unix:@a": "Stream (Unix)", "unixgram:/run/d": "Datagram (Unix)",
		"unixgram:@d": "Datagram (Unix)", "unixpacket:/run/p": "SequentialPacket (Unix)", "fifo:/run/f": "FIFO",
		"tcp:[::]:80": "Stream (TCP)", "udp:[::]:53": "Datagram (UDP)",
		"netlink:kobject-uevent 1": "Netlink", "special:/dev/rfkill": "Special", "special-rw:/dev/rfkill": "Special",
	} {
		if got := socketKind(in); got != want {
			t.Errorf("socketKind(%q) = %q, want %q", in, got, want)
		}
	}
}
