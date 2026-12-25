// Package mountwatch provides mount-based activation for slinit: start a
// service when a filesystem is mounted. This is launchd's StartOnMount.
//
// WHY NOT INOTIFY. pkg/pathwatch cannot do this. A mount creates no
// directory entry, so inotify produces no event for it — measured, not
// assumed: an IN_ALL_EVENTS watch on a directory reports nothing at all
// when a filesystem is mounted over it, and the watch stays attached to
// the now-hidden underlying inode. inotify has IN_UNMOUNT and no
// counterpart for mounting.
//
// The mechanism that does work is poll(2) on /proc/self/mountinfo, which
// reports POLLPRI|POLLERR when the mount table changes. It behaves well
// for this: each poll blocks until the next change rather than
// re-asserting, so the loop is not a busy wait. That was worth measuring
// too — a level-triggered reading of the same call would have returned
// immediately forever and burnt a core inside PID 1.
package mountwatch

import (
	"bufio"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// mountInfoPath is the mount table this watcher follows. A variable so a
// test can have it unreadable for a while.
var mountInfoPath = "/proc/self/mountinfo"

// rereadInterval is how often the table is read though the kernel reported
// no change to it: in case it does not report them (a sandbox with a /proc
// of its own). retryInterval is the same after a read that failed, for
// want of a descriptor most likely. Variables for the tests.
var (
	rereadInterval = time.Minute
	retryInterval  = time.Second
)

// At most mountRateBurst re-reads of the mount table per
// mountRateInterval: systemd's DefaultMountRateLimitBurst= and
// DefaultMountRateLimitIntervalSec=. Anyone may mount and unmount FUSE
// filesystems in PID 1's namespace, and each change woke the loop for a
// full parse of the table: 21000 a second, measured, from one process
// looping mount and unmount. Changes past the burst are picked up by
// the re-read that ends the wait, since each read is diffed against the
// last.
const (
	mountRateBurst    = 5
	mountRateInterval = time.Second
)

// AnyMount is the path registration that fires on every new mount,
// whatever it is: launchd's StartOnMount is a boolean with exactly that
// meaning.
const AnyMount = "*"

// Logger is the subset of slinit's logger this package needs.
type Logger interface {
	Info(format string, args ...interface{})
	Warn(format string, args ...interface{})
	Debug(format string, args ...interface{})
}

// Watcher multiplexes one /proc/self/mountinfo poll across many service
// registrations.
type Watcher struct {
	logger Logger

	// fd is the table the loop polls. A bare descriptor, not an os.File:
	// that would be in Go's netpoller as well, and the kernel reports a
	// change once, to whichever poll of the open file asks first
	// (mounts_poll). The runtime took up to 40 of 100 changes from the
	// loop, which read the whole table every second to make up for it.
	fd int
	// kickFd is an eventfd that wakes the poll: for Close, and for a
	// registration that the loop is to look at.
	kickFd int

	stop     chan struct{}
	stopOnce sync.Once

	// wake is signalled by the first Add. Until then Run does not poll
	// at all — see Run for why that matters.
	wake     chan struct{}
	wakeOnce sync.Once

	// done is closed by the poll loop when it exits, so Close can wait
	// for it to stop touching w.fd before closing it. Closing an fd
	// another thread is polling is not merely untidy: the number can be
	// reused by the next open and the poll then watches something else.
	done chan struct{}

	// onRead, when set, is called on each mount-table read. Test seam
	// for the idle-cost guarantee; nil in production.
	onRead func()

	// regs maps a path to its registrations, keyed by the registering
	// service: several services may wait for the same path (or for
	// AnyMount), and each must fire, and be removed, on its own.
	// unchecked holds those whose path has not been found mounted yet and
	// that the loop has not looked at since they registered: the next
	// read that succeeds answers for them.
	mu        sync.Mutex
	regs      map[string]map[string]func()
	unchecked map[string]map[string]bool
	known     mountTable // what the last read found
	closed    bool       // the descriptors are
}

// mountTable maps each mount point to the mounts on it, one unless they
// are stacked, each told by its mount id, device and root. A mount id
// alone does not do: the kernel gives the id of a mount that is gone to
// the next one made. The same file system mounted again at once, with
// nothing else mounted in between, so mostly looks as it did before.
type mountTable map[string][]string

// changes compares t with the table of the read before. appeared holds
// the paths that have become mount points: not one before, or one where
// nothing of what was mounted is left, so that it was unmounted in
// between and mounted again. anyNew reports a mount that was not there,
// one stacked on another included.
func (t mountTable) changes(before mountTable) (appeared []string, anyNew bool) {
	for mp, now := range t {
		kept := 0
		for _, m := range now {
			if slices.Contains(before[mp], m) {
				kept++
			}
		}
		anyNew = anyNew || kept < len(now)
		if kept == 0 {
			appeared = append(appeared, mp)
		}
	}
	return appeared, anyNew
}

// New opens the mount table. The caller must Run it and Close it.
func New(logger Logger) (*Watcher, error) {
	fd, err := unix.Open(mountInfoPath, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("opening the mount table: %w", err)
	}
	kickFd, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("eventfd: %w", err)
	}
	w := &Watcher{
		logger: logger,
		fd:     fd,
		kickFd: kickFd,
		stop:   make(chan struct{}),
		wake:   make(chan struct{}),
		done:   make(chan struct{}),
		regs:   make(map[string]map[string]func()),

		unchecked: make(map[string]map[string]bool),
	}
	// Seed the known set, so the first poll reports what changed rather
	// than treating every filesystem already mounted at boot as news.
	known, err := w.readMountpoints()
	if err != nil {
		unix.Close(fd)
		unix.Close(kickFd)
		return nil, err
	}
	w.known = known

	// The loop is started here rather than by the caller so the file has
	// exactly one owner. It costs nothing until a service registers.
	crashguard.Go("mountwatch.New/run", w.run)
	return w, nil
}

