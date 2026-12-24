package journalbin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The daemon died somewhere in an append: the header, written last, does not
// know the entry, of which the file has some part. Verify walked into that
// part and said "claims size past file end", as for a damaged file.
func TestVerifyFileNotClosed(t *testing.T) {
	dir := t.TempDir()
	key, err := NewFSSKey(0, DefaultFSSEpochUsec)
	if err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(dir, "live.journal")
	w, err := NewWriterWithOptions(live, WriterOptions{FSSKey: key, TagEvery: 3})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	read := func() []byte {
		b, err := os.ReadFile(live)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var states [][]byte // the file after each entry
	for i := range 9 {
		if _, err := w.Append(tornEvent(i, strings.Repeat("m", 10*i+1))); err != nil {
			t.Fatal(err)
		}
		states = append(states, read())
	}
	torn := filepath.Join(dir, "torn.journal")
	verify := func(header, body []byte, size int) (VerifyResult, error) {
		t.Helper()
		b := append(append([]byte(nil), header[:HeaderSize]...), body[HeaderSize:size]...)
		if err := os.WriteFile(torn, b, 0o640); err != nil {
			t.Fatal(err)
		}
		return Verify(torn, key)
	}
	for i := 3; i < 8; i++ { // from the first seal on; entry 5 brings another
		before, after := states[i], states[i+1]
		for size := len(before); size <= len(after); size += 4 {
			res, err := verify(before, after, size)
			if err != nil || !res.OK() || !res.NotClosed || res.UnfinishedBytes != uint64(size-len(before)) {
				t.Fatalf("entry %d, %d bytes of %d: %+v, %v", i+1, size-len(before), len(after)-len(before), res, err)
			}
			if res.TagsChecked != (i+1)/3 {
				t.Fatalf("entry %d: %d tags checked, want %d", i+1, res.TagsChecked, (i+1)/3)
			}
		}
	}
	// Two entries the header does not know are no unfinished append: a
	// power cut can leave them, but not hide what is sealed.
	if res, err := verify(states[5], states[7], len(states[7])); err != nil || !res.OK() || res.EntriesAfterTail != 2 {
		t.Errorf("a header two entries old: %+v, %v", res, err)
	}
	if res, err := verify(states[3], states[6], len(states[6])); err == nil || !strings.Contains(err.Error(), "1 seals and 3 entries") {
		t.Errorf("a header from before a seal: %+v, %v", res, err)
	}
	// Nor does the state excuse a change of what is sealed.
	b := append([]byte(nil), states[5]...)
	if err := os.WriteFile(torn, b, 0o640); err != nil {
		t.Fatal(err)
	}
	b[findObject(t, torn, ObjectEntry, false)+ObjectHeaderSize+8] ^= 1
	if res, err := verify(b, b, len(b)); err == nil && res.OK() {
		t.Error("a changed entry verified in a file that was not closed")
	}
}
