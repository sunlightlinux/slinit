package journalbin

import (
	"os"
	"path/filepath"
	"testing"
)

// A full disk cuts an entry off part way. The file was closed with that part
// after its last object, and Verify took it for a damaged one ("claims size
// past file end").
func TestCloseDropsAnUnfinishedEntry(t *testing.T) {
	key, err := NewFSSKey(0, DefaultFSSEpochUsec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "a.journal")
	w, err := NewWriterWithOptions(path, WriterOptions{FSSKey: key})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if _, err := w.Append(tornEvent(i, "m")); err != nil {
			t.Fatal(err)
		}
	}
	// The head of a DATA object of 300 bytes, and longer than the seal.
	part := make([]byte, 200)
	part[0], part[8], part[9] = byte(ObjectData), 300&0xff, 300>>8
	if _, err := w.f.WriteAt(part, int64(w.header.TailObjectOffset)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if res, err := Verify(path, key); err != nil || !res.OK() || res.NotClosed || res.EntriesSealed != 5 {
		t.Errorf("Verify: %+v, %v", res, err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if tail := r.Header().TailObjectOffset; uint64(st.Size()) != tail {
		t.Errorf("the file has %d bytes, its header ends it at %d", st.Size(), tail)
	}
}
