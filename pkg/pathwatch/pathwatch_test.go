package pathwatch

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// nullLogger drops all output.
type nullLogger struct{}

func (nullLogger) Info(string, ...interface{})  {}
func (nullLogger) Warn(string, ...interface{})  {}
func (nullLogger) Error(string, ...interface{}) {}

// testLogger captures Error messages so tests can inspect them.
type testLogger struct{ t *testing.T }

func (l testLogger) Info(f string, a ...interface{})  { l.t.Logf("INFO: "+f, a...) }
func (l testLogger) Warn(f string, a ...interface{})  { l.t.Logf("WARN: "+f, a...) }
func (l testLogger) Error(f string, a ...interface{}) { l.t.Logf("ERROR: "+f, a...) }

// newWatcher creates a Watcher running in the background and arranges
// Close on test cleanup.
func newWatcher(t *testing.T) *Watcher {
	t.Helper()
	w, err := New(testLogger{t})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	go w.Run()
	t.Cleanup(func() { w.Close() })
	return w
}

// waitFire returns true if the counter reaches the expected value within
// timeout. The watcher dispatches events via Run goroutine so callers
// must poll the side-effect.
func waitFire(t *testing.T, fired *atomic.Int32, want int32, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fired.Load() >= want {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// add registers one spec, as a service with one start-on-path-* stanza.
func add(t *testing.T, w *Watcher, path string, trig Trigger, fn func()) *Registration {
	t.Helper()
	r, err := w.Register("test", []Spec{{Path: path, Trigger: trig}}, func(Spec) { fn() })
	if err != nil {
		t.Fatalf("Register %s %s: %v", trig, path, err)
	}
	return r
}

func TestRegisterRejectsRelativePath(t *testing.T) {
	w := newWatcher(t)
	if _, err := w.Register("t", []Spec{{"relative/path", TriggerExists}}, func(Spec) {}); err == nil {
		t.Fatal("expected error for relative path")
	}
	// One bad spec rejects the registration: nothing is watched.
	if _, err := w.Register("t", []Spec{{"/tmp", TriggerExists}, {"rel", TriggerExists}}, func(Spec) {}); err == nil {
		t.Fatal("expected error for a relative path among absolute ones")
	}
}

func TestRegisterRejectsInvalidTrigger(t *testing.T) {
	w := newWatcher(t)
	if _, err := w.Register("t", []Spec{{"/tmp", Trigger(99)}}, func(Spec) {}); err == nil {
		t.Fatal("expected error for invalid trigger")
	}
	if _, err := w.Register("t", nil, func(Spec) {}); err == nil {
		t.Fatal("expected error for no spec")
	}
}

func TestExistsImmediateFire(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "marker")
	if err := os.WriteFile(path, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	add(t, w, path, TriggerExists, func() { fired.Add(1) })
	if fired.Load() != 1 {
		t.Errorf("expected immediate fire, got %d", fired.Load())
	}
}

func TestExistsFiresOnAppear(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "marker")
	var fired atomic.Int32
	add(t, w, path, TriggerExists, func() { fired.Add(1) })
	if fired.Load() != 0 {
		t.Fatalf("fired prematurely: %d", fired.Load())
	}
	if err := os.WriteFile(path, []byte("y"), 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &fired, 1, 2*time.Second) {
		t.Errorf("did not fire on appearance, fired=%d", fired.Load())
	}
}

func TestExistsIgnoresOtherFiles(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "want")
	other := filepath.Join(dir, "other")
	var fired atomic.Int32
	add(t, w, target, TriggerExists, func() { fired.Add(1) })
	// Touching an unrelated sibling must not fire.
	if err := os.WriteFile(other, []byte("z"), 0644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if fired.Load() != 0 {
		t.Errorf("fired on unrelated file: %d", fired.Load())
	}
}

func TestChangedFiresOnCloseWrite(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	add(t, w, path, TriggerChanged, func() { fired.Add(1) })
	if err := os.WriteFile(path, []byte("b"), 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &fired, 1, 2*time.Second) {
		t.Errorf("did not fire on close-write, fired=%d", fired.Load())
	}
}

// A change of the metadata fires, as IN_ATTRIB does in systemd: of a file,
// of a directory and of an entry of it. Reading does not, and a change made
// while the service runs is not told at the re-arm, so a job that touches
// its own path is not run again for it.
func TestChangedFiresOnAttributes(t *testing.T) {
	stamp := time.Unix(1, 0)
	for _, trig := range []Trigger{TriggerChanged, TriggerModified} {
		for name, change := range map[string]func(dir, file string) (watched string, err error){
			"touch":          func(_, f string) (string, error) { return f, os.Chtimes(f, stamp, stamp) },
			"chmod":          func(_, f string) (string, error) { return f, os.Chmod(f, 0o600) },
			"chmod dir":      func(d, _ string) (string, error) { return d, os.Chmod(d, 0o700) },
			"touch an entry": func(d, f string) (string, error) { return d, os.Chtimes(f, stamp, stamp) },
		} {
			t.Run(trig.String()+"/"+name, func(t *testing.T) {
				w := newWatcher(t)
				dir := t.TempDir()
				file := filepath.Join(dir, "f")
				if err := os.WriteFile(file, []byte("a"), 0o644); err != nil {
					t.Fatal(err)
				}
				watched, err := change(dir, file)
				if err != nil {
					t.Fatal(err)
				}
				// The marker's fire comes after any the read caused.
				marker := filepath.Join(t.TempDir(), "marker")
				var fired, seen atomic.Int32
				r := add(t, w, watched, trig, func() { fired.Add(1) })
				add(t, w, marker, TriggerExists, func() { seen.Add(1) })
				if _, err := os.ReadFile(file); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(marker, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				if !waitFire(t, &seen, 1, 10*time.Second) || fired.Load() != 0 {
					t.Fatalf("marker %d, fired %d after a read, want 1 and 0", seen.Load(), fired.Load())
				}
				if _, err := change(dir, file); err != nil {
					t.Fatal(err)
				}
				if !waitFire(t, &fired, 1, 10*time.Second) {
					t.Fatal("did not fire")
				}
				if _, err := change(dir, file); err != nil {
					t.Fatal(err)
				}
				r.Rearm()
				marker2 := marker + "2"
				add(t, w, marker2, TriggerExists, func() { seen.Add(1) })
				if err := os.WriteFile(marker2, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				if !waitFire(t, &seen, 2, 10*time.Second) || fired.Load() != 1 {
					t.Errorf("marker %d, fired %d: a change made while it ran fired the re-armed path", seen.Load(), fired.Load())
				}
			})
		}
	}
}

// TestChangedWaitsForMissingPath: a changed/modified path missing at
// registration was refused ("requires existing path") and the service
// never watched it. As in systemd, its appearance is a change: it fires,
// and once re-armed, writes to it fire.
func TestChangedWaitsForMissingPath(t *testing.T) {
	for _, trig := range []Trigger{TriggerChanged, TriggerModified} {
		t.Run(trig.String(), func(t *testing.T) {
			w := newWatcher(t)
			path := filepath.Join(t.TempDir(), "nope")
			var fired atomic.Int32
			r := add(t, w, path, trig, func() { fired.Add(1) })
			if fired.Load() != 0 {
				t.Fatal("fired on a missing path")
			}
			if err := os.WriteFile(path, []byte("a"), 0644); err != nil {
				t.Fatal(err)
			}
			if !waitFire(t, &fired, 1, 2*time.Second) {
				t.Fatal("did not fire when the path appeared")
			}
			// Let Run read the write's IN_CLOSE_WRITE while fired: an
			// event queued before Rearm fires after it.
			time.Sleep(100 * time.Millisecond)
			r.Rearm()
			if fired.Load() != 1 {
				t.Fatal("Rearm fired on a path that only exists")
			}
			if err := os.WriteFile(path, []byte("b"), 0644); err != nil {
				t.Fatal(err)
			}
			if !waitFire(t, &fired, 2, 2*time.Second) {
				t.Fatal("did not fire on a write after Rearm")
			}
		})
	}
}

func TestModifiedFiresOnWrite(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "log")
	if err := os.WriteFile(path, []byte(""), 0644); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	add(t, w, path, TriggerModified, func() { fired.Add(1) })
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	// IN_MODIFY fires on write before close.
	if !waitFire(t, &fired, 1, 2*time.Second) {
		f.Close()
		t.Errorf("did not fire on write, fired=%d", fired.Load())
		return
	}
	f.Close()
}

func TestDirNotEmptyImmediateWhenPopulated(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x"), []byte(""), 0644); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	add(t, w, dir, TriggerDirNotEmpty, func() { fired.Add(1) })
	if fired.Load() != 1 {
		t.Errorf("expected immediate fire, got %d", fired.Load())
	}
}

func TestDirNotEmptyFiresOnFirstEntry(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	var fired atomic.Int32
	add(t, w, dir, TriggerDirNotEmpty, func() { fired.Add(1) })
	if fired.Load() != 0 {
		t.Fatalf("fired prematurely: %d", fired.Load())
	}
	if err := os.WriteFile(filepath.Join(dir, "drop"), []byte(""), 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &fired, 1, 2*time.Second) {
		t.Errorf("did not fire on first entry, fired=%d", fired.Load())
	}
}

// TestDirNotEmptyOnFileWaits: a file where the directory belongs does
// not fire, and is waited on: replaced by a populated directory, it
// fires.
func TestDirNotEmptyOnFileWaits(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte(""), 0644); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	add(t, w, path, TriggerDirNotEmpty, func() { fired.Add(1) })
	if fired.Load() != 0 {
		t.Fatal("fired on a file")
	}
	if specLost(w) {
		t.Fatal("a file in place of the directory left the spec polling")
	}
	staged := filepath.Join(dir, "staged")
	if err := os.Mkdir(staged, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, "job"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, path); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &fired, 1, 2*time.Second) {
		t.Fatal("did not fire when the file was replaced by a populated directory")
	}
}

