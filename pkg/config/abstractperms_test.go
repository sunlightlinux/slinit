package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// An abstract socket has no mode or owner, so socket-permissions,
// socket-uid and socket-gid do nothing for it and any local user in the
// network namespace can connect. They were ignored without a word; the
// loader now says so through the ignored-setting channel, naming the
// abstract listeners when there are others they do apply to; a mode
// that lets every user connect anyway is not reported. Nothing
// changes in what is opened, and the service loads.
func TestAbstractSocketIgnoresModeAndOwner(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       []string // setting=value|a word of the reason
	}{
		{"every listener abstract", "socket-listen = unix:@a\nsocket-listen += unixgram:@b\nsocket-permissions = 660\nsocket-uid = 5\nsocket-gid = 6\n",
			[]string{"socket-permissions=0660|every socket-listen", "socket-uid=5|every socket-listen", "socket-gid=6|every socket-listen"}},
		{"the default mode is not a setting", "socket-listen = unixpacket:@a\n", nil},
		{"socket-permissions = 600 is", "socket-listen = unixpacket:@a\nsocket-permissions = 600\n",
			[]string{"socket-permissions=0600|every socket-listen"}},
		{"some abstract", "socket-listen = /run/x.sock\nsocket-listen += unix:@a\nsocket-uid = 5\n",
			[]string{"socket-uid=5|unix:@a"}},
		{"a mode that lets everyone in loses nothing", "socket-listen = unix:@a\nsocket-permissions = 666\nsocket-uid = 5\n", nil},
		{"no abstract", "socket-listen = /run/x.sock\nsocket-listen += unixgram:/run/d\nsocket-permissions = 660\n", nil},
		{"no Unix listener", "socket-listen = tcp:127.0.0.1:1\nsocket-gid = 6\n", nil},
	} {
		dir := t.TempDir()
		writeServiceFile(t, dir, "svc", "type = process\ncommand = /bin/true\n"+c.body)
		var got []string
		old := OnIgnoredSetting
		OnIgnoredSetting = func(svc, setting, value, reason string) {
			if svc != "svc" || !strings.HasPrefix(setting, "socket-") {
				return
			}
			key := setting + "=" + value
			for _, w := range c.want {
				if k, word, _ := strings.Cut(w, "|"); k == key && strings.Contains(reason, word) &&
					strings.Contains(reason, "any local user") {
					key = w
				}
			}
			got = append(got, key)
		}
		ss := service.NewServiceSet(&testReloadLogger{})
		loader := NewDirLoader(ss, []string{dir})
		ss.SetLoader(loader)
		_, err := loader.LoadService("svc")
		OnIgnoredSetting = old
		if err != nil {
			t.Fatalf("%s: load failed: %v", c.name, err)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: reported %q, want %q", c.name, got, c.want)
		}
	}
}
