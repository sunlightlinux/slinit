package service

import (
	"os"
	"path/filepath"
	"testing"
)

// A time-triggered rotation of a log that got nothing since the last one
// renames an empty file into the rotated set and, with log-max-files, prunes
// a real one to make room: a quiet service loses its history one empty
// rotation at a time.
func TestTimedRotationOfEmptyFileKeepsHistory(t *testing.T) {
	dir := t.TempDir()
	base := "svc.log"
	seedRotated(t, dir, base, 3) // three rotated files with content
	lr, err := NewLogRotator(LogRotatorConfig{
		FilePath: filepath.Join(dir, base), FileUID: -1, FileGID: -1,
		ServiceName: "t", LogLevelMax: -1, MaxFiles: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer lr.Close()
	lr.mu.Lock()
	if err := lr.openFileLocked(); err != nil {
		t.Fatal(err)
	}
	// What the rotateTimer callback does, three intervals with no output.
	for i := 0; i < 3; i++ {
		lr.timedRotateLocked()
	}
	lr.mu.Unlock()
	kept := 0
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if e.Name() == base {
			continue
		}
		if fi, _ := e.Info(); fi.Size() > 0 {
			kept++
		}
	}
	if kept != 3 {
		t.Fatalf("%d of 3 non-empty rotated files left after 3 idle rotations", kept)
	}
}

// Pruning matches "<base>." as a prefix, which is also the start of another
// service's log whose name merely begins with ours.
func TestPruneDoesNotTouchSiblingLog(t *testing.T) {
	dir := t.TempDir()
	sibling := filepath.Join(dir, "app.log") // another service's logfile
	if err := os.WriteFile(sibling, []byte("other service\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lr, err := NewLogRotator(LogRotatorConfig{
		FilePath: filepath.Join(dir, "app"), FileUID: -1, FileGID: -1,
		ServiceName: "t", LogLevelMax: -1, MaxFiles: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer lr.Close()
	lr.mu.Lock()
	lr.cleanOldFilesLocked(0)
	lr.mu.Unlock()
	if _, err := os.Stat(sibling); err != nil {
		t.Fatalf("pruning logfile %q removed %q: %v", "app", "app.log", err)
	}
}
