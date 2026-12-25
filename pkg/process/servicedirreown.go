package process

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

// A dynamic-user service gets a UID from a pool, and the UID goes back
// to the pool when the service stops; its runtime/state/cache/logs
// directories stay. Started again under another UID, a service whose
// directory alone was re-owned could no longer read its own files, and
// they stayed with the old UID, which the pool hands to the next
// dynamic service to start. systemd re-owns the whole tree when the
// top directory's owner differs (path_chown_recursive, called from
// setup_exec_directory in src/core/exec-invoke.c) and so does this.

// dynamicOwnsKind reports whether a directory of this kind belongs to a
// dynamic-user service, and is re-owned with it. systemd leaves the
// configuration directory out: it is the admin's, not the service's.
func dynamicOwnsKind(kind string) bool { return kind != "configuration" }

// lockedForGID reports whether st is a directory LockDynamicServiceDir
// closed when a service running as gid stopped: root's, with the
// service's GID kept as the marker. Nobody but root could enter it
// since, so its contents are still that UID's (a dynamic service's GID
// is its UID).
func lockedForGID(st *unix.Stat_t, gid uint32) bool {
	return st.Uid == 0 && st.Gid == gid && st.Mode&0o077 == 0
}

// UIDRange is the dynamic-user pool's inclusive UID range: a file owned
// by a UID in it was left by a dynamic service, and is the service's to
// take over when its directory is re-owned.
type UIDRange struct{ Min, Max uint32 }

// has never counts root: a range that reaches down to 0 does not make
// root's files the service's.
func (r UIDRange) has(uid uint32) bool { return uid != 0 && uid >= r.Min && uid <= r.Max }

// reownPrevXattr records, on a directory closed for a walk, the owner
// it had before: a walk that does not finish must be resumed with the
// same previous owner, or the files of a non-pool one (a static run-as
// service turned dynamic) would be left out for good. trusted.* only
// root can set or read. A variable for the tests, which run in a user
// namespace where trusted.* is refused.
var reownPrevXattr = "trusted.slinit.reown-prev"

// reownServiceDir re-owns the tree of the directory open at fd, whose
// stat is st, for a start as uid:gid.
//
// The directory is closed for the walk (root:root, walkClosedMode): the
// old UID makes no new lookup in it, and a walk that does not finish
// leaves it so, which is not the stop marker (root:<gid>), and the next
// start walks again, whether it is dynamic-user or not (leftByDynamic). Its previous owner goes with it: none to keep when it
// was root or a pool UID (the pool rule takes their files anyway);
// otherwise in reownPrevXattr, read back here when the walk resumes.
// Where the file system takes no such attribute, the directory is not
// closed but left with that owner until the walk ends, as systemd
// does, so an interrupted walk resumes from the same owner; that owner
// is an account the administrator gave the directory, not a recycled
// UID.
//
// began, when set, is called once the first change to the directory has
// been made, or is about to be where the directory is not closed: from
// then on something of it may be uid's. A directory that cannot be
// changed at all (a read-only file system) fails before it. uidBusy:
// processes may still run under uid (reownWalk.uidBusy).
func reownServiceDir(fd int, path string, st *unix.Stat_t, uid, gid uint32, pool UIDRange, skip map[DirID]struct{}, notes *walkNotes, began func(), uidBusy bool) error {
	prev := st.Uid
	if prev == 0 {
		buf := make([]byte, 16)
		if n, err := unix.Fgetxattr(fd, reownPrevXattr, buf); err == nil {
			if v, err := strconv.ParseUint(string(buf[:n]), 10, 32); err == nil {
				prev = uint32(v)
			}
		}
	}
	keepPrev := prev != 0 && !pool.has(prev)
	told := false
	tell := func() {
		if began != nil && !told {
			began()
		}
		told = true
	}
	closeIt := true
	if keepPrev && st.Uid != 0 {
		if unix.Fsetxattr(fd, reownPrevXattr, []byte(strconv.FormatUint(uint64(prev), 10)), 0) != nil {
			closeIt = false
		} else {
			tell()
		}
	}
	if closeIt {
		if err := closeForWalkThen(fd, path, tell); err != nil {
			return err
		}
	}
	tell()
	if err := reownTree(fd, path, prev, uid, gid, pool, skip, notes, uidBusy); err != nil {
		return err
	}
	if err := unix.Fremovexattr(fd, reownPrevXattr); err != nil && err != unix.ENODATA &&
		err != unix.EOPNOTSUPP && err != unix.EPERM {
		return fmt.Errorf("%s: remove %s: %w", path, reownPrevXattr, err)
	}
	return nil
}

// DirID names a directory by what it is, its device and inode, not by
// a path: a rename does not change it.
type DirID struct{ Dev, Ino uint64 }

func dirIDOf(st *unix.Stat_t) DirID { return DirID{Dev: uint64(st.Dev), Ino: st.Ino} }

// walkClosedMode is the mode of a directory closed for a walk, with
// root:root as its owner: nobody but root enters it, and the sticky bit
// tells it from a directory an administrator made root's and 0700, so
// that any start naming it, with dynamic-user or without, knows a walk
// began there and did not end (leftByDynamic). The start that completes
// the walk sets the configured mode.
const walkClosedMode = 0o1700

