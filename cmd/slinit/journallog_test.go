package main

import (
	"io"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/logging"
)

// What slinit logs lands in the journal ring with its level as the
// priority and "slinit" as the identifier.
func TestJournalLogSink(t *testing.T) {
	if err := journal.InitIDs("testhost"); err != nil {
		t.Fatal(err)
	}
	buf := journal.NewEventBuffer(16)
	em := journal.NewEmitter(buf, t.TempDir()+"/events.sock")
	defer em.Close()

	l := logging.New(logging.LevelInfo)
	l.SetOutput(io.Discard)
	l.SetJournal(journalLogSink(em))

	l.Warn("service %q: start skipped (%s)", "qemu-ga", "no virtio port")
	l.Error("boom")
	l.Debug("below the level")
	l.ServiceStarted("qemu-ga")

	evs, _ := buf.Snapshot()
	if len(evs) != 2 {
		t.Fatalf("journal holds %d events, want 2: %+v", len(evs), evs)
	}
	w, e := evs[0], evs[1]
	if w.Msg != `service "qemu-ga": start skipped (no virtio port)` || w.Prio != journal.PriorityWarning {
		t.Errorf("warning event = %q prio %d", w.Msg, w.Prio)
	}
	if e.Msg != "boom" || e.Prio != journal.PriorityError {
		t.Errorf("error event = %q prio %d", e.Msg, e.Prio)
	}
	for _, ev := range evs {
		if ev.SyslogIdentifier != "slinit" || ev.Unit != "" || ev.Transport != journal.TransportDriver {
			t.Errorf("event identity = ident %q unit %q transport %q", ev.SyslogIdentifier, ev.Unit, ev.Transport)
		}
	}
	if w.Fields["SLINIT_LOG_LEVEL"] != "warn" || e.Fields["SLINIT_LOG_LEVEL"] != "error" {
		t.Errorf("SLINIT_LOG_LEVEL = %q, %q", w.Fields["SLINIT_LOG_LEVEL"], e.Fields["SLINIT_LOG_LEVEL"])
	}
}
