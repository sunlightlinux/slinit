package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// status NAME --json for a user takes "type" from the read-only
// socket's list, looked up by the name asked for. The list gives a
// service under its own name; CmdFindService also answers an alias
// (provides =). Asked by alias, the user's JSON said "type": "" where
// root's says the type: a key the socket cannot give is left out, as
// the others are, never given a value nobody checked.
func TestStatusJSONReadOnlyAliasHasNoEmptyType(t *testing.T) {
	logger := logging.New(logging.LevelError)
	set := service.NewServiceSet(logger)
	dir := t.TempDir()
	srv := control.NewServer(set, filepath.Join(dir, "ctl.socket"), logger)
	srv.ROSockPath = filepath.Join(dir, "ctl-ro.socket")
	ctx, cancel := context.WithCancel(context.Background())
	if err := srv.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); srv.Stop() })

	up := service.NewInternalService(set, "nginx")
	set.AddService(up)
	set.RegisterAlias("web", up)
	set.StartService(up)

	dial := func(path string) net.Conn {
		t.Helper()
		conn, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if conn, err = versionHandshake(conn); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	one := func(path string, readOnly bool) map[string]any {
		t.Helper()
		var buf bytes.Buffer
		if err := cmdStatusJSON(&buf, dial(path), []string{"web"}, "short", false, readOnly); err != nil {
			t.Fatalf("readOnly=%v: %v: %s", readOnly, err, buf.String())
		}
		var st []map[string]any
		if err := json.Unmarshal(buf.Bytes(), &st); err != nil || len(st) != 1 {
			t.Fatalf("readOnly=%v: %v: %s", readOnly, err, buf.String())
		}
		return st[0]
	}
	root := one(filepath.Join(dir, "ctl.socket"), false)
	user := one(srv.ROSockPath, true)
	for _, k := range []string{"name", "state", "slinit_state", "target"} {
		if root[k] != user[k] {
			t.Errorf("status web --json, key %q: root gets %q, a user gets %q", k, root[k], user[k])
		}
	}
	if root["type"] != "internal" {
		t.Errorf("root's type = %q, want internal", root["type"])
	}
	if v, ok := user["type"]; ok && v != root["type"] {
		t.Errorf("status web --json, key \"type\": root gets %q, a user gets %q; want the same or no key", root["type"], v)
	}
}
