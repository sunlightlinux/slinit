package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// TestMergeBeforeKeepsDiskStartOnce — PID 1's ring holds the newest
// 4096 events of a boot, and slinit-journald wrote them to disk as
// well. A current-boot query showed only the ring: on a laptop up for
// half an hour `-b 0` began at second 1717, with the kernel's boot
// lines on disk. The disk entries the ring no longer holds come first,
// and an entry in both prints once.
func TestMergeBeforeKeepsDiskStartOnce(t *testing.T) {
	ev := func(i int) *journal.Event {
		return &journal.Event{Ts: int64(1000 + i), Mts: int64(i), BootID: testBoot1, Msg: fmt.Sprintf("m%d", i)}
	}
	var disk, ring []*journal.Event
	for i := 1; i <= 10; i++ {
		disk = append(disk, ev(i))
	}
	for i := 8; i <= 12; i++ {
		ring = append(ring, ev(i))
	}
	got := entries(t, mergeBefore(refsOf(disk), ring))
	var msgs []string
	for _, e := range got {
		msgs = append(msgs, e.Msg)
	}
	want := "m1 m2 m3 m4 m5 m6 m7 m8 m9 m10 m11 m12"
	if strings.Join(msgs, " ") != want {
		t.Fatalf("merged = %q, want %q", strings.Join(msgs, " "), want)
	}
	if got := mergeBefore(nil, ring); len(got) != len(ring) {
		t.Fatalf("no disk entries: got %d, want the ring's %d", len(got), len(ring))
	}
}

// TestCurrentBootFromDiskReadsOnlyThisBoot — the disk adds the current
// boot's entries, filtered as asked, and nothing of the boot before.
func TestCurrentBootFromDiskReadsOnlyThisBoot(t *testing.T) {
	files := writeTwoBootJournal(t, "jsonl")
	idFile := filepath.Join(t.TempDir(), "boot-id")
	if err := os.WriteFile(idFile, []byte(testBoot2+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := currentBootIDPath
	currentBootIDPath = idFile
	t.Cleanup(func() { currentBootIDPath = old })

	refs, err := currentBootFromDisk(options{grep: "msg [0-2]$"}, []string{filepath.Dir(files[0])})
	if err != nil {
		t.Fatal(err)
	}
	got := entries(t, refs)
	var msgs []string
	for _, e := range got {
		msgs = append(msgs, e.Msg)
	}
	if want := "boot2 msg 0|boot2 msg 1|boot2 msg 2"; strings.Join(msgs, "|") != want {
		t.Fatalf("disk entries = %q, want %q", strings.Join(msgs, "|"), want)
	}

	// No boot ID to compare against: the disk adds nothing.
	currentBootIDPath = filepath.Join(t.TempDir(), "missing")
	if got, err := currentBootFromDisk(options{}, []string{filepath.Dir(files[0])}); err != nil || len(got) != 0 {
		t.Fatalf("without a boot ID: %d entries, %v; want none", len(got), err)
	}
}

// TestCurrentBootDiskDirsOnlyForTheSystemJournal — another socket or a
// namespace is not what the system journal directory holds.
func TestCurrentBootDiskDirsOnlyForTheSystemJournal(t *testing.T) {
	if d := currentBootDiskDirs(options{systemMode: true}); len(d) == 0 {
		t.Fatal("system journal: no directories")
	}
	if d := currentBootDiskDirs(options{socketPath: "/tmp/other.sock"}); d != nil {
		t.Fatalf("--socket-path: %q, want none", d)
	}
	if d := currentBootDiskDirs(options{systemMode: true, namespace: "ns"}); d != nil {
		t.Fatalf("--namespace: %q, want none", d)
	}
}

// TestMergeBeforeBinaryJournalMicroseconds — the binary journal keeps
// times to the microsecond and the ring to the nanosecond, so an entry
// read back from disk is not equal to its ring copy to the nanosecond.
// Compared that way, every entry still in the ring printed twice.
func TestMergeBeforeBinaryJournalMicroseconds(t *testing.T) {
	dir := t.TempDir()
	s, err := journald.NewBinarySink(journald.BinarySinkOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour).UnixNano()
	var ring []*journal.Event
	for i := 0; i < 6; i++ {
		e := &journal.Event{Ts: base + int64(i)*1e6 + 123, Mts: int64(i+1)*1e9 + 456, BootID: testBoot1,
			Unit: "a.service", SyslogIdentifier: "a", Msg: fmt.Sprintf("m%d", i), Prio: journal.PriorityInfo}
		if err := s.Handle(e); err != nil {
			t.Fatal(err)
		}
		if i >= 3 {
			c := *e
			ring = append(ring, &c)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	idFile := filepath.Join(t.TempDir(), "boot-id")
	if err := os.WriteFile(idFile, []byte(testBoot1+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := currentBootIDPath
	currentBootIDPath = idFile
	t.Cleanup(func() { currentBootIDPath = old })

	disk, err := currentBootFromDisk(options{}, []string{dir})
	if err != nil || len(disk) != 6 {
		t.Fatalf("disk = %d entries, %v; want 6", len(disk), err)
	}
	var msgs []string
	for _, e := range entries(t, mergeBefore(disk, ring)) {
		msgs = append(msgs, e.Msg)
	}
	if want := "m0 m1 m2 m3 m4 m5"; strings.Join(msgs, " ") != want {
		t.Fatalf("merged = %q, want %q", strings.Join(msgs, " "), want)
	}
}
