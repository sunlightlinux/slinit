package control

import (
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// slinit-journald binds its socket and asks for the ring; what is emitted
// after the answer must reach it, though PID 1 had just found nobody there.
func TestJournalQueryEndsListenerBackoff(t *testing.T) {
	if err := journal.InitIDs("h"); err != nil {
		t.Skip(err)
	}
	setJournalGlobalForTest(t, 32)
	p := filepath.Join(t.TempDir(), "ev.sock")
	e := journal.NewEmitter(journal.NewEventBuffer(32), p)
	defer e.Close()
	journal.SetGlobal(e)
	journal.Emit(&journal.Event{Msg: "nobody yet"})

	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: p, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	server, sock := setupTestServer(t)
	defer server.Stop()
	conn := connectTest(t, sock)
	defer conn.Close()
	if err := WritePacket(conn, CmdJournalQuery, nil); err != nil {
		t.Fatal(err)
	}
	readJournalStream(t, conn)

	journal.Emit(&journal.Event{Msg: "after the answer"})
	ln.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := ln.Read(make([]byte, 64*1024)); err != nil {
		t.Errorf("the event after the answer did not arrive: %v", err)
	}
}
