package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestParseJSONFlag(t *testing.T) {
	for _, c := range []struct {
		args []string
		mode string
		rest []string
		bad  bool
	}{
		{[]string{"--json=pretty", "a"}, "pretty", []string{"a"}, false},
		{[]string{"--json", "short", "a"}, "short", []string{"a"}, false},
		{[]string{"--json=short", "--json=off"}, "", nil, false},
		{[]string{"--json", "a"}, "", nil, true}, // a is no mode
		{[]string{"--json"}, "", nil, true},
		{[]string{"-j"}, "short", nil, false}, // stdout is no terminal under go test
	} {
		mode, rest, err := parseJSONFlag(c.args)
		if (err != nil) != c.bad || mode != c.mode || strings.Join(rest, " ") != strings.Join(c.rest, " ") {
			t.Errorf("%q: mode %q rest %q err %v", c.args, mode, rest, err)
		}
	}
}

// list --json and status --json against an in-process daemon: one
// document, lowercase keys, is-active's words, absent fields left out
// (never null), timestamps in UTC.
func TestListAndStatusJSON(t *testing.T) {
	set, conn := editTestDaemon(t)
	up := service.NewInternalService(set, "up")
	set.AddService(up)
	failer := service.NewProcessService(set, "failer")
	failer.SetCommand([]string{"/nonexistent/slinit-test-binary"})
	set.AddService(failer)
	set.StartService(up)
	set.StartService(failer)
	for deadline := time.Now().Add(5 * time.Second); (failer.State() != service.StateStopped || up.State() != service.StateStarted) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}

	var buf bytes.Buffer
	if err := cmdListJSON(&buf, conn, "short", false, listFilter{}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf.Bytes(), []byte("null")) || bytes.Count(buf.Bytes(), []byte("\n")) != 1 {
		t.Errorf("list --json=short: %s", buf.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(buf.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, e := range list {
		got[e["name"].(string)] = e
	}
	if e := got["up"]; e["state"] != "active" || e["slinit_state"] != "started" || e["target"] != "start" || e["type"] != "internal" {
		t.Errorf("up: %v", e)
	}
	if e := got["failer"]; e["state"] != "failed" || e["stop_reason"] != "exec-failed" || e["pid"] != nil {
		t.Errorf("failer: %v", e)
	}
	buf.Reset()
	if err := cmdListJSON(&buf, conn, "short", true, listFilter{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"failer"`) || strings.Contains(buf.String(), `"up"`) {
		t.Errorf("list --failed --json: %s", buf.String())
	}

	buf.Reset()
	err := cmdStatusJSON(&buf, conn, []string{"failer", "nosuch", "up"}, "pretty", false, false)
	if err == nil {
		t.Error("status of a service that does not exist: no error")
	}
	var st []map[string]any
	if err := json.Unmarshal(buf.Bytes(), &st); err != nil {
		t.Fatalf("%v: %s", err, buf.String())
	}
	if len(st) != 2 || st[0]["name"] != "failer" || st[1]["name"] != "up" {
		t.Fatalf("status --json: %s", buf.String())
	}
	f := st[0]
	if f["state"] != "failed" || f["stop_reason"] != "exec-failed" || !strings.Contains(f["reason"].(string), "ENOENT") {
		t.Errorf("failer: %v", f)
	}
	since, _ := f["since"].(string)
	if ts, err := time.Parse(time.RFC3339, since); err != nil || !strings.HasSuffix(since, "Z") || time.Since(ts) > time.Minute {
		t.Errorf("since %q is not RFC 3339 UTC of now", since)
	}
	for _, k := range []string{"pid", "exit_status", "status_text"} {
		if _, ok := f[k]; ok {
			t.Errorf("failer has %s, which it does not have", k)
		}
	}
	if bytes.Contains(buf.Bytes(), []byte("null")) {
		t.Errorf("null in %s", buf.String())
	}
	if err := cmdStatusJSON(&buf, conn, nil, "short", false, false); err == nil {
		t.Error("status --json with no service: no error")
	}
}

// list --json and status --json as a user asks them, over the read-only
// socket (since 4.17.0): the same keys from what that socket answers,
// no PID, and status --json of two services inside its eight requests,
// the handshake included.
func TestListAndStatusJSONReadOnly(t *testing.T) {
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

	up := service.NewInternalService(set, "up")
	up.Record().SetDescription("Up here")
	set.AddService(up)
	sleeper := service.NewProcessService(set, "sleeper")
	sleeper.SetCommand([]string{"/bin/sleep", "60"})
	set.AddService(sleeper)
	failer := service.NewProcessService(set, "failer")
	failer.SetCommand([]string{"/nonexistent/slinit-test-binary"})
	set.AddService(failer)
	set.StartService(up)
	set.StartService(sleeper)
	set.StartService(failer)
	t.Cleanup(func() { set.StopService(sleeper) })
	for deadline := time.Now().Add(5 * time.Second); (failer.State() != service.StateStopped || sleeper.PID() <= 0) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if sleeper.PID() <= 0 {
		t.Fatal("sleeper did not start")
	}

	dial := func() net.Conn {
		t.Helper()
		conn, err := net.Dial("unix", srv.ROSockPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if conn, err = versionHandshake(conn); err != nil {
			t.Fatal(err)
		}
		return conn
	}

	var buf bytes.Buffer
	if err := cmdListJSON(&buf, dial(), "short", false, listFilter{}); err != nil {
		t.Fatal(err)
	}
	var list []map[string]any
	if err := json.Unmarshal(buf.Bytes(), &list); err != nil {
		t.Fatalf("%v: %s", err, buf.String())
	}
	got := map[string]map[string]any{}
	for _, e := range list {
		got[e["name"].(string)] = e
	}
	if e := got["sleeper"]; e["state"] != "active" || e["type"] != "process" || e["pid"] != nil {
		t.Errorf("sleeper over the read-only socket: %v", e)
	}
	if e := got["failer"]; e["state"] != "failed" || e["stop_reason"] != "exec-failed" {
		t.Errorf("failer over the read-only socket: %v", e)
	}

	buf.Reset()
	if err := cmdStatusJSON(&buf, dial(), []string{"sleeper", "failer"}, "short", false, true); err != nil {
		t.Fatalf("%v: %s", err, buf.String())
	}
	var st []map[string]any
	if err := json.Unmarshal(buf.Bytes(), &st); err != nil {
		t.Fatalf("%v: %s", err, buf.String())
	}
	if len(st) != 2 {
		t.Fatalf("status --json: %s", buf.String())
	}
	if s := st[0]; s["name"] != "sleeper" || s["state"] != "active" || s["slinit_state"] != "started" ||
		s["target"] != "start" || s["type"] != "process" {
		t.Errorf("sleeper: %v", s)
	}
	if f := st[1]; f["state"] != "failed" || f["type"] != "process" || f["stop_reason"] != "exec-failed" ||
		!strings.Contains(f["reason"].(string), "ENOENT") {
		t.Errorf("failer: %v", f)
	}
	for _, s := range st {
		for _, k := range []string{"pid", "file", "since", "skipped", "status_text"} {
			if _, ok := s[k]; ok {
				t.Errorf("%v has %s, which the read-only socket does not give", s["name"], k)
			}
		}
	}

	buf.Reset()
	if err := cmdStatusJSON(&buf, dial(), []string{"up"}, "short", false, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"description":"Up here"`) || !strings.Contains(buf.String(), `"type":"internal"`) {
		t.Errorf("up: %s", buf.String())
	}
}
