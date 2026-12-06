package control

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// pushMatchEvents seeds buf with five entries from two pids, the last
// one from pid 7.
func pushMatchEvents(buf *journal.EventBuffer) {
	for i, pid := range []int{7, 8, 8, 8, 7} {
		buf.Push(&journal.Event{Ts: int64(i+1) * 1e9, Mts: int64(i+1) * 1e9, Msg: "m" + string(rune('0'+i)),
			Pid: pid, Uid: 1000, Comm: "c", Transport: journal.TransportSyslog})
	}
}

func queryMsgs(t *testing.T, sockPath string, req JournalQueryRequest) (string, uint8, string) {
	t.Helper()
	conn := connectTest(t, sockPath)
	defer conn.Close()
	payload, _ := json.Marshal(req)
	if err := WritePacket(conn, CmdJournalQuery, payload); err != nil {
		t.Fatal(err)
	}
	events, term, errp := readJournalStream(t, conn)
	var msgs []string
	for _, e := range events {
		msgs = append(msgs, e.Msg)
	}
	return strings.Join(msgs, ","), term, string(errp)
}

// The server applies matches before its tail, so -n 2 _PID=7 gets both
// pid-7 entries even though they are not the last two in the ring.
func TestJournalQueryMatchesServerSide(t *testing.T) {
	buf := setJournalGlobalForTest(t, 32)
	pushMatchEvents(buf)
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	for _, tc := range []struct {
		name string
		req  JournalQueryRequest
		want string
	}{
		{"match", JournalQueryRequest{Matches: [][]string{{"_PID=7"}}}, "m0,m4"},
		{"match before limit", JournalQueryRequest{Matches: [][]string{{"_PID=7"}}, Limit: 2}, "m0,m4"},
		{"groups", JournalQueryRequest{Matches: [][]string{{"_PID=7", "MESSAGE=m4"}, {"MESSAGE=m2"}}}, "m2,m4"},
		{"AND with time", JournalQueryRequest{Matches: [][]string{{"_PID=8"}}, Since: 3e9}, "m2,m3"},
		{"unknown field", JournalQueryRequest{Matches: [][]string{{"_SYSTEMD_SESSION=1"}}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, term, errp := queryMsgs(t, sockPath, tc.req)
			if term != RplyJournalDone || got != tc.want {
				t.Errorf("got %q (term %d %s), want %q", got, term, errp, tc.want)
			}
		})
	}
}

// A hostile request is refused with a diagnostic, not served or
// crashed on: invalid terms, an empty group, too many terms, a value
// longer than the journal stores. Query and subscribe alike.
func TestJournalQueryMatchesBounded(t *testing.T) {
	buf := setJournalGlobalForTest(t, 32)
	pushMatchEvents(buf)
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	many := make([]string, journal.MaxMatchTerms+1)
	for i := range many {
		many[i] = "_PID=7"
	}
	for _, tc := range []struct {
		name    string
		matches [][]string
	}{
		{"no =", [][]string{{"_PID"}}},
		{"lowercase", [][]string{{"_pid=7"}}},
		{"empty group", [][]string{{"_PID=7"}, {}}},
		{"too many terms", [][]string{many}},
		{"long name", [][]string{{strings.Repeat("A", journal.MaxFieldNameLen+1) + "=1"}}},
	} {
		for _, cmd := range []uint8{CmdJournalQuery, CmdJournalSubscribe} {
			conn := connectTest(t, sockPath)
			payload, _ := json.Marshal(JournalQueryRequest{Matches: tc.matches})
			if err := WritePacket(conn, cmd, payload); err != nil {
				t.Fatal(err)
			}
			conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			events, term, errp := readJournalStream(t, conn)
			conn.Close()
			if term != RplyJournalErr || len(events) != 0 || !strings.Contains(string(errp), "bad match") {
				t.Errorf("%s (cmd %d): %d events, term %d %q; want RplyJournalErr bad match", tc.name, cmd, len(events), term, errp)
			}
		}
	}
	// Not JSON strings at all.
	conn := connectTest(t, sockPath)
	defer conn.Close()
	if err := WritePacket(conn, CmdJournalQuery, []byte(`{"matches":[[1,2]]}`)); err != nil {
		t.Fatal(err)
	}
	if _, term, _ := readJournalStream(t, conn); term != RplyJournalErr {
		t.Errorf("non-string matches: term %d, want RplyJournalErr", term)
	}
}

