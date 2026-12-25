package journald

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

// The bad place is in a file that has stored nothing yet, and only there.
func TestBinarySinkReplacesEmptyFileOnIOError(t *testing.T) {
	dir := t.TempDir()
	s, err := NewBinarySink(BinarySinkOptions{Dir: dir, MaxSize: 1 << 18})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	files := func() []string {
		t.Helper()
		l, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range l {
			names = append(names, e.Name())
		}
		return names
	}
	before := files()
	bad := s.w
	s.appendTo = func(w *journalbin.Writer, e *journal.Event) (uint64, error) {
		if w == bad {
			return 0, fmt.Errorf("write entry: %w", syscall.EIO)
		}
		return w.Append(e)
	}
	for i := range 3 {
		if err := s.Handle(journalEvent(i, "")); err != nil {
			t.Fatalf("event %d: %v", i, err)
		}
	}
	if n := s.Rotations(); n != 0 {
		t.Errorf("%d rotations of a file with nothing in it", n)
	}
	if after := files(); !slices.Equal(after, before) {
		t.Errorf("files %q, want %q as before", after, before)
	}
	s.Close()
	if n := countBinaryEntries(t, dir); n != 3 {
		t.Errorf("%d entries, want 3", n)
	}
}

// If there can be no new file, the old one stays in its place and in use.
func TestBinarySinkKeepsEmptyFileWithoutANewOne(t *testing.T) {
	dir := t.TempDir()
	s, err := NewBinarySink(BinarySinkOptions{Dir: dir, MaxSize: 1 << 18})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	good := s.appendTo
	s.appendTo = func(*journalbin.Writer, *journal.Event) (uint64, error) { return 0, syscall.EIO }
	s.dir = filepath.Join(dir, "gone") // where the new file would be
	if s.Handle(journalEvent(0, "")) == nil {
		t.Fatal("stored in a file that cannot be written")
	}
	s.dir, s.appendTo = dir, good
	if s.w == nil {
		t.Fatal("no writer is left")
	}
	if err := s.Handle(journalEvent(1, "")); err != nil {
		t.Errorf("once the file can be written: %v", err)
	}
	s.Close()
	if n := countBinaryEntries(t, dir); n != 1 {
		t.Errorf("%d entries, want 1", n)
	}
}

// Opening today's file reads its header and tail and marks it as in use:
// a bad place there kept the daemon from storing anything until the next
// UTC day. Not when no file can be written.
func TestBinarySinkOpensPastIOError(t *testing.T) {
	old := newBinaryWriter
	defer func() { newBinaryWriter = old }()
	dir := t.TempDir()
	s, err := NewBinarySink(BinarySinkOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Handle(journalEvent(0, "")); err != nil {
		t.Fatal(err)
	}
	path := s.CurrentPath()
	s.Close()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	broken := true
	newBinaryWriter = func(p string, o journalbin.WriterOptions) (*journalbin.Writer, error) {
		if _, err := os.Stat(p); err == nil || broken {
			return nil, fmt.Errorf("journalbin: read header %s: %w", p, syscall.EIO)
		}
		return old(p, o)
	}
	files := func() []string {
		names, _ := filepath.Glob(filepath.Join(dir, "*"))
		return names
	}
	if _, err := NewBinarySink(BinarySinkOptions{Dir: dir}); !errors.Is(err, syscall.EIO) {
		t.Errorf("a disk that is broken for good: %v", err)
	}
	if got := files(); len(got) != 1 || got[0] != path {
		t.Errorf("files after that: %q", got)
	}
	broken = false
	s, err = NewBinarySink(BinarySinkOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Handle(journalEvent(1, "")); err != nil {
		t.Error(err)
	}
	got := files()
	if len(got) != 2 {
		t.Fatalf("files: %q", got)
	}
	for _, f := range got {
		if f != s.CurrentPath() {
			if kept, _ := os.ReadFile(f); !bytes.Equal(kept, before) {
				t.Errorf("%s is not the file as it was", f)
			}
		}
	}
}