// closeChown is the chown that makes a directory root's when it is
// closed (closeForWalk, LockDynamicServiceDir): a variable for the
// tests, which stop there to see what an interruption leaves.
var closeChown = unix.Fchown

// closeForWalk closes the directory open at fd for a walk: root:root,
// walkClosedMode. The mode is the mark, so it comes first, as in
// restoreConfigDir: stopped before the chown the directory is still its
// earlier owner's, after it root's and marked, and either way the next
// start walks. Its owner can undo the chmod until the chown; it is done
// again after.
func closeForWalk(fd int, path string) error { return closeForWalkThen(fd, path, nil) }

// closeForWalkThen is closeForWalk, and calls changed as soon as the
// first change to the directory has been made.
func closeForWalkThen(fd int, path string, changed func()) error {
	if err := unix.Fchmod(fd, walkClosedMode); err != nil {
		return fmt.Errorf("%s: chmod: %w", path, err)
	}
	if changed != nil {
		changed()
	}
	if err := closeChown(fd, 0, 0); err != nil {
		return fmt.Errorf("%s: chown: %w", path, err)
	}
	if err := unix.Fchmod(fd, walkClosedMode); err != nil {
		return fmt.Errorf("%s: chmod: %w", path, err)
	}
	return nil
}

// leftByDynamic reports whether st is a directory a dynamic-user
// service left, as a start that is not dynamic-user (as uid:gid) finds
// it: owned by a UID of the pool, closed at such a service's stop
// (root's, a pool GID as the marker, LockDynamicServiceDir), or closed
// for a walk that did not end (root:root, walkClosedMode). What is in
// it may then be a pool UID's, and the pool hands that UID on. A
// directory that is uid's already is not, even when the administrator
// gave the account a UID in the pool's range, nor is one whose marker
// would be the service's own group.
func leftByDynamic(st *unix.Stat_t, uid, gid uint32, pool UIDRange) bool {
	switch {
	case st.Uid != 0:
		return st.Uid != uid && pool.has(st.Uid)
	case st.Gid == 0:
		return st.Mode&0o7777 == walkClosedMode
	default:
		return st.Gid != gid && pool.has(st.Gid) && st.Mode&0o077 == 0
	}
}

// reownStaticServiceDir takes the tree of the directory open at fd,
// which a dynamic-user service left (leftByDynamic), for a start that
// is not dynamic-user, as uid:gid (root's for a service without
// run-as): every entry a UID of the pool owns gets that owner and
// loses setuid/setgid and its POSIX ACLs, and group and other write as
// well when the new owner is root. Entries of anyone else are left as
// they are, nothing is followed, and the directories of other running
// services (skip) are not entered (reownWalk).
//
// The directory is closed first (closeForWalk) and each directory in
// it is taken before it is read, so a process still running as the
// pool UID gets nothing in meanwhile; the caller gives the directory
// its mode and owner last. A walk that fails fails the start, the
// directory stays closed and marked, and the next start walks again:
// one that is not dynamic-user completes the take-over, a dynamic-user
// one re-owns the tree, with what this walk had already given to uid
// where reownPrevXattr could be set.
func reownStaticServiceDir(fd int, path string, uid, gid uint32, pool UIDRange, skip map[DirID]struct{}, notes *walkNotes) error {
	// Before it is closed, as in restoreConfigDir.
	dfd, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	walking := false
	defer func() {
		if !walking {
			unix.Close(dfd)
		}
	}()
	// The new owner goes on the directory for the length of the walk,
	// where a dynamic-user re-own keeps the previous one: interrupted,
	// part of the tree is uid's already, and a dynamic-user start that
	// comes next must take those entries too (it reads this as the
	// owner to take from). Not needed for root, whose files no re-own
	// takes, nor for a UID of the pool. Where the file system refuses
	// the attribute that next dynamic-user start leaves uid's entries
	// as they are; a start as uid completes the take-over either way.
	if uid != 0 && !pool.has(uid) {
		_ = unix.Fsetxattr(fd, reownPrevXattr, []byte(strconv.FormatUint(uint64(uid), 10)), 0)
	}
	if err := closeForWalk(fd, path); err != nil {
		return err
	}
	// After the chown: until then its owner could set them again.
	if err := dropACLs(func(n string) error { return unix.Fremovexattr(fd, n) }, path); err != nil {
		return err
	}
	w := reownWalk{uid: uid, gid: gid, pool: pool, restore: true, skip: skip, notes: notes}
	walking = true // dir closes dfd
	if err := w.dir(dfd, path, nil, 0); err != nil {
		return err
	}
	w.finish()
	// The walk is complete: nothing is left for a later re-own to
	// resume, from this owner or from the one an interrupted
	// dynamic-user re-own recorded.
	if err := unix.Fremovexattr(fd, reownPrevXattr); err != nil && err != unix.ENODATA &&
		err != unix.EOPNOTSUPP && err != unix.EPERM {
		return fmt.Errorf("%s: remove %s: %w", path, reownPrevXattr, err)
	}
	return nil
}