// A new client's matches reach an old server as a key it does not
// know; json.Unmarshal drops it, and the old server answers as if
// there were no matches. That is what the client relies on (it filters
// again and tails itself). Checked against the request layout of
// before 4.15.0.
func TestJournalQueryMatchesIgnoredByOldLayout(t *testing.T) {
	type oldRequest struct {
		Units []string `json:"units,omitempty"`
		Limit int      `json:"limit,omitempty"`
	}
	payload, _ := json.Marshal(JournalQueryRequest{Units: []string{"u"}, Matches: [][]string{{"_PID=7"}}})
	var old oldRequest
	if err := json.Unmarshal(payload, &old); err != nil {
		t.Fatalf("old layout cannot decode a new request: %v", err)
	}
	if len(old.Units) != 1 {
		t.Fatalf("old layout lost units: %+v", old)
	}
	// And an old client's request decodes to no matches.
	var req JournalQueryRequest
	if err := json.Unmarshal([]byte(`{"units":["u"],"limit":3}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.Matches != nil || req.ToFilter().Matches != nil {
		t.Fatalf("old request grew matches: %+v", req)
	}
}

// Subscribe applies the matches to the backlog and to live events.
// Emit stamps PID 1's own pid on a live event, so the live half matches
// on a freeform field.
func TestJournalSubscribeMatches(t *testing.T) {
	journal.InitIDs("testhost")
	buf := journal.NewEventBuffer(32)
	em := journal.NewEmitter(buf, "/dev/null-nope")
	journal.SetGlobal(em)
	t.Cleanup(func() { journal.SetGlobal(nil) })
	pushMatchEvents(buf)
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	conn := connectTest(t, sockPath)
	defer conn.Close()
	payload, _ := json.Marshal(JournalQueryRequest{Matches: [][]string{{"_PID=7"}, {"P=7"}}, Limit: 1})
	if err := WritePacket(conn, CmdJournalSubscribe, payload); err != nil {
		t.Fatal(err)
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	typ, body, err := ReadPacket(conn)
	if err != nil || typ != RplyJournalEntry {
		t.Fatalf("backlog: %d %v", typ, err)
	}
	if e, _ := journal.UnmarshalEvent(body); e == nil || e.Msg != "m4" {
		t.Fatalf("backlog entry %s, want m4", body)
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		_ = em.Emit(&journal.Event{Msg: "live-8", Fields: map[string]string{"P": "8"}})
		_ = em.Emit(&journal.Event{Msg: "live-7", Fields: map[string]string{"P": "7"}})
	}()
	typ, body, err = ReadPacket(conn)
	if err != nil || typ != RplyJournalEntry {
		t.Fatalf("live: %d %v", typ, err)
	}
	if e, _ := journal.UnmarshalEvent(body); e == nil || e.Msg != "live-7" {
		t.Fatalf("live entry %s, want live-7", body)
	}
}

// The journal commands are served only to a peer the control socket
// authorizes (root or PID 1's own uid): a match is evaluated after that
// gate, so it cannot reach an entry the gate would not hand out. An
// unauthorized peer asking with matches gets RplyBadReq and no entry.
func TestJournalQueryMatchesUnauthorizedPeer(t *testing.T) {
	buf := setJournalGlobalForTest(t, 32)
	pushMatchEvents(buf)
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	c := &Connection{
		conn:       serverConn,
		handles:    make(map[uint32]service.Service),
		revHandles: make(map[service.Service]uint32),
		nextHandle: 1,
	}
	payload, _ := json.Marshal(JournalQueryRequest{Matches: [][]string{{"_PID=7"}}})
	for _, cmd := range []uint8{CmdJournalQuery, CmdJournalSubscribe} {
		done := make(chan error, 1)
		go func() { done <- c.dispatch(cmd, payload) }()
		clientConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		typ, _, err := ReadPacket(clientConn)
		if err != nil || typ != RplyBadReq {
			t.Errorf("cmd %d: reply %d err %v, want RplyBadReq", cmd, typ, err)
		}
		<-done
	}
}

// match_limit (since 4.15.0) is a limit only a 4.15 server knows: a
// client with matches sends limit 0 for older servers and match_limit
// for this one, which cuts to the newest N after every filter.
func TestJournalQueryMatchLimit(t *testing.T) {
	buf := setJournalGlobalForTest(t, 32)
	pushMatchEvents(buf)
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	for _, tc := range []struct {
		req  JournalQueryRequest
		want string
	}{
		{JournalQueryRequest{Matches: [][]string{{"_PID=8"}}, MatchLimit: 2}, "m2,m3"},
		{JournalQueryRequest{Matches: [][]string{{"_PID=7"}}, MatchLimit: 5}, "m0,m4"},
		{JournalQueryRequest{MatchLimit: 1}, "m4"},
		// limit, when set, is the old meaning and wins.
		{JournalQueryRequest{Limit: 3, MatchLimit: 1}, "m2,m3,m4"},
	} {
		got, term, errp := queryMsgs(t, sockPath, tc.req)
		if term != RplyJournalDone || got != tc.want {
			t.Errorf("%+v: %q (%d %s), want %q", tc.req, got, term, errp, tc.want)
		}
	}
}
