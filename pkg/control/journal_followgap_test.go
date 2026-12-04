package control

import (
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// handleJournalSubscribe runs the backlog query, writes the backlog, and only
// then subscribes to live events. Whatever is emitted while the backlog is
// being written (a slow reader: the write blocks) is in neither.
func TestJournalFollowKeepsEventsEmittedDuringBacklog(t *testing.T) {
	journal.InitIDs("testhost")
	buf := journal.NewEventBuffer(32)
	e := journal.NewEmitter(buf, "/dev/null-nope")
	journal.SetGlobal(e)
	t.Cleanup(func() { journal.SetGlobal(nil) })

	big := strings.Repeat("x", 60*1024)
	const backlog = 30 // 1.8 MB: far more than the socket buffers hold
	for i := 0; i < backlog; i++ {
		pushTestEvent(buf, "cron", journal.PriorityInfo, big, journal.TransportDriver, int64(i+1))
	}

	server, sockPath := setupTestServer(t)
	defer server.Stop()
	conn := connectTest(t, sockPath)
	defer conn.Close()
	if err := WritePacket(conn, CmdJournalSubscribe, nil); err != nil {
		t.Fatal(err)
	}

	// The server is now blocked writing the backlog to a client that has
	// not read yet (no subscription exists: SubscriberCount is 0).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && e.SubscriberCount() != 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if n := e.SubscriberCount(); n != 0 {
		t.Skipf("server already subscribed (%d); backlog did not block", n)
	}
	if err := e.Emit(&journal.Event{Msg: "emitted-during-backlog", Unit: "cron", Prio: journal.PriorityInfo}); err != nil {
		// no journald socket: expected, the buffer path succeeded
		_ = err
	}

	seen, got := false, 0
	for !seen {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		typ, body, err := ReadPacket(conn)
		if err != nil {
			t.Fatalf("after %d backlog packets, the event emitted while the backlog was written never arrived: %v", got, err)
		}
		if typ != RplyJournalEntry {
			t.Fatalf("unexpected reply %d", typ)
		}
		evt, _ := journal.UnmarshalEvent(body)
		seen = evt.Msg == "emitted-during-backlog"
		got++
	}
}