// maxReownDepth bounds how deep reownTree descends. Each level holds one
// descriptor in PID 1, and a tree deeper than this fails the start
// rather than run PID 1 out of descriptors. It is a bound on
// descriptors, not on paths: with one-letter names 512 levels make a
// path of about 1 KB, well within PATH_MAX, so a legitimate tree could
// in principle reach it.
const maxReownDepth = 512

// reownBatch is how many names reownTree reads from a directory at a
// time, so one huge directory is not loaded into PID 1's memory whole.
const reownBatch = 4096

// reownTree re-owns what is below the directory open at fd to uid:gid,
// and drops what an owner change must not carry over: the
// setuid/setgid bits (systemd masks the mode with 01777 for a dynamic
// user) and POSIX ACLs (an ACL naming the old UID would keep granting
// it access). The directory itself is left to the caller, which closes
// it (root:root 0700) before the walk and gives it its owner last: an
// interrupted walk leaves it closed and unmarked, and the next start
// walks again.
//
// Only an entry the service may take over is re-owned: one owned by
// prev (the directory's owner before this start; 0 when unknown, as
// after an interrupted walk), by uid already, or by a UID of the
// dynamic pool. Anything else (a file of root's or of a login user,
// renamed or hard-linked in) is left as it is, and directories are
// still descended into whoever owns them. systemd re-owns everything.
//
// Nothing is followed. Every entry is pinned with O_PATH|O_NOFOLLOW
// before it is looked at, a symlink is re-owned as a link, and a
// directory is entered through the pinned descriptor, so a rename by a
// process still running as the old UID cannot redirect the walk out of
// the tree. A mount point inside the tree is not crossed (otherMount):
// what is mounted there is not the directory's, and systemd, which
// crosses it, gives a bind mount's source to the service.
func reownTree(fd int, path string, prev, uid, gid uint32, pool UIDRange, skip map[DirID]struct{}, notes *walkNotes, uidBusy bool) error {
	dfd, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	w := reownWalk{prev: prev, uid: uid, gid: gid, pool: pool, skip: skip, notes: notes, uidBusy: uidBusy}
	if err := w.dir(dfd, path, nil, 0); err != nil {
		return err
	}
	w.finish()
	return dropACLs(func(name string) error { return unix.Fremovexattr(fd, name) }, path)
}

type reownWalk struct {
	prev, uid, gid uint32
	pool           UIDRange
	// restore: the walk of restoreConfigDir (for root, uid and gid
	// are 0) and of reownStaticServiceDir (for the service's static
	// uid:gid). Only what a pool UID owns is taken, group and other
	// write go with the setuid/setgid bits when the new owner is
	// root, and names are quoted in errors: a pool UID chose them.
	restore bool
	// skip: directories the walk does not enter and does not take,
	// those other running services name (ExecParams.OtherServiceDirs).
	skip map[DirID]struct{}
	// notes, when set, is told what the walk left alone.
	notes *walkNotes
	// links counts, for each file with more than one link that the walk
	// would take, the links to it met so far (allLinksMet); linksMore
	// the links met to files it had no room left to remember.
	links     map[DirID]uint64
	linksMore int
	// uidBusy: processes may still run under uid, so a directory that
	// is uid's is not one a link cannot be moved from (linksCountIn).
	uidBusy bool
	// counts: links met in the directory being read count, as they
	// cannot be moved from under the walk (dir).
	counts bool
	// mnt is the mount the top directory lies on, when the kernel says
	// (hasMnt), and dev its device: the walk stays on that mount
	// (otherMount).
	mnt    uint64
	hasMnt bool
	dev    uint64
}

// maxWalkNotes bounds how many directories a walk names in what it
// reports: a tree may hold any number of them.
const maxWalkNotes = 8

// walkNotes is what a walk left alone, for the start to log.
type walkNotes struct {
	// closed are the closed directories it did not enter, the first
	// maxWalkNotes of them by path; closedMore counts the rest.
	closed     []string
	closedMore int
	// others counts other running services' directories not entered.
	others int
	// rootLeft counts the entries root owns that a dynamic-user re-own
	// left in place: the service cannot change them, and nothing else
	// tells the operator why (a root service used the directory).
	rootLeft int
	// linked counts the files left with their owner because they have
	// a hard link the walk did not meet inside the tree, or met where
	// it does not count; linkedMore the links to further such files,
	// met when the walk remembered maxWalkLinks of them already.
	linked     int
	linkedMore int
	// mounts counts the mount points inside the tree not crossed.
	mounts int
}

// leaves notes an entry of owner's that the walk did not take.
func (w *reownWalk) leaves(owner uint32) {
	if owner == 0 && !w.restore && w.notes != nil {
		w.notes.rootLeft++
	}
}

// walkMountIDs is whether the walks ask the kernel for mount ids; a
// variable for the tests of what is done where it has none to give.
var walkMountIDs = true

