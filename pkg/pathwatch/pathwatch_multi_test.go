package pathwatch

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// watchCount is the number of inotify watches the watcher holds.
func watchCount(w *Watcher) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.byWd)
}

// specLost reports whether any spec failed to settle on a watch and is
// left to Run's retry, which costs a wakeup a second. failing, not
// lost: Run clears lost while it retries.
func specLost(w *Watcher) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for r := range w.regs {
		for _, s := range r.specs {
			if s.lost || s.failing {
				return true
			}
		}
	}
	return false
}

// TestSeveralPathsOneService: a service with several start-on-path-*
// stanzas (ca-certificates.path has four) starts when any one fires,
// once per arming, and a Rearm checks them all again.
func TestSeveralPathsOneService(t *testing.T) {
	w := newWatcher(t)
	dir := t.TempDir()
	exists := filepath.Join(dir, "exists")
	changed := filepath.Join(dir, "changed")
	queue := filepath.Join(dir, "queue")
	if err := os.WriteFile(changed, []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(queue, 0755); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []Spec
	r, err := w.Register("svc", []Spec{
		{exists, TriggerExists},
		{changed, TriggerChanged},
		{queue, TriggerDirNotEmpty},
		{changed + "/", TriggerChanged}, // the same spec once cleaned
	}, func(s Spec) {
		mu.Lock()
		got = append(got, s)
		mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(r.Specs()); n != 3 {
		t.Fatalf("%d specs, want 3 (duplicate kept?)", n)
	}
	fires := func() []Spec {
		mu.Lock()
		defer mu.Unlock()
		return append([]Spec(nil), got...)
	}
	waitN := func(n int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for len(fires()) < n && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if len(fires()) != n {
			t.Fatalf("fires %v, want %d", fires(), n)
		}
	}

	// The second path fires; the others then are ignored until Rearm.
	if err := os.WriteFile(changed, []byte("b"), 0644); err != nil {
		t.Fatal(err)
	}
	waitN(1)
	if f := fires()[0]; f.Path != changed || f.Trigger != TriggerChanged {
		t.Fatalf("fired by %v, want the changed file", f)
	}
	if err := os.WriteFile(filepath.Join(queue, "job"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	waitN(1)

	// Rearm: the queue is not empty, so it fires at once.
	r.Rearm()
	waitN(2)
	if f := fires()[1]; f.Path != queue {
		t.Fatalf("Rearm fired by %v, want the queue", f)
	}

	// Empty the queue; the first path now fires.
	if err := os.Remove(filepath.Join(queue, "job")); err != nil {
		t.Fatal(err)
	}
	r.Rearm()
	if err := os.WriteFile(exists, nil, 0644); err != nil {
		t.Fatal(err)
	}
	waitN(3)
	if f := fires()[2]; f.Path != exists {
		t.Fatalf("fired by %v, want the exists path", f)
	}
	r.Remove()
	if n := watchCount(w); n != 0 {
		t.Fatalf("%d watches left after Remove", n)
	}
}

// TestMissingParentChain: a path whose parent does not exist disabled
// the watch for good (changed, modified and not-empty refused a missing
// path; exists, a missing parent). systemd watches the nearest existing
// ancestor and walks down as directories appear; so does pathwatch, for
// all four triggers, whether the chain appears a level at a time or at
// once.
func TestMissingParentChain(t *testing.T) {
	for _, trig := range []Trigger{TriggerExists, TriggerChanged, TriggerModified, TriggerDirNotEmpty} {
		for _, oneByOne := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/stepwise=%v", trig, oneByOne), func(t *testing.T) {
				w := newWatcher(t)
				root := t.TempDir()
				dirs := []string{filepath.Join(root, "a"), filepath.Join(root, "a", "b"), filepath.Join(root, "a", "b", "c")}
				path := filepath.Join(dirs[2], "target")
				var fired atomic.Int32
				add(t, w, path, trig, func() { fired.Add(1) })
				if specLost(w) {
					t.Fatal("a missing path is retried by polling, not watched")
				}
				if oneByOne {
					for _, d := range dirs {
						if err := os.Mkdir(d, 0755); err != nil {
							t.Fatal(err)
						}
						time.Sleep(30 * time.Millisecond)
					}
				} else if err := os.MkdirAll(dirs[2], 0755); err != nil {
					t.Fatal(err)
				}
				time.Sleep(50 * time.Millisecond)
				if fired.Load() != 0 {
					t.Fatal("fired before the path appeared")
				}
				if trig == TriggerDirNotEmpty {
					if err := os.Mkdir(path, 0755); err != nil {
						t.Fatal(err)
					}
					time.Sleep(50 * time.Millisecond)
					if fired.Load() != 0 {
						t.Fatal("fired on an empty directory")
					}
					if err := os.WriteFile(filepath.Join(path, "job"), nil, 0644); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(path, []byte("x"), 0644); err != nil {
					t.Fatal(err)
				}
				if !waitFire(t, &fired, 1, 2*time.Second) {
					t.Fatal("did not fire once the chain and the path appeared")
				}
				if specLost(w) {
					t.Fatal("a spec was left polling")
				}
			})
		}
	}
}

// TestChainRemovedAndRecreated: removing the directories under a
// watched path moves the watch back up to what still exists, and
// recreating them moves it down again.
func TestChainRemovedAndRecreated(t *testing.T) {
	w := newWatcher(t)
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(deep, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(deep, "marker")
	var fired atomic.Int32
	add(t, w, path, TriggerExists, func() { fired.Add(1) })
	if err := os.RemoveAll(filepath.Join(root, "a")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if specLost(w) {
		t.Fatal("removing the chain left the spec polling")
	}
	if err := os.MkdirAll(deep, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &fired, 1, 2*time.Second) {
		t.Fatal("did not fire after the chain was recreated")
	}
}

// TestChangedFiresOnRemoval: a changed trigger fires when its path goes
// away (systemd: the existence flipped), then waits for it to return.
func TestChangedFiresOnRemoval(t *testing.T) {
	w := newWatcher(t)
	sub := filepath.Join(t.TempDir(), "sub")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	r := add(t, w, sub, TriggerChanged, func() { fired.Add(1) })
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &fired, 1, 2*time.Second) {
		t.Fatal("did not fire when the directory was removed")
	}
	r.Rearm()
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &fired, 2, 2*time.Second) {
		t.Fatal("did not fire when the directory came back")
	}
}

// TestNotADirectoryOnTheWay: a file where a directory of the path
// belongs is waited on, not polled, and replacing it lets the path
// appear.
func TestNotADirectoryOnTheWay(t *testing.T) {
	w := newWatcher(t)
	root := t.TempDir()
	blocker := filepath.Join(root, "a")
	if err := os.WriteFile(blocker, nil, 0644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(blocker, "b", "marker")
	var fired atomic.Int32
	add(t, w, path, TriggerExists, func() { fired.Add(1) })
	if specLost(w) {
		t.Fatal("a file on the way left the spec polling")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if !waitFire(t, &fired, 1, 2*time.Second) {
		t.Fatal("did not fire once the file on the way was replaced")
	}
}

// TestUnreadableAncestor: a directory slinit may not read (a --user
// instance) cannot be watched; the spec settles on its parent instead
// of re-walking forever.
func TestUnreadableAncestor(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	w := newWatcher(t)
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0755) })
	add(t, w, filepath.Join(locked, "x", "marker"), TriggerExists, func() {})
	if specLost(w) {
		t.Fatal("an unreadable ancestor left the spec polling")
	}
}

// TestQueueOverflowChanged: a changed path created while events were
// lost to an overflow fires on the re-check, as its appearance is a
// change.
func TestQueueOverflowChanged(t *testing.T) {
	w, err := New(testLogger{t})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		unix.Close(w.fd)
		unix.Close(w.wakeFd)
	})
	path := filepath.Join(t.TempDir(), "a", "file")
	var fired atomic.Int32
	add(t, w, path, TriggerChanged, func() { fired.Add(1) })
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, unix.SizeofInotifyEvent)
	ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[0]))
	ev.Wd = -1
	ev.Mask = unix.IN_Q_OVERFLOW
	w.dispatch(buf)
	w.rearmLost()
	if fired.Load() != 1 {
		t.Fatalf("fired %d times after an overflow, want 1", fired.Load())
	}
}

