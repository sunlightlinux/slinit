package svcdirwatch

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A services-dir replaced by renaming (the old one moved away, a new one
// moved into its place) kept its watch on the old directory: nothing that
// was done in the new one was seen again.
func TestReplacedDirIsWatched(t *testing.T) {
	old := rewatchInterval
	rewatchInterval = 10 * time.Millisecond
	root := t.TempDir()
	dir := filepath.Join(root, "slinit.d")
	next := filepath.Join(root, "slinit.d.new")
	for _, d := range []string{dir, next} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(dir, "kept"), "x\n")
	writeFile(t, filepath.Join(next, "kept"), "x\n")
	writeFile(t, filepath.Join(next, "new"), "x\n")

	var r recorder
	r.expect(1)
	w, err := New(testLogger{}, r.handler(), Options{DebounceInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	go w.Run()
	t.Cleanup(func() { w.Close(); rewatchInterval = old })
	if err := w.AddDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, dir); err != nil {
		t.Fatal(err)
	}
	r.wait(t, 15*time.Second)
	if got := r.snapshot(); len(got) != 1 || got[0] != "appeared:new" {
		t.Fatalf("after the swap: %v, want [appeared:new]", got)
	}
	// The directory moved away is none of ours any more.
	r.expect(1)
	writeFile(t, filepath.Join(dir+".old", "stray"), "x\n")
	writeFile(t, filepath.Join(dir, "later"), "x\n")
	r.wait(t, 15*time.Second)
	if got := r.snapshot(); len(got) != 2 || got[1] != "appeared:later" {
		t.Fatalf("after a change in the new directory: %v", got)
	}
}
