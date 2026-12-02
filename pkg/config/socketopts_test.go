package config

import (
	"os"
	"path/filepath"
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
