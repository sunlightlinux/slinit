// Package pathwatch provides inotify-based path activation for slinit
// services. A service declares start-on-path-* stanzas, each naming a
// path and a filesystem condition (the path exists, changed, was
// modified, a directory is not empty); the watcher calls the service's
// start callback when any of them is met. It fires once per arming;
// the caller re-arms the registration when the service becomes
// inactive again, mirroring systemd path-unit one-shot semantics.
//
// One Watcher serves every service through a single inotify fd.
// inotify keeps one watch descriptor per inode, so watches are shared:
// each descriptor carries the list of specs that use it, and is
// removed from the kernel only when the last one lets go.
//
// A path that does not exist yet is waited for as systemd waits for it
// (src/core/path.c, path_spec_watch): the nearest existing ancestor is
// watched for the next component of the path to appear, and the watch
// moves down as directories are created, and back up as they are
// removed. Every step adds the watch first and checks the filesystem
// after, so a component created between the two is not missed.
package pathwatch

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/safepath"
	"github.com/sunlightlinux/slinit/pkg/posixglob"
)

// Trigger selects the filesystem condition that activates the service.
type Trigger int

const (
	// TriggerNone means no trigger configured (zero value).
	TriggerNone Trigger = 0
	// TriggerExists fires when the path exists, at once if it already
	// does when armed.
	TriggerExists Trigger = 1
	// TriggerChanged fires when the path is written and closed (file),
	// has entries created/removed/renamed (directory), has its metadata
	// changed (IN_ATTRIB: touch, chmod, chown, an extended attribute; of
	// an entry too, for a directory), or appears, disappears or is
	// replaced: path.c's flags for PathChanged=.
	TriggerChanged Trigger = 2
	// TriggerModified is TriggerChanged plus every write (IN_MODIFY).
	TriggerModified Trigger = 3
	// TriggerDirNotEmpty fires when the directory contains at least one
	// entry, at once if it already does when armed.
	TriggerDirNotEmpty Trigger = 4
	// TriggerExistsGlob fires when something matches the path, a glob(3)
	// pattern with braces, at once if it already does when armed. As in
	// systemd only the directory of the first component with a wildcard is
	// watched: under /srv/*/ready a new directory in /srv is seen, with
	// what is in it by then, and a ready made in one that was there is not.
	TriggerExistsGlob Trigger = 5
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
	case TriggerExistsGlob:
		return "start-on-path-exists-glob"
	default:
		return "none"
	}
}

// Spec is one path a registration watches and the condition on it. For a
// TriggerExistsGlob one Path is the pattern, and in the callback the path
// that matched it.
type Spec struct {
	Path    string
	Trigger Trigger
}

