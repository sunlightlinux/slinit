package persist

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/statefile"
)

// TestPinStoreDisabledIsNoop guards the empty-dir contract every call
// site relies on: with persist-intent unset the store must silently
// swallow every method call so hook sites don't need a "feature on?"
// branch.
func TestPinStoreDisabledIsNoop(t *testing.T) {
	p := NewPinStore("")
	if p.Enabled() {
		t.Fatal("empty-dir store reported Enabled()=true")
	}
	if err := p.Set("svc", IntentPinnedStarted); err != nil {
		t.Errorf("Set on disabled store returned err: %v", err)
	}
	if err := p.Clear("svc"); err != nil {
		t.Errorf("Clear on disabled store returned err: %v", err)
	}
	got, err := p.Load()
	if err != nil {
		t.Errorf("Load on disabled store returned err: %v", err)
	}
	if got != nil {
		t.Errorf("Load on disabled store returned %v, want nil", got)
	}
}

// TestPinStoreRoundTripStarted exercises the write→read cycle for a
// pinned-started intent. After Set, Load must surface the exact
// intent for that service name.
func TestPinStoreRoundTripStarted(t *testing.T) {
	dir := t.TempDir()
	p := NewPinStore(dir)

	if err := p.Set("web", IntentPinnedStarted); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, err := p.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got["web"] != IntentPinnedStarted {
		t.Errorf("got[%q] = %q, want %q", "web", got["web"], IntentPinnedStarted)
	}
}

// TestPinStoreRoundTripStopped covers the parallel path for
// pinned-stopped, which is the more operator-visible case (a service
// held down across reboots).
func TestPinStoreRoundTripStopped(t *testing.T) {
	dir := t.TempDir()
	p := NewPinStore(dir)

	if err := p.Set("db", IntentPinnedStopped); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, err := p.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got["db"] != IntentPinnedStopped {
		t.Errorf("got[%q] = %q, want %q", "db", got["db"], IntentPinnedStopped)
	}
}

// TestPinStoreClear guards the "unpin drops the persisted intent"
// invariant so a subsequent boot doesn't re-apply a pin the operator
// already removed.
func TestPinStoreClear(t *testing.T) {
	dir := t.TempDir()
	p := NewPinStore(dir)

	_ = p.Set("svc", IntentPinnedStopped)
	if err := p.Clear("svc"); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	got, _ := p.Load()
	if _, ok := got["svc"]; ok {
		t.Errorf("Clear left intent behind: %v", got)
	}
	// Second Clear must be idempotent — otherwise `unpin` on a
	// never-pinned service would fail the caller with a spurious
	// "no such file" error.
	if err := p.Clear("svc"); err != nil {
		t.Errorf("second Clear: %v", err)
	}
}

// TestPinStoreRejectsInvalidIntent surfaces programming errors early
// rather than silently persisting a value Load can't parse back.
func TestPinStoreRejectsInvalidIntent(t *testing.T) {
	dir := t.TempDir()
	p := NewPinStore(dir)
	if err := p.Set("svc", "bogus"); err == nil {
		t.Fatal("Set with bogus intent should have errored")
	}
}

// TestPinStoreRejectsPathTraversal guards against a service name
// crafted to escape the store dir (e.g. a compromised config file).
// This isn't a full threat model — ValidateServiceName upstream is
// stricter — but the direct check keeps the store honest on its own.
func TestPinStoreRejectsPathTraversal(t *testing.T) {
	dir := t.TempDir()
	p := NewPinStore(dir)
	for _, bad := range []string{"", ".", "..", "svc/../etc/passwd", "svc\x00null"} {
		if err := p.Set(bad, IntentPinnedStopped); err == nil {
			t.Errorf("Set(%q) should have errored", bad)
		}
	}
}

// TestPinStoreLoadIgnoresCorruptFiles proves the load path is
// resilient: a corrupted file for one service must not gate the
// restore of every other service.
func TestPinStoreLoadIgnoresCorruptFiles(t *testing.T) {
	dir := t.TempDir()
	p := NewPinStore(dir)

	// Good entry.
	if err := p.Set("good", IntentPinnedStopped); err != nil {
		t.Fatalf("seed good: %v", err)
	}
	// Corrupt entry — directly write an unknown value.
	if err := os.WriteFile(filepath.Join(dir, "bad"), []byte("garbage"), 0644); err != nil {
		t.Fatalf("seed bad: %v", err)
	}
	// And what a power cut leaves of a file.
	if err := os.WriteFile(filepath.Join(dir, "empty"), nil, 0644); err != nil {
		t.Fatalf("seed empty: %v", err)
	}
	// A name can hold anything a file's can.
	if err := os.WriteFile(filepath.Join(dir, "new\nline"), nil, 0644); err != nil {
		t.Fatalf("seed new line: %v", err)
	}
	got, bad := p.Load()
	want := []string{`the pin of "bad" is lost: its file holds "garbage"`,
		`the pin of "empty" is lost: its file holds ""`, `the pin of "new\nline" is lost: its file holds ""`}
	if len(bad) != len(want) {
		t.Fatalf("Load reports %q, want one error for each of %q", bad, want)
	}
	for i, err := range bad {
		if err.Error() != want[i] {
			t.Errorf("Load reports %q, want %q", err, want[i])
		}
	}
	if got["good"] != IntentPinnedStopped {
		t.Errorf("good service intent missing: %v", got)
	}
	if _, ok := got["bad"]; ok {
		t.Errorf("corrupt entry should have been skipped, got: %v", got["bad"])
	}
}

