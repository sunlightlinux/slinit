// Package pathwatch provides inotify-based path activation for slinit
// services. A service can declare one of the start-on-path-* stanzas to
// be started when an external filesystem condition is met (file appears,
// file changes, directory becomes non-empty). The watcher fires the
// service's start callback once per arming; the caller is expected to
// re-arm the watch when the service becomes inactive again, mirroring
// systemd path-unit one-shot semantics.
package pathwatch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Trigger selects the filesystem condition that activates the service.
type Trigger int

const (
	// TriggerNone means no trigger configured (zero value).
	TriggerNone Trigger = 0
	// TriggerExists fires when the path exists. If the path already exists
	// at arm time, fires immediately; otherwise the parent directory is
	// watched for the basename to appear.
	TriggerExists Trigger = 1
	// TriggerChanged fires when the path is written and closed (file) or
	// has entries created/removed/renamed (directory).
	TriggerChanged Trigger = 2
	// TriggerModified fires on every write to the path (or to entries
	// inside a watched directory).
	TriggerModified Trigger = 3
	// TriggerDirNotEmpty fires when the directory contains at least one
	// entry. Fires immediately if already non-empty.
	TriggerDirNotEmpty Trigger = 4
)

// String returns the stanza name for a Trigger.
func (t Trigger) String() string {
	switch t {
	case TriggerExists:
		return "start-on-path-exists"
	case TriggerChanged:
		return "start-on-path-changed"
	case TriggerModified:
		return "start-on-path-modified"
	case TriggerDirNotEmpty:
		return "start-on-directory-not-empty"
	default:
		return "none"
	}
}

// Logger is the minimum interface pathwatch needs.
type Logger interface {
	Info(format string, args ...interface{})
	Warn(format string, args ...interface{})
	Error(format string, args ...interface{})
}

type entry struct {
	path    string // user-supplied absolute path
	parent  string // parent dir being watched (for "appear" mode)
	base    string // basename filter for parent-dir watches
	byName  bool   // changed/modified on a file: inode for writes, parent for base
	trigger Trigger
	fn      func()

	// State protected by Watcher.mu.
	wd       int32  // current inotify watch descriptor (-1 if none)
	dirWd    int32  // byName: the parent directory's watch (-1 if none)
	fired    bool   // one-shot: ignore further events until Rearm
	lost     bool   // the kernel dropped a watch before firing; Run re-arms

	// Trigger rate limit (systemd's TriggerLimitIntervalSec/Burst).
	limitStart time.Time // start of the current interval
	limitCount int       // fires in it
	limited    bool      // limit hit: Rearm leaves the entry fired
	watching string // path currently registered with inotify (parent or path itself)
}

// The trigger rate limit, systemd's defaults for a path unit
// (TriggerLimitIntervalSec=2s, TriggerLimitBurst=200). A service that
// fails while its condition still holds is re-armed and fired again at
// once; without a limit PID 1 forks it in a tight loop.
const (
	triggerLimitInterval = 2 * time.Second
	triggerLimitBurst    = 200
)

// Watcher multiplexes a single inotify fd across many service registrations.
type Watcher struct {
	fd     int
	wakeFd int // eventfd Close writes to, so Run's poll needs no timeout
	logger Logger

	mu      sync.Mutex
	entries map[string]*entry  // path → entry (callers key by path)
	byWd    map[int32][]*entry // wd → entries sharing it (one wd per inode)

	lastRearm time.Time // last rearmLost pass

	quit chan struct{}
	done chan struct{}
}

// New creates a Watcher with its own inotify fd. The caller must invoke
// Run() in a goroutine and Close() at shutdown.
func New(logger Logger) (*Watcher, error) {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, fmt.Errorf("inotify_init1: %w", err)
	}
	wakeFd, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("eventfd: %w", err)
	}
	return &Watcher{
		fd:      fd,
		wakeFd:  wakeFd,
		logger:  logger,
		entries: make(map[string]*entry),
		byWd:    make(map[int32][]*entry),
		quit:    make(chan struct{}),
		done:    make(chan struct{}),
	}, nil
}

