package journalbin

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// The disk was full when a TAG was to be written after an entry: Append
// failed though the entry was in the file, so its caller stored it again,
// and both had the same number. For every size the disk can have, an append
// that fails is repeated once there is room, as slinit-journald does.
func TestFullDiskAtTheSealStoresOnce(t *testing.T) {
	if inFreshProcess(t) {
		return
	}
	signal.Ignore(syscall.SIGXFSZ)
	defer signal.Reset(syscall.SIGXFSZ)
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	limitTo := func(n uint64) {
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: n, Max: old.Max}); err != nil {
			t.Skipf("cannot set RLIMIT_FSIZE: %v", err)
		}
	}
	const minute = 60_000_000
	key, err := NewFSSKey(0, 60*minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		every int
		ts    func(i int) int64 // µs
	}{
		{"every 2", 2, func(i int) int64 { return int64(i+1) * 1_000_000 }},
		{"new epoch", 1000, func(i int) int64 { return int64(i+1) * 40 * minute }},
	} {
		t.Run(c.name, func(t *testing.T) {
			event := func(i int) *journal.Event {
				e := tornEvent(i, fmt.Sprintf("m%d", i))
				e.Ts = c.ts(i) * 1000
				return e
			}
			path := filepath.Join(t.TempDir(), "j.journal")
			open := func() *Writer {
				t.Helper()
				_ = os.Remove(path)
				w, err := NewWriterWithOptions(path, WriterOptions{FSSKey: key, TagEvery: c.every})
				if err != nil {
					t.Fatal(err)
				}
				return w
			}
			size := func() uint64 {
				st, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				return uint64(st.Size())
			}
			const events = 6
			w := open()
			lo := size()
			for i := range events {
				if _, err := w.Append(event(i)); err != nil {
					t.Fatal(err)
				}
			}
			hi := size()
			w.Close()
			for limit := lo; limit < hi; limit += 8 {
				w := open()
				limitTo(limit)
				for i := range events {
					if _, err := w.Append(event(i)); err != nil {
						limitTo(old.Cur)
						if _, err := w.Append(event(i)); err != nil {
							t.Fatalf("limit %d: append once there is room: %v", limit, err)
						}
					}
				}
				limitTo(old.Cur)
				if err := w.Close(); err != nil {
					t.Fatalf("limit %d: %v", limit, err)
				}
				var want, got []string
				for i := range events {
					want = append(want, fmt.Sprintf("m%d", i))
				}
				if err := readsBack(path, want, -1, key); err != nil {
					t.Fatalf("limit %d: %v", limit, err)
				}
				r, err := OpenReader(path)
				if err != nil {
					t.Fatal(err)
				}
				r.Iter(func(e *journal.Event) bool { got = append(got, e.Fields["_SEQNUM"]); return true })
				r.Close()
				if fmt.Sprint(got) != "[1 2 3 4 5 6]" {
					t.Fatalf("limit %d: numbers %v", limit, got)
				}
			}
		})
	}
}
