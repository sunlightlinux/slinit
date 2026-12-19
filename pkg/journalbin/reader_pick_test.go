package journalbin

import (
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// IterPicked tells each entry's place, times and boot before its fields
// are read, and the same with the event; the place is one ReadEntryAt
// takes.
func TestIterPicked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.journal")
	w, err := NewWriter(path, testBootID, testMachineID)
	if err != nil {
		t.Fatal(err)
	}
	const other = "ffffffffffffffffffffffffffffffff"
	for i, boot := range []string{testBootID, other, testBootID, other} {
		if _, err := w.Append(&journal.Event{Ts: int64(i+1) * 1e9, Mts: int64(i+1) * 1e6, BootID: boot, Msg: itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var asked, got []string
	var places []EntryInfo
	err = r.IterPicked(func(k EntryInfo) bool {
		asked = append(asked, k.BootID[:2])
		places = append(places, k)
		return k.BootID == other
	}, func(k EntryInfo, e *journal.Event) bool {
		if k != places[len(places)-1] || k.Ts != e.Ts || k.Mts != e.Mts || k.BootID != e.BootID {
			t.Errorf("entry %q: told %+v, asked about %+v", e.Msg, k, places[len(places)-1])
		}
		got = append(got, e.Msg)
		return true
	})
	if err != nil || len(asked) != 4 || len(got) != 2 || got[0] != "1" || got[1] != "3" {
		t.Fatalf("asked %v, read %v, %v", asked, got, err)
	}
	for i, k := range places {
		if e, err := r.ReadEntryAt(k.Offset); err != nil || e.Msg != itoa(i) {
			t.Errorf("entry %d at %d: %v, %v", i, k.Offset, e, err)
		}
	}
}
