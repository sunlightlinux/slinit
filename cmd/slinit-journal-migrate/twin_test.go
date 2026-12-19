package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journalbin"
)

// The .jsonl.gz of an interrupted compression lies beside its .jsonl:
// the events were migrated twice, or a cut one failed the run.
func TestRunUnfinishedCompression(t *testing.T) {
	line := []byte(`{"ts":1000000000,"msg":"once"}` + "\n")
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write(line)
	w.Close()
	for _, n := range []int{gz.Len(), gz.Len() - 10} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			from, to := t.TempDir(), t.TempDir()
			for name, data := range map[string][]byte{"2026-01-01.jsonl": line, "2026-01-01.jsonl.gz": gz.Bytes()[:n]} {
				if err := os.WriteFile(filepath.Join(from, name), data, 0o640); err != nil {
					t.Fatal(err)
				}
			}
			if err := run(from, to, false, 0); err != nil {
				t.Fatalf("run: %v", err)
			}
			made, _ := filepath.Glob(filepath.Join(to, "*.journal"))
			if len(made) != 1 {
				t.Fatalf("files written: %v", made)
			}
			r, err := journalbin.OpenReader(made[0])
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if offs, err := r.EntryOffsets(); err != nil || len(offs) != 1 {
				t.Errorf("%d entries, %v; want 1", len(offs), err)
			}
		})
	}
}
