package service

import (
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// Default dynamic-user pool: systemd uses 61184..65519 (0xEF00..0xFFEF)
// for transient users. We use the same range so admins inspecting
// /proc/<pid>/status see a familiar value.
const (
	dynamicUIDMin uint32 = 61184
	dynamicUIDMax uint32 = 65519
)

// DynamicUIDRange is the default dynamic-user pool, inclusive: the
// UIDs a file left by a dynamic-user service may carry.
func DynamicUIDRange() (min, max uint32) { return dynamicUIDMin, dynamicUIDMax }

// UIDPool is an in-memory allocator for dynamic-user UIDs. It is
// per-ServiceSet — the pool does not survive a slinit restart, mirroring
// systemd's design (dynamic users are an isolation feature, not a
// stable identity).
//
// Allocation is deterministic and prefers a stable UID per service
// name (Allocate). Releasing a UID makes it available again.
type UIDPool struct {
	mu    sync.Mutex
	min   uint32
	max   uint32
	inUse map[uint32]string // uid → service name (for diagnostics)
	last  map[string]uint32 // service name → the UID it held last
	// reserved UIDs stay in inUse after their service stopped: its
	// directories could not be closed, and the UID must not reach
	// another service. Only the same name gets one back (Allocate).
	reserved map[uint32]bool
	// reservedDirs are the directories a reserved UID was given, which
	// its service's next stop or unload must still close.
	reservedDirs map[uint32][]process.ServiceDir
	// drain: UIDs reserved only because processes were left in their
	// service's own cgroup at its stop. They still run under the UID;
	// once the cgroup is empty the UID goes back to the pool
	// (releaseDrainedLocked, at the next Allocate).
	drain map[uint32]bool
	// cgroups are those the service of a reserved UID has run in, where
	// processes may still have the UID: more than one when a reload gave
	// the service another and something was left in the one before. For a
	// draining UID, those that had processes when last asked by a stop or
	// an unload.
	cgroups map[uint32][]string
	// drainDirs are the directories a draining UID was given. They were
	// closed at the stop, and are still its service's while processes
	// run under the UID (HeldDirs).
	drainDirs map[uint32][]process.ServiceDir
	// unloaded: the owner of a draining UID has been unloaded, and its
	// name is forgotten with the UID.
	unloaded map[uint32]bool
	// unreadable: the cgroup of a draining UID could not be read, and
	// that has been said (once for the UID, not at every Allocate).
	unreadable map[uint32]bool
	// warn reports it; nil says nothing (a pool with no set).
	warn func(format string, args ...interface{})
}

// NewUIDPool creates an allocator covering [min, max] inclusive.
// If min/max are zero the systemd-style default range is used.
func NewUIDPool(min, max uint32) *UIDPool {
	if min == 0 && max == 0 {
		min = dynamicUIDMin
		max = dynamicUIDMax
	}
	if max < min {
		min, max = max, min
	}
	if min == 0 {
		min = 1 // root is never a dynamic UID
	}
	if max < min {
		max = min
	}
	return &UIDPool{min: min, max: max, inUse: map[uint32]string{}, last: map[string]uint32{}, reserved: map[uint32]bool{}, reservedDirs: map[uint32][]process.ServiceDir{},
		drain: map[uint32]bool{}, cgroups: map[uint32][]string{}, drainDirs: map[uint32][]process.ServiceDir{}, unloaded: map[uint32]bool{}, unreadable: map[uint32]bool{}}
}

// Allocate returns a free UID for owner, recording it as in use. It
// prefers, in order, the UID owner held last in this pool, then the
// one owner's name hashes to, then the smallest free one: a service
// that gets the UID its directories are owned by needs no re-own of
// their contents at start (process.ensureServiceDirs). systemd's
// pick_uid (src/core/dynamic-user.c) does the same with the
// directories' owner, the hashed name, then random probes. Returns an
// error when the pool is exhausted.
func (p *UIDPool) Allocate(owner string) (uint32, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	try := func(uid uint32) bool {
		if uid < p.min || uid > p.max {
			return false
		}
		if _, taken := p.inUse[uid]; taken {
			return false
		}
		p.inUse[uid] = owner
		p.last[owner] = uid
		return true
	}
	if uid, ok := p.last[owner]; ok && p.reserved[uid] && p.inUse[uid] == owner {
		delete(p.reserved, uid)
		delete(p.reservedDirs, uid)
		delete(p.drain, uid)
		delete(p.cgroups, uid)
		delete(p.drainDirs, uid)
		delete(p.unloaded, uid)
		delete(p.unreadable, uid)
		return uid, nil
	}
	p.releaseDrainedLocked()
	if uid, ok := p.last[owner]; ok && try(uid) {
		return uid, nil
	}
	if uid := hashedUID(owner, p.min, p.max); try(uid) {
		return uid, nil
	}
	for uid := p.min; uid <= p.max; uid++ {
		if try(uid) {
			return uid, nil
		}
	}
	return 0, fmt.Errorf("dynamic-user pool exhausted (%d..%d all in use%s)", p.min, p.max, p.drainingLocked())
}

// drainingLocked is the part of the exhaustion error that says how many
// UIDs are held for a stopped service whose cgroup still has processes,
// and names a few of the services: ending those processes frees the
// UIDs. Then the same for the UIDs kept for a directory. Caller holds
// p.mu.
func (p *UIDPool) drainingLocked() string {
	// The other reason a stopped service keeps a UID: a directory of
	// it that could not be closed. Starting and stopping that service,
	// or unloading it, once nothing else uses the directory frees it.
	var draining, dirs []string
	for uid := range p.reserved {
		if p.drain[uid] {
			draining = append(draining, p.inUse[uid])
		} else {
			dirs = append(dirs, p.inUse[uid])
		}
	}
	few := func(names []string) string {
		sort.Strings(names)
		const show = 3
		more := ""
		if len(names) > show {
			more = fmt.Sprintf(" and %d more", len(names)-show)
			names = names[:show]
		}
		return strings.Join(names, ", ") + more
	}
	msg := ""
	if len(draining) > 0 {
		msg += fmt.Sprintf("; %d held for stopped services whose cgroup still has processes: %s", len(draining), few(draining))
	}
	if len(dirs) > 0 {
		msg += fmt.Sprintf("; %d kept for stopped services with a directory that could not be closed: %s", len(dirs), few(dirs))
	}
	return msg
}

// hashedUID maps a service name into [min, max] (FNV-1a).
func hashedUID(name string, min, max uint32) uint32 {
	h := fnv.New32a()
	h.Write([]byte(name))
	return min + uint32(uint64(h.Sum32())%(uint64(max-min)+1))
}

// Release returns the UID to the pool. Safe to call on a UID that was
// never allocated (no-op).
func (p *UIDPool) Release(uid uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.releaseLocked(uid)
}

func (p *UIDPool) releaseLocked(uid uint32) {
	delete(p.inUse, uid)
	delete(p.reserved, uid)
	delete(p.reservedDirs, uid)
	delete(p.drain, uid)
	delete(p.cgroups, uid)
	delete(p.drainDirs, uid)
	delete(p.unloaded, uid)
	delete(p.unreadable, uid)
}

// cgroupProcesses reports whether the cgroup at path, or one below it,
// holds a process. A cgroup that is gone (ENOENT, ENODEV) holds none.
// Any other failure to read cgroup.events (EACCES, or EMFILE, ENFILE
// and EIO in a PID 1 short of descriptors) says nothing about what
// runs there: it is reported as populated, with the error, so that a
// UID is kept rather than given away on a read that failed.
func cgroupProcesses(path string) (populated bool, err error) {
	populated, err = readCgroupPopulated(path)
	if err == nil {
		return populated, nil
	}
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENODEV) {
		return false, nil
	}
	return true, err
}