// statMount is fstat of the descriptor fd, O_PATH included, and where
// the kernel says it (statx with STATX_MNT_ID, Linux 5.8) the id of the
// mount it lies on: one call for each entry, as before.
func statMount(fd int, st *unix.Stat_t) (mnt uint64, ok bool, err error) {
	const basic = unix.STATX_TYPE | unix.STATX_MODE | unix.STATX_NLINK | unix.STATX_UID | unix.STATX_GID | unix.STATX_INO
	var sx unix.Statx_t
	if walkMountIDs && unix.Statx(fd, "", unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW, basic|unix.STATX_MNT_ID, &sx) == nil &&
		sx.Mask&basic == basic && sx.Mask&unix.STATX_MNT_ID != 0 {
		*st = unix.Stat_t{}
		st.Dev = unix.Mkdev(sx.Dev_major, sx.Dev_minor)
		st.Ino = sx.Ino
		st.Mode = uint32(sx.Mode)
		st.Uid, st.Gid = sx.Uid, sx.Gid
		setNlink(&st.Nlink, sx.Nlink)
		return sx.Mnt_id, true, nil
	}
	// No statx, none allowed (a seccomp filter of the container), or a
	// kernel that knows no mount ids.
	return 0, false, unix.Fstat(fd, st)
}

// otherMount reports whether the entry whose stat is st, on mount mnt
// when ok, lies on another mount than the top of the walk, and so is
// not the walk's.
//
// By the mount id where the kernel gives one. Where it does not (before
// Linux 5.8, or statx denied by a seccomp filter) by the device number,
// and then only for a directory: a mount point is a directory with
// another device than the tree's, while a file's device says nothing.
// On overlayfs a file reports the device of the layer it lies on, not
// the directory's, and a rule that left files by their device left
// every file of a container's service directory with its old owner.
// A file that is itself a mount point (a bind mount over a file) is
// then not told apart and is taken as any other file; so is a mount of
// the same file system (a bind mount of a directory of it), which no
// device number shows. A btrfs subvolume inside the tree has a device
// of its own and is left like a mount point.
func (w *reownWalk) otherMount(mnt uint64, ok bool, st *unix.Stat_t) bool {
	if ok && w.hasMnt {
		return mnt != w.mnt
	}
	return st.Mode&unix.S_IFMT == unix.S_IFDIR && uint64(st.Dev) != w.dev
}

// maxWalkLinks bounds how many files with more than one link a walk
// remembers at a time (16 bytes of key and a count each, in PID 1): a
// directory may hold any number of files linked from outside, and a
// service can make them. A variable for the tests.
var maxWalkLinks = 65536

// reownDirHook, when set, is called with the path of each directory a
// walk is about to read: the tests change the tree there.
var reownDirHook func(path string)

// allLinksMet reports whether the walk has now met every link to the
// file whose stat is st, this one included. A file with a link the walk
// does not meet has a name outside the tree, and may be anyone's there:
// a service could link another dynamic-user service's file into its
// directory (fs.protected_hardlinks = 0, or a file it could read and
// write), and a chown through the link here gave that file, wherever it
// lies, to the next owner of the directory. Such a file is taken only
// once the walk has seen as many links to it as it has; until then, and
// for good when one lies outside, it keeps its owner (finish counts
// them).
//
// A link counts only where nobody can move it while the walk goes on
// (w.counts, set by dir): one link carried from a directory already
// read to one not read yet would be met twice and stand for two, and a
// process of the old UID, still running, can do that wherever it can
// still write. Met anywhere else, the file is remembered and left.
//
// No more than maxWalkLinks files are remembered at a time; a link to
// one more is left without being counted, and so is that file.
func (w *reownWalk) allLinksMet(st *unix.Stat_t) bool {
	if st.Nlink <= 1 {
		return true
	}
	id := dirIDOf(st)
	n, known := w.links[id]
	if !known && len(w.links) >= maxWalkLinks {
		w.linksMore++
		return false
	}
	if w.links == nil {
		w.links = make(map[DirID]uint64)
	}
	if w.counts {
		n++
	}
	if n < uint64(st.Nlink) {
		w.links[id] = n
		return false
	}
	delete(w.links, id)
	return true
}

// linksCountIn reports whether a link met in the directory open at fd
// counts (allLinksMet): the directory is root's or the new owner's, the
// walk having taken it or found it so, and neither group nor other can
// write to it. Whoever owned it before can then neither take an entry
// out of it nor put one in, and cannot change its mode back. Read from
// the descriptor after the directory was taken, never from an earlier
// stat.
//
// The new owner can, in a directory that is its own, if anything runs
// under that UID. For a dynamic UID the pool knows the one case it can
// know (uidBusy: the UID came back to its service with processes left
// in the cgroup), and then only a directory that is root's counts. For
// a take-over by a run-as account nothing tells whether that account
// has a process in the tree: its directories count, and a process of
// it that holds a link to a pool UID's file (fs.protected_hardlinks =
// 0, or a file it could read and write) can still have that file given
// to its own account.
func (w *reownWalk) linksCountIn(fd int) bool {
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil {
		return false
	}
	return (st.Uid == 0 || (st.Uid == w.uid && !w.uidBusy)) && st.Mode&0o022 == 0
}

// finish is called when the walk has ended without an error: the files
// still counted have a link outside the tree, or one that did not
// count, and were left.
func (w *reownWalk) finish() {
	if w.notes != nil {
		w.notes.linked += len(w.links)
		w.notes.linkedMore += w.linksMore
	}
}

