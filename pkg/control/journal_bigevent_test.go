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

// A client that asks for it gets such an event whole, in parts.
func TestJournalQueryLongEventInParts(t *testing.T) {
	journal.InitIDs("testhost")
	buf := journal.NewEventBuffer(32)
	journal.SetGlobal(journal.NewEmitter(buf, "/dev/null-nope"))
	t.Cleanup(func() { journal.SetGlobal(nil) })
	long := strings.Repeat("x", 200*1024) + "end"
	for i, m := range []string{"before", long, "after"} {
		pushTestEvent(buf, "web", journal.PriorityInfo, m, journal.TransportStdout, int64(i+1))
	}
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	conn := connectTest(t, sockPath)
	defer conn.Close()
	payload, _ := json.Marshal(JournalQueryRequest{Long: true})
	if err := WritePacket(conn, CmdJournalQuery, payload); err != nil {
		t.Fatal(err)
	}
	var got []string
	var part []byte
	parts := 0
	for {
		typ, body, err := ReadPacket(conn)
		if err != nil {
			t.Fatal(err)
		}
		if typ == RplyJournalDone {
			break
		}
		part = append(part, body...)
		if typ == RplyJournalPart {
			parts++
			continue
		}
		evt, err := journal.UnmarshalEvent(part)
		if err != nil {
			t.Fatal(err)
		}
		got, part = append(got, evt.Msg), nil
	}
	if len(got) != 3 || got[0] != "before" || got[1] != long || got[2] != "after" || parts != 3 {
		t.Errorf("%d events in %d parts, the long one %d bytes; want 3, 3, %d", len(got), parts, len(got[min(1, len(got)-1)]), len(long))
	}
}
