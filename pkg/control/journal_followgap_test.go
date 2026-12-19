package control

import (
	"encoding/json"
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

// -f -n 0 wants only what is logged from now on. Cutting the backlog with
// Since at the client's clock also held back what followed it: a clock
// stepped back (NTP at boot, a resume) put every new entry before Since.
// NoBacklog holds nothing back.
func TestJournalSubscribeNoBacklog(t *testing.T) {
	journal.InitIDs("testhost")
	buf := journal.NewEventBuffer(32)
	e := journal.NewEmitter(buf, "/dev/null-nope")
	journal.SetGlobal(e)
	t.Cleanup(func() { journal.SetGlobal(nil) })
	for i := 0; i < 3; i++ {
		pushTestEvent(buf, "cron", journal.PriorityInfo, "old", journal.TransportDriver, int64(i+1))
	}
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	first := func(req JournalQueryRequest) (string, error) {
		conn := connectTest(t, sockPath)
		defer conn.Close()
		payload, _ := json.Marshal(req)
		if err := WritePacket(conn, CmdJournalSubscribe, payload); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && e.SubscriberCount() == 0 {
			time.Sleep(time.Millisecond)
		}
		// The handler subscribes before it reads the backlog, and the
		// backlog is written before anything live: wait for the request
		// to be taken, then log.
		time.Sleep(100 * time.Millisecond)
		_ = e.Emit(&journal.Event{Msg: "new", Unit: "cron", Prio: journal.PriorityInfo})
		_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		typ, body, err := ReadPacket(conn)
		if err != nil {
			return "", err
		}
		if typ != RplyJournalEntry {
			t.Fatalf("unexpected reply %d", typ)
		}
		evt, _ := journal.UnmarshalEvent(body)
		return evt.Msg, nil
	}

	if msg, err := first(JournalQueryRequest{NoBacklog: true, Limit: 1}); err != nil || msg != "new" {
		t.Errorf("NoBacklog: first entry %q, %v; want the new one", msg, err)
	}
	// What the client did before: Since, on a clock that is ahead of the
	// one stamping the entries.
	ahead := time.Now().Add(time.Hour).UnixNano()
	if msg, err := first(JournalQueryRequest{Since: ahead}); err == nil {
		t.Errorf("Since ahead of the clock still delivered %q: the premise of NoBacklog no longer holds", msg)
	}
}
