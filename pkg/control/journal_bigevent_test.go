package control

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// The ring accepts a message up to MaxMessageLen (256 KiB), but a control
// packet carries at most MaxPayloadSize (65535) bytes. One 70 KB log line in
// the ring makes every query that reaches it die: the failed WritePacket
// closes the connection, and the client never gets RplyJournalDone.
func TestJournalQueryWithOversizedEventInRing(t *testing.T) {
	journal.InitIDs("testhost")
	buf := journal.NewEventBuffer(32)
	journal.SetGlobal(journal.NewEmitter(buf, "/dev/null-nope"))
	t.Cleanup(func() { journal.SetGlobal(nil) })
	pushTestEvent(buf, "web", journal.PriorityInfo, "before", journal.TransportDriver, 1)
	pushTestEvent(buf, "web", journal.PriorityInfo, strings.Repeat("x", 70*1024), journal.TransportStdout, 2)
	pushTestEvent(buf, "web", journal.PriorityInfo, "after", journal.TransportDriver, 3)

	server, sockPath := setupTestServer(t)
	defer server.Stop()
	conn := connectTest(t, sockPath)
	defer conn.Close()

	payload, _ := json.Marshal(JournalQueryRequest{})
	if err := WritePacket(conn, CmdJournalQuery, payload); err != nil {
		t.Fatal(err)
	}
	var msgs []string
	for {
		typ, body, err := ReadPacket(conn)
		if err != nil {
			t.Fatalf("stream cut after %v: %v (no RplyJournalDone)", msgs, err)
		}
		if typ == RplyJournalDone {
			break
		}
		evt, _ := journal.UnmarshalEvent(body)
		msgs = append(msgs, evt.Msg[:min(len(evt.Msg), 6)])
	}
	if len(msgs) != 3 {
		t.Fatalf("got %v, want the 3 events (the oversized one may be cut, not the rest)", msgs)
	}
}
