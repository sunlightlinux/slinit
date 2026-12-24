package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// One file may be 128 MiB before it is rotated, and only rotated files are
// pruned: the volatile journal filled a small /run with its current file,
// whatever the limit on the total.
func TestVolatileFileFitsItsLimit(t *testing.T) {
	if err := journal.InitIDs("testhost"); err != nil {
		t.Skipf("journal IDs: %v", err)
	}
	volatile := t.TempDir()
	const limit = 4 << 20 // the total; tests cannot choose the file system's size
	for _, sfx := range []string{".journal", ".jsonl"} {
		f := sinkFactory{
			volatileDir: volatile,
			vacuum:      journald.VacuumOptions{MaxTotalSize: limit, Suffixes: []string{sfx}},
			fileOpts:    journald.FileSinkOptions{FsyncEvery: 1000, MaxSize: journald.DefaultMaxSize},
		}
		open := f.binary
		if sfx == ".jsonl" {
			open = f.jsonl
		}
		s, _, err := open(volatile)
		if err != nil {
			t.Fatal(err)
		}
		msg := make([]byte, 32<<10)
		for i := range msg {
			msg[i] = 'a'
		}
		for i := range 3 * limit / len(msg) {
			msg[0] = byte('a' + i%26)
			msg[1] = byte('a' + i/26%26)
			if err := s.Handle(&journal.Event{Ts: int64(i+1) * 1e9, Msg: string(msg)}); err != nil {
				t.Fatal(err)
			}
		}
		s.Close()
		files, _ := filepath.Glob(filepath.Join(volatile, "*"+sfx))
		total := int64(0)
		for _, p := range files {
			if st, err := os.Stat(p); err == nil {
				total += st.Size()
			}
		}
		if total > limit+limit/4 {
			t.Errorf("%s: %d bytes in %d files, the limit is %d", sfx, total, len(files), limit)
		}
	}
	// The persistent journal keeps the size it is told.
	if n := (sinkFactory{volatileDir: volatile, fileOpts: journald.FileSinkOptions{MaxSize: 5}}).maxFileSize(t.TempDir()); n != 5 {
		t.Errorf("persistent file size %d, want 5", n)
	}
}

// With no size asked for, a large /run does not make the files larger than
// the default either.
func TestVolatileFileSizeWithoutLimit(t *testing.T) {
	for _, c := range []struct{ asked, total, want int64 }{
		{0, 4 << 30, journald.DefaultMaxSize},
		{-1, 4 << 30, journald.DefaultMaxSize},
		{0, 8 << 20, 1 << 20},
		{0, 1 << 20, 512 << 10},
		{256 << 20, 4 << 30, 256 << 20},
	} {
		if got := volatileFileSize(c.asked, c.total); got != c.want {
			t.Errorf("-max-size %d, %d in all: %d, want %d", c.asked, c.total, got, c.want)
		}
	}
}