// closedDir reports whether st is a directory closed by slinit: at a
// dynamic-user service's stop (root's, a pool GID as the marker, no
// access for group and other) or for a walk (root:root,
// walkClosedMode).
func (w *reownWalk) closedDir(st *unix.Stat_t) bool {
	if st.Uid != 0 {
		return false
	}
	if st.Gid == 0 {
		return st.Mode&0o7777 == walkClosedMode
	}
	return w.pool.has(st.Gid) && st.Mode&0o077 == 0
}

// takes reports whether an entry owned by owner is the service's to
// re-own.
func (w *reownWalk) takes(owner uint32) bool {
	if w.restore {
		// Not what is the new owner's already: an account the
		// administrator gave a UID in the pool's range keeps the
		// modes and ACLs of its own files.
		return w.pool.has(owner) && (w.uid == 0 || owner != w.uid)
	}
	return owner == w.uid || (w.prev != 0 && owner == w.prev) || w.pool.has(owner)
}

// mode is the mode a taken entry whose mode is m gets, and whether it
// differs.
func (w *reownWalk) mode(m uint32) (uint32, bool) {
	if w.restore {
		n := m & 0o7777 &^ 0o6000
		if w.uid == 0 {
			// Root's file that anyone can write is worse than a
			// pool UID's.
			n &^= 0o022
			// A pool UID's own directory with mode 1700 would become
			// root:root 1700, which is what a directory closed for a
			// walk looks like (walkClosedMode), and no later walk
			// would enter it. The sticky bit means nothing where
			// nobody else can write, and goes.
			if n == walkClosedMode {
				n &^= unix.S_ISVTX
			}
		}
		return n, n != m&0o7777
	}
	return m & 0o1777, m&0o6000 != 0
}

// q is path as an error names it.
func (w *reownWalk) q(path string) string {
	if w.restore {
		return strconv.Quote(path)
	}
	return path
}

// take gives the entry behind the two closures its new owner, then its
// mode and no ACL, in that order and with the mode read again after
// the chown: until the chown the old owner can still chmod the entry,
// and a mode worked out from an earlier stat is the old owner's to
// change underneath. After it only root can.
func (w *reownWalk) take(path string, isLink bool, chown func() error, stat func(*unix.Stat_t) error,
	chmod func(uint32) error, rmxattr func(string) error) error {
	if err := chown(); err != nil {
		return fmt.Errorf("%s: chown: %w", w.q(path), err)
	}
	if isLink {
		return nil
	}
	var st unix.Stat_t
	if err := stat(&st); err != nil {
		return fmt.Errorf("%s: %w", w.q(path), err)
	}
	if m, change := w.mode(st.Mode); change {
		if err := chmod(m); err != nil {
			return fmt.Errorf("%s: chmod: %w", w.q(path), err)
		}
	}
	return dropACLs(rmxattr, w.q(path))
}

// dir re-owns the directory open at dfd (which it closes) when st, its
// stat, is not nil, then its entries.
//
// The directory comes first. Taken after its entries had been read, it
// stayed its old owner's for the whole walk below it, and a process of
// that UID with its working directory there could add an entry the
// walk never saw, or open the directory to everyone. Once it is the
// new owner's the old one creates nothing in it, unless its mode lets
// group or other write (the restore of a configuration directory takes
// those bits away; a re-own keeps the mode the service gave it).
func (w *reownWalk) dir(dfd int, path string, st *unix.Stat_t, depth int) error {
	f := os.NewFile(uintptr(dfd), path)
	defer f.Close()
	fd := int(f.Fd())
	if st == nil {
		// The top of the walk: the mount everything taken lies on.
		var top unix.Stat_t
		mnt, ok, err := statMount(fd, &top)
		if err != nil {
			return fmt.Errorf("%s: %w", w.q(path), err)
		}
		w.mnt, w.hasMnt, w.dev = mnt, ok, uint64(top.Dev)
	}
	if st != nil && !w.takes(st.Uid) {
		w.leaves(st.Uid)
	}
	if st != nil && w.takes(st.Uid) {
		// A directory that is about to be root's must not look closed
		// (closedDir) at any moment: stopped between the chown and the
		// chmod of take, one with the sticky bit and no access for
		// group and other would be root:root 1700 with its entries not
		// walked, and every later walk would leave it. The bit goes
		// before the chown; take reads the mode again after it, when
		// its owner can no longer set it back.
		if m, _ := w.mode(st.Mode); w.restore && w.uid == 0 && st.Mode&unix.S_ISVTX != 0 && m&unix.S_ISVTX == 0 {
			if err := unix.Fchmod(fd, st.Mode&0o7777&^unix.S_ISVTX); err != nil {
				return fmt.Errorf("%s: chmod: %w", w.q(path), err)
			}
		}
		err := w.take(path, false,
			func() error { return unix.Fchown(fd, int(w.uid), int(w.gid)) },
			func(st *unix.Stat_t) error { return unix.Fstat(fd, st) },
			func(m uint32) error { return unix.Fchmod(fd, m) },
			func(n string) error { return unix.Fremovexattr(fd, n) })
		if err != nil {
			return err
		}
	}
	if reownDirHook != nil {
		reownDirHook(path)
	}
	counts := w.linksCountIn(fd)
	for {
		names, err := f.Readdirnames(reownBatch)
		for _, n := range names {
			// Set for each entry: a directory among them set it for
			// its own.
			w.counts = counts
			if err := w.entry(fd, n, filepath.Join(path, n), depth+1); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", w.q(path), err)
		}
	}
}

