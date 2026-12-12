package config

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// An Accept=yes socket unit whose listener cannot accept. systemd
// refuses such a socket unit (socket_verify, have_non_accept_socket: a
// FIFO, a datagram socket). The converter knows that for netlink and
// special listeners ("systemd refuses the unit, and it is not read"),
// but for the FIFO and Unix datagram listeners new in 4.15.0 it writes
// socket-accept = yes next to them, a description the native loader
// then refuses with advice about a setting the unit does not have.
func TestAcceptSocketWithNonAcceptingListener(t *testing.T) {
	for _, listen := range []string{"ListenFIFO=/run/zz.fifo", "ListenDatagram=/run/zz.dg", "ListenDatagram=@zz", "ListenDatagram=514"} {
		t.Run(listen, func(t *testing.T) {
			units := t.TempDir()
			writeUnit(t, units, "foo@.service", "[Service]\nExecStart=/usr/bin/foo\nStandardInput=socket\n")
			writeUnit(t, units, "foo.socket", "[Socket]\n"+listen+"\nAccept=yes\n")
			cfg, warns, err := ConvertSystemdAcceptUnitIn(filepath.Join(units, "foo@.service"), "foo", []string{units})
			if err != nil {
				t.Fatalf("convert: %v", err)
			}
			said := false
			for _, w := range warns {
				if strings.Contains(w.Msg, "does not accept") {
					said = true
				}
			}
			if !cfg.SocketAccept() {
				if !said {
					t.Errorf("the socket unit is not read, and no warning says why: %v", warns)
				}
				return
			}
			dl := NewDirLoader(service.NewServiceSet(&testReloadLogger{}), []string{t.TempDir()})
			dl.SetSystemdDirs([]string{units})
			desc, _, err := dl.findAndParse("foo")
			if err != nil {
				t.Fatalf("findAndParse: %v", err)
			}
			if err := dl.validateDesc("foo", desc); err != nil {
				t.Errorf("converter wrote socket-accept = yes with socket-listen %q (warned that it does not accept: %v); the loader refuses its own conversion: %v",
					desc.SocketPaths, said, err)
			}
		})
	}
}