// TestRegisterRemoveRace: services loaded, re-armed and unloaded while
// their paths churn. Run under -race; every watch must be gone at the
// end.
func TestRegisterRemoveRace(t *testing.T) {
	w := newWatcher(t)
	root := t.TempDir()
	stop := make(chan struct{})
	var churn sync.WaitGroup
	churn.Add(1)
	go func() {
		defer churn.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			d := filepath.Join(root, fmt.Sprintf("d%d", i%3), "sub")
			os.MkdirAll(d, 0755)
			os.WriteFile(filepath.Join(d, "f"), []byte("x"), 0644)
			os.RemoveAll(filepath.Dir(d))
		}
	}()

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				var specs []Spec
				for k := 0; k < 3; k++ {
					specs = append(specs, Spec{filepath.Join(root, fmt.Sprintf("d%d", k), "sub", "f"), Trigger(1 + (g+k)%4)})
				}
				r, err := w.Register("svc", specs, func(Spec) {})
				if err != nil {
					t.Error(err)
					return
				}
				r.Rearm()
				r.Remove()
				r.Rearm()
			}
		}(g)
	}
	wg.Wait()
	close(stop)
	churn.Wait()
	// Let Run finish the re-watches already gathered.
	time.Sleep(100 * time.Millisecond)
	if n := watchCount(w); n != 0 {
		t.Errorf("%d watches leaked", n)
	}
}

