package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/nstest"
	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// Something else fills /run. The volatile journal pruned all its rotated
// files to keep 5% free, one after the other, and had no room all the same.
// It keeps what it had at the start.
func TestFullRunKeepsTheOldFiles(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("mounts, only inside a namespace of the test's own")
	}
	if err := journal.InitIDs("testhost"); err != nil {
		t.Skipf("journal IDs: %v", err)
	}
	run := t.TempDir()
	if err := unix.Mount("small", run, "tmpfs", 0, "size=16m"); err != nil {
		t.Skipf("mount a tmpfs: %v", err)
	}
	defer unix.Unmount(run, unix.MNT_DETACH)
	for i, name := range []string{"1", "2", "3"} {
		p := filepath.Join(run, "2020-01-0"+name+".1.journal")
		if err := os.WriteFile(p, make([]byte, 400<<10), 0o640); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(time.Duration(i-10) * time.Minute)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	f := sinkFactory{
		volatileDir: run,
		vacuum:      journald.VacuumOptions{Suffixes: []string{".journal"}},
		fileOpts:    journald.FileSinkOptions{FsyncEvery: 1000},
	}
	s, _, err := f.binary(run)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	other, err := os.Create(filepath.Join(run, "other"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	refused := false
	for end := time.Now().Add(3500 * time.Millisecond); time.Now().Before(end); {
		for b := make([]byte, 64<<10); ; { // takes what a prune frees
			if _, err := other.Write(b); err != nil {
				break
			}
		}
		for i := range 20 {
			if s.Handle(&journal.Event{Ts: int64(i+1) * 1e9, Msg: "m"}) != nil {
				refused = true
			}
		}
	}
	if !refused {
		t.Fatal("the disk was not full; the test proves nothing")
	}
	if left, _ := filepath.Glob(filepath.Join(run, "2020-*")); len(left) != 3 {
		t.Errorf("%d of 3 old files left: %v", len(left), left)
	}
}

// The journal itself fills a small disk, with one archive that is larger
// than what a full disk leaves the old files. Kept for that, it had nearly
// all events refused until the next day.
func TestJournalFillsASmallDisk(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("mounts, only inside a namespace of the test's own")
	}
	if err := journal.InitIDs("testhost"); err != nil {
		t.Skipf("journal IDs: %v", err)
	}
	dir := t.TempDir()
	if err := unix.Mount("small", dir, "tmpfs", 0, "size=24m"); err != nil {
		t.Skipf("mount a tmpfs: %v", err)
	}
	defer unix.Unmount(dir, unix.MNT_DETACH)
	f := sinkFactory{
		vacuum:   journald.VacuumOptions{Suffixes: []string{".journal"}, KeepFree: 2 << 20},
		fileOpts: journald.FileSinkOptions{FsyncEvery: 1000, MaxSize: 14 << 20},
	}
	s, _, err := f.binary(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := range 570 { // 57 MB
		msg := fmt.Sprintf("%06d", i) + strings.Repeat("m", 100_000)
		// Room is made once a second at most.
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			err := s.Handle(&journal.Event{Ts: int64(i+1) * 1e9, Msg: msg})
			if err == nil {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("event %d of 570 is still refused: %v", i, err)
			}
		}
	}
}