func TestOneShotIgnoresSubsequentEvents(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	add(t, w, path, TriggerModified, func() { fired.Add(1) })
	for i := 0; i < 3; i++ {
		if err := os.WriteFile(path, []byte("b"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if got := fired.Load(); got != 1 {
		t.Errorf("expected exactly one fire, got %d", got)
	}
}

func TestRearmFiresAgain(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	rp := add(t, w, path, TriggerModified, func() { fired.Add(1) })
	if err := os.WriteFile(path, []byte("b"), 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &fired, 1, 2*time.Second) {
		t.Fatalf("did not fire initially")
	}

	rp.Rearm()
	if err := os.WriteFile(path, []byte("c"), 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &fired, 2, 2*time.Second) {
		t.Errorf("did not fire after rearm, fired=%d", fired.Load())
	}
}

func TestRearmExistsRefiresImmediatelyIfStillThere(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "m")
	if err := os.WriteFile(path, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	rp := add(t, w, path, TriggerExists, func() { fired.Add(1) })
	if fired.Load() != 1 {
		t.Fatalf("first fire expected, got %d", fired.Load())
	}
	rp.Rearm()
	if fired.Load() != 2 {
		t.Errorf("expected re-fire on Rearm while path exists, got %d", fired.Load())
	}
}

func TestRemoveStopsFiring(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	rp := add(t, w, path, TriggerModified, func() { fired.Add(1) })
	rp.Remove()
	if err := os.WriteFile(path, []byte("b"), 0644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if fired.Load() != 0 {
		t.Errorf("fired after Remove: %d", fired.Load())
	}
}

// TestTwoServicesOnePath: watches were keyed by path, so a second
// service naming a path another one watched got "already registered"
// and no watch. Both fire now, and removing one leaves the other's
// watch in place, the inotify watch they share included.
func TestTwoServicesOnePath(t *testing.T) {
	w := newWatcher(t)
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte(""), 0644); err != nil {
		t.Fatal(err)
	}
	var one, two atomic.Int32
	r1 := add(t, w, path, TriggerModified, func() { one.Add(1) })
	r2 := add(t, w, path, TriggerModified, func() { two.Add(1) })
	if err := os.WriteFile(path, []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &one, 1, 2*time.Second) || !waitFire(t, &two, 1, 2*time.Second) {
		t.Fatalf("fired %d and %d, want both", one.Load(), two.Load())
	}
	r1.Remove()
	r1.Rearm() // after Remove: a no-op
	r2.Rearm()
	if err := os.WriteFile(path, []byte("b"), 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &two, 2, 2*time.Second) {
		t.Fatal("removing one service dropped the other's watch")
	}
	time.Sleep(100 * time.Millisecond)
	if one.Load() != 1 {
		t.Fatalf("a removed registration fired: %d", one.Load())
	}
	r2.Remove()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.byWd) != 0 || len(w.regs) != 0 {
		t.Fatalf("after removing both: %d watches, %d registrations left", len(w.byWd), len(w.regs))
	}
}

func TestTriggerStringForLogs(t *testing.T) {
	cases := []struct {
		tr   Trigger
		want string
	}{
		{TriggerExists, "start-on-path-exists"},
		{TriggerChanged, "start-on-path-changed"},
		{TriggerModified, "start-on-path-modified"},
		{TriggerDirNotEmpty, "start-on-directory-not-empty"},
		{TriggerNone, "none"},
	}
	for _, c := range cases {
		if got := c.tr.String(); got != c.want {
			t.Errorf("%d: got %q want %q", c.tr, got, c.want)
		}
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	w, err := New(nullLogger{})
	if err != nil {
		t.Fatal(err)
	}
	go w.Run()
	w.Close()
	w.Close() // must not panic
}

// TestTwoTriggersInOneDirectory: inotify gives one watch descriptor
// per inode, so two triggers watching the same directory share a wd.
// byWd kept only the last entry, so the first trigger never fired, and
// removing either one dropped the watch the other still needed.
func TestTwoTriggersInOneDirectory(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	var firedA, firedB atomic.Int32
	ra := add(t, w, a, TriggerExists, func() { firedA.Add(1) })
	rb := add(t, w, b, TriggerExists, func() { firedB.Add(1) })
	if err := os.WriteFile(a, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &firedA, 1, 2*time.Second) {
		t.Errorf("first trigger in the directory did not fire")
	}

	// Remove b: a's re-armed watch on the same directory must survive.
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	ra.Rearm()
	rb.Remove()
	if err := os.WriteFile(a, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &firedA, 2, 2*time.Second) {
		t.Errorf("removing one trigger dropped the other's watch")
	}
	if firedB.Load() != 0 {
		t.Errorf("removed trigger fired")
	}
}

// TestTwoTriggersOneDirectoryMasks: a second watch on the same inode
// replaced the first one's mask, so a directory-changed trigger lost
// IN_DELETE once a path-exists trigger shared its directory.
func TestTwoTriggersOneDirectoryMasks(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	var changed, exists atomic.Int32
	add(t, w, dir, TriggerChanged, func() { changed.Add(1) })
	add(t, w, filepath.Join(dir, "later"), TriggerExists, func() { exists.Add(1) })
	if err := os.Remove(victim); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &changed, 1, 2*time.Second) {
		t.Errorf("directory trigger missed IN_DELETE after a second watch on the same inode")
	}
}

// replaceFile writes data to path the way editors and package managers
// do: a temporary file renamed over it.
func replaceFile(t *testing.T, path, data string) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// TestChangedFiresOnRenameOver: the watch sat on the file's inode, so
// a file replaced by rename produced only IN_DELETE_SELF/IN_IGNORED on
// the old inode — no fire, and the IGNORED cleared the watch, so the
// trigger was dead from then on, Rearm or not.
func TestChangedFiresOnRenameOver(t *testing.T) {
	for _, trig := range []Trigger{TriggerChanged, TriggerModified} {
		t.Run(trig.String(), func(t *testing.T) {
			w := newWatcher(t)
			path := filepath.Join(t.TempDir(), "config")
			if err := os.WriteFile(path, []byte("a"), 0644); err != nil {
				t.Fatal(err)
			}
			var fired atomic.Int32
			rp := add(t, w, path, trig, func() { fired.Add(1) })
			replaceFile(t, path, "b")
			if !waitFire(t, &fired, 1, 2*time.Second) {
				t.Fatalf("did not fire on rename-over")
			}
			rp.Rearm()
			replaceFile(t, path, "c")
			if !waitFire(t, &fired, 2, 2*time.Second) {
				t.Fatalf("did not fire on a second rename-over after Rearm")
			}
			rp.Rearm()
			if err := os.WriteFile(path, []byte("d"), 0644); err != nil {
				t.Fatal(err)
			}
			if !waitFire(t, &fired, 3, 2*time.Second) {
				t.Fatalf("did not fire on an in-place write to the replacement")
			}
			// A sibling's changes are not the watched file's.
			rp.Rearm()
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), "other"), []byte("x"), 0644); err != nil {
				t.Fatal(err)
			}
			time.Sleep(200 * time.Millisecond)
			if n := fired.Load(); n != 3 {
				t.Errorf("fired on a sibling file: %d", n)
			}
		})
	}
}