// TestDirectoryTargetIgnoresSiblings: a watched directory's parent is
// not watched, so entries coming and going beside it (/run) queue no
// event; its removal is still seen through its own watch.
func TestDirectoryTargetIgnoresSiblings(t *testing.T) {
	for _, trig := range []Trigger{TriggerChanged, TriggerDirNotEmpty} {
		t.Run(trig.String(), func(t *testing.T) {
			w, err := New(testLogger{t})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				unix.Close(w.fd)
				unix.Close(w.wakeFd)
			})
			parent := t.TempDir()
			target := filepath.Join(parent, "spool")
			if err := os.Mkdir(target, 0755); err != nil {
				t.Fatal(err)
			}
			add(t, w, target, trig, func() {})
			queued := func() bool {
				fds := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}}
				n, _ := unix.Poll(fds, 100)
				return n > 0
			}
			for i := 0; i < 10; i++ {
				f := filepath.Join(parent, fmt.Sprintf("sib%d", i))
				os.WriteFile(f, nil, 0644)
				os.Remove(f)
			}
			if queued() {
				t.Error("entries beside the watched directory queued events")
			}
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			if !queued() {
				t.Error("removing the watched directory queued no event")
			}
		})
	}
}

// TestRearmDropsQueuedEvents: events queued before Rearm (a write the
// fired service has seen) must not fire the registration again once it
// is re-armed. Rearm starts from no watch, so they arrive for a
// descriptor nothing uses. Without Run, the events are read and
// dispatched by hand, around the Rearm.
func TestRearmDropsQueuedEvents(t *testing.T) {
	w, err := New(testLogger{t})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		unix.Close(w.fd)
		unix.Close(w.wakeFd)
	})
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	r := add(t, w, path, TriggerModified, func() { fired.Add(1) })
	buf := make([]byte, 4096)
	read := func() []byte {
		t.Helper()
		n, err := readWithPoll(w.fd, w.wakeFd, buf, 1000, nil)
		if err != nil || n == 0 {
			t.Fatalf("no event read: %d %v", n, err)
		}
		return append([]byte(nil), buf[:n]...)
	}
	os.WriteFile(path, []byte("a"), 0644)
	w.dispatch(read())
	if fired.Load() != 1 {
		t.Fatalf("fired %d, want 1", fired.Load())
	}
	os.WriteFile(path, []byte("b"), 0644)
	stale := read()
	r.Rearm()
	w.dispatch(stale)
	if fired.Load() != 1 {
		t.Fatal("an event queued before Rearm fired the registration again")
	}
	os.WriteFile(path, []byte("c"), 0644)
	w.dispatch(read())
	if fired.Load() != 2 {
		t.Fatalf("a write after Rearm did not fire: %d", fired.Load())
	}
}