// Add registers fn, on behalf of id (the service's name), to run when
// path becomes a mountpoint. path may be AnyMount to fire on every
// mount. A second Add with the same path and id replaces the first.
//
// For a concrete path that is ALREADY mounted, fn fires immediately:
// "start when /mnt/data is mounted" is a statement about the state the
// service needs, and a service loaded after the mount landed would
// otherwise wait for an unmount-remount cycle that never comes. The
// AnyMount form does not fire on Add, because there is no "already" for
// it — every mount is the event.
func (w *Watcher) Add(path, id string, fn func()) error {
	if path == "" {
		return fmt.Errorf("empty mount path")
	}
	if path != AnyMount && !strings.HasPrefix(path, "/") {
		return fmt.Errorf("mount path %q is not absolute", path)
	}

	// Registered first, and as not looked at yet: from here on the next
	// read of the loop answers for the path, if the one below does not.
	// Read first, a mount that landed before the registration was seen by
	// neither, the loop taking it for one that was there all along.
	w.mu.Lock()
	if w.regs[path] == nil {
		w.regs[path] = make(map[string]func())
	}
	w.regs[path][id] = fn
	delete(w.unchecked[path], id)
	if path != AnyMount {
		if w.unchecked[path] == nil {
			w.unchecked[path] = make(map[string]bool)
		}
		w.unchecked[path][id] = true
	}
	w.mu.Unlock()

	// Checked against a fresh read, not the set seeded at New: a path
	// mounted between startup and this registration is mounted now, and
	// that is the question being asked.
	already := false
	if path != AnyMount {
		current, err := w.readMountpoints()
		if err != nil {
			w.logger.Warn("mountwatch: is %s mounted: %v; looking again", path, err)
		}
		if current[path] != nil {
			w.mu.Lock()
			already = w.unchecked[path][id] // else the loop has fired it
			delete(w.unchecked[path], id)
			w.mu.Unlock()
		}
	}

	w.wakeOnce.Do(func() { close(w.wake) })
	if !already {
		w.kick()
	}

	if already {
		w.logger.Debug("mountwatch: %s is already mounted, firing on arm", path)
		fn()
	}
	return nil
}

// Remove drops id's registration for path, leaving any other service's
// registration for the same path in place.
func (w *Watcher) Remove(path, id string) {
	w.mu.Lock()
	delete(w.regs[path], id)
	delete(w.unchecked[path], id)
	if len(w.regs[path]) == 0 {
		delete(w.regs, path)
	}
	w.mu.Unlock()
}

// run polls the mount table until Close. Started by New.
func (w *Watcher) run() {
	defer close(w.done)
	// Idle cost has to be zero. Until some service declares
	// start-on-mount there is nothing to notice, and a once-per-second
	// wakeup in PID 1 on every system that never uses the directive
	// would be a regression nobody asked for — path activation sets the
	// bar here, since an inotify read costs literally nothing while it
	// waits. So this blocks until the first Add.
	select {
	case <-w.wake:
	case <-w.stop:
		return
	}

	// Re-seed now that watching has actually begun. Filesystems the boot
	// sequence mounted between New and the first registration are not
	// news: without this the wildcard form fires for /dev/pts and
	// friends on every boot.
	if known, err := w.readMountpoints(); err == nil {
		w.mu.Lock()
		w.known = known
		w.mu.Unlock()
	}

	var windowStart time.Time
	inWindow := 0
	timeout := rereadInterval
	for {
		select {
		case <-w.stop:
			return
		default:
		}

		// POLLIN is deliberately NOT requested. mounts_poll() always
		// returns EPOLLIN|EPOLLRDNORM and adds EPOLLERR|EPOLLPRI only
		// when the namespace's mount-event counter has moved, so asking
		// for POLLIN makes poll return instantly, every time: measured
		// at 23,289 iterations in one second inside the test VM, which
		// is a core burnt in PID 1 for nothing.
		fds := []unix.PollFd{{
			Fd:     int32(w.fd),
			Events: unix.POLLPRI | unix.POLLERR,
		}, {
			Fd:     int32(w.kickFd),
			Events: unix.POLLIN,
		}}
		_, err := unix.Poll(fds, int(timeout.Milliseconds()))
		if err != nil && err != unix.EINTR {
			w.logger.Warn("mountwatch: poll failed, falling back to the "+
				"interval re-read only: %v", err)
			select {
			case <-w.stop:
				return
			case <-time.After(retryInterval):
			}
		}
		if fds[1].Revents != 0 {
			var b [8]byte
			_, _ = unix.Read(w.kickFd, b[:])
		}

		// The table is diffed on every wake, whatever it was for. A
		// change that comes while it is read is reported by the next
		// poll: the kernel keeps count for the open file.
		now := time.Now()
		if now.Sub(windowStart) >= mountRateInterval {
			windowStart, inWindow = now, 0
		}
		if inWindow >= mountRateBurst {
			select {
			case <-w.stop:
				return
			case <-time.After(windowStart.Add(mountRateInterval).Sub(now)):
			}
			windowStart, inWindow = time.Now(), 0
		}
		inWindow++
		timeout = rereadInterval
		if !w.dispatch() {
			timeout = retryInterval
		}
	}
}