// TestFileTriggerIgnoresSiblingWrites: a changed/modified trigger on a
// file watched its directory for writes, so every write by any process
// to any file in that directory (/var/log, /run) woke PID 1's inotify
// loop, only to be filtered out by name. Writes to a sibling must not
// queue an event at all; the watcher is not run, so whatever the kernel
// queued is still there to see. Before the fix the inotify fd was
// readable after the sibling writes, for both triggers.
func TestFileTriggerIgnoresSiblingWrites(t *testing.T) {
	for _, trig := range []Trigger{TriggerChanged, TriggerModified} {
		t.Run(trig.String(), func(t *testing.T) {
			w, err := New(testLogger{t})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			t.Cleanup(func() { unix.Close(w.fd) })
			dir := t.TempDir()
			path, sibling := filepath.Join(dir, "config"), filepath.Join(dir, "busy.log")
			for _, f := range []string{path, sibling} {
				if err := os.WriteFile(f, []byte("a"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			add(t, w, path, trig, func() {})
			queued := func() bool {
				fds := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}}
				n, _ := unix.Poll(fds, 100)
				return n > 0
			}

			f, err := os.OpenFile(sibling, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 100; i++ {
				f.WriteString("line\n")
			}
			f.Close()
			if queued() {
				t.Errorf("writes to a sibling file queued inotify events")
			}

			// The harness can still see one: a write to the file itself.
			if err := os.WriteFile(path, []byte("b"), 0644); err != nil {
				t.Fatal(err)
			}
			if !queued() {
				t.Errorf("a write to the watched file queued no event")
			}
		})
	}
}

// TestFileTriggerSharesDirectoryWithExists: a changed trigger's
// directory watch shares its wd with a path-exists trigger in the same
// directory; each fires on its own name, and removing the exists
// trigger leaves the changed trigger's directory watch in place.
func TestFileTriggerSharesDirectoryWithExists(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	path, later := filepath.Join(dir, "config"), filepath.Join(dir, "later")
	if err := os.WriteFile(path, []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	var changed, exists atomic.Int32
	add(t, w, path, TriggerChanged, func() { changed.Add(1) })
	rl := add(t, w, later, TriggerExists, func() { exists.Add(1) })
	if err := os.WriteFile(later, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &exists, 1, 2*time.Second) {
		t.Errorf("exists trigger sharing the directory did not fire")
	}
	if changed.Load() != 0 {
		t.Errorf("changed trigger fired on another name")
	}
	rl.Remove()
	replaceFile(t, path, "b")
	if !waitFire(t, &changed, 1, 2*time.Second) {
		t.Errorf("removing the exists trigger dropped the changed trigger's directory watch")
	}
}

// TestCloseWakesRun: Run sleeps in poll with no timeout and Close wakes
// it through an eventfd, then closes the fds once Run has returned. Run
// used to poll every 200ms only to notice Close (five wakeups a second in
// an idle PID 1), and Close closed the inotify fd under it, so Close took
// up to 200ms and Run could poll a reused fd number.
func TestCloseWakesRun(t *testing.T) {
	const n, limit = 10, 150 * time.Millisecond
	closeAll := func() time.Duration {
		var ws []*Watcher
		for i := 0; i < n; i++ {
			w, err := New(nullLogger{})
			if err != nil {
				t.Fatal(err)
			}
			go w.Run()
			ws = append(ws, w)
		}
		// Let every Run reach its poll.
		time.Sleep(50 * time.Millisecond)
		start := time.Now()
		for _, w := range ws {
			w.Close()
			select {
			case <-w.done:
			default:
				t.Fatal("Close returned before Run exited")
			}
		}
		return time.Since(start)
	}
	// A loaded machine can be slow to run ten goroutines in turn, so
	// the time is measured again. Closes that wait for a poll to run
	// out are slow every time.
	d := closeAll()
	for try := 1; try < 5 && d > limit; try++ {
		d = min(d, closeAll())
	}
	if d > limit {
		t.Errorf("%d Closes took %v at best; Close did not wake Run", n, d)
	}
}

// TestExistsSurvivesParentRecreate: removing the watched directory makes
// the kernel drop the watch (IN_IGNORED). The entry was left with no
// watch and no log, and never fired again even once the directory and
// the file were back. Run now re-arms it.
func TestExistsSurvivesParentRecreate(t *testing.T) {
	w := newWatcher(t)
	sub := filepath.Join(t.TempDir(), "sub")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	add(t, w, filepath.Join(sub, "marker"), TriggerExists, func() { fired.Add(1) })
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // let Run see IN_IGNORED
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "marker"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &fired, 1, 3*time.Second) {
		t.Fatal("exists trigger did not fire after its directory was recreated")
	}
}

// TestDirNotEmptySurvivesRecreate: as above for the watched directory
// itself, recreated empty and filled afterwards, so the fire has to come
// from the new watch rather than from the re-arm's own check.
func TestDirNotEmptySurvivesRecreate(t *testing.T) {
	w := newWatcher(t)
	sub := filepath.Join(t.TempDir(), "queue")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	add(t, w, sub, TriggerDirNotEmpty, func() { fired.Add(1) })
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	// Wait out a re-arm pass, so the entry is armed on the empty dir.
	time.Sleep(2 * time.Second)
	if fired.Load() != 0 {
		t.Fatal("fired on an empty directory")
	}
	if err := os.WriteFile(filepath.Join(sub, "job"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &fired, 1, 2*time.Second) {
		t.Fatal("directory-not-empty did not fire after the directory was recreated")
	}
}

// TestQueueOverflowRearms: IN_Q_OVERFLOW comes with wd -1 and was
// dropped like an event for an unknown watch, so a trigger whose event
// was among those lost never fired. On overflow every unfired entry is
// re-armed, which checks its condition afresh.
func TestQueueOverflowRearms(t *testing.T) {
	// No Run: the file's real IN_CREATE stays unread in the kernel, as
	// if the overflow had swallowed it.
	w, err := New(testLogger{t})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		unix.Close(w.fd)
		unix.Close(w.wakeFd)
	})
	path := filepath.Join(t.TempDir(), "marker")
	var fired atomic.Int32
	add(t, w, path, TriggerExists, func() { fired.Add(1) })
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, unix.SizeofInotifyEvent)
	ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[0]))
	ev.Wd = -1
	ev.Mask = unix.IN_Q_OVERFLOW
	w.dispatch(buf)
	w.rearmLost() // what Run does after each dispatch

	if fired.Load() != 1 {
		t.Fatalf("fired %d times after a queue overflow, want 1", fired.Load())
	}
}

