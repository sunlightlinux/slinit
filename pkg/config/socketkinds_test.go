package config

import (
	"bytes"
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
	if sockMode(desc) != 0o660 {
		t.Errorf("socket-permissions %o", sockMode(desc))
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
		{"socket-listen = fifo:run/f\n", "fifo: needs an absolute path"},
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

// ListenNetlink= and ListenSpecial= are carried as netlink: and special:
// (special-rw: with Writable=yes, which may come after the listener and
// is the unit's own), with the socket options that apply to them.
func TestSystemdSocketNetlinkSpecial(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenNetlink=kobject-uevent 1\nListenSpecial=/dev/rfkill\nReceiveBuffer=128M\nPassCredentials=yes\nWritable=yes\n")
	writeUnit(t, dir, "other.socket", "[Socket]\nListenSpecial=/dev/other\nListenNetlink=15\n")
	desc, warns := sockConvert(t, dir, "[Service]\nExecStart=/usr/bin/foo\nSockets=foo.socket other.socket\n")
	want := []string{"netlink:kobject-uevent 1", "special-rw:/dev/rfkill", "special:/dev/other", "netlink:15"}
	if !slices.Equal(desc.SocketPaths, want) {
		t.Errorf("socket-listen %q, want %q", desc.SocketPaths, want)
	}
	o := desc.SocketOpts
	if !o.PassCredentials || o.ReceiveBuffer != 128<<20 {
		t.Errorf("socket options %+v, want PassCredentials and a 128M receive buffer", o)
	}
	for _, w := range warns {
		if strings.Contains(w.Msg, "left out") || strings.Contains(w.Msg, "Writable") {
			t.Errorf("warned: %s", w.Msg)
		}
	}

	// What systemd would refuse is left out with a warning, the rest kept.
	dir = t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenNetlink=bogus\nListenNetlink=route 1 2\nListenSpecial=dev/x\n"+
		"ListenNetlink=audit -1\nListenSpecial=/dev/ok\n")
	desc, warns = sockConvert(t, dir, sockSvc)
	if !slices.Equal(desc.SocketPaths, []string{"special:/dev/ok"}) {
		t.Errorf("socket-listen %q, want only special:/dev/ok", desc.SocketPaths)
	}
	for _, w := range []string{"ListenNetlink=bogus left out", "ListenNetlink=route 1 2 left out", "ListenSpecial=dev/x left out",
		"ListenNetlink=audit -1 left out"} {
		if !sockWarned(warns, w) {
			t.Errorf("no warning containing %q: %v", w, warns)
		}
	}

	// Accept=yes with either is a unit systemd refuses: not read.
	dir = t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/s\nListenSpecial=/dev/x\nAccept=yes\n")
	tmpl := writeUnit(t, dir, "foo@.service", sockSvc)
	cfg, warns, err := ConvertSystemdAcceptUnitIn(tmpl, "foo", []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	EmitSlinitFile(&buf, cfg)
	if strings.Contains(buf.String(), "socket-") || !sockWarned(warns, "special:/dev/x, which does not accept") {
		t.Errorf("Accept=yes with a special file was read:\n%s\n%v", buf.String(), warns)
	}
}

// The loader checks the netlink: and special: forms and refuses
// socket-accept with them: neither accepts a connection.
func TestSocketListenNetlinkSpecialLoad(t *testing.T) {
	hdr := "type = process\ncommand = /bin/true\n"
	for _, tc := range []struct {
		src, errs string
	}{
		{"socket-listen = netlink:kobject-uevent 1\nsocket-listen += special:/dev/rfkill\nsocket-listen += special-rw:/dev/rfkill\n", ""},
		{"socket-listen = netlink:nosuch\n", "netlink"},
		{"socket-listen = netlink:route x\n", "group"},
		{"socket-listen = special:dev/rfkill\n", "absolute"},
		{"socket-listen = netlink:route\nsocket-accept = yes\n", "socket-accept cannot be used"},
		{"socket-listen = special:/dev/rfkill\nsocket-accept = yes\n", "socket-accept cannot be used"},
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

// An Accept=yes instance gets its connection as fd 3 (LISTEN_FDS=1) from
// systemd, unless one of its streams is socket: then it gets it on
// stdio ONLY and no LISTEN_FDS (exec-invoke.c sets n_socket_fds to 0;
// systemd.exec(5), StandardInput=socket). slinit-inetd's default,
// stdio, is that second case; listen-fds is the first.
func TestSystemdAcceptTemplateStdin(t *testing.T) {
	for _, tc := range []struct {
		body, socket, fds string
		fdnames           []string
		note              string // a NOTE that must be there
	}{
		{body: "ExecStart=/bin/v\n", fds: "listen-fds"},
		// sshd -i: stdio only, as before socket-accept-fds; with the
		// connection also on fd 3 a handler that closes stdio and runs
		// on never lets the peer see EOF.
		{body: "ExecStart=/bin/v\nStandardInput=socket\n", fds: ""},
		{body: "ExecStart=/bin/v\nStandardInput=null\n", fds: "listen-fds"},
		{body: "ExecStart=/bin/v\nStandardOutput=socket\n", fds: "", note: "stdin"},
		{body: "ExecStart=/bin/v\nStandardError=socket\n", fds: "", note: "stdin"},
		// The connection's name, as systemd's socket_fdname: "connection"
		// unless FileDescriptorName= says otherwise.
		{body: "ExecStart=/bin/v\n", socket: "FileDescriptorName=varlink\n", fds: "listen-fds", fdnames: []string{"varlink"}},
		// On stdio the connection has no name to pass.
		{body: "ExecStart=/bin/v\nStandardInput=socket\n", socket: "FileDescriptorName=varlink\n", fds: ""},
	} {
		dir := t.TempDir()
		writeUnit(t, dir, "v.socket", "[Socket]\nListenStream=/run/v\nAccept=yes\n"+tc.socket)
		tmpl := writeUnit(t, dir, "v@.service", "[Service]\n"+tc.body)
		cfg, warns, err := ConvertSystemdAcceptUnitIn(tmpl, "v", []string{dir})
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		EmitSlinitFile(&buf, cfg)
		desc, err := Parse(bytes.NewReader(buf.Bytes()), "v", tmpl)
		if err != nil {
			t.Fatalf("%q: %v\n%s", tc.body, err, buf.String())
		}
		if got := desc.SocketOpts.AcceptFDs; got != tc.fds {
			t.Errorf("%q: socket-accept-fds = %q, want %q\n%s", tc.body, got, tc.fds, buf.String())
		}
		if !slices.Equal(desc.SocketOpts.FDNames, tc.fdnames) {
			t.Errorf("%q %q: socket-fdname = %q, want %q", tc.body, tc.socket, desc.SocketOpts.FDNames, tc.fdnames)
		}
		noted := false
		for _, w := range warns {
			if w.Level == "WARN" && strings.Contains(w.Msg, "fd 3") {
				t.Errorf("%q: still warned: %v", tc.body, w)
			}
			if strings.Contains(w.Msg, "both") {
				t.Errorf("%q: a message names the value both: %v", tc.body, w)
			}
			noted = noted || (tc.note != "" && w.Level == "NOTE" && strings.Contains(w.Msg, tc.note) &&
				strings.Contains(w.Msg, "socket"))
		}
		if tc.note != "" && !noted {
			t.Errorf("%q: no NOTE that the instance's stdin is the connection: %v", tc.body, warns)
		}
	}
}

// ListenSpecial= and ListenFIFO= paths are simplified as systemd's
// path_simplify_and_warn does (repeated and trailing slashes, "."), and
// one with a ".." component is left out, as systemd ignores it.
func TestSystemdSocketPathSimplified(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenSpecial=/dev//rfkill/\nListenSpecial=/dev/../etc/x\n"+
		"ListenFIFO=/run/./foo//f/\nListenFIFO=/run/../tmp/f\n")
	desc, warns := sockConvert(t, dir, sockSvc)
	if want := []string{"special:/dev/rfkill", "fifo:/run/foo/f"}; !slices.Equal(desc.SocketPaths, want) {
		t.Errorf("socket-listen %q, want %q", desc.SocketPaths, want)
	}
	for _, w := range []string{"ListenSpecial=/dev/../etc/x left out", "ListenFIFO=/run/../tmp/f left out"} {
		if !sockWarned(warns, w) {
			t.Errorf("no warning containing %q: %v", w, warns)
		}
	}
}

// slinit has one set of socket options per service, so an option one of
// several socket units sets reaches the other units' listeners too
// (udevd's kernel socket's ReceiveBuffer= on its control socket); a note
// says so. Nothing is noted for one unit, or an option every unit sets.
func TestSystemdSocketOptionAcrossUnitsNoted(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "ctl.socket", "[Socket]\nListenSequentialPacket=/run/udev/control\nPassCredentials=yes\n")
	writeUnit(t, dir, "kern.socket", "[Socket]\nListenNetlink=kobject-uevent 1\nReceiveBuffer=128M\nPassCredentials=yes\n")
	desc, warns := sockConvert(t, dir, "[Service]\nExecStart=/usr/bin/foo\nSockets=ctl.socket kern.socket\n")
	if desc.SocketOpts.ReceiveBuffer != 128<<20 {
		t.Errorf("receive buffer %d: the merge changed", desc.SocketOpts.ReceiveBuffer)
	}
	var notes []string
	for _, w := range warns {
		if w.Level == "NOTE" && strings.Contains(w.Msg, "every listener") {
			notes = append(notes, w.Msg)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "kern.socket: ReceiveBuffer=") || !strings.Contains(notes[0], "ctl.socket") {
		t.Errorf("notes %q, want one on kern.socket's ReceiveBuffer reaching ctl.socket", notes)
	}
	dir = t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/a\nListenStream=/run/b\nReceiveBuffer=1M\n")
	_, warns = sockConvert(t, dir, sockSvc)
	for _, w := range warns {
		if strings.Contains(w.Msg, "every listener") {
			t.Errorf("noted for a single unit: %s", w.Msg)
		}
	}
}

// A FIFO without SocketMode= gets systemd's 0666, written out: slinit's
// own default, for a FIFO as for a socket, is 0600, which would turn
// away the clients that are not root a FIFO unit like dm-event's is for.
func TestSystemdFIFOKeepsSystemdMode(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenFIFO=/run/foo.fifo\n")
	desc, _ := sockConvert(t, dir, sockSvc)
	if !slices.Equal(desc.SocketPaths, []string{"fifo:/run/foo.fifo"}) {
		t.Fatalf("socket-listen %q", desc.SocketPaths)
	}
	if sockMode(desc) != 0o666 || len(desc.SocketOpts.Modes) == 0 {
		t.Errorf("socket-permissions %#o (set %v), want 0666 written out", sockMode(desc), len(desc.SocketOpts.Modes) > 0)
	}
}