// populatedCgroups are those of paths, each once, that cgroupProcesses
// says hold a process, and the first error met reading one.
func populatedCgroups(paths []string) (left []string, err error) {
	for _, p := range paths {
		if p == "" || slices.Contains(left, p) {
			continue
		}
		populated, e := cgroupProcesses(p)
		if populated {
			left = append(left, p)
		}
		if err == nil {
			err = e
		}
	}
	return left, err
}

// HoldWhileCgroupPopulated keeps uid allocated to its owner, as Reserve
// does, when a cgroup of cgPaths has processes, or cannot be read:
// what a stop left there still runs under uid. It reports whether the
// UID is held; when not, the caller releases it. unloaded says the
// owner is being unloaded, so its name goes with the UID. dirs are the
// directories the UID was given, closed by now: while it is held they
// are not another service's to take (HeldDirs). None given leaves those
// of an earlier hold.
func (p *UIDPool) HoldWhileCgroupPopulated(uid uint32, cgPaths []string, unloaded bool, dirs []process.ServiceDir) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.inUse[uid]; !ok {
		return false
	}
	left, err := populatedCgroups(cgPaths)
	if len(left) == 0 {
		return false
	}
	p.reserved[uid] = true
	delete(p.reservedDirs, uid)
	p.drain[uid], p.cgroups[uid] = true, left
	if len(dirs) > 0 {
		p.drainDirs[uid] = append([]process.ServiceDir(nil), dirs...)
	}
	if unloaded {
		p.unloaded[uid] = true
	}
	p.noteUnreadableLocked(uid, err)
	return true
}