// rearmLoop re-arms path n times, as pathRearmListener does after each
// stop of a service that fails while its condition still holds.
func rearmLoop(t *testing.T, r *Registration, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		r.Rearm()
	}
}

// TestTriggerLimit: each Rearm of a condition that still holds fires
// again at once, so a failing path-activated service was forked by PID 1
// in a tight loop. Like a systemd path unit, an entry stops firing after
// triggerLimitBurst fires within triggerLimitInterval.
func TestTriggerLimit(t *testing.T) {
	w := newWatcher(t)
	path := filepath.Join(t.TempDir(), "marker")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	rp := add(t, w, path, TriggerExists, func() { fired.Add(1) })
	rearmLoop(t, rp, 300)
	if got := fired.Load(); got != 200 {
		t.Fatalf("fired %d times in a burst, want the limit of 200", got)
	}
}

// A registration's own limit, and none at all.
func TestTriggerLimitOfItsOwn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marker")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		limit Limit
		want  int32
	}{{Limit{3, time.Hour}, 3}, {Limit{Burst: -1}, 301}} {
		w := newWatcher(t)
		var fired atomic.Int32
		r, err := w.RegisterLimited("x", []Spec{{path, TriggerExists}}, tc.limit, func(Spec) { fired.Add(1) })
		if err != nil {
			t.Fatal(err)
		}
		rearmLoop(t, r, 300)
		if got := fired.Load(); got != tc.want {
			t.Errorf("%+v: fired %d times, want %d", tc.limit, got, tc.want)
		}
	}
}

