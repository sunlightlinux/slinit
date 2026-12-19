package main

import (
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// TestFollowBacklogHonoursLimitAndCursor — -f used to send the daemon
// no limit when a client-side filter was set, and ignored the cursor
// options (measured: -f -n 3 -t sshd printed 10 entries, -f
// --after-cursor <last> printed all 20).
func TestFollowBacklogHonoursLimitAndCursor(t *testing.T) {
	sock := startFakeJournalServer(t)
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"-f", "-n", "3", "-t", "sshd"}, "msg 15\nmsg 17\nmsg 19\n"},
		{[]string{"-f", "-n", "2", "-g", "msg 1"}, "msg 18\nmsg 19\n"},
		{[]string{"-f", "-n", "2"}, "msg 18\nmsg 19\n"},
	}
	for _, c := range cases {
		if out, err := queryLive(t, sock, c.args...); err != nil || out != c.want {
			t.Errorf("%v: %q, %v; want %q", c.args, out, err, c.want)
		}
	}

	out, err := queryLive(t, sock, "-n", "2", "--show-cursor")
	if err != nil {
		t.Fatal(err)
	}
	_, cur, _ := strings.Cut(out, "-- cursor: ")
	cur = strings.TrimSpace(cur)
	if out, err := queryLive(t, sock, "-f", "--after-cursor", cur); err != nil || out != "" {
		t.Errorf("-f --after-cursor <last>: %q, %v; want nothing", out, err)
	}
	if out, err := queryLive(t, sock, "-f", "-c", cur); err != nil || out != "msg 19\n" {
		t.Errorf("-f -c <last>: %q, %v; want msg 19", out, err)
	}
	if _, err := queryLive(t, sock, "-f", "-c", "garbage"); err == nil {
		t.Error("-f -c garbage: want an error")
	}
	// Without -n the whole matching buffer is replayed, as documented.
	if out, _ := queryLive(t, sock, "-f"); strings.Count(out, "\n") != 20 {
		t.Errorf("-f: %d lines, want 20", strings.Count(out, "\n"))
	}
}

// captureSubscribe serves one subscribe request and returns it.
func captureSubscribe(t *testing.T, args ...string) (control.JournalQueryRequest, error) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got := make(chan control.JournalQueryRequest, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		if typ, body, err := control.ReadPacket(c); err == nil && typ == control.CmdJournalSubscribe {
			var req control.JournalQueryRequest
			_ = json.Unmarshal(body, &req)
			got <- req
		}
	}()
	opts, err := parseArgs(append([]string{"--socket-path", sock, "-o", "cat", "-f"}, args...))
	if err != nil {
		return control.JournalQueryRequest{}, err
	}
	if _, err := captureStdout(t, func() error { return runQuery(opts) }); err != nil {
		return control.JournalQueryRequest{}, err
	}
	select {
	case req := <-got:
		return req, nil
	case <-time.After(5 * time.Second):
		t.Fatal("no subscribe request")
	}
	return control.JournalQueryRequest{}, nil
}

// -f -n 0 asks the server for no backlog and does not look at the clock;
// a cursor wins over it, as in journalctl, and --since stays a filter.
func TestFollowZeroLines(t *testing.T) {
	req, err := captureSubscribe(t, "-n", "0")
	if err != nil || !req.NoBacklog || req.Since != 0 {
		t.Errorf("-f -n 0: %+v, %v; want NoBacklog and no Since", req, err)
	}
	req, err = captureSubscribe(t, "-n", "0", "--since", "@1797720917")
	if err != nil || !req.NoBacklog || req.Since != 1797720917e9 {
		t.Errorf("-f -n 0 --since: %+v, %v", req, err)
	}
	req, err = captureSubscribe(t, "-n", "0", "--after-cursor", "s=1797720919166935000;b=49056c96956f44dcfb9c731e14dc8070")
	if err != nil || req.NoBacklog || req.Since != 1797720919166935000+1000 {
		t.Errorf("-f -n 0 --after-cursor: %+v, %v; want the entries after the cursor", req, err)
	}
	req, err = captureSubscribe(t, "-n", "5")
	if err != nil || req.NoBacklog || req.Limit != 5 {
		t.Errorf("-f -n 5: %+v, %v", req, err)
	}
	opts, err := parseArgs([]string{"-f", "-n", "0", "--file", "/nonexistent"})
	if err == nil {
		err = runQuery(opts)
	}
	if err == nil {
		t.Error("-f -n 0 --file accepted")
	}
}
