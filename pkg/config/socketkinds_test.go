package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Every listener kind slinit opens is carried: abstract stream sockets,
// Unix datagram and sequenced-packet sockets by path or abstract name,
// and FIFOs, in the order the unit lists them, with the socket mode and
// owner (which an abstract socket has no use for).
func TestSystemdSocketKinds(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", `[Socket]
ListenStream=@/run/rpcbind.sock
ListenStream=/run/s
ListenDatagram=/run/journal/socket
ListenDatagram=@dg
ListenSequentialPacket=/run/udev/control
ListenSequentialPacket=@sp
ListenFIFO=%t/foo.fifo
ListenStream=127.0.0.1:9090
SocketMode=0660
`)
	desc, warns := sockConvert(t, dir, sockSvc)
	want := []string{"unix:@/run/rpcbind.sock", "/run/s", "unixgram:/run/journal/socket", "unixgram:@dg",
		"unixpacket:/run/udev/control", "unixpacket:@sp", "fifo:/run/foo.fifo", "tcp:127.0.0.1:9090"}
	if !slices.Equal(desc.SocketPaths, want) {
		t.Errorf("socket-listen %q, want %q", desc.SocketPaths, want)
	}
	if desc.SocketPerms != 0o660 {
		t.Errorf("socket-permissions %o", desc.SocketPerms)
	}
	for _, w := range warns {
		if strings.Contains(w.Msg, "left out") {
			t.Errorf("warned that a listener was left out: %s", w.Msg)
		}
	}
	// What the daemon cannot be handed is still reported, and the
	// others kept.
	dir = t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenFIFO=relative\nListenSequentialPacket=22\nListenDatagram=@\n"+
		"ListenStream=@"+strings.Repeat("x", 120)+"\nListenStream=/run/ok\n")
	desc, warns = sockConvert(t, dir, sockSvc)
	if !slices.Equal(desc.SocketPaths, []string{"/run/ok"}) {
		t.Errorf("socket-listen %q, want only /run/ok", desc.SocketPaths)
	}
	for _, w := range []string{"ListenFIFO=relative left out", "ListenSequentialPacket=22 left out", "ListenDatagram=@ left out", "left out: unix:"} {
		if !sockWarned(warns, w) {
			t.Errorf("no warning containing %q: %v", w, warns)
		}
	}
}

// The loader checks the forms, and refuses socket-accept with a socket
// or FIFO that cannot accept; a sequenced-packet socket can.
func TestSocketListenFormsLoad(t *testing.T) {
	hdr := "type = process\ncommand = /bin/true\n"
	for _, tc := range []struct {
		src, errs string
	}{
		{"socket-listen = unix:@a\nsocket-listen += unixgram:/run/d\nsocket-listen += unixpacket:@p\nsocket-listen += fifo:/run/f\n", ""},
		{"socket-listen = unix:/run/x\n", "abstract name"},
		{"socket-listen = fifo:\n", "needs a path"},
		{"socket-listen = unixgram:\n", "needs a path"},
		{"socket-listen = unixpacket:/run/p\nsocket-accept = yes\n", ""},
		{"socket-listen = unixgram:/run/d\nsocket-accept = yes\n", "socket-accept cannot be used"},
		{"socket-listen = fifo:/run/f\nsocket-accept = yes\n", "socket-accept cannot be used"},
		{"socket-listen = udp:[::]:53\nsocket-accept = yes\n", "socket-accept cannot be used with a udp"},
	} {
		dir := t.TempDir()
		writeServiceFile(t, dir, "k", hdr+tc.src)
		dl := NewDirLoader(service.NewServiceSet(&testReloadLogger{}), []string{dir})
		_, err := dl.LoadService("k")
		switch {
		case tc.errs == "" && err != nil:
			t.Errorf("%q: %v", tc.src, err)
		case tc.errs != "" && (err == nil || !strings.Contains(err.Error(), tc.errs)):
			t.Errorf("%q: error %v, want one containing %q", tc.src, err, tc.errs)
		}
	}
}
