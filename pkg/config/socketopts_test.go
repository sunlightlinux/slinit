package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// loadSockSvc loads a service named "s" with body through the loader,
// so the cross-directive checks run too.
func loadSockSvc(t *testing.T, body string) (service.Service, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "s"), []byte("type = process\ncommand = /bin/true\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
	set := service.NewServiceSet(&testReloadLogger{})
	return NewDirLoader(set, []string{dir}).LoadService("s")
}

func TestSocketFDNameParse(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []string
		err        string
	}{
		{name: "one for all", body: "socket-listen = /run/a\nsocket-listen += /run/b\nsocket-fdname = web\n",
			want: []string{"web"}},
		{name: "one per listener", body: "socket-listen = /run/a\nsocket-listen += /run/b\n" +
			"socket-fdname = a\nsocket-fdname += b\n", want: []string{"a", "b"}},
		{name: "= replaces", body: "socket-listen = /run/a\nsocket-fdname = a\nsocket-fdname = b\n",
			want: []string{"b"}},
		{name: "empty clears", body: "socket-listen = /run/a\nsocket-fdname = a\nsocket-fdname =\n"},
		{name: "colon refused", body: "socket-listen = /run/a\nsocket-fdname = a:b\n", err: "not a valid descriptor name"},
		{name: "control char refused", body: "socket-listen = /run/a\nsocket-fdname = a\x01b\n", err: "not a valid descriptor name"},
		{name: "too long refused", body: "socket-listen = /run/a\nsocket-fdname = " + strings.Repeat("x", 256) + "\n",
			err: "not a valid descriptor name"},
		{name: "255 accepted", body: "socket-listen = /run/a\nsocket-fdname = " + strings.Repeat("x", 255) + "\n",
			want: []string{strings.Repeat("x", 255)}},
		{name: "no listener", body: "socket-fdname = a\n", err: "socket-fdname requires a socket-listen"},
		{name: "count fits neither form", body: "socket-listen = /run/a\nsocket-listen += /run/b\nsocket-listen += /run/c\n" +
			"socket-fdname = a\nsocket-fdname += b\n", err: "2 names for 3 socket-listen"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, err := loadSockSvc(t, tc.body)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want one containing %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := svc.Record().SocketOptions().FDNames; !slices.Equal(got, tc.want) {
				t.Errorf("FDNames = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSocketOptionsParse(t *testing.T) {
	const listen = "socket-listen = tcp:127.0.0.1:0\n"
	for _, tc := range []struct {
		name, body string
		want       service.SocketOptions
		err        string
	}{
		{name: "none", body: listen},
		{name: "booleans", body: listen + "socket-pass-credentials = yes\nsocket-pass-security = true\n" +
			"socket-pass-packet-info = 1\nsocket-keepalive = yes\n",
			want: service.SocketOptions{PassCredentials: true, PassSecurity: true, PassPacketInfo: true, KeepAlive: true}},
		{name: "a later no wins", body: listen + "socket-keepalive = yes\nsocket-keepalive = no\n"},
		{name: "sizes", body: listen + "socket-receive-buffer = 4M\nsocket-send-buffer = 65536\n",
			want: service.SocketOptions{ReceiveBuffer: 4 << 20, SendBuffer: 65536}},
		{name: "size 0 is the default", body: listen + "socket-receive-buffer = 0\n"},
		{name: "size past INT_MAX", body: listen + "socket-receive-buffer = 2G\n", err: "more than a socket buffer"},
		{name: "size garbage", body: listen + "socket-send-buffer = lots\n", err: "socket-send-buffer"},
		{name: "backlog", body: listen + "socket-backlog = 128\n", want: service.SocketOptions{Backlog: 128}},
		{name: "backlog 0", body: listen + "socket-backlog = 0\n", err: "socket-backlog: want a number"},
		{name: "backlog past INT_MAX", body: listen + "socket-backlog = 2147483648\n", err: "socket-backlog"},
		{name: "directory mode, priority, timestamping", body: listen + "socket-directory-mode = 0700\nsocket-priority = 6\nsocket-timestamping = us\nsocket-non-blocking = yes\n",
			want: service.SocketOptions{DirectoryModes: []uint32{0o700}, Priority: 7, Timestamping: "us", NonBlocking: true}},
		{name: "priority 0 is one", body: listen + "socket-priority = 0\n", want: service.SocketOptions{Priority: 1}},
		{name: "timestamping off", body: listen + "socket-timestamping = ns\nsocket-timestamping = off\n"},
		{name: "directory mode 0", body: listen + "socket-directory-mode = 0000\n", err: "socket-directory-mode"},
		{name: "directory mode no mode", body: listen + "socket-directory-mode = rwx\n", err: "socket-directory-mode"},
		{name: "negative priority", body: listen + "socket-priority = -1\n", err: "socket-priority"},
		{name: "timestamping garbage", body: listen + "socket-timestamping = ms\n", err: "socket-timestamping"},
		{name: "non-blocking with accept", body: listen + "socket-accept = yes\nsocket-non-blocking = yes\n", err: "socket-non-blocking"},
		{name: "inet booleans", body: listen + "socket-free-bind = yes\nsocket-transparent = yes\nsocket-broadcast = yes\n" +
			"socket-no-delay = yes\nsocket-pass-pidfd = yes\nsocket-accept-file-descriptors = no\n",
			want: service.SocketOptions{FreeBind: true, Transparent: true, Broadcast: true, NoDelay: true, PassPIDFD: true, RefuseFDs: true}},
		{name: "file descriptors accepted", body: listen + "socket-accept-file-descriptors = no\nsocket-accept-file-descriptors = yes\n"},
		{name: "tcp times", body: listen + "socket-keepalive-time = 60\nsocket-keepalive-interval = 10\nsocket-keepalive-probes = 4\nsocket-defer-accept = 3\n",
			want: service.SocketOptions{KeepAliveTime: 60, KeepAliveInterval: 10, KeepAliveProbes: 4, DeferAccept: 3}},
		{name: "fraction of a second", body: listen + "socket-keepalive-time = 0.5\n", err: "want whole seconds"},
		{name: "keepalive time past the kernel's", body: listen + "socket-keepalive-time = 40000\n", err: "want whole seconds"},
		{name: "too many probes", body: listen + "socket-keepalive-probes = 128\n", err: "socket-keepalive-probes"},
		{name: "ip options", body: listen + "socket-ip-tos = low-delay\nsocket-ip-ttl = 1\nsocket-mark = 0x1f\nsocket-tcp-congestion = bbr\nsocket-pipe-size = 1M\n",
			want: service.SocketOptions{IPTOS: 0x11, IPTTL: 2, Mark: 32, TCPCongestion: "bbr", PipeSize: 1 << 20}},
		{name: "ip-tos and mark 0 are ones", body: listen + "socket-ip-tos = 0\nsocket-mark = 0\n", want: service.SocketOptions{IPTOS: 1, Mark: 1}},
		{name: "ip-tos too large", body: listen + "socket-ip-tos = 256\n", err: "socket-ip-tos"},
		{name: "ttl 0", body: listen + "socket-ip-ttl = 0\n", err: "socket-ip-ttl"},
		{name: "mark garbage", body: listen + "socket-mark = red\n", err: "socket-mark"},
		{name: "congestion no name", body: listen + "socket-tcp-congestion = a/b\n", err: "socket-tcp-congestion"},
		{name: "device", body: listen + "socket-bind-to-device = eth0\n", want: service.SocketOptions{BindToDevice: "eth0"}},
		{name: "device taken back", body: listen + "socket-bind-to-device = eth0\nsocket-bind-to-device =\n"},
		{name: "device no name", body: listen + "socket-bind-to-device = a/b\n", err: "socket-bind-to-device"},
		{name: "bad boolean", body: listen + "socket-keepalive = maybe\n", err: "socket-keepalive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, err := loadSockSvc(t, tc.body)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want one containing %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := svc.Record().SocketOptions()
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("options %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSocketSymlinksParse(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []string
		err        string
	}{
		{name: "list", body: "socket-listen = /run/a.sock\nsocket-symlinks = /run/x /run/y//z\n",
			want: []string{"/run/x", "/run/y/z"}},
		{name: "+= adds", body: "socket-listen = /run/a.sock\nsocket-symlinks = /run/x\nsocket-symlinks += /run/y\n",
			want: []string{"/run/x", "/run/y"}},
		{name: "empty clears", body: "socket-listen = /run/a.sock\nsocket-symlinks = /run/x\nsocket-symlinks =\n"},
		{name: "relative refused", body: "socket-listen = /run/a.sock\nsocket-symlinks = run/x\n", err: "not an absolute path"},
		{name: "beside an inet listener", body: "socket-listen = /run/a.sock\nsocket-listen += tcp:127.0.0.1:0\n" +
			"socket-symlinks = /run/x\n", want: []string{"/run/x"}},
		{name: "no Unix socket", body: "socket-listen = tcp:127.0.0.1:0\nsocket-symlinks = /run/x\n",
			err: "exactly one Unix socket or FIFO socket-listen to point to, not 0"},
		{name: "two Unix sockets", body: "socket-listen = /run/a.sock\nsocket-listen += /run/b.sock\nsocket-symlinks = /run/x\n",
			err: "not 2"},
		// systemd's rule (socket_find_symlink_target): exactly one node
		// in the file system, a Unix socket of any kind or a FIFO.
		{name: "two Unix sockets, each link with its own", body: "socket-listen = /run/a.sock\nsocket-listen += unixgram:/run/b.sock\n" +
			"socket-symlinks = /run//x=/run/a.sock /run/y=/run/b.sock\n", want: []string{"/run/x=/run/a.sock", "/run/y=/run/b.sock"}},
		{name: "one of them without", body: "socket-listen = /run/a.sock\nsocket-listen += /run/b.sock\nsocket-symlinks = /run/x=/run/a.sock /run/y\n",
			err: "not 2"},
		{name: "no such socket", body: "socket-listen = /run/a.sock\nsocket-symlinks = /run/x=/run/b.sock\n", err: "no Unix socket"},
		{name: "a FIFO", body: "socket-listen = fifo:/run/initctl\nsocket-symlinks = /dev/initctl\n",
			want: []string{"/dev/initctl"}},
		{name: "a datagram socket", body: "socket-listen = unixgram:/run/g\nsocket-symlinks = /run/x\n",
			want: []string{"/run/x"}},
		// Loaded before the FIFO and the other Unix sockets counted, and
		// linked to the one stream socket: it still does (with a
		// warning, TestSocketSymlinksOldShapeWarns), though systemd
		// refuses such a unit.
		{name: "a Unix socket and a FIFO", body: "socket-listen = /run/a.sock\nsocket-listen += fifo:/run/f\nsocket-symlinks = /run/x\n",
			want: []string{"/run/x"}},
		{name: "a Unix socket and a datagram socket", body: "socket-listen = unixgram:/run/g\nsocket-listen += /run/a.sock\n" +
			"socket-symlinks = /run/x\n", want: []string{"/run/x"}},
		// No stream socket path, or two: never loaded.
		{name: "two FIFOs", body: "socket-listen = fifo:/run/f\nsocket-listen += fifo:/run/g\nsocket-symlinks = /run/x\n",
			err: "not 2"},
		{name: "two stream sockets and a FIFO", body: "socket-listen = /run/a.sock\nsocket-listen += /run/b.sock\n" +
			"socket-listen += fifo:/run/f\nsocket-symlinks = /run/x\n", err: "not 3"},
		{name: "an abstract socket is no node", body: "socket-listen = unix:@a\nsocket-symlinks = /run/x\n",
			err: "not 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, err := loadSockSvc(t, tc.body)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want one containing %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := svc.Record().SocketOptions().Symlinks; !slices.Equal(got, tc.want) {
				t.Errorf("Symlinks = %q, want %q", got, tc.want)
			}
		})
	}
}

// socket-accept-fds says where slinit-inetd puts each connection; it
// reaches ExecParams through SocketOptions.AcceptFDs.
func TestSocketAcceptFDsParse(t *testing.T) {
	const accept = "socket-listen = tcp:127.0.0.1:0\nsocket-accept = yes\n"
	for _, tc := range []struct {
		name, body, want, err string
	}{
		{name: "unset", body: accept},
		{name: "stdio", body: accept + "socket-accept-fds = stdio\n", want: "stdio"},
		{name: "listen-fds", body: accept + "socket-accept-fds = listen-fds\n", want: "listen-fds"},
		// systemd never passes a connection both ways (StandardInput=
		// socket passes no LISTEN_FDS), so there is no value for it.
		{name: "both refused", body: accept + "socket-accept-fds = both\n", err: "want stdio or listen-fds"},
		{name: "unknown refused", body: accept + "socket-accept-fds = fd3\n", err: "want stdio or listen-fds"},
		{name: "without socket-accept", body: "socket-listen = tcp:127.0.0.1:0\nsocket-accept-fds = listen-fds\n",
			err: "needs socket-accept"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, err := loadSockSvc(t, tc.body)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want one containing %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := svc.Record().SocketOptions().AcceptFDs; got != tc.want {
				t.Errorf("AcceptFDs = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSocketMaxConnectionsParse(t *testing.T) {
	const accept = "socket-listen = tcp:127.0.0.1:0\nsocket-accept = yes\n"
	for _, tc := range []struct {
		name, body    string
		total, perSrc int
		err           string
	}{
		{name: "both", body: accept + "socket-max-connections = 10\nsocket-max-connections-per-source = 3\n", total: 10, perSrc: 3},
		{name: "per-source 0 is no cap", body: accept + "socket-max-connections-per-source = 0\n"},
		{name: "total 0 refused", body: accept + "socket-max-connections = 0\n", err: "from 1 to"},
		{name: "negative refused", body: accept + "socket-max-connections-per-source = -1\n", err: "from 0 to"},
		{name: "without socket-accept", body: "socket-listen = tcp:127.0.0.1:0\nsocket-max-connections = 10\n",
			err: "need socket-accept"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, err := loadSockSvc(t, tc.body)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want one containing %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			o := svc.Record().SocketOptions()
			if o.MaxConnections != tc.total || o.MaxConnectionsPerSource != tc.perSrc {
				t.Errorf("caps %d/%d, want %d/%d", o.MaxConnections, o.MaxConnectionsPerSource, tc.total, tc.perSrc)
			}
		})
	}
}

// The shape that loaded before every Unix socket and FIFO counted (one
// Unix stream socket path beside other nodes) loads as it did, and
// says that systemd refuses it, through the ignored-setting channel
// slinit-check reports.
func TestSocketSymlinksOldShapeWarns(t *testing.T) {
	var got []string
	old := OnIgnoredSetting
	OnIgnoredSetting = func(svc, setting, value, reason string) {
		got = append(got, setting+": "+value+": "+reason)
	}
	defer func() { OnIgnoredSetting = old }()
	if _, err := loadSockSvc(t, "socket-listen = /run/a.sock\nsocket-listen += fifo:/run/f\nsocket-symlinks = /run/x\n"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.HasPrefix(got[0], "socket-listen: fifo:/run/f: as a target of socket-symlinks") ||
		!strings.Contains(got[0], "/run/a.sock") || !strings.Contains(got[0], "refuses") {
		t.Errorf("warnings %q, want one that fifo:/run/f is no target, the links point at /run/a.sock, "+
			"and systemd refuses this", got)
	}
	got = nil
	if _, err := loadSockSvc(t, "socket-listen = fifo:/run/f\nsocket-symlinks = /run/x\n"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("one node, as systemd takes it: warned %q", got)
	}
}

// sockMode, sockUID and sockGID are what the first listener gets.
func sockMode(d *ServiceDescription) uint32 {
	return listenerValue(d.SocketOpts.Modes, 0, defaultSocketMode)
}
func sockUID(d *ServiceDescription) int { return listenerValue(d.SocketOpts.UIDs, 0, -1) }
func sockGID(d *ServiceDescription) int { return listenerValue(d.SocketOpts.GIDs, 0, -1) }