func (w *reownWalk) entry(dirfd int, name, path string, depth int) error {
	pfd, err := unix.Openat(dirfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		return nil // removed since the directory was read
	}
	if err != nil {
		return fmt.Errorf("%s: %w", w.q(path), err)
	}
	var st unix.Stat_t
	mnt, hasMnt, err := statMount(pfd, &st)
	if err != nil {
		unix.Close(pfd)
		return fmt.Errorf("%s: %w", w.q(path), err)
	}
	if w.otherMount(mnt, hasMnt, &st) {
		unix.Close(pfd)
		if w.notes != nil {
			w.notes.mounts++
		}
		return nil
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		// Another running service's own directory, lying in this tree
		// (state-directory = app/data under this service's app): it and
		// what is in it are that service's, whatever UID owns them, and
		// stay so. Known by what the descriptor is, not by its name: a
		// rename inside the tree does not bring it into the walk.
		if _, other := w.skip[dirIDOf(&st)]; other {
			unix.Close(pfd)
			if w.notes != nil {
				w.notes.others++
			}
			return nil
		}
		// A closed directory inside the tree is not this walk's: a
		// stopped dynamic-user service's own directory, whose marker
		// says its contents are that service's UID's, or one whose
		// walk did not end. Taking entries in it while leaving the
		// marker on it had that service start again under the same
		// UID, trust the marker, skip its walk and run on files
		// another UID owned by then. The start of the service that
		// names it deals with it, and takes it over whole. Leaving it
		// is safe whoever holds the UID it was closed for by now:
		// closed means nobody but root gets in, so what a pool UID
		// owns in there is out of that UID's reach until then.
		if w.closedDir(&st) {
			unix.Close(pfd)
			if n := w.notes; n != nil {
				if len(n.closed) < maxWalkNotes {
					n.closed = append(n.closed, path)
				} else {
					n.closedMore++
				}
			}
			return nil
		}
		if depth > maxReownDepth {
			unix.Close(pfd)
			// Quoted whatever the walk: the name is long, and whoever
			// made the tree chose it.
			return fmt.Errorf("%s is more than %d levels deep and no start can walk it: "+
				"remove it, or move it out of the directory, by hand", strconv.Quote(path), maxReownDepth)
		}
		dfd, err := unix.Openat(pfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		unix.Close(pfd) // one descriptor per level: the directory's own
		if err != nil {
			return fmt.Errorf("%s: %w", w.q(path), err)
		}
		return w.dir(dfd, path, &st, depth)
	}
	defer unix.Close(pfd)
	if !w.takes(st.Uid) {
		w.leaves(st.Uid)
		return nil
	}
	// What is the new owner's already changes hands with nobody.
	if st.Uid != w.uid && !w.allLinksMet(&st) {
		return nil
	}
	// An O_PATH descriptor takes neither fchmod nor fremovexattr; its
	// /proc/self/fd entry reaches the pinned inode, not a path a
	// rename could change.
	proc := "/proc/self/fd/" + strconv.Itoa(pfd)
	return w.take(path, st.Mode&unix.S_IFMT == unix.S_IFLNK,
		// The link itself, as lchown(2) would: AT_EMPTY_PATH on an
		// O_PATH|O_NOFOLLOW descriptor never reaches the target.
		func() error { return unix.Fchownat(pfd, "", int(w.uid), int(w.gid), unix.AT_EMPTY_PATH) },
		func(st *unix.Stat_t) error { return unix.Fstat(pfd, st) },
		func(m uint32) error { return unix.Fchmodat(unix.AT_FDCWD, proc, m, 0) },
		func(n string) error { return unix.Removexattr(proc, n) })
}

// linkedLeft is the warning for the files in the directory at path
// that n says were left with their owner for a hard link.
func linkedLeft(n *walkNotes, path string) string {
	more := ""
	if n.linkedMore > 0 {
		more = fmt.Sprintf(" (and %d more links to such files, met when %d files were being counted already, "+
			"were left without being counted)", n.linkedMore, maxWalkLinks)
	}
	return fmt.Sprintf("%d files in %s have a hard link that is not inside it, or that lies in a directory group or other can write, "+
		"and were left with the owner they have%s: through that link they may be another service's, or anyone's; "+
		"list them with `find %s -xdev -type f -links +1` and remove the link that should not be", n.linked, path, more, path)
}

// dropACLs removes the POSIX ACLs through remove, as systemd's
// chown_one does; a file without one, or a file system without them,
// is no error.
func dropACLs(remove func(name string) error, path string) error {
	for _, n := range []string{"system.posix_acl_access", "system.posix_acl_default"} {
		if err := remove(n); err != nil && err != unix.ENODATA && err != unix.EOPNOTSUPP && err != unix.ENOTSUP {
			return fmt.Errorf("%s: remove %s: %w", path, n, err)
		}
	}
	return nil
}

// LockDynamicServiceDir closes a dynamic-user service's directory when
// the service stops and its UID goes back to the pool: the directory
// becomes root's, mode 0700, so the next service the pool gives that
// UID to cannot enter it and read what the stopped one left. systemd
// gets there by keeping such directories under a root-only
// /var/lib/private (setup_exec_directory, src/core/exec-invoke.c); this
// keeps the paths and closes the directory itself instead. The start
// that follows restores its mode and owner (ensureServiceDirs).
//
// The GID is set as a marker when the directory is still uid's, as this
// start left it (its group is not looked at: the service may chgrp it): a start under the same UID then knows
// the contents are already its own and skips the walk. A directory
// owned by anyone else gets no marker (root:root, with walkClosedMode
// in its place), and the next start walks it. A directory that does not exist is no error, nor is
// one that is no longer a dynamic service's own kind.
func LockDynamicServiceDir(d ServiceDir, uid, gid uint32) error {
	if !dynamicOwnsKind(d.Kind) {
		return nil
	}
	if _, err := os.Lstat(d.Path); os.IsNotExist(err) {
		return nil
	}
	fd, err := openServiceDir(d.Path, serviceDirStrictFrom(d), d.Mode)
	if err != nil {
		return fmt.Errorf("service directory %s: %w", d.Path, err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("service directory %s: %w", d.Path, err)
	}
	keep := 0
	if st.Uid == uid || lockedForGID(&st, gid) {
		keep = int(gid) // a start that never reached its directories keeps the marker
	}
	// Without the marker the mode says who closed it (walkClosedMode):
	// root:root 0700 alone could be a directory the administrator
	// made, and a start that is not dynamic-user would take the
	// contents for its own.
	mode := uint32(0o700)
	if keep == 0 {
		mode = walkClosedMode
	}
	// The mode first, as in closeForWalk: interrupted before the
	// chown the directory is still a pool UID's, closed; after it,
	// root's with the mode that says who closed it; a start of either
	// kind knows both. Chown first left it root's with the mode it
	// had, which nothing tells from a directory of root's own. Its
	// owner can undo the chmod until the chown: done again after,
	// when only root can.
	if err := unix.Fchmod(fd, mode); err != nil {
		return fmt.Errorf("service directory %s: chmod: %w", d.Path, err)
	}
	if err := closeChown(fd, 0, keep); err != nil {
		return fmt.Errorf("service directory %s: chown: %w", d.Path, err)
	}
	if err := unix.Fchmod(fd, mode); err != nil {
		return fmt.Errorf("service directory %s: chmod: %w", d.Path, err)
	}
	return nil
}

// DynamicOwnsDir reports whether d is a directory a dynamic-user
// service owns while it runs and that is closed when it stops. The
// configuration directory is not: the service owns nothing there.
func DynamicOwnsDir(d ServiceDir) bool { return dynamicOwnsKind(d.Kind) }

// configRestoreXattr marks a configuration directory whose restore
// (restoreConfigDir) has begun, and holds the mode it had, in octal: a
// restore that does not finish is resumed by the next start, which
// could not tell otherwise once the directory is root's. trusted.* only
// root can set or read. A variable for the tests, as reownPrevXattr.
var configRestoreXattr = "trusted.slinit.config-restore"

// The two calls on the mark whose failure is told apart, for the
// tests to make fail.
var (
	configRestoreGet    = unix.Fgetxattr
	configRestoreRemove = unix.Fremovexattr
)

// configRestoreMode is the mark where the file system takes no such
// attribute: the directory root:root with this mode, the sticky bit
// and no permission at all. Nothing else here leaves a directory so
// (a closed one is 0700), only root can make one root:root, and it
// cannot be a directory an administrator prepared for a service to
// read, since nobody can enter it.
const configRestoreMode = 0o1000

// ensureDynamicConfigDir is ensureServiceDirs for the configuration
// directory, open at fd, of a dynamic-user service. The directory is
// the administrator's and the service owns nothing in it, ever: its UID
// goes back to the pool when it stops, and the next service given that
// UID would own /etc/NAME.
//
// One that exists is left exactly as found, owner, group and mode, as
// systemd leaves an existing one (setup_exec_directory,
// src/core/exec-invoke.c): the service reads it through whatever the
// administrator arranged. One just created (created) is root's, with
// the configured mode less group and other write.
//
// The exception is a directory a pool UID owns: starts of 4.15 to 4.17
// chowned it to the dynamic UID. That one is taken back
// (restoreConfigDir), and so is one whose restore did not finish.
func ensureDynamicConfigDir(fd int, d ServiceDir, created bool, pool UIDRange, warn func(string)) error {
	configured := d.mode() &^ unix.S_ISVTX // nobody else may write in it
	if created {
		if os.Geteuid() == 0 {
			if err := unix.Fchown(fd, 0, 0); err != nil {
				return fmt.Errorf("chown: %w", err)
			}
		}
		if err := unix.Fchmod(fd, configured&^0o022); err != nil {
			return fmt.Errorf("chmod: %w", err)
		}
		return nil
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	// The mode to end with: the one the directory has, or had when
	// its restore began; the configured one where that is not known.
	mode, pending := st.Mode&0o777, false
	buf := make([]byte, 64)
	switch n, err := configRestoreGet(fd, configRestoreXattr, buf); err {
	case nil:
		mode, pending = configured, true
		if v, err := strconv.ParseUint(string(buf[:n]), 8, 32); err == nil {
			mode = uint32(v) & 0o777
		}
	case unix.ERANGE, unix.E2BIG:
		// There is one, longer than any mode: a restore began.
		mode, pending = configured, true
	default:
		// None, none possible here, or one that cannot be read (an
		// LSM's EACCES, EIO, ...). A failed read is never a reason
		// to touch a directory: only what the directory itself
		// shows counts, the mark by mode here and a pool UID's
		// ownership below.
		if st.Uid == 0 && st.Gid == 0 && st.Mode&0o7777 == configRestoreMode {
			mode, pending = configured, true
		}
	}
	if !pending && !pool.has(st.Uid) {
		return nil
	}
	return restoreConfigDir(fd, d.Path, mode, configured, pool, warn)
}

// restoreConfigDir takes back to root a configuration directory a pool
// UID was given, open at fd, with every entry in it a pool UID owns:
// files the service wrote there would otherwise stay with a UID the
// pool hands on. Taken entries become root:root and lose
// setuid/setgid, group and other write, and their POSIX ACLs; entries
// of anyone else, root's included, are not touched, and nothing is
// followed (reownWalk).
//
// A process may still run as the recycled UID, so the order matters.
// The restore is marked on the directory before anything changes
// (configRestoreXattr, with the directory's mode), then the directory
// is root's and closed (0700), its ACLs gone, so that such a process
// gets in by no path; one already inside finds each directory taken
// before the walk reads it (reownWalk.dir). The directory gets its
// mode back, less group and other write, last, and the mark goes only
// after a complete walk. A walk that fails fails the start and the next
// start walks again.
//
// Where the file system takes no such attribute the directory is
// closed all the same, with configRestoreMode as the mark. The mode it
// had is then not kept: it ends with the configured one (configured),
// less group and other write.
func restoreConfigDir(fd int, path string, mode, configured uint32, pool UIDRange, warn func(string)) error {
	// Before the directory is closed: once it has no permission bits
	// a root without CAP_DAC_READ_SEARCH (a restricted container)
	// could not open it to read.
	dfd, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	walking := false
	defer func() {
		if !walking {
			unix.Close(dfd)
		}
	}()
	closed := uint32(0o700)
	marked := unix.Fsetxattr(fd, configRestoreXattr, []byte(strconv.FormatUint(uint64(mode), 8)), 0) == nil
	if !marked {
		closed, mode = configRestoreMode, configured
		// The mode is the mark here, so it comes first: stopped
		// after this the directory is still a pool UID's, after
		// the chown it is root's and marked, and either way the
		// next start restores. A chown first would leave it root's
		// with its old mode and nothing to go by. Its owner can
		// undo this chmod until the chown; it is done again below.
		if err := unix.Fchmod(fd, closed); err != nil {
			return fmt.Errorf("chmod: %w", err)
		}
	}
	if err := unix.Fchown(fd, 0, 0); err != nil {
		return fmt.Errorf("chown: %w", err)
	}
	if err := unix.Fchmod(fd, closed); err != nil {
		return fmt.Errorf("chmod: %w", err)
	}
	// After the chown: until then its owner could set them again.
	if err := dropACLs(func(n string) error { return unix.Fremovexattr(fd, n) }, path); err != nil {
		return err
	}
	var notes walkNotes
	w := reownWalk{pool: pool, restore: true, notes: &notes}
	walking = true // dir closes dfd
	if err := w.dir(dfd, path, nil, 0); err != nil {
		return fmt.Errorf("taking it back from the dynamic-user pool: %w", err)
	}
	w.finish()
	if notes.linked+notes.linkedMore > 0 && warn != nil {
		warn(linkedLeft(&notes, path))
	}
	if err := unix.Fchmod(fd, mode&^0o022); err != nil {
		return fmt.Errorf("chmod: %w", err)
	}
	// A mark that was set must go, or every start would restore
	// again. Where none could be set there is none to remove, and
	// whatever the attempt says does not undo a complete restore.
	if err := configRestoreRemove(fd, configRestoreXattr); err != nil && err != unix.ENODATA && marked {
		return fmt.Errorf("remove %s: %w", configRestoreXattr, err)
	}
	if warn != nil {
		warn(fmt.Sprintf("configuration directory %s was left to a UID of the dynamic-user pool by an earlier version: "+
			"it is root's again (mode %04o), with every entry in it that a pool UID owned", path, mode&^0o022))
	}
	return nil
}

// ConfigDirRestorePending reports whether the directory at path, which
// is not followed if a link, carries the mark of a restore that did
// not finish (restoreConfigDir): the attribute, or root:root with
// configRestoreMode. For slinit-check; the attribute is root's to see.
func ConfigDirRestorePending(path string) bool {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return false
	}
	if st.Uid == 0 && st.Gid == 0 && st.Mode&0o7777 == configRestoreMode {
		return true
	}
	_, err := unix.Lgetxattr(path, configRestoreXattr, make([]byte, 64))
	return err == nil || err == unix.ERANGE || err == unix.E2BIG
}

// setNlink is for Stat_t.Nlink, which is 64 bits wide on amd64 and 32 on
// arm64 and riscv64.
func setNlink[T uint32 | uint64](dst *T, n uint32) { *dst = T(n) }
