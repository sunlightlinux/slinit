package svcdirwatch

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// testLogger captures log lines for assertions (unused so far, but
// handy for debugging when a test misbehaves).
type testLogger struct{}

func (testLogger) Info(f string, a ...interface{})  {}
func (testLogger) Warn(f string, a ...interface{})  {}
func (testLogger) Error(f string, a ...interface{}) {}

// recorder captures Appeared/Disappeared/Modified callbacks in order.
type recorder struct {
	mu     sync.Mutex
	events []string // "appeared:name" / "disappeared:name" / "modified:name"
	wg     sync.WaitGroup
	want   int32 // events remaining for wg
}

func (r *recorder) handler() Handler {
	return Handler{
		Appeared: func(name string) {
			r.mu.Lock()
			r.events = append(r.events, "appeared:"+name)
			r.mu.Unlock()
			r.done()
		},
		Disappeared: func(name string) {
			r.mu.Lock()
			r.events = append(r.events, "disappeared:"+name)
			r.mu.Unlock()
			r.done()
		},
		Modified: func(name string) {
			r.mu.Lock()
			r.events = append(r.events, "modified:"+name)
			r.mu.Unlock()
			r.done()
		},
	}
}

func (r *recorder) expect(n int) {
	atomic.StoreInt32(&r.want, int32(n))
	r.wg.Add(n)
}

func (r *recorder) done() {
	// Guard against extra events after expected count fills.
	if atomic.AddInt32(&r.want, -1) < 0 {
		return
	}
	r.wg.Done()
}

func (r *recorder) wait(t *testing.T, d time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
		r.mu.Lock()
		got := append([]string{}, r.events...)
		r.mu.Unlock()
		t.Fatalf("timeout waiting for events, got so far: %v", got)
	}
}

func (r *recorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string{}, r.events...)
}

// newTestWatcher returns a watcher with a short debounce interval for
// faster tests.
func newTestWatcher(t *testing.T, h Handler) *Watcher {
	t.Helper()
	w, err := New(testLogger{}, h, Options{DebounceInterval: 40 * time.Millisecond})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	go w.Run()
	t.Cleanup(w.Close)
	return w
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestAppearedOnCreate(t *testing.T) {
	dir := t.TempDir()
	var r recorder
	w := newTestWatcher(t, r.handler())
	if err := w.AddDir(dir); err != nil {
		t.Fatalf("AddDir: %v", err)
	}
	r.expect(1)
	writeFile(t, filepath.Join(dir, "svc-a"), "type = process\ncommand = /bin/true\n")
	r.wait(t, 2*time.Second)
	got := r.snapshot()
	if len(got) != 1 || got[0] != "appeared:svc-a" {
		t.Fatalf("want [appeared:svc-a], got %v", got)
	}
}

func TestDisappearedOnDelete(t *testing.T) {
	dir := t.TempDir()
	// Preseed a file before AddDir so it's in the known-set (not appeared).
	writeFile(t, filepath.Join(dir, "svc-b"), "type = process\ncommand = /bin/true\n")
	var r recorder
	w := newTestWatcher(t, r.handler())
	if err := w.AddDir(dir); err != nil {
		t.Fatalf("AddDir: %v", err)
	}
	r.expect(1)
	if err := os.Remove(filepath.Join(dir, "svc-b")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	r.wait(t, 2*time.Second)
	got := r.snapshot()
	if len(got) != 1 || got[0] != "disappeared:svc-b" {
		t.Fatalf("want [disappeared:svc-b], got %v", got)
	}
}

func TestModifiedOnRewrite(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "svc-c"), "type = process\ncommand = /bin/true\n")
	var r recorder
	w := newTestWatcher(t, r.handler())
	if err := w.AddDir(dir); err != nil {
		t.Fatalf("AddDir: %v", err)
	}
	r.expect(1)
	writeFile(t, filepath.Join(dir, "svc-c"), "type = process\ncommand = /bin/false\n")
	r.wait(t, 2*time.Second)
	got := r.snapshot()
	if len(got) != 1 || got[0] != "modified:svc-c" {
		t.Fatalf("want [modified:svc-c], got %v", got)
	}
}

