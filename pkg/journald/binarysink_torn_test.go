package journald

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
)

func tornSinkEvent(i int) *journal.Event {
	return &journal.Event{Ts: int64(i+1) * 1e9, Mts: int64(i+1) * 1e6, Unit: "x.service",
		Msg: fmt.Sprintf("event %d", i)}
}

// A slinit-journald killed part way through an append leaves today's
// file with the append's objects, hash-bucket links and array slot on
// disk up to wherever it died, and a header that does not take them in.
// Started again, the sink appended on top of that: the old slot then
// named whatever the next append wrote there, and the directory no
// longer read. The file is now rotated away as it is and a new one
// started, so both read: every entry the old header describes, then
// every new one.
func TestBinarySinkRotatesTornDayFile(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src.journal")
	for _, k := range []int{1, 4} {
		_ = os.Remove(src)
		w, err := journalbin.NewWriter(src, "", "")
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < k; i++ {
			if _, err := w.Append(tornSinkEvent(i)); err != nil {
				t.Fatal(err)
			}
		}
		before, _ := os.ReadFile(src)
		if _, err := w.Append(tornSinkEvent(k)); err != nil {
			t.Fatal(err)
		}
		full, _ := os.ReadFile(src)
		w.Close()

		for cut := len(before); cut <= len(full); cut++ {
			torn := append([]byte(nil), full[:cut]...)
			copy(torn, before[:journalbin.HeaderSize])
			dir := t.TempDir()
			path := filepath.Join(dir, binaryCurrentFileName(time.Now().UTC()))
			if err := os.WriteFile(path, torn, 0o640); err != nil {
				t.Fatal(err)
			}
			s, err := NewBinarySink(BinarySinkOptions{Dir: dir, FsyncEvery: 1})
			if err != nil {
				t.Fatalf("k=%d cut=%d: start: %v", k, cut, err)
			}
			for i := k + 1; i < k+4; i++ {
				if err := s.Handle(tornSinkEvent(i)); err != nil {
					t.Fatalf("k=%d cut=%d: handle: %v", k, cut, err)
				}
			}
			s.Close()

			mr, err := journalbin.OpenDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			err = mr.Iter(func(e *journal.Event) bool { got = append(got, e.Msg); return true })
			mr.Close()
			var want []string
			for i := 0; i < k; i++ {
				want = append(want, fmt.Sprintf("event %d", i))
			}
			for i := k + 1; i < k+4; i++ {
				want = append(want, fmt.Sprintf("event %d", i))
			}
			if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("k=%d cut=%d: read %v, %v; want %v", k, cut, got, err, want)
			}
		}
	}
}

// A closed day file the writer refuses as damaged (here a header whose
// tail lies past the file's end) is rotated away too: the sink starts
// a new file instead of failing, which sent slinit-journald to the
// volatile directory for the rest of the day.
func TestBinarySinkRotatesDamagedDayFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, binaryCurrentFileName(time.Now().UTC()))
	w, err := journalbin.NewWriter(path, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append(tornSinkEvent(0)); err != nil {
		t.Fatal(err)
	}
	w.Close()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0, 0, 0, 0, 1, 0, 0, 0}, 136); err != nil { // tail = 1<<32
		t.Fatal(err)
	}
	f.Close()

	s, err := NewBinarySink(BinarySinkOptions{Dir: dir, FsyncEvery: 1})
	if err != nil {
		t.Fatalf("start with a damaged day file: %v", err)
	}
	if err := s.Handle(tornSinkEvent(1)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if kept, _ := filepath.Glob(filepath.Join(dir, "*.*.journal")); len(kept) != 1 {
		t.Errorf("damaged file not rotated: %v", kept)
	}
}

// So is one whose list of entries is damaged.
func TestBinarySinkRotatesDayFileWithDamagedArray(t *testing.T) {
	const arrayOffsetInHeader = 176
	for name, damage := range map[string]func(array uint64) (at int64, value uint64){
		"offset":     func(uint64) (int64, uint64) { return arrayOffsetInHeader, math.MaxUint64 },
		"offset 2":   func(uint64) (int64, uint64) { return arrayOffsetInHeader, math.MaxInt64 },
		"no size":    func(a uint64) (int64, uint64) { return int64(a) + 8, 0 },
		"great size": func(a uint64) (int64, uint64) { return int64(a) + 8, 1 << 40 },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, binaryCurrentFileName(time.Now().UTC()))
			w, err := journalbin.NewWriter(path, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Append(tornSinkEvent(0)); err != nil {
				t.Fatal(err)
			}
			w.Close()
			f, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			var b [8]byte
			if _, err := f.ReadAt(b[:], arrayOffsetInHeader); err != nil {
				t.Fatal(err)
			}
			at, value := damage(binary.LittleEndian.Uint64(b[:]))
			binary.LittleEndian.PutUint64(b[:], value)
			if _, err := f.WriteAt(b[:], at); err != nil {
				t.Fatal(err)
			}
			s, err := NewBinarySink(BinarySinkOptions{Dir: dir, FsyncEvery: 1})
			if err != nil {
				t.Fatalf("start with a damaged day file: %v", err)
			}
			defer s.Close()
			if err := s.Handle(tornSinkEvent(1)); err != nil {
				t.Fatal(err)
			}
		})
	}
}
