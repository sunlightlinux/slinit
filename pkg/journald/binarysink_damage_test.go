package journald

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
)

// Damage under the writer used to refuse every event until the next
// rotation, up to a day later: an append looks each field up in the file,
// and a file cut short, or one whose hash table points at something else,
// fails that for every entry. The file is rotated away and the event goes
// to a new one.
func TestBinarySinkReplacesDamagedFile(t *testing.T) {
	for name, damage := range map[string]func(path string) error{
		"cut short": func(p string) error { return os.Truncate(p, 0) },
		"hash table": func(p string) error {
			f, err := os.OpenFile(p, os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			defer f.Close()
			b := make([]byte, 4096)
			for i := range b {
				b[i] = 0x10 // every bucket names an offset that is no object
			}
			_, err = f.WriteAt(b, journalbin.HeaderSize+journalbin.ObjectHeaderSize)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			rotated := 0
			s, err := NewBinarySink(BinarySinkOptions{Dir: dir, FsyncEvery: 1, MaxSize: 1,
				RotatedHook: func(string, string) { rotated++ }})
			if err != nil {
				t.Fatal(err)
			}
			s.maxSize = 1 << 30 // MaxSize 1 kept the hash table small
			if err := s.Handle(tornSinkEvent(0)); err != nil {
				t.Fatal(err)
			}
			if err := damage(s.CurrentPath()); err != nil {
				t.Fatal(err)
			}
			for i := 1; i < 4; i++ {
				if err := s.Handle(tornSinkEvent(i)); err != nil {
					t.Fatalf("event %d after the damage: %v", i, err)
				}
			}
			cur := s.CurrentPath()
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			r, err := journalbin.OpenReader(cur)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			var got []string
			err = r.Iter(func(e *journal.Event) bool { got = append(got, e.Msg); return true })
			if err != nil || fmt.Sprint(got) != "[event 1 event 2 event 3]" {
				t.Errorf("new file holds %v, %v", got, err)
			}
			if kept, _ := filepath.Glob(filepath.Join(dir, "*.*.journal")); len(kept) != 1 || rotated != 1 {
				t.Errorf("rotated files %v, %d rotations; want one", kept, rotated)
			}
		})
	}
}