// noteUnreadableLocked says, once for uid, that its cgroup could not be
// read. Caller holds p.mu.
func (p *UIDPool) noteUnreadableLocked(uid uint32, err error) {
	if err == nil || p.unreadable[uid] {
		return
	}
	p.unreadable[uid] = true
	if p.warn != nil {
		p.warn("Service '%s': dynamic-user: UID %d stays reserved: cgroup.events of its cgroup cannot be read (%v), "+
			"so what still runs under the UID is not known", p.inUse[uid], uid, err)
	}
}

// releaseDrainedLocked gives back every UID held by
// HoldWhileCgroupPopulated whose cgroup has emptied or is gone: one read
// of cgroup.events each, and there are none but after a stop that left
// processes behind. A read that fails releases nothing. Caller holds
// p.mu.
func (p *UIDPool) releaseDrainedLocked() {
	for uid := range p.drain {
		if left, err := populatedCgroups(p.cgroups[uid]); len(left) > 0 {
			p.noteUnreadableLocked(uid, err)
			continue
		}
		// Kept for its directories as well (KeepForDir): the cgroup
		// is no longer a reason, the open directory still is.
		if len(p.reservedDirs[uid]) > 0 {
			delete(p.drain, uid)
			delete(p.cgroups, uid)
			delete(p.unreadable, uid)
			continue
		}
		if owner := p.inUse[uid]; p.unloaded[uid] && p.last[owner] == uid {
			delete(p.last, owner)
		}
		p.releaseLocked(uid)
	}
}

// MarkUnloaded notes that the owner of the reserved uid has been
// unloaded with a directory of the UID still open: no stop or unload
// of it will come to close the directory and give the UID back, so the
// set does (ServiceSet.releaseOrphanUIDs).
//
// A UID kept for a directory was never asked about its cgroups (the
// stop found the directory in use first): when one has processes, or
// cannot be read, the UID is held for it as well, as
// HoldWhileCgroupPopulated holds one, and Orphans does not list it
// until the cgroup is empty.
func (p *UIDPool) MarkUnloaded(uid uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reserved[uid] {
		return
	}
	p.unloaded[uid] = true
	if left, err := populatedCgroups(p.cgroups[uid]); len(left) > 0 {
		p.drain[uid], p.cgroups[uid] = true, left
		p.noteUnreadableLocked(uid, err)
	}
}

// orphanUID is a UID kept for the directories of a service that has
// been unloaded.
type orphanUID struct {
	uid  uint32
	dirs []process.ServiceDir
}

// Orphans lists the UIDs kept for the directories of unloaded services
// whose cgroup, if they were held for one, has emptied: the UIDs that
// can go back to the pool once those directories are closed. None, and
// nothing read, unless a service was unloaded with a UID kept.
func (p *UIDPool) Orphans() []orphanUID {
	p.mu.Lock()
	defer p.mu.Unlock()
	kept := false
	for uid := range p.unloaded {
		if kept = p.reserved[uid] && len(p.reservedDirs[uid]) > 0; kept {
			break
		}
	}
	if !kept {
		return nil
	}
	p.releaseDrainedLocked()
	var out []orphanUID
	for uid := range p.unloaded {
		if p.drain[uid] || !p.reserved[uid] || len(p.reservedDirs[uid]) == 0 {
			continue
		}
		out = append(out, orphanUID{uid, append([]process.ServiceDir(nil), p.reservedDirs[uid]...)})
	}
	return out
}

// ReleaseOrphan gives back a UID listed by Orphans, its directories
// closed, and forgets its owner's name.
func (p *UIDPool) ReleaseOrphan(uid uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.unloaded[uid] {
		return
	}
	if owner := p.inUse[uid]; p.last[owner] == uid {
		delete(p.last, owner)
	}
	p.releaseLocked(uid)
}