// Set must make the intent durable: the temp file is fsynced before the
// rename, else a power cut can leave the renamed file empty and Load
// drops the pin; and the directory after it, else the rename itself
// can be lost.
func TestPinStoreSetSyncsBeforeAndAfterRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db")

	type call struct {
		name        string
		finalExists bool
	}
	var calls []call
	t.Cleanup(statefile.SetSyncHook(func(f *os.File) error {
		_, err := os.Stat(path)
		calls = append(calls, call{f.Name(), err == nil})
		return f.Sync()
	}))

	if err := NewPinStore(dir).Set("db", IntentPinnedStopped); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("fsync calls = %+v, want the temp file then the directory", calls)
	}
	if tmp := filepath.Join(dir, ".db.tmp"); calls[0].name != tmp || calls[0].finalExists {
		t.Errorf("first fsync = %+v, want %s before the rename", calls[0], tmp)
	}
	if calls[1].name != dir || !calls[1].finalExists {
		t.Errorf("second fsync = %+v, want %s after the rename", calls[1], dir)
	}
}

// A service whose name ends in ".tmp" is a valid name, but Load skipped
// every "*.tmp" entry as Set's temp file, so its pin was lost at boot.
// Set's own temp file must still be skipped.
func TestPinStoreLoadKeepsDotTmpServiceName(t *testing.T) {
	dir := t.TempDir()
	p := NewPinStore(dir)
	if err := p.Set("backup.tmp", IntentPinnedStopped); err != nil {
		t.Fatalf("Set: %v", err)
	}
	// A temp file a crash left behind between write and rename.
	if err := os.WriteFile(filepath.Join(dir, ".db.tmp"), []byte(IntentPinnedStarted+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err := p.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got["backup.tmp"] != IntentPinnedStopped {
		t.Errorf("pin of backup.tmp = %q, want %q", got["backup.tmp"], IntentPinnedStopped)
	}
	if len(got) != 1 {
		t.Errorf("Load = %v, want only backup.tmp (a temp file is not a pin)", got)
	}
}

// A FIFO or a link in the intent directory is not a pin. Load read
// every entry with os.ReadFile, which waits for a writer to open a
// FIFO: boot replays the pins before anything starts.
func TestLoadSkipsFifoAndSymlink(t *testing.T) {
	dir := t.TempDir()
	p := NewPinStore(dir)
	if err := p.Set("web", IntentPinnedStopped); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A link to a good pin file is not followed either.
	if err := os.Symlink(filepath.Join(dir, "web"), filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	type result struct {
		got map[string]string
		err []error
	}
	done := make(chan result, 1)
	go func() {
		got, err := p.Load()
		done <- result{got, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		if len(r.got) != 1 || r.got["web"] != IntentPinnedStopped {
			t.Errorf("Load = %v, want only web", r.got)
		}
	case <-time.After(5 * time.Second):
		// Let the blocked open finish so the goroutine ends.
		if f, err := os.OpenFile(filepath.Join(dir, "fifo"), os.O_RDWR, 0); err == nil {
			f.Close()
		}
		t.Fatal("Load blocked on a FIFO in the intent directory")
	}
}

// An unpin must be durable as a pin is: without the fsync of the directory
// a power cut brings the file, and the pin, back.
func TestPinStoreClearSyncsTheDirectory(t *testing.T) {
	dir := t.TempDir()
	p := NewPinStore(dir)
	if err := p.Set("db", IntentPinnedStopped); err != nil {
		t.Fatal(err)
	}
	var synced []string
	t.Cleanup(statefile.SetSyncHook(func(f *os.File) error {
		if _, err := os.Lstat(filepath.Join(dir, "db")); !os.IsNotExist(err) {
			t.Errorf("synced before the removal: %v", err)
		}
		synced = append(synced, f.Name())
		return f.Sync()
	}))
	if err := p.Clear("db"); err != nil {
		t.Fatal(err)
	}
	if len(synced) != 1 || synced[0] != dir {
		t.Errorf("synced %q, want the directory %s", synced, dir)
	}
	// Nothing removed, nothing to sync.
	if err := p.Clear("db"); err != nil || len(synced) != 1 {
		t.Errorf("Clear of no pin: %v, synced %q", err, synced)
	}
}

// What is at the temporary name is replaced, not opened: a FIFO there held
// the client's request for good, and a link was written through.
func TestPinStoreSetReplacesWhatIsAtTheTempName(t *testing.T) {
	dir := t.TempDir()
	p := NewPinStore(dir)
	tmp := filepath.Join(dir, ".db.tmp")
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, plant := range map[string]func() error{
		"link": func() error { return os.Symlink(victim, tmp) },
		"fifo": func() error { return syscall.Mkfifo(tmp, 0o600) },
		"file": func() error { return os.WriteFile(tmp, []byte("pinned-started, cut sh"), 0o644) },
	} {
		if err := plant(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- p.Set("db", IntentPinnedStopped) }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: Set: %v", name, err)
			}
		case <-time.After(10 * time.Second):
			if f, err := os.OpenFile(tmp, os.O_RDWR, 0); err == nil {
				f.Close() // lets the open finish
			}
			t.Fatalf("%s: Set does not return", name)
		}
		if got, err := p.Load(); err != nil || got["db"] != IntentPinnedStopped {
			t.Errorf("%s: Load = %v, %v", name, got, err)
		}
		if b, _ := os.ReadFile(victim); string(b) != "keep" {
			t.Fatalf("%s: written through the link: %q", name, b)
		}
	}
}
