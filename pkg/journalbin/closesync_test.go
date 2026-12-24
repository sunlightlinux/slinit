package journalbin

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The header that calls a file closed must not reach the disk before the
// file's last entries: a power cut in the only sync left a closed file with
// its end missing.
func TestCloseSyncsEntriesBeforeTheState(t *testing.T) {
	defer func(f func(*os.File) error) { syncFile = f }(syncFile)
	path := filepath.Join(t.TempDir(), "a.journal")
	var synced [][]byte
	syncFile = func(*os.File) error {
		b, err := os.ReadFile(path)
		synced = append(synced, b)
		return err
	}
	key, err := NewFSSKey(0, DefaultFSSEpochUsec)
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWriterWithOptions(path, WriterOptions{FSSKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append(tornEvent(1, "m")); err != nil {
		t.Fatal(err)
	}
	synced = nil
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if len(synced) != 2 {
		t.Fatalf("%d syncs, want one of the entries and one of the header", len(synced))
	}
	if h, err := DecodeHeader(synced[0]); err != nil || h.State != StateOnline {
		t.Errorf("the first sync has state %v, %v", h, err)
	}
	if h, err := DecodeHeader(synced[1]); err != nil || h.State != StateArchived {
		t.Errorf("the second sync has state %v, %v", h, err)
	}
	if !bytes.Equal(synced[0][HeaderSize:], synced[1][HeaderSize:]) {
		t.Error("something besides the header changed after the first sync")
	}
}
