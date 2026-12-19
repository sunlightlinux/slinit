package journald

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Vacuum removes journal files of its own directory and nothing else: a
// symlink, a directory or a companion that points outside is not
// followed, and what it points at stays. Every cap is set to remove
// everything it may.
func TestVacuumNeverTouchesFilesOutsideTheDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "journal")
	out := filepath.Join(root, "outside")
	for _, d := range []string{dir, out} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-100 * 24 * time.Hour)
	outFiles := []string{"precious.jsonl", "precious.journal", "precious.jsonl.gz", "precious.jsonl.idx", "precious.journal.idx"}
	for _, n := range outFiles {
		writeFake(t, filepath.Join(out, n), 1000, old)
	}
	inner := filepath.Join(out, "dir.journal")
	os.Mkdir(inner, 0o755)
	writeFake(t, filepath.Join(inner, "keep.jsonl"), 10, old)

	// Links inside the journal directory that point out, by every name a
	// candidate or companion has.
	links := map[string]string{
		"a.jsonl":          "precious.jsonl",
		"b.journal":        "precious.journal",
		"c.jsonl.gz":       "precious.jsonl.gz",
		"d.jsonl":          "precious.jsonl",
		"d.jsonl.idx":      "precious.jsonl.idx",
		"e.journal":        "precious.journal",
		"e.journal.idx":    "precious.journal.idx",
		"f.jsonl":          "precious.jsonl",
		"f.jsonl.gz":       "precious.jsonl.gz",
		"sub.journal":      "dir.journal",
		"abs.jsonl":        filepath.Join(out, "precious.jsonl"),
		"updir.jsonl":      filepath.Join("..", "outside", "precious.jsonl"),
		"dir-escape.jsonl": filepath.Join("..", "outside", "dir.journal", "keep.jsonl"),
	}
	for name, target := range links {
		if !filepath.IsAbs(target) {
			target = filepath.Join("..", "outside", filepath.Base(target))
			if name == "dir-escape.jsonl" {
				target = filepath.Join("..", "outside", "dir.journal", "keep.jsonl")
			}
		}
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	// A directory and a FIFO-free regular file of ours, to see it works.
	writeFake(t, filepath.Join(dir, "mine.jsonl"), 10, old)

	opts := VacuumOptions{MaxFiles: 1, MaxTotalSize: 1, MaxAge: time.Hour, KeepFree: 1 << 62,
		Suffixes: []string{".jsonl", ".jsonl.gz", ".journal"}}
	if _, err := Vacuum(dir, opts); err != nil {
		t.Logf("vacuum: %v", err)
	}
	for _, n := range outFiles {
		if _, err := os.Stat(filepath.Join(out, n)); err != nil {
			t.Errorf("outside file %s is gone: %v", n, err)
		}
	}
	if _, err := os.Stat(filepath.Join(inner, "keep.jsonl")); err != nil {
		t.Errorf("a file below a directory outside is gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "mine.jsonl")); err == nil {
		t.Errorf("the journal's own file was not pruned")
	}
}