// TestAddWatchIgnoredBeforeRecord: the descriptor inotify_add_watch
// returns dies, and Run reads its IN_IGNORED, before addWatch records
// it. Recorded anyway, the spec waited on a watch that could never
// report, and the path appearing never fired. The kernel watch is
// removed and its IN_IGNORED dispatched in the window by a hook; the
// add must ask again and settle on a live watch.
func TestAddWatchIgnoredBeforeRecord(t *testing.T) {
	for _, trig := range []Trigger{TriggerExists, TriggerChanged, TriggerDirNotEmpty} {
		t.Run(trig.String(), func(t *testing.T) {
			w, err := New(testLogger{t})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				unix.Close(w.fd)
				unix.Close(w.wakeFd)
			})
			buf := make([]byte, 4096)
			// drain reads and dispatches whatever is queued.
			drain := func() {
				for {
					n, err := readWithPoll(w.fd, w.wakeFd, buf, 200, nil)
					if err != nil || n == 0 {
						return
					}
					w.dispatch(append([]byte(nil), buf[:n]...))
				}
			}
			adds := 0
			w.testAfterAdd = func(wd int32) {
				adds++
				if adds == 1 {
					unix.InotifyRmWatch(w.fd, uint32(wd))
					drain()
				}
			}
			// The parent of a missing path: watched as its ancestor.
			path := filepath.Join(t.TempDir(), "x")
			var fired atomic.Int32
			add(t, w, path, trig, func() { fired.Add(1) })
			w.testAfterAdd = nil
			if adds < 2 {
				t.Fatalf("%d adds: a descriptor ignored before it was recorded was kept", adds)
			}
			if trig == TriggerDirNotEmpty {
				os.Mkdir(path, 0755)
				drain()
				os.WriteFile(filepath.Join(path, "job"), nil, 0644)
			} else {
				os.WriteFile(path, nil, 0644)
			}
			drain()
			if fired.Load() != 1 {
				t.Fatalf("fired %d, want 1: the spec kept a dead watch", fired.Load())
			}
		})
	}
}

// A path that comes to lead elsewhere, by a symlink on the way or at its
// end replaced, or a directory above it renamed, is watched at its new
// place.
func TestPathLeadsElsewhere(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string // under the test's directory
		link bool   // current is a symlink to rel1, not a directory
	}{
		{"symlink on the way", "current/queue", true},
		{"symlink at the end", "current", true},
		{"directory above renamed", "current/queue", false},
	} {
		for _, trig := range []Trigger{TriggerDirNotEmpty, TriggerChanged} {
			t.Run(fmt.Sprintf("%s, %v", tc.name, trig), func(t *testing.T) {
				w := newWatcher(t)
				dir := t.TempDir()
				must := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				in := func(p string) string { return filepath.Join(dir, p) }
				queue := func(top string) string { return filepath.Join(in(top), tc.path[len("current"):]) }
				must(os.MkdirAll(queue("rel1"), 0o755))
				must(os.MkdirAll(queue("rel2"), 0o755))
				if tc.link {
					must(os.Symlink("rel1", in("current")))
				} else {
					must(os.Rename(in("rel1"), in("current")))
				}
				var fired atomic.Int32
				r := add(t, w, in(tc.path), trig, func() { fired.Add(1) })

				if tc.link {
					must(os.Symlink("rel2", in("new")))
					must(os.Rename(in("new"), in("current")))
				} else {
					must(os.Rename(in("current"), in("rel1")))
					must(os.Rename(in("rel2"), in("current")))
				}
				// Watched at the new place, once Run has handled that.
				for deadline := time.Now().Add(10 * time.Second); !watches(w, r, queue("current")); time.Sleep(time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatal("the new place is not watched")
					}
				}
				if trig == TriggerDirNotEmpty && fired.Load() != 0 {
					t.Fatal("fired for an empty directory")
				}
				must(os.WriteFile(filepath.Join(queue("current"), "job"), nil, 0o644))
				if !waitFire(t, &fired, 1, 10*time.Second) {
					t.Error("an entry at the new place did not fire")
				}
			})
		}
	}
}

