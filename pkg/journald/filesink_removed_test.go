package journald

import (
	"fmt"
	"os"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// The jsonl file being written was removed or renamed under the sink: the
// events went on into the unlinked file until the next rotation, up to a
// day later. (TestBinarySinkActiveFileRemoved is the binary one.)
func TestFileSinkActiveFileRemoved(t *testing.T) {
	dir := t.TempDir()
	s, err := NewFileSinkWithOptions(dir, FileSinkOptions{FsyncEvery: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Handle(journalEvent(1, ""))
	if err := os.Remove(s.CurrentPath()); err != nil {
		t.Fatal(err)
	}
	// This one lands in the removed file; the sink notices after it.
	s.Handle(journalEvent(2, ""))
	for i := 3; i < 6; i++ {
		if err := s.Handle(journalEvent(i, "")); err != nil {
			t.Fatalf("event after the file was removed: %v", err)
		}
	}
	path := s.CurrentPath()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if n := checkJSONLFiles(t, dir); n != 3 {
		t.Fatalf("%d lines on disk, want 3 (events 3 to 5)", n)
	}
	checkIdxMatches(t, path)
}

// logrotate renames the file and creates an empty one in its place: the
// daemon wrote on into the renamed one.
func TestSinkActiveFileReplaced(t *testing.T) {
	for _, format := range []string{"jsonl", "binary"} {
		t.Run(format, func(t *testing.T) {
			dir, away := t.TempDir(), t.TempDir()
			var s interface {
				Handle(*journal.Event) error
				Close() error
				CurrentPath() string
			}
			var err error
			if format == "jsonl" {
				s, err = NewFileSinkWithOptions(dir, FileSinkOptions{FsyncEvery: 1})
			} else {
				s, err = NewBinarySink(BinarySinkOptions{Dir: dir, FsyncEvery: 1})
			}
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			s.Handle(journalEvent(1, ""))
			path := s.CurrentPath()
			if err := os.Rename(path, fmt.Sprintf("%s/old.%s", away, format)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, nil, 0o640); err != nil {
				t.Fatal(err)
			}
			// The first lands in the renamed file; the sink notices after it.
			for i := 2; i < 6; i++ {
				if err := s.Handle(journalEvent(i, "")); err != nil {
					t.Fatalf("event after the file was replaced: %v", err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			n := 0
			if format == "jsonl" {
				n = checkJSONLFiles(t, dir)
				checkIdxMatches(t, path)
			} else {
				n = countBinaryEntries(t, dir)
			}
			if n != 3 {
				t.Errorf("%d entries on disk, want 3 (events 3 to 5)", n)
			}
		})
	}
}
