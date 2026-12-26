package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// --verify --directory over a sealed journal passes: the file PID 1 writes
// at the end of a shutdown is one of its files, and was not sealed.
func TestVerifyDirectoryWithShutdownTail(t *testing.T) {
	dir, keyPath := t.TempDir(), filepath.Join(t.TempDir(), "key")
	key, err := journalbin.NewFSSKey(1795260000e6, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := journalbin.SaveFSSKey(keyPath, key); err != nil {
		t.Fatal(err)
	}
	const boot = "33333333333333333333333333333333"
	event := func(n int64) *journal.Event {
		return &journal.Event{BootID: boot, Ts: 1795260900e9 + n*1e9, Mts: n * 1e9, Msg: "m", Unit: "u"}
	}
	sink, err := journald.NewBinarySink(journald.BinarySinkOptions{Dir: dir, BootID: boot, FSSKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.Handle(event(1)); err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	marker := journald.PersistedMarker{BootID: boot, Mts: 1e9, Dir: dir, Format: "binary", FSSKey: keyPath}
	n, err := journald.WriteShutdownTail(marker, []*journal.Event{event(1), event(2)}, boot, "", time.Now())
	if err != nil || n != 1 {
		t.Fatalf("shutdown tail: %d, %v", n, err)
	}
	if err := runVerifyDir(options{directory: dir, fssKeyPath: keyPath}); err != nil {
		t.Error(err)
	}
}