// watches reports whether r is settled (or has fired) with its target
// watch on the inode path names now: a watch asked for again on the same
// inode is the same descriptor.
func watches(w *Watcher, r *Registration, path string) bool {
	wd, err := unix.InotifyAddWatch(w.fd, path, unix.IN_DELETE_SELF|unix.IN_MASK_ADD)
	if err != nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return r.fired || r.specs[0].targetWd == int32(wd)
}

// A path whose events were not heard, as when a file system was mounted
// over a directory on the way, is found by Recheck.
func TestRecheck(t *testing.T) {
	w := newWatcher(t)
	path := filepath.Join(t.TempDir(), "flag")
	var fired atomic.Int32
	r := add(t, w, path, TriggerExists, func() { fired.Add(1) })
	w.mu.Lock()
	w.dropSpecLocked(r.specs[0]) // the watch now hears nothing
	w.mu.Unlock()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	w.Recheck()
	if !waitFire(t, &fired, 1, 10*time.Second) {
		t.Error("Recheck did not find the path")
	}
}

// What a mount on the way hides or brings is not a change of the path: the
// Recheck after the boot's mounts only notes it. One whose directory is
// the same, and whose event was not heard, is a change.
func TestRecheckAfterMount(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after bool // the path exists
		mount         bool
		want          int32
	}{
		{"appears with the mount", false, true, true, 0},
		{"hidden by the mount", true, false, true, 0},
		{"made meanwhile", false, true, false, 1},
		{"removed meanwhile", true, false, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, err := New(testLogger{t}) // Run is not started: see below
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			defer close(w.done)
			top := t.TempDir()
			dir := filepath.Join(top, "srv")
			set := func(dir string, exists bool) {
				t.Helper()
				err := os.MkdirAll(dir, 0o755)
				if err == nil && exists {
					err = os.WriteFile(filepath.Join(dir, "flag"), nil, 0o644)
				} else if err == nil {
					if err = os.Remove(filepath.Join(dir, "flag")); os.IsNotExist(err) {
						err = nil
					}
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			set(dir, tc.before)
			var fired atomic.Int32
			add(t, w, filepath.Join(dir, "flag"), TriggerChanged, func() { fired.Add(1) })
			if tc.mount {
				// Another directory in its place, as a mount puts one.
				if err := os.Rename(dir, filepath.Join(top, "under")); err != nil {
					t.Fatal(err)
				}
			}
			set(dir, tc.after)
			// No event of it is heard, as of a mount.
			var buf [4096]byte
			if _, err := unix.Read(w.fd, buf[:]); err != nil {
				t.Fatal(err)
			}
			w.Recheck()
			w.rearmLost()
			if got := fired.Load(); got != tc.want {
				t.Errorf("fired %d times, want %d", got, tc.want)
			}
		})
	}
}

// "/" has no component to watch.
func TestWatchRoot(t *testing.T) {
	for _, trig := range []Trigger{TriggerExists, TriggerDirNotEmpty} {
		w := newWatcher(t)
		var fired atomic.Int32
		add(t, w, "/", trig, func() { fired.Add(1) })
		if !waitFire(t, &fired, 1, 10*time.Second) {
			t.Errorf("%v / did not fire", trig)
		}
	}
	w := newWatcher(t)
	r := add(t, w, "/", TriggerChanged, func() {})
	w.Recheck()
	waitUntilSettled(t, w, r)
}

func waitUntilSettled(t *testing.T, w *Watcher, r *Registration) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		w.mu.Lock()
		busy := !r.fired && (r.specs[0].lost || r.specs[0].mounted)
		w.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the path was not looked at again")
		}
	}
}
