package config

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// `socket-listen +=` as the first (or only) socket-listen line.
// The parser appends to SocketPaths but leaves SocketPath empty, and
// applyToService installs the listeners only when SocketPath != "", so
// the listener is dropped with nothing said: the description loads,
// validateDesc checks the listener (and accepts socket-fdname for it),
// and the service starts with no socket at all.
func TestSocketListenPlusEqualsFirstUse(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"equals", "socket-listen = /run/zz-a.sock\n", "/run/zz-a.sock"},
		{"plus-first", "socket-listen += /run/zz-a.sock\n", "/run/zz-a.sock"},
		{"plus-twice", "socket-listen += /run/zz-a.sock\nsocket-listen += tcp:127.0.0.1:9\n", "/run/zz-a.sock tcp:127.0.0.1:9"},
		// An empty value names no socket: "=" clears, "+=" adds nothing,
		// and the primary socket is the first one named after it.
		{"empty-then-plus", "socket-listen =\nsocket-listen += /run/zz-b.sock\n", "/run/zz-b.sock"},
		{"reset-then-plus", "socket-listen = /run/zz-a.sock\nsocket-listen =\nsocket-listen += /run/zz-b.sock\n", "/run/zz-b.sock"},
		{"empty-plus-then-plus", "socket-listen +=\nsocket-listen += /run/zz-b.sock\n", "/run/zz-b.sock"},
		{"empty-plus-keeps", "socket-listen = /run/zz-a.sock\nsocket-listen +=\n", "/run/zz-a.sock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeServiceFile(t, dir, "a", "type = process\ncommand = /bin/true\nsocket-fdname = zz\n"+tc.body)
			ss := service.NewServiceSet(&testReloadLogger{})
			dl := NewDirLoader(ss, []string{dir})
			ss.SetLoader(dl)
			svc, err := dl.LoadService("a")
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			var got string
			for _, l := range strings.Split(service.RenderShow(svc), "\n") {
				if v, ok := strings.CutPrefix(l, "SocketPaths="); ok {
					got = v
				}
			}
			if got != tc.want {
				t.Errorf("loaded service has SocketPaths=%q, want %q (the socket-listen was accepted and then dropped)", got, tc.want)
			}
		})
	}
}
