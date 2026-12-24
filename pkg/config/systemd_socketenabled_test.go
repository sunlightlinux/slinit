package config

import (
	"os"
	"path/filepath"
	"testing"
)

// A socket unit of the service's name that nothing enables is opened, with
// a warning that names what other hosts can reach.
func TestSystemdSocketNotEnabledWarned(t *testing.T) {
	const install = "[Install]\nWantedBy=sockets.target\n"
	const far = "ListenStream=3306\n"
	const isFar = "with tcp:[::]:3306, which other hosts can reach"
	for name, c := range map[string]struct {
		socket, unit string
		links        map[string]string // by link, its target
		dropin       string
		want         string // a part of the warning, "" for none
		closed       bool
	}{
		"far":           {socket: "ListenStream=/run/x.sock\n" + far + install, want: isFar},
		"local":         {socket: "ListenStream=/run/x.sock\nListenStream=127.0.0.1:80\nListenStream=[::1]:80\n" + install, want: "the service's own; mask it (ln -s /dev/null /etc/systemd/system/foo.socket)"},
		"upheld":        {socket: far + "[Install]\nUpheldBy=x.service\n", want: isFar},
		"after alone":   {socket: far + install, unit: "[Unit]\nAfter=foo.socket\n", want: isFar},
		"no install":    {socket: far},
		"emptied":       {socket: far + install, dropin: "[Install]\nWantedBy=\n"},
		"emptied, set":  {socket: far + install, dropin: "[Install]\nWantedBy=\nWantedBy=x.target\n", want: isFar},
		"wants link":    {socket: far + install, links: map[string]string{"sockets.target.wants/foo.socket": "../foo.socket"}},
		"requires link": {socket: far + install, links: map[string]string{"foo.service.requires/foo.socket": "../foo.socket"}},
		"upholds link":  {socket: far + install, links: map[string]string{"x.service.upholds/foo.socket": "../foo.socket"}},
		"alias link":    {socket: far + install, links: map[string]string{"sockets.target.wants/bar.socket": "../foo.socket"}},
		"masked link":   {socket: far + install, links: map[string]string{"sockets.target.wants/foo.socket": "/dev/null"}, want: isFar},
		"other link":    {socket: far + install, links: map[string]string{"sockets.target.wants/bar.socket": "../bar.socket"}, want: isFar},
		"requires":      {socket: far + install, unit: "[Unit]\nRequires=foo.socket\n"},
		"sockets":       {socket: far + install, unit: "[Service]\nSockets=foo.socket\n"},
		"also":          {socket: far + install, unit: "[Install]\nWantedBy=x.target\nAlso=bar.socket foo.socket\n"},
		"oneshot":       {socket: far + install, unit: "[Service]\nType=oneshot\n", closed: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeUnit(t, dir, "foo.socket", "[Socket]\n"+c.socket)
			for link, target := range c.links {
				link = filepath.Join(dir, link)
				if err := os.Mkdir(filepath.Dir(link), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
			}
			if c.dropin != "" {
				if err := os.Mkdir(filepath.Join(dir, "foo.socket.d"), 0o755); err != nil {
					t.Fatal(err)
				}
				writeUnit(t, filepath.Join(dir, "foo.socket.d"), "x.conf", c.dropin)
			}
			desc, warns := sockConvert(t, dir, c.unit+"[Service]\nExecStart=/bin/true\n")
			if open := len(desc.SocketPaths) > 0 || desc.SocketPath != ""; !open && !c.closed {
				t.Error("the socket is not opened")
			}
			if got := sockWarned(warns, "nothing found that enables foo.socket"); got != (c.want != "") || !sockWarned(warns, c.want) && got {
				t.Errorf("warned %v, want %q: %v", got, c.want, warns)
			}
		})
	}
}

// A user's unit is masked in the user's directory.
func TestSystemdSocketNotEnabledUser(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=%t/x\n[Install]\nWantedBy=sockets.target\n")
	p := writeUnit(t, dir, "foo.service", "[Service]\nExecStart=/bin/true\n")
	_, warns, err := ConvertSystemdUnitFor(&ManagerScope{User: true, RuntimeDir: "/run/user/1"}, p, []string{dir})
	if err != nil || !sockWarned(warns, "(ln -s /dev/null ~/.config/systemd/user/foo.socket)") {
		t.Errorf("%v, %v", err, warns)
	}
}