// TestTriggerLimitReset: once the limit is hit the entry stays down
// through Rearm until ResetLimit (the service started by other means).
func TestTriggerLimitReset(t *testing.T) {
	w := newWatcher(t)
	path := filepath.Join(t.TempDir(), "marker")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	rp := add(t, w, path, TriggerExists, func() { fired.Add(1) })
	rearmLoop(t, rp, 250)
	before := fired.Load()
	rearmLoop(t, rp, 1)
	if fired.Load() != before {
		t.Fatal("a limited entry fired on Rearm")
	}
	rp.ResetLimit()
	rearmLoop(t, rp, 1)
	if fired.Load() != before+1 {
		t.Fatal("Rearm after ResetLimit did not fire")
	}
}

// A spec that cannot be watched when registered on an idle watcher is
// retried, as the warning says: Run was asleep in a poll with no
// timeout, and nothing woke it until some unrelated event.
func TestLostSpecRetriedOnIdleWatcher(t *testing.T) {
	w := newWatcher(t)
	time.Sleep(100 * time.Millisecond) // let Run settle in its idle poll
	dir := t.TempDir()
	loop := filepath.Join(dir, "loop")
	if err := os.Symlink("loop", loop); err != nil { // ELOOP on every walk
		t.Fatal(err)
	}
	var fired atomic.Int32
	add(t, w, filepath.Join(loop, "f"), TriggerExists, func() { fired.Add(1) })
	os.Remove(loop)
	os.Mkdir(loop, 0o755)
	os.WriteFile(filepath.Join(loop, "f"), []byte("x"), 0o644)
	deadline := time.Now().Add(5 * time.Second)
	for fired.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if fired.Load() == 0 {
		t.Error("the lost spec was never retried while the watcher was idle")
	}
}

// RearmNext waits for the condition to be met anew: what holds already
// does not fire, what comes after does.
func TestRearmNextWaitsForTheNextChange(t *testing.T) {
	for _, trig := range []Trigger{TriggerExists, TriggerDirNotEmpty, TriggerChanged} {
		t.Run(trig.String(), func(t *testing.T) {
			w := newWatcher(t)
			dir := t.TempDir()
			path, entry := dir+"/f", dir+"/f"
			if trig == TriggerDirNotEmpty {
				path = dir
			}
			touch := func() {
				if err := os.WriteFile(entry, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if trig != TriggerChanged {
				touch()
			}
			var fired atomic.Int32
			r := add(t, w, path, trig, func() { fired.Add(1) })
			if trig == TriggerChanged {
				touch()
			}
			if !waitFire(t, &fired, 1, 5*time.Second) {
				t.Fatal("did not fire at first")
			}
			r.RearmNext()
			if n := fired.Load(); n != 1 {
				t.Fatalf("fired %d times: at once for what holds already", n)
			}
			if err := os.Remove(entry); err != nil {
				t.Fatal(err)
			}
			touch()
			if !waitFire(t, &fired, 2, 5*time.Second) {
				t.Error("did not fire for the next change")
			}
		})
	}
}