// Add registers a service callback for the given path and trigger. The
// callback may be invoked from the watcher's Run goroutine (or
// synchronously, for triggers that match at arm time). It is the
// caller's responsibility to make fn goroutine-safe.
//
// Returns an error if the configuration is unusable (relative path,
// missing parent for "appear" mode, missing path for in-place modes).
// The error is non-fatal: the caller should log it and continue.
func (w *Watcher) Add(path string, trigger Trigger, fn func()) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("path must be absolute: %q", path)
	}
	if trigger < TriggerExists || trigger > TriggerDirNotEmpty {
		return fmt.Errorf("invalid trigger %d", trigger)
	}

	e := &entry{
		path:    path,
		parent:  filepath.Dir(path),
		base:    filepath.Base(path),
		trigger: trigger,
		fn:      fn,
		wd:      -1,
		dirWd:   -1,
	}

	w.mu.Lock()
	if existing, ok := w.entries[path]; ok {
		w.mu.Unlock()
		_ = existing
		return fmt.Errorf("path %q already registered", path)
	}
	w.entries[path] = e
	w.mu.Unlock()

	return w.arm(e)
}

// Rearm clears the one-shot fired flag and re-evaluates the trigger so
// the service can be activated again. Called when the service becomes
// inactive (BecomingInactive / EventStopped). Safe to call concurrently.
func (w *Watcher) Rearm(path string) error {
	w.mu.Lock()
	e, ok := w.entries[path]
	if !ok {
		w.mu.Unlock()
		return fmt.Errorf("path %q not registered", path)
	}
	if !e.fired {
		w.mu.Unlock()
		return nil // already armed
	}
	if e.limited {
		w.mu.Unlock()
		return nil // trigger limit hit; ResetLimit or a reload lifts it
	}
	e.fired = false
	e.lost = false
	// Drop any old watch — arm() will install a fresh one matching current state.
	w.dropWatchLocked(e)
	w.mu.Unlock()
	return w.arm(e)
}

// ResetLimit lifts a trigger limit hit on path, so the next Rearm arms
// it again. Called when the service is started by other means. It does
// no I/O and is a no-op unless the limit was hit.
func (w *Watcher) ResetLimit(path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if e, ok := w.entries[path]; ok && e.limited {
		e.limited = false
		e.limitStart = time.Time{}
		e.limitCount = 0
	}
}

// Remove cancels a registration and drops its inotify watch.
func (w *Watcher) Remove(path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	e, ok := w.entries[path]
	if !ok {
		return
	}
	w.dropWatchLocked(e)
	delete(w.entries, path)
}

// dropWatchLocked detaches e from its watch descriptors. Caller holds
// w.mu.
func (w *Watcher) dropWatchLocked(e *entry) {
	w.unlinkLocked(e, e.wd)
	w.unlinkLocked(e, e.dirWd)
	e.wd = -1
	e.dirWd = -1
	e.watching = ""
}

