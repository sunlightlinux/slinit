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

	// Wait for the server to take the request (it subscribes first), then
	// give it time to fill the socket buffers and block in the backlog
	// write: this client has not read yet. The pause must stay well under
	// writeDeadline, after which the server gives the client up.
	//
	// This used to wait for SubscriberCount to be 0 and skip otherwise,
	// which fitted the handler that subscribed after the backlog. With
	// the fix the count is 1, so the test skipped on every run, and on a
	// runner where the server subscribed before the first look it spun
	// for 5s without reading, the server timed the write out, and the
	// test failed with "unexpected EOF" (CI, 2026-12-06).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && e.SubscriberCount() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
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
