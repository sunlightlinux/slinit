package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// A 0666 events.sock sender may put up to MaxEventSize bytes of JSON in one
// datagram. FileSink re-encodes with encoding/json, which writes '<' as the
// six bytes <, so a 200 KB message becomes a 1.2 MB line: the reader's
// scanner refuses it and the whole file stops being readable.
func TestJSONLEscapedLongLineKeepsLaterEvents(t *testing.T) {
	dir := t.TempDir()
	s, err := journald.NewFileSink(dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(msg string) *journal.Event {
		e := &journal.Event{Msg: msg, Prio: journal.PriorityInfo, Transport: journal.TransportNative}
		e.Now()
		return e
	}
	raw := `{"ts":1,"msg":"` + strings.Repeat("<", 200*1024) + `","prio":6}` // hand-written datagram, 200 KB
	if _, err := journal.UnmarshalEvent([]byte(raw)); err != nil {
		t.Fatalf("receiver would refuse the datagram: %v", err)
	}
	_ = s.Handle(mk("before"))
	big, _ := journal.UnmarshalEvent([]byte(raw))
	_ = s.Handle(big)
	_ = s.Handle(mk("after"))
	s.Close()
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	f, _ := os.Open(files[0])
	defer f.Close()
	var got []string
	err = iterJSONL(f, func(e *journal.Event) bool {
		if len(e.Msg) < 100 {
			got = append(got, e.Msg)
		}
		return true
	})
	if err != nil || len(got) != 2 {
		t.Fatalf("err=%v got=%v, want [before after] and no error", err, got)
	}
}