// MakeDirectories creates the paths of specs, parents included, with the
// Unix permission bits mode (less the umask), as systemd's MakeDirectory=
// does for the paths of a path unit before it watches them (path.c
// path_spec_mkdir, mkdir_p_label): every one but a TriggerExists or
// TriggerExistsGlob path, which systemd leaves alone. Every directory it makes, a parent as well,
// has that mode, as in systemd, and as there the kernel keeps the sticky
// bit and drops setuid and setgid on mkdir. A path that cannot be made is
// reported and the rest still are.
func MakeDirectories(specs []Spec, unixMode uint32) []error {
	perm := unixMode & 0o1777 // mkdirat(2) takes the sticky bit as is
	var errs []error
	for _, s := range specs {
		if s.Trigger == TriggerExists || s.Trigger == TriggerExistsGlob {
			continue
		}
		// Made one component at a time under safepath's rule: a
		// symlink a service's user planted on the path does not have
		// root make directories in its target.
		if err := safepath.MkdirAllFor(s.Path, perm, mkdirSelf()); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// Logger is the minimum interface pathwatch needs.
type Logger interface {
	Info(format string, args ...interface{})
	Warn(format string, args ...interface{})
	Error(format string, args ...interface{})
}

// Registration is one service's path activation: its specs, the
// callback, and the one-shot and rate-limit state they share. Any spec
// meeting its condition fires the registration, as any path of a
// systemd path unit starts its service.
type Registration struct {
	w     *Watcher
	name  string
	specs []*spec
	fn    func(Spec)

	// Protected by Watcher.mu.
	fired   bool // one-shot: ignore further events until Rearm
	removed bool // Remove was called; nothing may install a watch

	// Trigger rate limit (systemd's TriggerLimitIntervalSec/Burst).
	limitStart time.Time // start of the current interval
	limitCount int       // fires in it
	limited    bool      // limit hit: Rearm leaves the registration fired
	limit      Limit     // set by Register alone
}

// Limit is how often a registration may fire: Burst times in Interval. The
// zero Limit is systemd's default, and a Burst below 0 none at all.
type Limit struct {
	Burst    int
	Interval time.Duration
}

// spec is one watched path of a registration.
type spec struct {
	reg     *Registration
	path    string
	parent  string
	base    string
	trigger Trigger
	// TriggerExistsGlob: path is the directory to watch, glob the whole
	// pattern and first its component below path.
	glob, first string

	// armMu serializes building this spec's watches (Register, Rearm,
	// Run's re-watch after an event). It is taken before Watcher.mu and
	// never held while a callback runs. Remove does not take it, so a
	// path on a hung filesystem cannot block a service unload.
	armMu sync.Mutex

	// Protected by Watcher.mu. Exactly one of the two shapes holds:
	// the path exists and targetWd (plus dirWd on its parent) is set,
	// or it does not and ancWd watches the nearest existing ancestor for
	// the component next.
	targetWd int32
	dirWd    int32
	ancWd    int32
	next     string
	// compWds watch each component of the path itself, symlinks not
	// followed, for being moved or removed (watchComponents).
	compWds []int32
	isDir   bool   // the target was a directory when watched
	existed bool   // changed/modified: the path existed at the last check
	touched []bool // slots the current watch step added (index in slots())
	lost    bool   // needs re-watching by Run (error, overflow)
	mounted bool   // lost for a Recheck: a mount is not a change
	failing bool   // the last watch attempt failed (logged once)
	notDir  bool   // directory-not-empty on a non-directory (logged once)
	match   string // TriggerExistsGlob: what the last check found
}

// name is the path as configured, for the logs and Specs.
func (s *spec) name() string {
	if s.trigger == TriggerExistsGlob {
		return s.glob
	}
	return s.path
}

// The trigger rate limit, systemd's defaults for a path unit
// (TriggerLimitIntervalSec=2s, TriggerLimitBurst=200). A service that
// fails while its condition still holds is re-armed and fired again at
// once; without a limit PID 1 forks it in a tight loop.
const (
	triggerLimitInterval = 2 * time.Second
	triggerLimitBurst    = 200
)

// maxWalkSteps bounds one re-watch: each step either settles or finds
// a component that appeared between adding a watch and checking for it,
// and goes one level deeper. A path whose components are created and
// removed faster than that is retried by Run a second later instead of
// spinning PID 1.
const maxWalkSteps = 64

// Masks. A directory watched in place of a missing path waits for its
// next component; the parent of an existing path watches its name, so
// a replacement or removal is seen; the target's own mask depends on
// the trigger.
const (
	selfGone  = unix.IN_DELETE_SELF | unix.IN_MOVE_SELF
	nameMask  = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MOVED_TO | unix.IN_MOVED_FROM
	ancMask   = unix.IN_CREATE | unix.IN_MOVED_TO | selfGone | unix.IN_ONLYDIR
	dirMask   = nameMask | selfGone | unix.IN_ONLYDIR
	appearing = unix.IN_CREATE | unix.IN_MOVED_TO
)

// Watcher multiplexes a single inotify fd across many registrations.
type Watcher struct {
	fd     int
	wakeFd int // eventfd Close and kick write to, so Run's poll needs no timeout
	// fdsClosed is set under mu once Close has closed fd and wakeFd, so a
	// late kick does not write to a number reused for another file.
	fdsClosed bool
	logger    Logger

	mu   sync.Mutex
	regs map[*Registration]struct{}
	byWd map[int32][]*spec // wd → specs using it (one wd per inode)

	lastRearm time.Time // last rearmLost pass

	// IN_IGNORED bookkeeping for addWatch: ignoredSeq counts the ones
	// Run handled, ignored maps a descriptor to the count when it was
	// last ignored, kept only while an add is in flight (adding > 0).
	ignoredSeq uint64
	ignored    map[int32]uint64
	adding     int

	// testAfterAdd, when set, runs between the kernel add and the
	// bookkeeping (tests inject an IN_IGNORED there).
	testAfterAdd func(wd int32)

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
		regs:    make(map[*Registration]struct{}),
		byWd:    make(map[int32][]*spec),
		ignored: make(map[int32]uint64),
		quit:    make(chan struct{}),
		done:    make(chan struct{}),
	}, nil
}

// Register watches specs for one service (name is for logs) and calls
// fn with the spec that met its condition. fn may be called from the
// Run goroutine, or synchronously from Register and Rearm for a
// condition that already holds; it must not block or call back into the
// Watcher on the same goroutine.
//
// An error means the configuration is unusable (no spec, a relative
// path, an unknown trigger) and nothing is watched. A path that does not
// exist is not an error: it is waited for. A watch the kernel refuses
// (the watch limit, a permission) is logged and retried every second.
// Several registrations may watch the same path.
func (w *Watcher) Register(name string, specs []Spec, fn func(Spec)) (*Registration, error) {
	return w.RegisterLimited(name, specs, Limit{}, fn)
}

// RegisterLimited is Register with a trigger limit of its own.
func (w *Watcher) RegisterLimited(name string, specs []Spec, limit Limit, fn func(Spec)) (*Registration, error) {
	if limit == (Limit{}) {
		limit = Limit{triggerLimitBurst, triggerLimitInterval}
	}
	if len(specs) == 0 {
		return nil, errors.New("no path to watch")
	}
	r := &Registration{w: w, name: name, fn: fn, limit: limit}
	seen := make(map[Spec]bool)
	for _, sp := range specs {
		if !filepath.IsAbs(sp.Path) {
			return nil, fmt.Errorf("path must be absolute: %q", sp.Path)
		}
		if sp.Trigger < TriggerExists || sp.Trigger > TriggerExistsGlob {
			return nil, fmt.Errorf("invalid trigger %d for %q", sp.Trigger, sp.Path)
		}
		sp.Path = filepath.Clean(sp.Path)
		if seen[sp] {
			continue
		}
		seen[sp] = true
		path, first, glob := sp.Path, "", ""
		if sp.Trigger == TriggerExistsGlob {
			glob = sp.Path
			path, first = posixglob.Base(glob)
		}
		s := &spec{
			reg:      r,
			path:     path,
			glob:     glob,
			first:    first,
			parent:   filepath.Dir(path),
			base:     filepath.Base(path),
			trigger:  sp.Trigger,
			targetWd: -1,
			dirWd:    -1,
			ancWd:    -1,
		}
		if s.path != "/" {
			s.compWds = make([]int32, strings.Count(s.path, "/"))
		}
		for i := range s.compWds {
			s.compWds[i] = -1
		}
		s.touched = make([]bool, len(s.slots()))
		r.specs = append(r.specs, s)
	}
	w.mu.Lock()
	w.regs[r] = struct{}{}
	w.mu.Unlock()
	r.arm(true)
	return r, nil
}

// Specs returns the registration's specs, cleaned and de-duplicated.
func (r *Registration) Specs() []Spec {
	out := make([]Spec, len(r.specs))
	for i, s := range r.specs {
		out[i] = Spec{Path: s.name(), Trigger: s.trigger}
	}
	return out
}

// arm watches every spec, firing on the first whose condition holds.
func (r *Registration) arm(initial bool) {
	for _, s := range r.specs {
		if r.w.watchSpec(s, initial, !initial) {
			r.w.fire(s)
			return
		}
	}
}

// Rearm clears the one-shot fired flag and checks every spec again, so
// the service can be activated again. Called when the service becomes
// inactive. Safe to call concurrently; a no-op after Remove, while
// armed, or once the trigger limit is hit.
func (r *Registration) Rearm() { r.rearm(false) }

// RearmNext is Rearm for a service that did not start, or would not: the
// paths are watched for their next change, and a condition that holds
// already (a path that exists, a directory with entries) does not fire
// until it is met anew.
func (r *Registration) RearmNext() { r.rearm(true) }

func (r *Registration) rearm(next bool) {
	w := r.w
	w.mu.Lock()
	if r.removed || !r.fired || r.limited {
		w.mu.Unlock()
		return
	}
	r.fired = false
	for _, s := range r.specs {
		s.lost = false
		// Start from no watch, as systemd does (path_unwatch while
		// running): an inotify watch kept across the run would deliver
		// events still queued from before the service stopped, firing
		// it again for a write it has seen. A watch no other spec
		// uses gets a new descriptor, and the old one's events are
		// dropped as unknown.
		w.dropSpecLocked(s)
	}
	w.mu.Unlock()
	if next {
		for _, s := range r.specs {
			w.watchSpec(s, false, true)
		}
		return
	}
	r.arm(false)
}

// ResetLimit lifts a trigger limit, so the next Rearm arms again.
// Called when the service is started by other means. No I/O.
func (r *Registration) ResetLimit() {
	r.w.mu.Lock()
	defer r.w.mu.Unlock()
	if r.limited {
		r.limited = false
		r.limitStart = time.Time{}
		r.limitCount = 0
	}
}

// Remove cancels the registration and drops its watches. It does no
// path lookup, so it cannot block on a hung filesystem; a watch being
// built concurrently is dropped as soon as it is added. Idempotent.
func (r *Registration) Remove() {
	w := r.w
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.removed {
		return
	}
	r.removed = true
	for _, s := range r.specs {
		w.dropSpecLocked(s)
		s.lost = false
	}
	delete(w.regs, r)
}

// dropSpecLocked detaches s from all its watch descriptors. Caller
// holds w.mu.
func (w *Watcher) dropSpecLocked(s *spec) {
	for _, slot := range s.slots() {
		w.unlinkLocked(s, *slot)
		*slot = -1
	}
	s.next = ""
}

// dropUntouchedLocked detaches s from the watches the last step did
// not add. Caller holds w.mu.
func (w *Watcher) dropUntouchedLocked(s *spec) {
	for i, slot := range s.slots() {
		if !s.touched[i] {
			w.unlinkLocked(s, *slot)
			*slot = -1
		}
	}
	if s.ancWd < 0 {
		s.next = ""
	}
}

// slots are s's watch descriptor fields; touched[i] is slot i's.
func (s *spec) slots() []*int32 {
	out := make([]*int32, 0, 3+len(s.compWds))
	out = append(out, &s.targetWd, &s.dirWd, &s.ancWd)
	for i := range s.compWds {
		out = append(out, &s.compWds[i])
	}
	return out
}

// unlinkLocked detaches s from wd, removing the inotify watch only when
// no other spec uses it. The kernel mask keeps the bits s added; events
// no remaining spec wants are filtered in specEvent. Caller holds w.mu.
func (w *Watcher) unlinkLocked(s *spec, wd int32) {
	if wd < 0 {
		return
	}
	list := w.byWd[wd]
	for i, other := range list {
		if other == s {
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

// errRemoved: the registration was removed while a watch was built.
var errRemoved = errors.New("registration removed")

// addWatch adds an inotify watch on target and records it in *slot.
// The kernel call is made outside w.mu (it resolves a path, which may
// block), the bookkeeping under it.
//
// The descriptor the kernel returns can die before w.mu is taken: its
// inode removed, or its last other user dropping it (unlinkLocked). If
// Run reads that IN_IGNORED in the window, it finds no record of s on
// the descriptor, and s would keep a watch that can never report
// again. So every IN_IGNORED Run handles bumps ignoredSeq and is noted
// in ignored while an add is in flight; an add whose descriptor was
// ignored after its call began asks the kernel again, which returns a
// live descriptor or the error for a path that is gone.
func (w *Watcher) addWatch(s *spec, slot *int32, target string, mask uint32) error {
	for attempt := 0; ; attempt++ {
		w.mu.Lock()
		seq := w.ignoredSeq
		w.adding++
		w.mu.Unlock()

		wd, err := unix.InotifyAddWatch(w.fd, target, mask|unix.IN_MASK_ADD)
		if w.testAfterAdd != nil && err == nil {
			w.testAfterAdd(int32(wd))
		}

		w.mu.Lock()
		w.adding--
		stale := err == nil && w.ignored[int32(wd)] > seq
		if w.adding == 0 {
			clear(w.ignored)
		}
		if err != nil {
			w.mu.Unlock()
			return err
		}
		if !stale {
			err = w.recordWatchLocked(s, slot, wd)
			w.mu.Unlock()
			return err
		}
		w.mu.Unlock()
		if attempt >= maxStaleAdds {
			return fmt.Errorf("inotify_add_watch %q: the watch was removed under every one of %d attempts", target, maxStaleAdds+1)
		}
	}
}

// maxStaleAdds bounds addWatch's retries of a descriptor that died
// while it was being added.
const maxStaleAdds = 8

// recordWatchLocked records the live descriptor wd for s's slot.
// Caller holds w.mu.
func (w *Watcher) recordWatchLocked(s *spec, slot *int32, wd int) error {
	if s.reg.removed {
		if len(w.byWd[int32(wd)]) == 0 {
			_, _ = unix.InotifyRmWatch(w.fd, uint32(wd))
			delete(w.byWd, int32(wd))
		}
		return errRemoved
	}
	for i, sl := range s.slots() {
		if sl == slot {
			s.touched[i] = true
		}
	}
	if *slot == int32(wd) {
		return nil
	}
	w.unlinkLocked(s, *slot)
	*slot = int32(wd)
	w.byWd[int32(wd)] = append(w.byWd[int32(wd)], s)
	return nil
}

// watchSpec rebuilds s's watches for the current state of the
// filesystem and reports whether its condition holds. initial is the
// registration's first check, rearm one after the service stopped:
// neither counts a changed/modified path's appearance or disappearance
// since the last check as a change, as in systemd's
// path_spec_check_good. A failure marks s lost for Run to retry.
func (w *Watcher) watchSpec(s *spec, initial, rearm bool) bool {
	s.armMu.Lock()
	defer s.armMu.Unlock()

	w.mu.Lock()
	holder, mounted := s.holderLocked(), s.mounted
	s.mounted = false
	w.mu.Unlock()

	var err error
	for step := 0; step < maxWalkSteps; step++ {
		w.mu.Lock()
		if s.reg.removed || s.reg.fired {
			w.mu.Unlock()
			return false
		}
		clear(s.touched)
		w.mu.Unlock()

		// The new watches are added before the old ones are dropped,
		// so a watch kept across the step (the same inode) is never
		// briefly missing, and its events are not lost.
		var good, again bool
		err = w.watchComponents(s)
		if err == nil {
			good, again, err = w.watchStep(s, initial, rearm)
		}
		if errors.Is(err, errRemoved) {
			return false
		}
		if err != nil {
			break
		}
		w.mu.Lock()
		w.dropUntouchedLocked(s)
		w.mu.Unlock()
		if again {
			continue
		}
		w.mu.Lock()
		recovered := s.failing
		s.failing = false
		s.lost = false
		if mounted && good && holder >= 0 && (s.trigger == TriggerChanged || s.trigger == TriggerModified) {
			// It came or went. With the directory it was in, under or
			// on a mount, that is no change of the path, as it is none
			// at the first check.
			good = slices.Contains(s.compWds, holder)
		}
		w.mu.Unlock()
		if recovered {
			w.logger.Info("pathwatch: %s %q is watched again", s.trigger, s.name())
		}
		return good
	}
	if err == nil {
		err = fmt.Errorf("the path changed under every one of %d attempts", maxWalkSteps)
	}
	w.mu.Lock()
	if s.reg.removed {
		w.mu.Unlock()
		return false
	}
	w.dropSpecLocked(s)
	s.lost = true
	logIt := !s.failing
	s.failing = true
	// Run may be idle in a poll with no timeout (nothing was lost when
	// it computed it): wake it, so it polls at rearmInterval and the
	// retry the log line promises happens. watchSpec is also called from
	// Register and Rearm, outside Run's goroutine.
	w.kickLocked()
	w.mu.Unlock()
	if logIt {
		w.logger.Warn("pathwatch: %s %q: cannot watch: %v; retrying every %v",
			s.trigger, s.name(), err, rearmInterval)
	}
	return false
}

// holderLocked is the watch on the directory the path, or what is missing
// of it, is in or is to appear in; -1 when there is none. Caller holds w.mu.
func (s *spec) holderLocked() int32 {
	if !s.existed {
		if len(s.compWds) == 0 || s.compWds[0] < 0 {
			return -1 // "/", which no mount hides and compWds does not have
		}
		return s.ancWd
	}
	if n := len(s.compWds); n > 1 {
		return s.compWds[n-2]
	}
	return -1
}

// watchComponents watches every component of s's path, as far as it
// exists, for being moved or removed: the last one if it is a symlink,
// and those on the way to it. The watch on the target is on an inode, and
// hears nothing when the path comes to lead elsewhere: a symlink (current
// -> release-7) is replaced, or a directory above is renamed. The path
// was then watched at its old place for good. systemd watches them all
// too (path_spec_watch). Before the target, so that a change between the
// two is heard.
func (w *Watcher) watchComponents(s *spec) error {
	n := 0
	for i := 1; i <= len(s.path) && n < len(s.compWds); i++ {
		if i < len(s.path) && s.path[i] != '/' {
			continue
		}
		err := w.addWatch(s, &s.compWds[n], s.path[:i], selfGone|unix.IN_DONT_FOLLOW)
		if err != nil {
			if missing(err) || errors.Is(err, unix.EACCES) {
				return nil // watchStep waits for it
			}
			return err
		}
		n++
	}
	return nil
}

// watchStep is one attempt of watchSpec. again: a component appeared
// between adding a watch and checking for it; watch from scratch.
func (w *Watcher) watchStep(s *spec, initial, rearm bool) (good, again bool, err error) {
	exists := false
	switch s.trigger {
	case TriggerExists:
		if _, serr := os.Stat(s.path); serr == nil {
			return true, false, nil
		}

	case TriggerChanged, TriggerModified:
		info, serr := os.Stat(s.path)
		if serr != nil {
			break
		}
		mask := uint32(unix.IN_CLOSE_WRITE | unix.IN_ATTRIB | selfGone)
		if s.trigger == TriggerModified {
			mask |= unix.IN_MODIFY
		}
		if info.IsDir() {
			mask |= nameMask
		}
		// A file needs its directory watched too. A watch on its inode
		// alone dies when the file is replaced by rename, the way
		// editors and package managers write; a watch on the directory
		// for writes would wake PID 1 for every write to every file in
		// it (/run, /var/log). So the directory is watched for names
		// only, filtered by basename, and the inode for its writes. A
		// directory needs no such watch: its removal or replacement
		// ends its inode's watch (IN_DELETE_SELF / IN_MOVE_SELF), and
		// the parent's every entry would wake PID 1 for nothing.
		if err := w.addWatch(s, &s.targetWd, s.path, mask); err != nil {
			if !missing(err) {
				return false, false, err
			}
			break
		}
		if !info.IsDir() {
			if err := w.watchParent(s); err != nil {
				return false, false, err
			}
		}
		w.mu.Lock()
		s.isDir = info.IsDir()
		w.mu.Unlock()
		exists = true

	case TriggerExistsGlob:
		err := w.addWatch(s, &s.targetWd, s.path, ancMask)
		if err != nil {
			// watchAncestor waits for a directory to come, or for one in
			// the place of a file.
			if !missing(err) {
				return false, false, err
			}
			break
		}
		// After the watch, as for a directory's entries below.
		if m := posixglob.GlobBrace(s.glob); len(m) > 0 {
			w.mu.Lock()
			s.match = m[0]
			w.mu.Unlock()
			return true, false, nil
		}
		return false, false, nil

	case TriggerDirNotEmpty:
		err := w.addWatch(s, &s.targetWd, s.path, appearing|selfGone|unix.IN_ONLYDIR)
		if errors.Is(err, unix.ENOTDIR) {
			if _, serr := os.Lstat(s.path); serr == nil {
				// It is there but not a directory: wait for its name
				// to be replaced.
				w.mu.Lock()
				logIt := !s.notDir
				s.notDir = true
				w.mu.Unlock()
				if logIt {
					w.logger.Warn("pathwatch: %s %q is not a directory; waiting for it to become one",
						s.trigger, s.name())
				}
				return false, false, w.watchParent(s)
			}
		}
		if err != nil {
			if !missing(err) {
				return false, false, err
			}
			break
		}
		// No parent watch, as for a changed directory: its own watch
		// reports it removed or replaced.
		w.mu.Lock()
		s.notDir = false
		w.mu.Unlock()
		// After the watch: an entry made before it is seen here, one
		// made after by the watch.
		empty, derr := dirIsEmpty(s.path)
		if derr != nil {
			if missing(derr) {
				return false, true, nil
			}
			return false, false, derr
		}
		return !empty, false, nil
	}

	if !exists {
		again, err = w.watchAncestor(s)
		if err != nil || again {
			return false, again, err
		}
	}
	if s.trigger == TriggerChanged || s.trigger == TriggerModified {
		w.mu.Lock()
		good = !initial && !rearm && exists != s.existed
		s.existed = exists
		w.mu.Unlock()
	}
	return good, false, nil
}

// watchParent watches the parent of an existing path for its name, so
// its replacement or removal is seen.
func (w *Watcher) watchParent(s *spec) error {
	if s.parent == s.path { // "/"
		return nil
	}
	err := w.addWatch(s, &s.dirWd, s.parent, dirMask)
	if err != nil && missing(err) {
		// The parent went away after the path was found; the watch on
		// the path reports it gone.
		return nil
	}
	return err
}

// watchAncestor watches the nearest existing ancestor of the missing
// path for the next component to appear. The watch is added before the
// check for that component, so one created in between is seen by the
// check (again) if not by the watch.
//
// A component that is there but cannot be watched — a file where a
// directory belongs, a directory slinit may not read (a --user
// instance) — is not one that appeared: the walk settles on its parent
// and waits for it to be replaced, as systemd does, rather than going
// round again.
func (w *Watcher) watchAncestor(s *spec) (again bool, err error) {
	childDenied := false
	for dir := s.parent; ; dir = filepath.Dir(dir) {
		aerr := w.addWatch(s, &s.ancWd, dir, ancMask)
		if aerr == nil {
			next := strings.TrimPrefix(s.path[len(dir):], "/")
			if i := strings.IndexByte(next, '/'); i >= 0 {
				next = next[:i]
			}
			w.mu.Lock()
			s.next = next
			w.mu.Unlock()
			if childDenied {
				return false, nil
			}
			child := filepath.Join(dir, next)
			if info, serr := os.Stat(child); serr == nil && (child == s.path || info.IsDir()) {
				return true, nil
			}
			return false, nil
		}
		if errors.Is(aerr, errRemoved) || (!missing(aerr) && !errors.Is(aerr, unix.EACCES)) {
			return false, aerr
		}
		if dir == "/" {
			return false, aerr
		}
		childDenied = errors.Is(aerr, unix.EACCES)
	}
}

// missing reports a lookup error meaning the path is not (or no
// longer) there.
func missing(err error) bool {
	return errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) ||
		errors.Is(err, os.ErrNotExist)
}

// fire runs s's registration callback once per arming. The fired flag
// flips under w.mu; the callback runs without it.
func (w *Watcher) fire(s *spec) {
	r := s.reg
	w.mu.Lock()
	if r.fired || r.removed {
		w.mu.Unlock()
		return
	}
	r.fired = true
	now := time.Now()
	if now.Sub(r.limitStart) > r.limit.Interval {
		r.limitStart = now
		r.limitCount = 0
	}
	if r.limit.Burst >= 0 && r.limitCount >= r.limit.Burst {
		r.limited = true
		w.mu.Unlock()
		w.logger.Warn("pathwatch: %s: %s %q: trigger limit hit (%d in %v), refusing further activation until the service is started or reloaded",
			r.name, s.trigger, s.name(), r.limit.Burst, r.limit.Interval)
		return
	}
	r.limitCount++
	fn, path := r.fn, s.path
	if s.trigger == TriggerExistsGlob {
		path = filepath.Clean(s.match)
	}
	w.mu.Unlock()
	if fn != nil {
		fn(Spec{Path: path, Trigger: s.trigger})
	}
}

// Run reads inotify events in a loop and dispatches them. Returns when
// Close() is called or the inotify fd fails.
func (w *Watcher) Run() {
	defer close(w.done)
	var buf [16 * 1024]byte
	for {
		n, err := readWithPoll(w.fd, w.wakeFd, buf[:], w.pollTimeout(), w.quit)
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

// rearmInterval is how often Run retries a spec it could not watch.
const rearmInterval = time.Second

// pollTimeout is Run's poll timeout in ms: rearmInterval while a spec
// waits to be re-watched, otherwise none, so an idle watcher costs PID 1
// no wakeups.
func (w *Watcher) pollTimeout() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	for r := range w.regs {
		if r.fired {
			continue
		}
		for _, s := range r.specs {
			if s.lost {
				return int(rearmInterval / time.Millisecond)
			}
		}
	}
	return -1
}

// rearmLost re-watches each spec of an unfired registration marked
// lost: one whose watch failed, or every one after a queue overflow.
// Re-watching checks the condition afresh, so a trigger whose event was
// lost fires now.
func (w *Watcher) rearmLost() {
	w.mu.Lock()
	if time.Since(w.lastRearm) < rearmInterval {
		w.mu.Unlock()
		return
	}
	var lost []*spec
	for r := range w.regs {
		if r.fired {
			continue
		}
		for _, s := range r.specs {
			if s.lost {
				s.lost = false
				lost = append(lost, s)
			}
		}
	}
	if len(lost) > 0 {
		w.lastRearm = time.Now()
	}
	w.mu.Unlock()

	for _, s := range lost {
		if w.watchSpec(s, false, false) {
			w.fire(s)
		}
	}
}

// Recheck has Run watch every path afresh and check its condition, as
// after a queue overflow: for mounts, which inotify does not report. A
// file system mounted over a directory on the way leaves the watch on
// what it hides. A changed or modified path that the mount brought or hid
// has not changed.
func (w *Watcher) Recheck() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.allLostLocked()
	for r := range w.regs {
		for _, s := range r.specs {
			s.mounted = true
		}
	}
	w.kickLocked()
}

// allLostLocked marks every spec for rearmLost to watch afresh, at once.
// Caller holds w.mu.
func (w *Watcher) allLostLocked() {
	for r := range w.regs {
		for _, s := range r.specs {
			s.lost = true
		}
	}
	w.lastRearm = time.Time{}
}

// Actions an event asks of a spec.
const (
	actFire    = 1 << iota // the condition is met
	actRewatch             // the path's shape changed: watch it afresh
)

// dispatch parses inotify events out of buf, then fires and re-watches
// the specs they concern. Actions are gathered for the whole buffer
// first, so several events about one spec cost one re-watch.
func (w *Watcher) dispatch(buf []byte) {
	acts := make(map[*spec]int)
	var order []*spec
	var gone []*spec
	overflowed := false

	w.mu.Lock()
	for off := 0; off+unix.SizeofInotifyEvent <= len(buf); {
		raw := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
		nameStart := off + unix.SizeofInotifyEvent
		nameEnd := nameStart + int(raw.Len)
		if nameEnd > len(buf) {
			break
		}
		off = nameEnd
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

		// The kernel's queue filled and events were dropped (wd is -1).
		// Any spec may have missed its event: re-watch them all, which
		// checks each condition afresh.
		if raw.Mask&unix.IN_Q_OVERFLOW != 0 {
			w.allLostLocked()
			overflowed = true
			continue
		}

		list := w.byWd[raw.Wd]

		// IN_IGNORED: the kernel removed the watch (its inode is gone).
		// Forget the descriptor in every spec using it, and re-watch
		// them, which climbs to an ancestor that still exists.
		if raw.Mask&unix.IN_IGNORED != 0 {
			w.ignoredSeq++
			if w.adding > 0 {
				w.ignored[raw.Wd] = w.ignoredSeq
			}
			for _, s := range list {
				for _, slot := range s.slots() {
					if *slot == raw.Wd {
						*slot = -1
					}
				}
				gone = append(gone, s)
			}
			delete(w.byWd, raw.Wd)
			continue
		}

		for _, s := range list {
			if a := specEvent(s, raw.Wd, raw.Mask, name); a != 0 {
				if acts[s] == 0 {
					order = append(order, s)
				}
				acts[s] |= a
			}
		}
	}
	for _, s := range gone {
		if acts[s] == 0 {
			order = append(order, s)
		}
		acts[s] |= actRewatch
	}
	w.mu.Unlock()
	if overflowed {
		w.logger.Warn("pathwatch: inotify queue overflowed, re-checking every watched path")
	}

	for _, s := range order {
		a := acts[s]
		if a&actFire != 0 {
			w.fire(s)
			continue
		}
		if a&actRewatch != 0 && w.watchSpec(s, false, false) {
			w.fire(s)
		}
	}
}

// specEvent decides what an event on watch wd means for s. Caller
// holds w.mu.
func specEvent(s *spec, wd int32, mask uint32, name string) int {
	if s.reg.fired || s.reg.removed {
		return 0
	}
	act := 0
	if mask&selfGone != 0 && slices.Contains(s.compWds, wd) {
		act |= actRewatch
	}
	if wd == s.ancWd {
		// Waiting for the next component of a missing path, or the
		// ancestor itself went away.
		if (mask&appearing != 0 && name == s.next) || mask&selfGone != 0 {
			act |= actRewatch
		}
	}
	if wd == s.dirWd {
		if mask&selfGone != 0 {
			act |= actRewatch
		}
		if name == s.base && mask&nameMask != 0 {
			// The path was created, replaced or removed.
			if s.trigger == TriggerChanged || s.trigger == TriggerModified {
				act |= actFire
			} else {
				act |= actRewatch
			}
		}
	}
	if wd == s.targetWd {
		if mask&selfGone != 0 {
			act |= actRewatch
		}
		switch s.trigger {
		case TriggerChanged, TriggerModified:
			writes := uint32(unix.IN_CLOSE_WRITE | unix.IN_ATTRIB)
			if s.trigger == TriggerModified {
				writes |= unix.IN_MODIFY
			}
			if s.isDir {
				writes |= nameMask
			}
			if mask&writes != 0 {
				act |= actFire
			}
		case TriggerDirNotEmpty:
			if mask&appearing != 0 {
				act |= actFire
			}
		case TriggerExistsGlob:
			// Only a name the pattern can go through is worth a look
			// for a match: the directory may be /run or /tmp.
			if mask&appearing != 0 && posixglob.MatchBrace(s.first, name) {
				act |= actRewatch
			}
		}
	}
	return act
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
	w.mu.Lock()
	w.fdsClosed = true
	_ = unix.Close(w.fd)
	_ = unix.Close(w.wakeFd)
	w.mu.Unlock()
}

// kickLocked wakes Run's poll so it recomputes its timeout. Caller holds
// mu. The eventfd is non-blocking; a pending kick is enough.
func (w *Watcher) kickLocked() {
	if w.fdsClosed {
		return
	}
	_, _ = unix.Write(w.wakeFd, []byte{1, 0, 0, 0, 0, 0, 0, 0})
}

// errQuit is a sentinel from readWithPoll when Close woke it.
var errQuit = errors.New("pathwatch: quit")

// readWithPoll reads from fd, returning errQuit once wakeFd is
// signalled. A poll timeout (timeout ms) returns (0, nil); Run passes -1
// unless a spec waits to be re-watched.
func readWithPoll(fd, wakeFd int, buf []byte, timeout int, quit <-chan struct{}) (int, error) {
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
			if quit == nil {
				return 0, errQuit // no way to tell a kick: as before
			}
			select {
			case <-quit:
				return 0, errQuit
			default:
			}
			// A kick, not Close: drain it and return, so Run
			// recomputes its poll timeout and retries what was lost.
			var b [8]byte
			_, _ = unix.Read(wakeFd, b[:])
			return 0, nil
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
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return len(names) == 0, nil
}

// mkdirSelf is the uid, besides root, whose symlinks MakeDirectories
// follows (safepath's rule): the process's own. Tests set it to 0.
var mkdirSelf = func() uint32 { return uint32(os.Geteuid()) }