func TestMovedInIsAppeared(t *testing.T) {
	dir := t.TempDir()
	staging := t.TempDir()
	src := filepath.Join(staging, "svc-d")
	writeFile(t, src, "type = process\ncommand = /bin/true\n")
	var r recorder
	w := newTestWatcher(t, r.handler())
	if err := w.AddDir(dir); err != nil {
		t.Fatalf("AddDir: %v", err)
	}
	r.expect(1)
	if err := os.Rename(src, filepath.Join(dir, "svc-d")); err != nil {
		t.Fatalf("rename: %v", err)
	}
	r.wait(t, 2*time.Second)
	got := r.snapshot()
	if len(got) != 1 || got[0] != "appeared:svc-d" {
		t.Fatalf("want [appeared:svc-d], got %v", got)
	}
}

func TestDotfileIgnored(t *testing.T) {
	dir := t.TempDir()
	var r recorder
	w := newTestWatcher(t, r.handler())
	if err := w.AddDir(dir); err != nil {
		t.Fatalf("AddDir: %v", err)
	}
	// No expect() — we assert nothing fires.
	writeFile(t, filepath.Join(dir, ".hidden"), "x")
	writeFile(t, filepath.Join(dir, "editor.swp"), "x")
	writeFile(t, filepath.Join(dir, "backup~"), "x")
	writeFile(t, filepath.Join(dir, "svc.new"), "x")
	writeFile(t, filepath.Join(dir, "svc.bak"), "x")
	writeFile(t, filepath.Join(dir, "svc.d"), "x") // overlay-suffix filter
	time.Sleep(200 * time.Millisecond)
	if got := r.snapshot(); len(got) != 0 {
		t.Fatalf("want no events for junk files, got %v", got)
	}
}

func TestSubdirectoryIgnored(t *testing.T) {
	dir := t.TempDir()
	var r recorder
	w := newTestWatcher(t, r.handler())
	if err := w.AddDir(dir); err != nil {
		t.Fatalf("AddDir: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "svc-e.d"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "svc-e-plain"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := r.snapshot(); len(got) != 0 {
		t.Fatalf("want no events for directories, got %v", got)
	}
}

func TestDebounceCoalesces(t *testing.T) {
	dir := t.TempDir()
	var r recorder
	// Long debounce so we can fire multiple writes before it drains.
	w, err := New(testLogger{}, r.handler(), Options{DebounceInterval: 250 * time.Millisecond})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	go w.Run()
	t.Cleanup(w.Close)

	if err := w.AddDir(dir); err != nil {
		t.Fatalf("AddDir: %v", err)
	}
	r.expect(1)
	path := filepath.Join(dir, "svc-f")
	for i := 0; i < 5; i++ {
		writeFile(t, path, fmt.Sprintf("iter=%d\n", i))
		time.Sleep(30 * time.Millisecond) // shorter than debounce
	}
	r.wait(t, 2*time.Second)
	got := r.snapshot()
	if len(got) != 1 || got[0] != "appeared:svc-f" {
		t.Fatalf("want exactly 1 appeared:svc-f (debounced), got %v", got)
	}
}

func TestCreateThenDeleteCoalescesToDisappeared(t *testing.T) {
	dir := t.TempDir()
	var r recorder
	w, err := New(testLogger{}, r.handler(), Options{DebounceInterval: 200 * time.Millisecond})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	go w.Run()
	t.Cleanup(w.Close)

	if err := w.AddDir(dir); err != nil {
		t.Fatalf("AddDir: %v", err)
	}
	// Expect ONE final event: disappeared. Create-then-delete inside
	// the debounce window collapses; the file is gone when it fires.
	r.expect(1)
	path := filepath.Join(dir, "svc-g")
	writeFile(t, path, "x")
	time.Sleep(20 * time.Millisecond)
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove: %v", err)
	}
	r.wait(t, 2*time.Second)
	got := r.snapshot()
	if len(got) != 1 || got[0] != "disappeared:svc-g" {
		t.Fatalf("want [disappeared:svc-g], got %v", got)
	}
}

