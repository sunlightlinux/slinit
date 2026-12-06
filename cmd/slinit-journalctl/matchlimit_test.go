package main

import (
	"encoding/json"
	"net"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/journal"
)

// recordingServer is serveJournalBuffer that also records each request
// and how many entries it sent.
type recordingServer struct {
	mu   sync.Mutex
	reqs []control.JournalQueryRequest
	sent []int
}

func serveRecording(t *testing.T, buf *journal.EventBuffer) (string, *recordingServer) {
	t.Helper()
	rs := &recordingServer{}
	sock := filepath.Join(t.TempDir(), "rec.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				for {
					typ, body, err := control.ReadPacket(c)
					if err != nil {
						return
					}
					var req control.JournalQueryRequest
					_ = json.Unmarshal(body, &req)
					f := req.ToFilter()
					_ = f.CompileMatches()
					evs, _ := buf.Query(f, req.EffectiveLimit())
					rs.mu.Lock()
					rs.reqs = append(rs.reqs, req)
					rs.sent = append(rs.sent, len(evs))
					rs.mu.Unlock()
					for _, e := range evs {
						d, _ := e.MarshalJSONL()
						control.WritePacket(c, control.RplyJournalEntry, d)
					}
					if typ == control.CmdJournalSubscribe {
						return
					}
					control.WritePacket(c, control.RplyJournalDone, nil)
				}
			}(c)
		}
	}()
	return sock, rs
}

func (rs *recordingServer) last() (control.JournalQueryRequest, int) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.reqs[len(rs.reqs)-1], rs.sent[len(rs.sent)-1]
}

// With matches and -n, a 4.15 server cuts to N after the matches
// (match_limit) while limit stays 0 for older ones; the client's own
// tail is then a no-op. Same answer as the old server gives.
func TestMatchLimitNewServerSendsN(t *testing.T) {
	sock, rs := serveRecording(t, matchRing())
	got, err := queryLive(t, sock, "-n", "2", "_COMM=sshd")
	if err != nil || got != "msg 10\nmsg 11\n" {
		t.Fatalf("-n 2 _COMM=sshd: %q, %v", got, err)
	}
	req, sent := rs.last()
	if req.Limit != 0 || req.MatchLimit != 2 || sent != 2 {
		t.Errorf("request limit %d match_limit %d, server sent %d; want 0, 2, 2", req.Limit, req.MatchLimit, sent)
	}
	// -r reverses the same N.
	if got, err := queryLive(t, sock, "-r", "-n", "2", "_COMM=sshd"); err != nil || got != "msg 11\nmsg 10\n" {
		t.Errorf("-r -n 2: %q, %v", got, err)
	}
	// Without -n nothing is cut.
	if _, err := queryLive(t, sock, "_COMM=sshd"); err != nil {
		t.Fatal(err)
	}
	if req, sent := rs.last(); req.MatchLimit != 0 || sent != 8 {
		t.Errorf("no -n: match_limit %d, sent %d", req.MatchLimit, sent)
	}
	// The old server's answer is the same.
	old := serveOldJournalBuffer(t, matchRing())
	if got, err := queryLive(t, old, "-n", "2", "_COMM=sshd"); err != nil || got != "msg 10\nmsg 11\n" {
		t.Errorf("old server: %q, %v", got, err)
	}
}

// --cursor-file drops the cursor's own entry after the query, so the
// server must not cut first: no match_limit then.
func TestMatchLimitNotWithCursorFile(t *testing.T) {
	sock, rs := serveRecording(t, matchRing())
	cf := filepath.Join(t.TempDir(), "cursor")
	if got, err := queryLive(t, sock, "--cursor-file", cf, "-n", "2", "_COMM=cron"); err != nil || got != "msg 2\nmsg 3\n" {
		t.Fatalf("first run: %q, %v", got, err)
	}
	if got, err := queryLive(t, sock, "--cursor-file", cf, "-n", "2", "_COMM=cron"); err != nil || got != "" {
		t.Errorf("second run: %q, %v", got, err)
	}
	if req, _ := rs.last(); req.MatchLimit != 0 {
		t.Errorf("cursor-file resume sent match_limit %d", req.MatchLimit)
	}
}