// unlinkLocked detaches e from wd, removing the inotify watch only when
// no other entry shares it. The kernel mask keeps the bits e added;
// events no remaining entry wants are filtered by eventMatches. Caller
// holds w.mu.
func (w *Watcher) unlinkLocked(e *entry, wd int32) {
	if wd < 0 {
		return
	}
	list := w.byWd[wd]
	for i, other := range list {
		if other == e {
			list = append(list[:i:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		_, _ = unix.InotifyRmWatch(w.fd, uint32(wd))
		delete(w.byWd, wd)
	} else {
		w.byWd[wd] = list
	}
}

// arm installs the inotify watch appropriate for the entry's current
// trigger and filesystem state, firing synchronously if the condition
// already holds. Always called outside w.mu.
func (w *Watcher) arm(e *entry) error {
	switch e.trigger {
	case TriggerExists:
		if _, err := os.Stat(e.path); err == nil {
			w.fire(e)
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			w.logger.Warn("pathwatch: stat %q: %v", e.path, err)
		}
		// Watch parent for IN_CREATE | IN_MOVED_TO.
		return w.addWatch(e, e.parent, unix.IN_CREATE|unix.IN_MOVED_TO)

	case TriggerChanged, TriggerModified:
		info, err := os.Stat(e.path)
		if err != nil {
			return fmt.Errorf("%s requires existing path: %w", e.trigger, err)
		}
		writes := uint32(unix.IN_CLOSE_WRITE)
		if e.trigger == TriggerModified {
			writes |= unix.IN_MODIFY
		}
		e.byName = !info.IsDir()
		if !e.byName {
			return w.addWatch(e, e.path, writes|unix.IN_CREATE|unix.IN_DELETE|unix.IN_MOVED_TO|unix.IN_MOVED_FROM)
		}
		// A file needs two watches. A watch on its inode alone died
		// when the file was replaced by rename — the way editors and
		// package managers write — and saw only IN_DELETE_SELF; a
		// watch on its directory for writes woke PID 1 for every write
		// to every file there (/run, /var/log). So the directory is
		// watched for names only, filtered by basename, which sees a
		// replacement or removal, and the inode for its writes. Firing
		// on the replacement leads to Rearm, which watches the new
		// inode.
		if err := w.addWatchSlot(e, &e.dirWd, e.parent,
			unix.IN_CREATE|unix.IN_DELETE|unix.IN_MOVED_TO|unix.IN_MOVED_FROM); err != nil {
			return err
		}
		return w.addWatch(e, e.path, writes)

	case TriggerDirNotEmpty:
		info, err := os.Stat(e.path)
		if err != nil {
			return fmt.Errorf("%s requires existing directory: %w", e.trigger, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s: %q is not a directory", e.trigger, e.path)
		}
		empty, err := dirIsEmpty(e.path)
		if err != nil {
			return fmt.Errorf("%s: read %q: %w", e.trigger, e.path, err)
		}
		if !empty {
			w.fire(e)
			return nil
		}
		return w.addWatch(e, e.path, unix.IN_CREATE|unix.IN_MOVED_TO)
	}
	return fmt.Errorf("unhandled trigger %v", e.trigger)
}

// addWatch installs an inotify watch on `target` with `mask` and records
// the wd in the entry. target may be the path itself or its parent.
//
// inotify keeps one watch per inode: adding a watch on an inode already
// watched returns the same wd, and without IN_MASK_ADD replaces its
// mask. Two triggers in one directory therefore share a wd, so the mask
// is OR'd in and byWd keeps every entry on it.
func (w *Watcher) addWatch(e *entry, target string, mask uint32) error {
	return w.addWatchSlot(e, &e.wd, target, mask)
}

// addWatchSlot is addWatch for either of e's watches: slot is &e.wd or
// &e.dirWd.
func (w *Watcher) addWatchSlot(e *entry, slot *int32, target string, mask uint32) error {
	wd, err := unix.InotifyAddWatch(w.fd, target, mask|unix.IN_MASK_ADD)
	if err != nil {
		return fmt.Errorf("inotify_add_watch %q: %w", target, err)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if *slot == int32(wd) {
		return nil
	}
	// If another arm() raced us (unlikely — arm is serialized per entry by
	// the caller flow), drop the duplicate.
	w.unlinkLocked(e, *slot)
	*slot = int32(wd)
	if slot == &e.wd {
		e.watching = target
	}
	w.byWd[int32(wd)] = append(w.byWd[int32(wd)], e)
	return nil
}

// fire invokes the entry's callback under w.mu so the fired flag flips
// atomically with the call. The callback runs synchronously — service
// callers must not block (slinit's StartService returns immediately
// after queuing the start).
func (w *Watcher) fire(e *entry) {
	w.mu.Lock()
	if e.fired {
		w.mu.Unlock()
		return
	}
	e.fired = true
	now := time.Now()
	if now.Sub(e.limitStart) > triggerLimitInterval {
		e.limitStart = now
		e.limitCount = 0
	}
	if e.limitCount >= triggerLimitBurst {
		e.limited = true
		w.mu.Unlock()
		w.logger.Warn("pathwatch: %s %q: trigger limit hit (%d in %v), refusing further activation until the service is started or reloaded",
			e.trigger, e.path, triggerLimitBurst, triggerLimitInterval)
		return
	}
	e.limitCount++
	fn := e.fn
	w.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// Run reads inotify events in a loop and dispatches to entries. Returns
// when Close() is called or the inotify fd is shut down.
func (w *Watcher) Run() {
	defer close(w.done)
	var buf [16 * 1024]byte
	for {
		n, err := readWithPoll(w.fd, w.wakeFd, buf[:], w.pollTimeout())
		if err != nil {
			if errors.Is(err, errQuit) {
				return
			}
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			w.logger.Error("pathwatch: read inotify: %v", err)
			return
		}
		w.dispatch(buf[:n])
		w.rearmLost()
	}
}

// rearmInterval is how often Run retries arming an entry whose watch
// the kernel dropped.
const rearmInterval = time.Second

// pollTimeout is Run's poll timeout in ms: rearmInterval while an entry
// is lost, otherwise none.
func (w *Watcher) pollTimeout() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range w.entries {
		if e.lost && !e.fired {
			return int(rearmInterval / time.Millisecond)
		}
	}
	return -1
}

// rearmLost arms again each unfired entry whose watch the kernel dropped
// (its directory was removed). Until the directory is back arm fails and
// the entry stays lost; once it is, arm fires at once if the condition
// already holds, so a file created before the retry is not missed.
func (w *Watcher) rearmLost() {
	w.mu.Lock()
	if time.Since(w.lastRearm) < rearmInterval {
		w.mu.Unlock()
		return
	}
	var lost []*entry
	for _, e := range w.entries {
		if e.lost && !e.fired {
			e.lost = false
			w.dropWatchLocked(e)
			lost = append(lost, e)
		}
	}
	if len(lost) > 0 {
		w.lastRearm = time.Now()
	}
	w.mu.Unlock()

	for _, e := range lost {
		if err := w.arm(e); err != nil {
			w.mu.Lock()
			if w.entries[e.path] == e && !e.fired {
				e.lost = true
			}
			w.mu.Unlock()
			continue
		}
		w.logger.Info("pathwatch: %s %q is watched again", e.trigger, e.path)
	}
}

// dispatch parses inotify events out of buf and notifies matching entries.
func (w *Watcher) dispatch(buf []byte) {
	for off := 0; off+unix.SizeofInotifyEvent <= len(buf); {
		raw := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
		nameStart := off + unix.SizeofInotifyEvent
		nameEnd := nameStart + int(raw.Len)
		if nameEnd > len(buf) {
			break
		}
		name := ""
		if raw.Len > 0 {
			// name is NUL-terminated, possibly NUL-padded.
			b := buf[nameStart:nameEnd]
			for i, c := range b {
				if c == 0 {
					b = b[:i]
					break
				}
			}
			name = string(b)
		}

		w.mu.Lock()

		// The kernel's queue filled and events were dropped (wd is -1).
		// Any unfired entry may have missed its trigger: re-arm them
		// all, which checks each condition afresh.
		if raw.Mask&unix.IN_Q_OVERFLOW != 0 {
			for _, e := range w.entries {
				if !e.fired {
					e.lost = true
				}
			}
			w.lastRearm = time.Time{}
			w.mu.Unlock()
			w.logger.Warn("pathwatch: inotify queue overflowed, re-arming every watch")
			off = nameEnd
			continue
		}

		list := w.byWd[raw.Wd]

		// IN_IGNORED means the kernel removed the watch (target was
		// deleted, or InotifyRmWatch was called). Drop our record. An
		// entry still waiting to fire would never fire again: Run
		// re-arms it once its directory is back.
		if raw.Mask&unix.IN_IGNORED != 0 {
			var lost []*entry
			for _, e := range list {
				if e.wd == raw.Wd {
					e.wd = -1
					e.watching = ""
				}
				if e.dirWd == raw.Wd {
					e.dirWd = -1
				}
				if !e.fired && !e.lost {
					e.lost = true
					lost = append(lost, e)
				}
			}
			delete(w.byWd, raw.Wd)
			w.mu.Unlock()
			for _, e := range lost {
				w.logger.Warn("pathwatch: %s %q lost its watch (directory removed?), retrying every %v",
					e.trigger, e.path, rearmInterval)
			}
			off = nameEnd
			continue
		}

		var matched []*entry
		for _, e := range list {
			if w.eventMatches(e, raw.Wd, raw.Mask, name) {
				matched = append(matched, e)
			}
		}
		w.mu.Unlock()

		for _, e := range matched {
			w.fire(e)
		}
		off = nameEnd
	}
}

// eventMatches decides whether `mask`/`name` on watch `wd` of `e`
// represents the configured trigger condition. Caller holds w.mu.
func (w *Watcher) eventMatches(e *entry, wd int32, mask uint32, name string) bool {
	if e.fired {
		return false
	}
	switch e.trigger {
	case TriggerExists:
		// Watching parent dir for basename appearance.
		return (mask&(unix.IN_CREATE|unix.IN_MOVED_TO) != 0) && name == e.base
	case TriggerChanged, TriggerModified:
		// A file's directory watch is for its name being created,
		// replaced or removed; the directory may be shared with other
		// triggers, so the name must be the file's.
		if e.byName && wd == e.dirWd {
			return name == e.base &&
				mask&(unix.IN_CREATE|unix.IN_DELETE|unix.IN_MOVED_TO|unix.IN_MOVED_FROM) != 0
		}
		// The file's inode, or a directory target and its entries.
		writes := uint32(unix.IN_CLOSE_WRITE)
		if e.trigger == TriggerModified {
			writes |= unix.IN_MODIFY
		}
		if e.byName {
			return mask&writes != 0
		}
		return mask&(writes|unix.IN_CREATE|unix.IN_DELETE|
			unix.IN_MOVED_TO|unix.IN_MOVED_FROM) != 0
	case TriggerDirNotEmpty:
		return mask&(unix.IN_CREATE|unix.IN_MOVED_TO) != 0
	}
	return false
}

// Close stops the Run goroutine and releases the inotify fd. Safe to
// call multiple times.
func (w *Watcher) Close() {
	select {
	case <-w.quit:
		return
	default:
		close(w.quit)
	}
	// Wake Run's poll. The fds are closed only once Run has returned:
	// closed under it, Run could poll or read a number the process had
	// already reused for another file.
	_, _ = unix.Write(w.wakeFd, []byte{1, 0, 0, 0, 0, 0, 0, 0})
	<-w.done
	_ = unix.Close(w.fd)
	_ = unix.Close(w.wakeFd)
}

// errQuit is a sentinel from readWithPoll when Close woke it.
var errQuit = errors.New("pathwatch: quit")

// readWithPoll reads from fd, returning errQuit once wakeFd is
// signalled. A poll timeout (timeout ms) returns (0, nil); Run passes -1
// unless an entry waits to be re-armed, so an idle watcher costs PID 1
// no wakeups.
func readWithPoll(fd, wakeFd int, buf []byte, timeout int) (int, error) {
	for {
		fds := []unix.PollFd{
			{Fd: int32(fd), Events: unix.POLLIN},
			{Fd: int32(wakeFd), Events: unix.POLLIN},
		}
		ready, err := unix.Poll(fds, timeout)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return 0, err
		}
		if ready == 0 {
			return 0, nil
		}
		if fds[1].Revents != 0 {
			return 0, errQuit
		}
		if fds[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) == 0 {
			continue
		}
		n, err := unix.Read(fd, buf)
		if err != nil {
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) {
				continue
			}
			return 0, err
		}
		return n, nil
	}
}

// dirIsEmpty returns true if dir has no entries (excluding . and ..).
func dirIsEmpty(dir string) (bool, error) {
	// O_DIRECTORY: a FIFO put in its place since the watch was added would
	// block the open.
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return true, nil
		}
		// os.ReadDirnames returns io.EOF when truly empty.
		if err.Error() == "EOF" {
			return true, nil
		}
		// Fall through: empty if names is empty.
	}
	return len(names) == 0, nil
}