func TestMultipleDirs(t *testing.T) {
	d1 := t.TempDir()
	d2 := t.TempDir()
	var r recorder
	w := newTestWatcher(t, r.handler())
	if err := w.AddDir(d1); err != nil {
		t.Fatalf("AddDir d1: %v", err)
	}
	if err := w.AddDir(d2); err != nil {
		t.Fatalf("AddDir d2: %v", err)
	}
	r.expect(2)
	writeFile(t, filepath.Join(d1, "svc-h1"), "x")
	writeFile(t, filepath.Join(d2, "svc-h2"), "x")
	r.wait(t, 2*time.Second)
	got := r.snapshot()
	if len(got) != 2 {
		t.Fatalf("want 2 events, got %v", got)
	}
	// Order not guaranteed across dirs; check as a set.
	set := map[string]bool{got[0]: true, got[1]: true}
	if !set["appeared:svc-h1"] || !set["appeared:svc-h2"] {
		t.Fatalf("want both appeared, got %v", got)
	}
}

func TestAddDirRejectsMissing(t *testing.T) {
	var r recorder
	w := newTestWatcher(t, r.handler())
	err := w.AddDir("/nonexistent/does/not/exist")
	if err == nil {
		t.Fatal("want error for missing dir")
	}
}

func TestAddDirRejectsFile(t *testing.T) {
	tmp := t.TempDir()
	f := filepath.Join(tmp, "file")
	writeFile(t, f, "")
	var r recorder
	w := newTestWatcher(t, r.handler())
	err := w.AddDir(f)
	if err == nil {
		t.Fatal("want error when target is a file")
	}
}

