package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

func TestParseMaxLevel(t *testing.T) {
	for in, want := range map[string]journal.Priority{"err": 3, "4": 4, "Notice": 5, "0": 0} {
		if p, err := parseMaxLevel(in); err != nil || p == nil || *p != want {
			t.Errorf("%q: %v, %v", in, p, err)
		}
	}
	for _, in := range []string{"debug", "7"} {
		if p, err := parseMaxLevel(in); err != nil || p != nil {
			t.Errorf("%q: %v, %v, want no limit", in, p, err)
		}
	}
	for _, in := range []string{"", "8", "loud"} {
		if _, err := parseMaxLevel(in); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

// An event that is left out moved the marker past one that could not be
// stored before it, and PID 1 did not write that one either.
func TestMaxLevelMarkerStaysBeforeLost(t *testing.T) {
	captureWarnings(t)
	const boot = "44444444444444444444444444444444"
	level := journal.PriorityWarning
	marker := filepath.Join(t.TempDir(), "marker")
	sink := &fullSink{}
	g := &guardedSink{inner: sink, currentDir: t.TempDir(), format: "binary", markerPath: marker, maxLevel: &level, flushDelay: time.Hour}
	send := func(mts int64, p journal.Priority) error {
		return g.Handle(&journal.Event{BootID: boot, Ts: 1795260900e9 + mts, Mts: mts, Prio: p, Msg: "m"})
	}
	if err := send(1, journal.PriorityError); err != nil {
		t.Fatal(err)
	}
	sink.err = os.ErrPermission
	if err := send(2, journal.PriorityError); err == nil {
		t.Fatal("the sink took an event it should refuse")
	}
	if err := send(3, journal.PriorityInfo); err != nil {
		t.Fatal(err)
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	if m, err := journald.ReadPersistedMarker(marker); err != nil || m.Mts != 1 {
		t.Errorf("marker %+v, %v, want the last event stored, 1", m, err)
	}
}

// The boot's first event is lost and only events that are left out follow:
// there was no marker, and PID 1 wrote no shutdown tail.
func TestMaxLevelMarkerWhenFirstIsLost(t *testing.T) {
	captureWarnings(t)
	const boot = "44444444444444444444444444444444"
	level := journal.PriorityWarning
	marker := filepath.Join(t.TempDir(), "marker")
	sink := &fullSink{err: os.ErrPermission}
	g := &guardedSink{inner: sink, currentDir: t.TempDir(), format: "binary", markerPath: marker, maxLevel: &level, flushDelay: time.Hour}
	send := func(mts int64, p journal.Priority) error {
		return g.Handle(&journal.Event{BootID: boot, Ts: 1795260900e9 + mts, Mts: mts, Prio: p, Msg: "m"})
	}
	if err := send(5, journal.PriorityError); err == nil {
		t.Fatal("the sink took an event it should refuse")
	}
	sink.err = os.ErrClosed
	if err := send(6, journal.PriorityError); err == nil {
		t.Fatal("the sink took an event it should refuse")
	}
	if err := send(7, journal.PriorityInfo); err != nil {
		t.Fatal(err)
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	if m, err := journald.ReadPersistedMarker(marker); err != nil || m.Mts != 4 {
		t.Errorf("marker %+v, %v, want one just before the first lost, 4", m, err)
	}
}

// With -max-level-store the daemon and what PID 1 writes after it store
// the same events, also when the boot had stored none.
func TestMaxLevelStore(t *testing.T) {
	dir := t.TempDir()
	const boot = "44444444444444444444444444444444"
	sink, err := journald.NewBinarySink(journald.BinarySinkOptions{Dir: dir, BootID: boot})
	if err != nil {
		t.Fatal(err)
	}
	level := journal.PriorityWarning
	marker := filepath.Join(t.TempDir(), "marker")
	g := &guardedSink{inner: sink, currentDir: dir, format: "binary", markerPath: marker, maxLevel: &level, flushDelay: time.Hour}
	event := func(n int64, p journal.Priority, msg string) *journal.Event {
		return &journal.Event{BootID: boot, Ts: 1795260900e9 + n*1e9, Mts: n * 1e9, Prio: p, Msg: msg, Unit: "u"}
	}
	if err := g.Handle(event(1, journal.PriorityInfo, "info")); err != nil {
		t.Fatal(err)
	}
	if err := g.Flush(); err != nil {
		t.Fatal(err)
	}
	if m, err := journald.ReadPersistedMarker(marker); err != nil || m.Mts != 1e9 {
		t.Errorf("marker after an event that is not stored: %+v, %v", m, err)
	}
	if err := g.Handle(event(2, journal.PriorityWarning, "warning")); err != nil {
		t.Fatal(err)
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	m, err := journald.ReadPersistedMarker(marker)
	if err != nil || m.MaxLevel == nil || *m.MaxLevel != level {
		t.Fatalf("marker %+v, %v", m, err)
	}
	n, err := journald.WriteShutdownTail(m, []*journal.Event{
		event(2, journal.PriorityWarning, "warning"),
		event(3, journal.PriorityNotice, "late notice"),
		event(4, journal.PriorityError, "late error"),
	}, boot, "", time.Now())
	if err != nil || n != 1 {
		t.Errorf("shutdown tail: %d, %v, want 1", n, err)
	}
	got := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join(dir, "*.journal"))
	for _, f := range files {
		r, err := journalbin.OpenReader(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Iter(func(e *journal.Event) bool { got[e.Msg] = true; return true }); err != nil {
			t.Error(err)
		}
		r.Close()
	}
	if len(got) != 2 || !got["warning"] || !got["late error"] {
		t.Errorf("stored %v in %v", got, files)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Error(err)
	}
}