// Forget drops what the pool remembers of owner, the UID it held last,
// when owner is unloaded: a name that is gone must not stay in PID 1's
// memory for good (transient and templated services each have their
// own). Not while a UID is reserved for owner: the name is how the
// reservation is found again. A later load of the same name gets the
// UID its name hashes to, as a first start does.
func (p *UIDPool) Forget(owner string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if uid, ok := p.last[owner]; ok && !(p.reserved[uid] && p.inUse[uid] == owner) {
		delete(p.last, owner)
	}
}

// Reserve keeps uid allocated to its owner after the owner stopped: no
// other service gets it, the owner's next Allocate does. Release ends
// the reservation. cgroups are those the owner ran in.
func (p *UIDPool) Reserve(uid uint32, dirs []process.ServiceDir, cgroups ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.inUse[uid]; ok {
		p.reserved[uid] = true
		p.reservedDirs[uid] = append([]process.ServiceDir(nil), dirs...)
		p.cgroups[uid] = cgroups
	}
}

// Cgroups are those in which processes may still have the reserved uid.
func (p *UIDPool) Cgroups(uid uint32) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.cgroups[uid])
}

// ReservedFor returns the UID reserved for owner, if any, and the
// directories it was given: those that could not be closed and those,
// closed, of a UID held for its cgroup. The owner's next start gets
// them all back with the UID (Allocate forgets them), so that a start
// that fails before it reaches its directories, and the stop that
// follows, still know them.
func (p *UIDPool) ReservedFor(owner string) (uint32, []process.ServiceDir, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	uid, ok := p.last[owner]
	if !ok || !p.reserved[uid] || p.inUse[uid] != owner {
		return 0, nil, false
	}
	dirs := append([]process.ServiceDir(nil), p.reservedDirs[uid]...)
	return uid, append(dirs, p.drainDirs[uid]...), true
}

// HeldDirs lists the directories of every UID the pool keeps for a
// stopped or unloaded service other than except: the directories that
// UID was given and that could not be closed, and those, closed, of a
// UID kept for the processes left in its service's cgroup, which still
// run under it. They are still that service's
// (ServiceRecord.otherHeldDirs). A UID whose cgroup has emptied is
// given back first, so it holds nothing here.
func (p *UIDPool) HeldDirs(except string) []process.ServiceDir {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.releaseDrainedLocked()
	var dirs []process.ServiceDir
	for uid := range p.reserved {
		if p.inUse[uid] != except {
			dirs = append(dirs, p.reservedDirs[uid]...)
			dirs = append(dirs, p.drainDirs[uid]...)
		}
	}
	return dirs
}

// DrainingDirs lists the directories of the UIDs held for processes
// left in the cgroup of a stopped or unloaded service other than
// except: those processes still run there. A UID whose cgroup has
// emptied is given back first. Nothing is read while no UID is held so.
func (p *UIDPool) DrainingDirs(except string) []process.ServiceDir {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.drain) == 0 {
		return nil
	}
	p.releaseDrainedLocked()
	var dirs []process.ServiceDir
	for uid := range p.drain {
		if p.inUse[uid] != except {
			dirs = append(dirs, p.drainDirs[uid]...)
			dirs = append(dirs, p.reservedDirs[uid]...)
		}
	}
	return dirs
}

// KeepForDir is told that a start of except left the directory at path
// to the service that holds it, and opened it: a start without
// dynamic-user gives the directory its mode and owner all the same. A
// UID held only for its cgroup, whose directory this is, now owns files
// in a directory that is no longer closed, and must not go back to the
// pool when the cgroup empties: it is kept for its directories instead,
// as Reserve keeps one, until its service's next stop or unload closes
// them. The cgroup is still watched, and a service that was unloaded
// stays marked so: it has no stop or unload to come, and its UID goes
// back through Orphans once the cgroup is empty.
func (p *UIDPool) KeepForDir(path, except string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for uid := range p.drain {
		if p.inUse[uid] == except {
			continue
		}
		for _, d := range p.drainDirs[uid] {
			if d.Path == path {
				p.reservedDirs[uid] = p.drainDirs[uid]
				delete(p.drainDirs, uid)
				break
			}
		}
	}
}

// InUse reports whether the given UID is currently allocated.
func (p *UIDPool) InUse(uid uint32) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, taken := p.inUse[uid]
	return taken
}

// Owner returns the service name that holds the given UID, or "" if
// the UID is free.
func (p *UIDPool) Owner(uid uint32) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inUse[uid]
}

// Range returns the inclusive [min, max] UID range covered by the pool.
func (p *UIDPool) Range() (uint32, uint32) { return p.min, p.max }
