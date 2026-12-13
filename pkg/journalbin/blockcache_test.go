package journalbin

import (
	"bytes"
	"io"
	"math/rand"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// countingReaderAt counts the reads that reach the file.
type countingReaderAt struct {
	r     io.ReaderAt
	reads int
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	c.reads++
	return c.r.ReadAt(p, off)
}

// The cache must answer every read as the file does: the same bytes,
// the same count and the same error, across block edges, at the end of
// the file and past it, and after blocks have been evicted.
func TestBlockCacheReadsAsTheFileDoes(t *testing.T) {
	// More blocks than the cache keeps, and a last one cut short.
	data := make([]byte, (cacheBlocks+3)*cacheBlockSize+12345)
	rng := rand.New(rand.NewSource(1))
	rng.Read(data)
	src := bytes.NewReader(data)
	c := newBlockCache(src)

	check := func(off int64, n int) {
		t.Helper()
		want := make([]byte, n)
		wn, werr := src.ReadAt(want, off)
		got := make([]byte, n)
		gn, gerr := c.ReadAt(got, off)
		if gn != wn || gerr != werr || !bytes.Equal(got[:gn], want[:wn]) {
			t.Fatalf("ReadAt(%d bytes at %d) = %d, %v; the file gives %d, %v", n, off, gn, gerr, wn, werr)
		}
	}
	size := int64(len(data))
	check(0, 16)
	check(cacheBlockSize-8, 16)             // across a block edge
	check(cacheBlockSize, cacheBlockSize-1) // a whole block but one
	check(3*cacheBlockSize+5, 2*cacheBlockSize)
	check(size-16, 16) // ends with the file
	check(size-8, 16)  // the file ends in it
	check(size, 16)    // at the end
	check(size+100, 16)
	check(size+cacheBlockSize, 16)
	check(0, 0)
	for i := 0; i < 5000; i++ {
		check(rng.Int63n(size+64), rng.Intn(300))
	}
}

// What the cache is for: many small reads near each other reach the
// file once.
func TestBlockCacheSavesReads(t *testing.T) {
	data := make([]byte, 4*cacheBlockSize)
	src := &countingReaderAt{r: bytes.NewReader(data)}
	c := newBlockCache(src)
	buf := make([]byte, 16)
	for off := int64(0); off+16 <= int64(len(data)); off += 16 {
		if _, err := c.ReadAt(buf, off); err != nil {
			t.Fatal(err)
		}
	}
	if src.reads != 4 {
		t.Fatalf("%d reads reached the file for %d small ones over 4 blocks, want 4", src.reads, len(data)/16)
	}
}

// Iter must give back the reader it found: the cache is for the walk
// only, as a file still written changes under a reader.
func TestIterDropsTheCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.journal")
	w, err := NewWriter(path, testBootID, testMachineID)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if _, err := w.Append(&journal.Event{Ts: int64(i+1) * 1e9, Mts: int64(i+1) * 1e9, Msg: "m", BootID: testBootID}); err != nil {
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
	n := 0
	if err := r.Iter(func(*journal.Event) bool { n++; return true }); err != nil {
		t.Fatal(err)
	}
	if n != 50 {
		t.Fatalf("Iter gave %d entries, want 50", n)
	}
	if r.src != io.ReaderAt(r.f) {
		t.Fatalf("after Iter the reader still reads through %T", r.src)
	}
}

// MultiReader.Iter gives every reader back as well, the ones it took
// the cache from on the way and the ones that had it at the end.
func TestMultiReaderIterDropsTheCaches(t *testing.T) {
	dir := t.TempDir()
	const files = multiCachedReaders + 2
	for f := 0; f < files; f++ {
		w, err := NewWriter(filepath.Join(dir, string(rune('a'+f))+".journal"), testBootID, testMachineID)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 10; i++ {
			// The files' times interleave, so the readers take turns.
			ts := int64(i*files+f+1) * 1e6
			if _, err := w.Append(&journal.Event{Ts: ts, Mts: ts, Msg: "m", BootID: testBootID}); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	mr, err := OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer mr.Close()
	n, last := 0, int64(0)
	err = mr.Iter(func(e *journal.Event) bool {
		if e.Mts <= last {
			t.Fatalf("entry %d at %d comes after one at %d", n, e.Mts, last)
		}
		n, last = n+1, e.Mts
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != files*10 {
		t.Fatalf("Iter gave %d entries, want %d", n, files*10)
	}
	for i, r := range mr.Readers() {
		if r.src != io.ReaderAt(r.f) {
			t.Fatalf("after Iter reader %d still reads through %T", i, r.src)
		}
	}
}
