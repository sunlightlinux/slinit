package config

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// FuzzSystemdSocketUnit converts a service with the socket unit and drop-in
// of a package beside it. What comes out has to load: a listener or an option
// that the converter lets through and slinit refuses keeps the whole service
// from starting, which systemd starts.
func FuzzSystemdSocketUnit(f *testing.F) {
	f.Add("ListenStream=/run/foo/foo.sock\nListenStream=8080\nListenDatagram=[::1]:53\nSocketMode=0660\nBacklog=128\nFileDescriptorName=foo\n", "")
	f.Add("ListenStream=0.0.0.0:111\nBindIPv6Only=ipv6-only\nListenStream=[::]:111\n", "ListenStream=\nListenStream=81\n")
	f.Add("ListenFIFO=/run/a b\nListenSpecial=/dev/log\nWritable=yes\nListenNetlink=kobject-uevent 1\nPipeSize=4K\n", "SocketMode=0\nSymlinks=/run/x /run/y\n")
	f.Add("ListenSequentialPacket=@a%n\nPassCredentials=yes\nReceiveBuffer=8M\nDirectoryMode=0755\nSocketUser=0\nMark=3\n", "Service=foo.service\nKeepAliveTimeSec=5min\nPriority=6\n")
	f.Add("ListenStream=/run/\"x\" #y\nListenDatagram=/run/$HOME\\\nTimeoutSec=3\n", "[Unit]\nx=y\n[Socket]\nMaxConnections=4\nIPTOS=low-delay\nIPTTL=300\n")
	f.Add("ListenDatagram=@\nListenFIFO=/\nListenSpecial=/a/../b\nListenNetlink=\nListenSequentialPacket=/x\nListenStream=0\nListenStream=:80\n", "ListenStream=/")
	f.Add("ListenStream=@a%H\nListenStream=@b%%%n\n", "ListenFIFO=/run/%b\n")
	f.Fuzz(func(t *testing.T, socket, dropin string) {
		dir := t.TempDir()
		write := func(name, text string) {
			p := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		unit := filepath.Join(dir, "foo.service")
		write("foo.service", sockSvc)
		write("foo.socket", "[Socket]\n"+socket)
		write("foo.socket.d/x.conf", "[Socket]\n"+dropin)
		cfg, _, err := ConvertSystemdUnitIn(unit, []string{dir})
		if err != nil {
			return
		}
		var out bytes.Buffer
		EmitSlinitFile(&out, cfg)
		desc, err := Parse(bytes.NewReader(out.Bytes()), "foo", unit)
		if err != nil {
			t.Fatalf("socket unit %q, drop-in %q: slinit does not load what they are converted to: %v\n%s", socket, dropin, err, &out)
		}
		for _, l := range desc.SocketPaths {
			if err := service.CheckSocketListen(l); err != nil {
				t.Fatalf("listener %q: %v", l, err)
			}
		}
		if len(desc.SocketPaths) == 0 && strings.Contains(out.String(), "\nsocket-listen") {
			t.Fatalf("the listeners are lost:\n%s", &out)
		}
		// Other specifiers are of the machine and the boot: the converted
		// file, which may go elsewhere, does not have them as the unit
		// read here does.
		if strings.Contains(strings.NewReplacer("%%", "", "%n", "").Replace(socket+"\n"+dropin), "%") {
			return
		}
		direct, err := SystemdUnitToServiceDescription(unit, "foo", dir)
		if err != nil {
			t.Fatalf("loaded from the unit: %v; from the converted file it loads", err)
		}
		if !slices.Equal(direct.SocketPaths, desc.SocketPaths) {
			t.Fatalf("listeners %q from the unit, %q from the converted file", direct.SocketPaths, desc.SocketPaths)
		}
	})
}
