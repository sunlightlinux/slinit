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
// The directory is closed for the walk (root:root 0700): the old UID
// makes no new lookup in it, and a walk that does not finish leaves it
// so, which is not the stop marker (root:<gid>), and the next start
// walks again. Its previous owner goes with it: none to keep when it
// was root or a pool UID (the pool rule takes their files anyway);
// otherwise in reownPrevXattr, read back here when the walk resumes.
// Where the file system takes no such attribute, the directory is not
// closed but left with that owner until the walk ends, as systemd
// does, so an interrupted walk resumes from the same owner; that owner
// is an account the administrator gave the directory, not a recycled
// UID.
func reownServiceDir(fd int, path string, st *unix.Stat_t, uid, gid uint32, pool UIDRange, warn func(string)) error {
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
	closeIt := true
	if keepPrev && st.Uid != 0 {
		if unix.Fsetxattr(fd, reownPrevXattr, []byte(strconv.FormatUint(uint64(prev), 10)), 0) != nil {
			closeIt = false
		}
	}
	if closeIt {
		if err := unix.Fchown(fd, 0, 0); err != nil {
			return fmt.Errorf("%s: chown: %w", path, err)
		}
		if err := unix.Fchmod(fd, 0o700); err != nil {
			return fmt.Errorf("%s: chmod: %w", path, err)
		}
	}
	linked, err := reownTree(fd, path, prev, uid, gid, pool)
	if err != nil {
		return err
	}
	if linked > 0 && warn != nil {
		warn(linkedLeft(linked, path))
	}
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
// the tree. Mount points inside the tree are crossed, as systemd does:
// only root mounts there, and a read-only one fails the start.
//
// linked is the number of files left with their owner for a hard link
// the walk did not meet inside the tree (allLinksMet).
func reownTree(fd int, path string, prev, uid, gid uint32, pool UIDRange) (linked int, err error) {
	dfd, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	w := reownWalk{prev: prev, uid: uid, gid: gid, pool: pool}
	if err := w.dir(dfd, path, nil, 0); err != nil {
		return 0, err
	}
	return len(w.links), dropACLs(func(name string) error { return unix.Fremovexattr(fd, name) }, path)
}

// inodeID names a file by its device and inode.
type inodeID struct{ dev, ino uint64 }

type reownWalk struct {
	prev, uid, gid uint32
	pool           UIDRange
	// restore: the walk of restoreConfigDir. Only what a pool UID
	// owns is taken, for root (uid and gid are 0), group and other
	// write go with the setuid/setgid bits, and names are quoted in
	// errors: a pool UID chose them.
	restore bool
	// links counts, for each file with more than one link that the walk
	// would take, the links to it met so far (allLinksMet). What is left
	// in it when the walk has ended are the files it did not take.
	links map[inodeID]uint64
}

// allLinksMet reports whether the walk has now met every link to the
// file whose stat is st, this one included. A file with a link the walk
// does not meet has a name outside the tree, and may be anyone's there:
// a service could link another dynamic-user service's file into its
// directory (fs.protected_hardlinks = 0, or a file it could read and
// write), and a chown through the link here gave that file, wherever it
// lies, to the next owner of the directory. Such a file is taken only
// once the walk has seen as many links to it as it has; until then, and
// for good when one lies outside, it keeps its owner.
func (w *reownWalk) allLinksMet(st *unix.Stat_t) bool {
	if st.Nlink <= 1 {
		return true
	}
	if w.links == nil {
		w.links = make(map[inodeID]uint64)
	}
	id := inodeID{dev: uint64(st.Dev), ino: st.Ino}
	w.links[id]++
	if w.links[id] < uint64(st.Nlink) {
		return false
	}
	delete(w.links, id)
	return true
}

// linkedLeft is the warning for n files in the directory at path left
// with their owner for a hard link outside it.
func linkedLeft(n int, path string) string {
	return fmt.Sprintf("%d files in %s have a hard link that is not inside it and were left with the owner they have: "+
		"through that link they may be another service's, or anyone's; list them with `find %s -xdev -type f -links +1` "+
		"and remove the link that should not be", n, path, path)
}

// takes reports whether an entry owned by owner is the service's to
// re-own.
func (w *reownWalk) takes(owner uint32) bool {
	if w.restore {
		return w.pool.has(owner)
	}
	return owner == w.uid || (w.prev != 0 && owner == w.prev) || w.pool.has(owner)
}

// mode is the mode a taken entry whose mode is m gets, and whether it
// differs.
func (w *reownWalk) mode(m uint32) (uint32, bool) {
	if w.restore {
		n := m & 0o7777 &^ 0o6022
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
	if st != nil && w.takes(st.Uid) {
		err := w.take(path, false,
			func() error { return unix.Fchown(fd, int(w.uid), int(w.gid)) },
			func(st *unix.Stat_t) error { return unix.Fstat(fd, st) },
			func(m uint32) error { return unix.Fchmod(fd, m) },
			func(n string) error { return unix.Fremovexattr(fd, n) })
		if err != nil {
			return err
		}
	}
	for {
		names, err := f.Readdirnames(reownBatch)
		for _, n := range names {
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
	if err := unix.Fstat(pfd, &st); err != nil {
		unix.Close(pfd)
		return fmt.Errorf("%s: %w", w.q(path), err)
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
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
// owned by anyone else gets no marker (root:root), and the next start
// walks it. A directory that does not exist is no error, nor is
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
	// Root's first: from then on the old UID cannot chmod it back.
	if err := unix.Fchown(fd, 0, keep); err != nil {
		return fmt.Errorf("service directory %s: chown: %w", d.Path, err)
	}
	if err := unix.Fchmod(fd, 0o700); err != nil {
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
	configured := uint32(d.Mode.Perm())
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
	w := reownWalk{pool: pool, restore: true}
	walking = true // dir closes dfd
	if err := w.dir(dfd, path, nil, 0); err != nil {
		return fmt.Errorf("taking it back from the dynamic-user pool: %w", err)
	}
	if n := len(w.links); n > 0 && warn != nil {
		warn(linkedLeft(n, path))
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
