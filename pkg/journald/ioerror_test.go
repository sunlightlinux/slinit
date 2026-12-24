package journald

import (
	"fmt"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
)

// A place of the file that every append reads or writes gives an I/O error
// (a seal that is due covers one, say): every event was refused until the
// next rotation, up to a day later.
func TestBinarySinkRotatesOnIOError(t *testing.T) {
	dir := t.TempDir()
	s, err := NewBinarySink(BinarySinkOptions{Dir: dir, MaxSize: 1 << 18})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var bad *journalbin.Writer
	s.appendTo = func(w *journalbin.Writer, e *journal.Event) (uint64, error) {
		if w == bad {
			return 0, fmt.Errorf("write tag: %w", syscall.EIO)
		}
		return w.Append(e)
	}
	if err := s.Handle(journalEvent(0, "")); err != nil {
		t.Fatal(err)
	}
	bad = s.w
	for i := 1; i < 4; i++ {
		if err := s.Handle(journalEvent(i, "")); err != nil {
			t.Fatalf("event %d: %v", i, err)
		}
	}
	// On a disk that is broken for good, not a new file for each event.
	bad = s.w
	for i := range 20 {
		if s.Handle(journalEvent(i, "")) == nil {
			t.Fatal("stored in a file that cannot be written")
		}
	}
	if n := s.Rotations(); n != 1 {
		t.Errorf("%d rotations within a minute, want 1", n)
	}
	s.ioRetryAt = time.Time{}
	if err := s.Handle(journalEvent(4, "")); err != nil {
		t.Errorf("event a minute later: %v", err)
	}
	// Nor one a minute, for a file that has stored nothing.
	s.ioRetryAt = time.Time{}
	s.appendTo = func(*journalbin.Writer, *journal.Event) (uint64, error) { return 0, syscall.EIO }
	for i := range 5 {
		_ = s.Handle(journalEvent(i, ""))
		s.ioRetryAt = time.Time{}
	}
	if n := s.Rotations(); n != 3 {
		t.Errorf("%d rotations on a disk that fails for good, want one more than the 2 before", n)
	}
	s.Close()
	if n := countBinaryEntries(t, dir); n != 5 {
		t.Errorf("%d entries, want 5", n)
	}
}
