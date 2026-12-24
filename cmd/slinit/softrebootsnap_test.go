package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
	"github.com/sunlightlinux/slinit/pkg/snapshot"
)

// A snapshot that an earlier generation could not read must not be there
// for the next one when the new one cannot be written.
func TestSoftRebootSnapshotDropsOld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.json")
	logger := logging.New(logging.LevelError)
	set := service.NewServiceSet(logger)
	set.GlobalSetEnv("GEN", "new")
	if err := os.WriteFile(path, []byte(`{"version": 9999, "services": [{"name": "old", "activated": true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// The name of the temporary file is taken: the write fails.
	if err := os.MkdirAll(path+".tmp/x", 0o755); err != nil {
		t.Fatal(err)
	}
	saveSoftRebootSnapshot(path, set, logger)
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the old snapshot is still there (%v)", err)
	}

	if err := os.RemoveAll(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	saveSoftRebootSnapshot(path, set, logger)
	snap, err := snapshot.Read(path)
	if err != nil || len(snap.GlobalEnv) != 1 || snap.GlobalEnv[0] != "GEN=new" {
		t.Errorf("snapshot %+v, %v; want GEN=new", snap, err)
	}
}
