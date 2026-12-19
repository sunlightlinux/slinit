package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// A machine turned off every day starts a new file each day and rotates
// none, and the limits were applied only after a rotation: its journal
// grew for ever, years past -vacuum-age. They are applied at the start,
// and the file just opened is not one of those pruned.
func TestLimitsAppliedAtStart(t *testing.T) {
	if err := journal.InitIDs("testhost"); err != nil {
		t.Skipf("journal IDs: %v", err)
	}
	for _, sfx := range []string{".journal", ".jsonl"} {
		t.Run(sfx, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now()
			for i, age := range []time.Duration{60, 40, 2, 1} {
				p := filepath.Join(dir, fmt.Sprintf("2020-01-0%d%s", i+1, sfx))
				if err := os.WriteFile(p, []byte("x"), 0o640); err != nil {
					t.Fatal(err)
				}
				mt := now.Add(-age * 24 * time.Hour)
				if err := os.Chtimes(p, mt, mt); err != nil {
					t.Fatal(err)
				}
			}
			f := sinkFactory{
				vacuum:   journald.VacuumOptions{MaxAge: 30 * 24 * time.Hour, MaxFiles: 1, Suffixes: []string{sfx}},
				fileOpts: journald.FileSinkOptions{MaxSize: 1 << 20, MaxAge: time.Hour},
			}
			open := f.binary
			if sfx == ".jsonl" {
				open = f.jsonl
			}
			s, _, err := open(dir)
			if err != nil {
				t.Fatal(err)
			}
			cur := s.(interface{ CurrentPath() string }).CurrentPath()
			left, _ := filepath.Glob(filepath.Join(dir, "*"+sfx))
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			want := []string{filepath.Join(dir, "2020-01-04"+sfx), cur}
			if fmt.Sprint(left) != fmt.Sprint(want) {
				t.Errorf("after the start: %v; want %v", left, want)
			}
		})
	}
}