// kick wakes the loop.
func (w *Watcher) kick() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		_, _ = unix.Write(w.kickFd, []byte{1, 0, 0, 0, 0, 0, 0, 0})
	}
}

// dispatch re-reads the table and fires the registrations whose
// mountpoint has just appeared. False: the table could not be read.
func (w *Watcher) dispatch() bool {
	current, err := w.readMountpoints()
	if err != nil {
		w.logger.Warn("mountwatch: re-reading the mount table: %v", err)
		return false
	}

	w.mu.Lock()
	var fire []func()
	appeared, anyNew := current.changes(w.known)
	// Registered without a look at the table: mounted since before then
	// counts as Add's "already mounted" does. One that has just appeared
	// fires below, with the others of its path.
	for path, ids := range w.unchecked {
		if current[path] != nil && !slices.Contains(appeared, path) {
			for id := range ids {
				fire = append(fire, w.regs[path][id])
			}
		}
	}
	clear(w.unchecked)
	w.known = current
	for _, mp := range appeared {
		for _, fn := range w.regs[mp] {
			fire = append(fire, fn)
		}
	}
	if anyNew {
		for _, fn := range w.regs[AnyMount] {
			fire = append(fire, fn)
		}
	}
	w.mu.Unlock()

	// Callbacks run outside the lock: one of them starting a service
	// must not be able to block the next mount event behind this one.
	for _, fn := range fire {
		fn()
	}
	return true
}

// readMountpoints returns the mount points in the table, with what is
// mounted on each.
//
// It OPENS THE FILE FRESH every time rather than rewinding the fd used
// for poll. That is not a style choice. /proc/self/mountinfo is a
// seq_file, and seeking it back to zero does not reliably regenerate
// its contents: measured inside the test VM, a watcher that seeked and
// re-read reported the same 7 mount points before and after a tmpfs
// mount that /proc/1/mountinfo plainly showed. Nothing ever looked
// newly mounted, so nothing ever fired, and there was no error anywhere
// to say so.
//
// Field 5 is the mount point and it is octal-escaped by the kernel for
// space, tab, newline and backslash, so a path with a space in it would
// otherwise never match a registration.
func (w *Watcher) readMountpoints() (mountTable, error) {
	if w.onRead != nil {
		w.onRead()
	}
	f, err := os.Open(mountInfoPath)
	if err != nil {
		return nil, fmt.Errorf("opening the mount table: %w", err)
	}
	defer f.Close()

	out := make(mountTable)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		fields := strings.Split(sc.Text(), " ") // other white space can be in a name
		if len(fields) < 5 {
			continue
		}
		mp := unescapeMountPath(fields[4])
		out[mp] = append(out[mp], fields[0]+" "+fields[2]+" "+fields[3])
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading the mount table: %w", err)
	}
	return out, nil
}

// unescapeMountPath reverses the kernel's octal escaping in
// /proc/*/mountinfo. Only four characters are ever escaped there, so
// this is not a general octal decoder.
func unescapeMountPath(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			switch s[i+1 : i+4] {
			case "040":
				b.WriteByte(' ')
				i += 3
				continue
			case "011":
				b.WriteByte('\t')
				i += 3
				continue
			case "012":
				b.WriteByte('\n')
				i += 3
				continue
			case "134":
				b.WriteByte('\\')
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// Close stops Run and releases the mount table.
func (w *Watcher) Close() {
	w.stopOnce.Do(func() {
		close(w.stop)
		w.kick()
		<-w.done
		w.mu.Lock()
		defer w.mu.Unlock()
		w.closed = true
		unix.Close(w.fd)
		unix.Close(w.kickFd)
	})
}

// Watching reports whether any service has registered, i.e. whether the
// poll loop is doing anything at all. Exists for the test that holds the
// idle-cost promise.
func (w *Watcher) Watching() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.regs) > 0
}
