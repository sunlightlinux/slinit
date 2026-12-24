package journald

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/nstest"
	"github.com/sunlightlinux/slinit/pkg/journal"
)

// smallDisk returns a directory on a file system of 1 MiB, or "" in the
// process that only waits for the test to run in its own namespace.
func smallDisk(t *testing.T) string {
	t.Helper()
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return ""
	}
	if !nstest.Inside() {
		t.Skip("mounts, only inside a namespace of the test's own")
	}
	dir := t.TempDir()
	if err := unix.Mount("small", dir, "tmpfs", 0, "size=1m"); err != nil {
		t.Skipf("mount a tmpfs: %v", err)
	}
	t.Cleanup(func() { unix.Unmount(dir, unix.MNT_DETACH) })
	return dir
}

// fillDisk writes the file name in dir until the disk is full.
func fillDisk(t *testing.T, dir, name string) (path string) {
	t.Helper()
	path = filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for b := make([]byte, 4096); err == nil; {
		_, err = f.Write(b)
	}
	return path
}

// The disk filled up with rotated files that the limits allow to prune.
// They were pruned after a rotation that worked only: one that found no
// room for the new file pruned nothing, and no event was stored any more.
func TestBinarySinkPrunesWhenTheNewFileDoesNotFit(t *testing.T) {
	dir := smallDisk(t)
	if dir == "" {
		return
	}
	old := filepath.Join(dir, "old")
	s, err := NewBinarySink(BinarySinkOptions{Dir: dir, MaxSize: 1 << 18, FullHook: func(string) bool {
		return os.Remove(old) == nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Handle(journalEvent(1, "")); err != nil {
		t.Fatal(err)
	}
	fillDisk(t, dir, "old")
	if err := s.Rotate(); err != nil {
		t.Errorf("Rotate with a file to prune: %v", err)
	}
	if err := s.Handle(journalEvent(2, "")); err != nil {
		t.Errorf("event after the rotation: %v", err)
	}
}

// The same when the current file cannot grow. A prune that frees nothing is
// not tried for each event.
func TestSinksPruneWhenAnEventDoesNotFit(t *testing.T) {
	dir := smallDisk(t)
	if dir == "" {
		return
	}
	for _, format := range []string{"binary", "jsonl"} {
		pruned, old := 0, ""
		hook := func(current string) bool {
			if current == "" {
				t.Errorf("%s: the hook is not told which file is current", format)
			}
			pruned++
			return old != "" && os.Remove(old) == nil
		}
		var s Sink
		var full *fullPruner
		if format == "binary" {
			b, err := NewBinarySink(BinarySinkOptions{Dir: dir, MaxSize: 1 << 18, FullHook: hook})
			if err != nil {
				t.Fatal(err)
			}
			s, full = b, &b.full
		} else {
			f, err := NewFileSinkWithOptions(dir, FileSinkOptions{FsyncEvery: 1, FullHook: hook})
			if err != nil {
				t.Fatal(err)
			}
			s, full = f, &f.full
		}
		event := func(i int) *journal.Event {
			e := journalEvent(i, "")
			e.Msg = string(make([]byte, 500)) + e.Msg
			return e
		}
		filler := fillDisk(t, dir, "other")
		start, failed := time.Now(), 0
		for i := range 100 {
			if s.Handle(event(i)) != nil {
				failed++
			}
		}
		if most := 1 + int(time.Since(start)/reopenInterval); failed < 50 || pruned == 0 || pruned > most {
			t.Errorf("%s: %d of 100 events failed, pruned %d times; want 1 to %d", format, failed, pruned, most)
		}
		old, full.next = filler, time.Time{}
		s.Handle(event(100)) // jsonl loses this one
		if err := s.Handle(event(101)); err != nil {
			t.Errorf("%s: event after the prune: %v", format, err)
		}
		s.Close()
	}
}

// KeepFree leaves the files MinUse; the other limits do not know it.
func TestVacuumKeepFreeStopsAtMinUse(t *testing.T) {
	was := statfsSize
	defer func() { statfsSize = was }()
	statfsSize = func(string) (int64, int64, error) { return 100 << 20, 0, nil }
	dir := t.TempDir()
	for i, name := range []string{"a", "b", "c", "d"} {
		p := filepath.Join(dir, name+".journal")
		if err := os.WriteFile(p, make([]byte, 1000), 0o640); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(time.Duration(i-10) * time.Minute)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	sfx := []string{".journal"}
	n, err := Vacuum(dir, VacuumOptions{Suffixes: sfx, KeepFree: 1 << 20, MinUse: 2500})
	if n != 1 || err != nil {
		t.Errorf("pruned %d (%v), want 1", n, err)
	}
	if n, _ = Vacuum(dir, VacuumOptions{Suffixes: sfx, MaxFiles: 1, MinUse: 3000}); n != 2 {
		t.Errorf("MaxFiles pruned %d, want 2", n)
	}
	if got := MinUse(dir, sfx, ""); got != 2<<20 {
		t.Errorf("MinUse %d, want 2%% of 100 MiB", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "e.journal"), make([]byte, 5<<20), 0o640); err != nil {
		t.Fatal(err)
	}
	if got := MinUse(dir, sfx, ""); got != 5<<20+1000 {
		t.Errorf("MinUse %d, want what the files take", got)
	}
	if got := MinUse(dir, sfx, filepath.Join(dir, "e.journal")); got != 2<<20 {
		t.Errorf("MinUse %d counts the current file", got)
	}
}

// The floor is for what something else than the journal fills the disk with.
// A file larger than it is not kept for it: one 14 MiB archive on a disk of
// 24 MiB had the events refused until the next day.
func TestVacuumKeepFreeOfLargeFiles(t *testing.T) {
	was := statfsSize
	defer func() { statfsSize = was }()
	const kib = int64(1 << 10)
	for _, c := range []struct {
		name       string
		avail, min int64 // KiB
		files      []int64
		left       []int64
	}{
		{"one archive fills the disk", 0, 1024, []int64{14336}, nil},
		{"the oldest is enough", 0, 1024, []int64{4096, 4096, 512}, []int64{4096, 512}},
		{"small ones are enough", 0, 1024, []int64{1024, 1024, 4096}, []int64{4096}},
		{"no need", 2048, 1024, []int64{14336}, []int64{14336}},
		{"/run keeps its two", 0, 1024, []int64{512, 512}, []int64{512, 512}},
		{"what was there at the start", 0, 2048, []int64{1024, 1024}, []int64{1024, 1024}},
		{"and a larger one since", 0, 1536, []int64{512, 1024, 3072}, []int64{512, 1024}},
	} {
		avail := c.avail * kib
		statfsSize = func(string) (int64, int64, error) { return 100 << 20, avail, nil }
		dir := t.TempDir()
		for i, size := range c.files {
			p := filepath.Join(dir, string(rune('a'+i))+".journal")
			if err := os.WriteFile(p, make([]byte, size*kib), 0o640); err != nil {
				t.Fatal(err)
			}
			mt := time.Now().Add(time.Duration(i-10) * time.Minute)
			if err := os.Chtimes(p, mt, mt); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := Vacuum(dir, VacuumOptions{Suffixes: []string{".journal"}, KeepFree: 2 << 20, MinUse: c.min * kib}, ""); err != nil {
			t.Fatal(err)
		}
		var left []int64
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			fi, err := e.Info()
			if err != nil {
				t.Fatal(err)
			}
			left = append(left, fi.Size()/kib)
		}
		if !slices.Equal(left, c.left) {
			t.Errorf("%s: %v KiB left of %v, want %v", c.name, left, c.files, c.left)
		}
	}
}
