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
func reownServiceDir(fd int, path string, st *unix.Stat_t, uid, gid uint32, pool UIDRange) error {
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
	if err := reownTree(fd, path, prev, uid, gid, pool); err != nil {
		return err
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
func reownTree(fd int, path string, prev, uid, gid uint32, pool UIDRange) error {
	dfd, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	w := reownWalk{prev: prev, uid: uid, gid: gid, pool: pool}
	if err := w.dir(dfd, path, nil, 0); err != nil {
		return err
	}
	return dropACLs(func(name string) error { return unix.Fremovexattr(fd, name) }, path)
}

type reownWalk struct {
	prev, uid, gid uint32
	pool           UIDRange
}

// takes reports whether an entry owned by owner is the service's to
// re-own.
func (w *reownWalk) takes(owner uint32) bool {
	return owner == w.uid || (w.prev != 0 && owner == w.prev) || w.pool.has(owner)
}

// dir re-owns the entries of the directory open at dfd (which it
// closes), then, when st is not nil, the directory itself.
func (w *reownWalk) dir(dfd int, path string, st *unix.Stat_t, depth int) error {
	f := os.NewFile(uintptr(dfd), path)
	defer f.Close()
	fd := int(f.Fd())
	for {
		names, err := f.Readdirnames(reownBatch)
		for _, n := range names {
			if err := w.entry(fd, n, filepath.Join(path, n), depth+1); err != nil {
				return err
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	if st == nil || !w.takes(st.Uid) {
		return nil
	}
	if err := unix.Fchown(fd, int(w.uid), int(w.gid)); err != nil {
		return fmt.Errorf("%s: chown: %w", path, err)
	}
	if st.Mode&0o6000 != 0 {
		if err := unix.Fchmod(fd, st.Mode&0o1777); err != nil {
			return fmt.Errorf("%s: chmod: %w", path, err)
		}
	}
	return dropACLs(func(n string) error { return unix.Fremovexattr(fd, n) }, path)
}

func (w *reownWalk) entry(dirfd int, name, path string, depth int) error {
	pfd, err := unix.Openat(dirfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		return nil // removed since the directory was read
	}
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(pfd, &st); err != nil {
		unix.Close(pfd)
		return fmt.Errorf("%s: %w", path, err)
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		if depth > maxReownDepth {
			unix.Close(pfd)
			return fmt.Errorf("more than %d levels deep; not re-owned", maxReownDepth)
		}
		dfd, err := unix.Openat(pfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		unix.Close(pfd) // one descriptor per level: the directory's own
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		return w.dir(dfd, path, &st, depth)
	}
	defer unix.Close(pfd)
	if !w.takes(st.Uid) {
		return nil
	}
	// The link itself, as lchown(2) would: AT_EMPTY_PATH on an
	// O_PATH|O_NOFOLLOW descriptor never reaches the target.
	if err := unix.Fchownat(pfd, "", int(w.uid), int(w.gid), unix.AT_EMPTY_PATH); err != nil {
		return fmt.Errorf("%s: chown: %w", path, err)
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return nil
	}
	// An O_PATH descriptor takes neither fchmod nor fremovexattr; its
	// /proc/self/fd entry reaches the pinned inode, not a path a
	// rename could change.
	proc := "/proc/self/fd/" + strconv.Itoa(pfd)
	if st.Mode&0o6000 != 0 {
		if err := unix.Fchmodat(unix.AT_FDCWD, proc, st.Mode&0o1777, 0); err != nil {
			return fmt.Errorf("%s: chmod: %w", path, err)
		}
	}
	return dropACLs(func(n string) error { return unix.Removexattr(proc, n) }, path)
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
