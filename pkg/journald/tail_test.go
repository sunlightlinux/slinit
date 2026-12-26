package journald

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
)

func TestPersistedMarkerRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "persisted")
	want := PersistedMarker{BootID: "abcd", Mts: 12345, Dir: "/var/log/slinit-journal", Format: "binary"}
	if err := WritePersistedMarker(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadPersistedMarker(path)
	if err != nil || got != want {
		t.Fatalf("read %+v, %v; want %+v", got, err, want)
	}
	if _, err := ReadPersistedMarker(filepath.Join(t.TempDir(), "missing")); !os.IsNotExist(err) {
		t.Errorf("missing marker: err = %v, want not-exist", err)
	}
}

func tailEvents(boot string) []*journal.Event {
	var evs []*journal.Event
	for i := int64(1); i <= 6; i++ {
		evs = append(evs, &journal.Event{BootID: boot, Mts: i * 1e9, Ts: 1795260900e9 + i*1e9,
			Msg: "m" + string(rune('0'+i)), Unit: "u"})
	}
	evs = append(evs, &journal.Event{BootID: "otherboot", Mts: 9e9, Ts: 1, Msg: "other", Unit: "u"})
	return evs
}

// Only this boot's events after the marker go to disk, into a file of
// PID 1's own that the journal readers pick up beside journald's.
func TestWriteShutdownTailBinary(t *testing.T) {
	dir := t.TempDir()
	m := PersistedMarker{BootID: "b1", Mts: 4e9, Dir: dir, Format: "binary"}
	n, err := WriteShutdownTail(m, tailEvents("b1"), "b1", "mach", time.Unix(1795261000, 0))
	if err != nil || n != 2 {
		t.Fatalf("wrote %d, %v; want 2 (m5, m6)", n, err)
	}
	mr, err := journalbin.OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer mr.Close()
	var msgs []string
	mr.Iter(func(e *journal.Event) bool { msgs = append(msgs, e.Msg); return true })
	if strings.Join(msgs, ",") != "m5,m6" {
		t.Errorf("persisted %v, want m5, m6", msgs)
	}
}

func TestWriteShutdownTailJSONL(t *testing.T) {
	dir := t.TempDir()
	m := PersistedMarker{BootID: "b1", Mts: 5e9, Dir: dir, Format: "jsonl"}
	if n, err := WriteShutdownTail(m, tailEvents("b1"), "b1", "mach", time.Now()); err != nil || n != 1 {
		t.Fatalf("wrote %d, %v; want 1", n, err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "shutdown-*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	data, _ := os.ReadFile(files[0])
	if !strings.Contains(string(data), `"m6"`) || strings.Contains(string(data), `"m5"`) {
		t.Errorf("jsonl tail = %s", data)
	}
}

// A marker from another boot, or nothing newer than it, writes nothing:
// journald never persisted this boot, or persisted all of it.
func TestWriteShutdownTailNothing(t *testing.T) {
	dir := t.TempDir()
	for _, m := range []PersistedMarker{
		{BootID: "oldboot", Mts: 0, Dir: dir, Format: "binary"},
		{BootID: "b1", Mts: 6e9, Dir: dir, Format: "binary"},
	} {
		if n, err := WriteShutdownTail(m, tailEvents("b1"), "b1", "mach", time.Now()); err != nil || n != 0 {
			t.Errorf("marker %+v: wrote %d, %v; want nothing", m, n, err)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("files created: %v", entries)
	}
}

// The rest of a shutdown is sealed as journald's own files are, so that a
// verify of the directory passes, and an altered one is told.
func TestWriteShutdownTailSealed(t *testing.T) {
	dir := t.TempDir()
	key, err := journalbin.NewFSSKey(1795260000e6, 0)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "key")
	if err := journalbin.SaveFSSKey(keyPath, key); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "persisted")
	want := PersistedMarker{BootID: "b1", Mts: 1e9, Dir: dir, Format: "binary", FSSKey: keyPath, TagEvery: 2}
	if err := WritePersistedMarker(marker, want); err != nil {
		t.Fatal(err)
	}
	m, err := ReadPersistedMarker(marker)
	if err != nil || m != want {
		t.Fatalf("read %+v, %v; want %+v", m, err, want)
	}
	if n, err := WriteShutdownTail(m, tailEvents("b1"), "b1", "mach", time.Unix(1795261000, 0)); err != nil || n != 5 {
		t.Fatalf("wrote %d, %v; want 5", n, err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "shutdown-*.journal"))
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	res, err := journalbin.Verify(files[0], key)
	if err != nil || !res.OK() || res.EntriesSealed != 5 || res.TagsChecked != 3 || res.UnsealedTailBytes != 0 {
		t.Fatalf("verify: %+v, %v; want 5 entries under 3 seals", res, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	altered := strings.Replace(string(data), "MESSAGE=m4", "MESSAGE=x4", 1)
	if altered == string(data) {
		t.Fatal("the message is not in the file")
	}
	if err := os.WriteFile(files[0], []byte(altered), 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := journalbin.Verify(files[0], key); err == nil && res.OK() {
		t.Error("an altered file verifies")
	}
}

// Without the key the events are worth more than the seal: they are
// written, and the caller is told.
func TestWriteShutdownTailKeyMissing(t *testing.T) {
	dir := t.TempDir()
	m := PersistedMarker{BootID: "b1", Mts: 4e9, Dir: dir, Format: "binary", FSSKey: filepath.Join(dir, "no-key")}
	n, err := WriteShutdownTail(m, tailEvents("b1"), "b1", "mach", time.Unix(1795261000, 0))
	if n != 2 || err == nil || !strings.Contains(err.Error(), "not sealed") {
		t.Fatalf("wrote %d, %v; want 2 and that they are not sealed", n, err)
	}
}

// A file begun before sealing was turned on is rotated: sealed on, its
// header still said unsealed and no verify could pass until the next day,
// and its first seal would have covered what nothing had protected.
func TestBinarySinkSealingTurnedOn(t *testing.T) {
	dir := t.TempDir()
	key, err := journalbin.NewFSSKey(1795260000e6, 0)
	if err != nil {
		t.Fatal(err)
	}
	store := func(key *journalbin.FSSKey, ev *journal.Event) string {
		t.Helper()
		s, err := NewBinarySink(BinarySinkOptions{Dir: dir, FSSKey: key})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Handle(ev); err != nil {
			t.Fatal(err)
		}
		path := s.CurrentPath()
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	evs := tailEvents("b1")
	store(nil, evs[0])
	for i := 1; i <= 2; i++ { // the second goes on in the first one's file
		path := store(key, evs[i])
		res, err := journalbin.Verify(path, key)
		if err != nil || !res.OK() {
			t.Fatalf("event %d: verify of %s: %+v, %v", i, path, res, err)
		}
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.journal"))
	mr, err := journalbin.OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer mr.Close()
	n := 0
	mr.Iter(func(*journal.Event) bool { n++; return true })
	if n != 3 || len(files) < 2 {
		t.Errorf("%d events in %v; want 3, the first in a file of its own", n, files)
	}
}