func TestNilCallbacksAreOptional(t *testing.T) {
	dir := t.TempDir()
	// Only Appeared wired; Modified/Disappeared are nil.
	seen := make(chan string, 8)
	w, err := New(testLogger{}, Handler{
		Appeared: func(name string) { seen <- name },
	}, Options{DebounceInterval: 40 * time.Millisecond})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	go w.Run()
	t.Cleanup(w.Close)
	if err := w.AddDir(dir); err != nil {
		t.Fatalf("AddDir: %v", err)
	}
	writeFile(t, filepath.Join(dir, "svc-i"), "x")
	select {
	case name := <-seen:
		if name != "svc-i" {
			t.Fatalf("want svc-i, got %s", name)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for Appeared")
	}
	// Then remove it — Disappeared is nil, must not panic.
	if err := os.Remove(filepath.Join(dir, "svc-i")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	// If we got here without panic, the nil-callback path is safe.
}

func TestCloseIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	var r recorder
	w := newTestWatcher(t, r.handler())
	if err := w.AddDir(dir); err != nil {
		t.Fatalf("AddDir: %v", err)
	}
	w.Close()
	w.Close() // must not panic or hang
}

func TestIsServiceFile(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"svc", true},
		{"svc-a", true},
		{"my.service", true},
		{"", false},
		{".hidden", false},
		{"foo~", false},
		{"foo.swp", false},
		{"foo.swx", false},
		{"foo.swo", false},
		{"foo.tmp", false},
		{"foo.new", false},
		{"foo.bak", false},
		{"foo.d", false},
	}
	for _, tc := range cases {
		if got := isServiceFile(tc.name); got != tc.want {
			t.Errorf("isServiceFile(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// settle waits out the debounce and returns everything dispatched.
func settle(r *recorder, d time.Duration) []string {
	time.Sleep(d)
	return r.snapshot()
}

// vim's default save (writebackup, backupcopy=auto) renames the file
// to svc~ and writes a fresh svc. The file never stops existing as far
// as the operator is concerned: that is a modification, not a removal.
func TestVimSaveIsModifiedNotDisappeared(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "svc")
	writeFile(t, p, "type = internal\n")
	var r recorder
	w, err := New(testLogger{}, r.handler(), Options{DebounceInterval: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	go w.Run()
	t.Cleanup(w.Close)
	if err := w.AddDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p, p+"~"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, "type = internal\n# edited\n")
	if err := os.Remove(p + "~"); err != nil {
		t.Fatal(err)
	}
	got := settle(&r, 400*time.Millisecond)
	if len(got) != 1 || got[0] != "modified:svc" {
		t.Fatalf("want [modified:svc], got %v", got)
	}
}

// `rm svc; cp new svc` inside the debounce window: same as above.
func TestRemoveThenRecreateIsModified(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "svc")
	writeFile(t, p, "a\n")
	var r recorder
	w, err := New(testLogger{}, r.handler(), Options{DebounceInterval: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	go w.Run()
	t.Cleanup(w.Close)
	if err := w.AddDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, "b\n")
	got := settle(&r, 400*time.Millisecond)
	if len(got) != 1 || got[0] != "modified:svc" {
		t.Fatalf("want [modified:svc], got %v", got)
	}
}

// The handler only gets the name, so removing one copy of a service
// that another watched directory still provides must not report it
// gone: the handler would unload the copy that is still there.
func TestRemovingShadowedCopyIsNotDisappeared(t *testing.T) {
	d1 := t.TempDir()
	d2 := t.TempDir()
	writeFile(t, filepath.Join(d1, "svc"), "x\n")
	writeFile(t, filepath.Join(d2, "svc"), "x\n")
	var r recorder
	w := newTestWatcher(t, r.handler())
	if err := w.AddDir(d1); err != nil {
		t.Fatal(err)
	}
	if err := w.AddDir(d2); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(d2, "svc")); err != nil {
		t.Fatal(err)
	}
	for _, ev := range settle(&r, 300*time.Millisecond) {
		if ev == "disappeared:svc" {
			t.Fatalf("got disappeared:svc while %s still provides it", d1)
		}
	}
}

// More events than the kernel queues (max_queued_events) end in one
// IN_Q_OVERFLOW and the rest are lost. The watcher must rescan, not go
// on as if the events it got were all there were.
func TestQueueOverflowRescans(t *testing.T) {
	b, err := os.ReadFile("/proc/sys/fs/inotify/max_queued_events")
	if err != nil {
		t.Skipf("max_queued_events: %v", err)
	}
	var max int
	fmt.Sscan(string(b), &max)
	if max <= 0 || max > 100000 {
		t.Skipf("max_queued_events = %d", max)
	}
	n := max + 100

	dir := t.TempDir()
	var mu sync.Mutex
	appeared := map[string]bool{}
	h := Handler{Appeared: func(name string) {
		mu.Lock()
		appeared[name] = true
		mu.Unlock()
	}}
	w, err := New(testLogger{}, h, Options{DebounceInterval: 40 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.AddDir(dir); err != nil {
		t.Fatal(err)
	}
	// Nothing reads the queue yet, so it overflows.
	for i := 0; i < n; i++ {
		f, err := os.Create(filepath.Join(dir, fmt.Sprintf("s%d", i)))
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	go w.Run()
	t.Cleanup(w.Close)

	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		got := len(appeared)
		mu.Unlock()
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d files created, %d reported Appeared", n, got)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// A rescan that cannot list a dir is done again. The dir was taken as
// empty: what had come in was never reported, and what was there before
// was reported modified.
func TestFailedRescanIsTriedAgain(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "old"), "x\n")
	oldInterval := rewatchInterval
	rewatchInterval = 10 * time.Millisecond
	var fails atomic.Int32
	var r recorder
	r.expect(1)
	w, err := New(testLogger{}, r.handler(), Options{DebounceInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.AddDir(dir); err != nil {
		t.Fatal(err)
	}
	// Its event is lost, as in an overflow.
	writeFile(t, filepath.Join(dir, "new"), "x\n")
	if _, err := unix.Read(w.fd, make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
	readDir = func(string) ([]os.DirEntry, error) {
		if fails.Add(1) > 3 {
			return os.ReadDir(dir)
		}
		return nil, &os.PathError{Op: "open", Path: dir, Err: syscall.EMFILE}
	}
	overflow := unix.InotifyEvent{Wd: -1, Mask: unix.IN_Q_OVERFLOW}
	w.dispatch((*[unix.SizeofInotifyEvent]byte)(unsafe.Pointer(&overflow))[:])
	go w.Run()
	t.Cleanup(func() {
		w.Close()
		readDir, rewatchInterval = os.ReadDir, oldInterval
	})
	r.wait(t, 20*time.Second)
	if got := r.snapshot(); len(got) != 1 || got[0] != "appeared:new" {
		t.Fatalf("want [appeared:new], got %v", got)
	}
}

// The listing AddDir could not make is made later, and reports nothing of
// what was there: those files were taken as absent, so a change to one was
// reported as a new service.
func TestFailedFirstListingIsMadeLater(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "old"), "x\n")
	oldInterval := rewatchInterval
	rewatchInterval = 10 * time.Millisecond
	listed := make(chan struct{}, 100)
	var calls atomic.Int32
	readDir = func(string) ([]os.DirEntry, error) {
		if calls.Add(1) > 3 {
			defer func() { listed <- struct{}{} }()
			return os.ReadDir(dir)
		}
		return nil, &os.PathError{Op: "open", Path: dir, Err: syscall.EMFILE}
	}
	var r recorder
	r.expect(1)
	w, err := New(testLogger{}, r.handler(), Options{DebounceInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.AddDir(dir); err != nil {
		t.Fatal(err)
	}
	go w.Run()
	t.Cleanup(func() {
		w.Close()
		readDir, rewatchInterval = os.ReadDir, oldInterval
	})
	select {
	case <-listed:
	case <-time.After(20 * time.Second):
		t.Fatal("the directory was not listed again")
	}
	w.mu.Lock() // held until the listing is recorded
	w.mu.Unlock()
	writeFile(t, filepath.Join(dir, "old"), "y\n")
	r.wait(t, 20*time.Second)
	if got := r.snapshot(); len(got) != 1 || got[0] != "modified:old" {
		t.Fatalf("want [modified:old], got %v", got)
	}
}

// A services-dir removed and created again must be watched again.
func TestRecreatedDirIsWatchedAgain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	var r recorder
	w := newTestWatcher(t, r.handler())
	if err := w.AddDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	r.expect(1)
	writeFile(t, filepath.Join(dir, "newsvc"), "x\n")
	r.wait(t, 5*time.Second)
	if got := r.snapshot(); len(got) != 1 || got[0] != "appeared:newsvc" {
		t.Fatalf("want [appeared:newsvc], got %v", got)
	}
}

// TestCloseWakesRun: Run sleeps in poll with no timeout while no dir is
// lost and Close wakes it through an eventfd, then closes the fds once
// Run has returned. Run used to poll every 200ms only to notice Close,
// and Close closed the inotify fd under it, so Close took up to 200ms and
// Run could poll a reused fd number.
func TestCloseWakesRun(t *testing.T) {
	const n, limit = 10, 150 * time.Millisecond
	closeAll := func() time.Duration {
		var ws []*Watcher
		for i := 0; i < n; i++ {
			w, err := New(testLogger{}, Handler{}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if err := w.AddDir(t.TempDir()); err != nil {
				t.Fatal(err)
			}
			go w.Run()
			ws = append(ws, w)
		}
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
