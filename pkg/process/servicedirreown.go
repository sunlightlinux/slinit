package process

import (
	"fmt"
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

// reownTree re-owns everything below the directory open at fd to
// uid:gid, and drops what an owner change must not carry over: the
// setuid/setgid bits (systemd masks the mode with 01777 for a dynamic
// user) and POSIX ACLs (an ACL naming the old UID would keep granting
// it access). The directory itself is left to the caller, which
// re-owns it last: a walk that fails leaves it with the old owner, and
// the next start walks again.
//
// Nothing is followed. Every entry is pinned with O_PATH|O_NOFOLLOW
// before it is looked at, a symlink is re-owned as a link, and a
// directory is entered through the pinned descriptor, so a rename by a
// process still running as the old UID cannot redirect the walk out of
// the tree. Mount points inside the tree are crossed, as systemd does:
// only root mounts there, and a read-only one fails the start.
//
// A file with more than one link may be another's inode, hard-linked
// in (fs.protected_hardlinks lets a user link a file it can read and
// write, which includes a world-writable file of root's). Re-owning it
// would hand that inode to the service; systemd does. Here it is
// re-owned only when the directory's previous owner owned it (or it is
// already uid's: a second link to a file this walk re-owned), and the
// start fails otherwise.
func reownTree(fd int, path string, uid, gid uint32) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	prev := st.Uid
	if prev == 0 {
		prev = st.Gid // closed at stop: the GID is the UID it had
	}
	if err := reownEntries(fd, path, prev, uid, gid); err != nil {
		return err
	}
	return dropACLs(func(name string) error { return unix.Fremovexattr(fd, name) }, path)
}

func reownEntries(fd int, path string, prev, uid, gid uint32) error {
	dfd, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	dir := os.NewFile(uintptr(dfd), path)
	names, err := dir.Readdirnames(-1)
	dir.Close()
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for _, n := range names {
		if err := reownEntry(fd, n, filepath.Join(path, n), prev, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func reownEntry(dirfd int, name, path string, prev, uid, gid uint32) error {
	pfd, err := unix.Openat(dirfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		return nil // removed since the directory was read
	}
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	defer unix.Close(pfd)
	var st unix.Stat_t
	if err := unix.Fstat(pfd, &st); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFLNK:
		// The link itself, as lchown(2) would: AT_EMPTY_PATH on an
		// O_PATH|O_NOFOLLOW descriptor never reaches the target.
		if err := unix.Fchownat(pfd, "", int(uid), int(gid), unix.AT_EMPTY_PATH); err != nil {
			return fmt.Errorf("%s: chown: %w", path, err)
		}
		return nil
	case unix.S_IFDIR:
		dfd, err := unix.Openat(pfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		defer unix.Close(dfd)
		if err := reownEntries(dfd, path, prev, uid, gid); err != nil {
			return err
		}
		if err := unix.Fchown(dfd, int(uid), int(gid)); err != nil {
			return fmt.Errorf("%s: chown: %w", path, err)
		}
		if st.Mode&0o6000 != 0 {
			if err := unix.Fchmod(dfd, st.Mode&0o1777); err != nil {
				return fmt.Errorf("%s: chmod: %w", path, err)
			}
		}
		return dropACLs(func(n string) error { return unix.Fremovexattr(dfd, n) }, path)
	}
	if st.Nlink > 1 && st.Uid != uid && (st.Uid == 0 || st.Uid != prev) {
		return fmt.Errorf("%s: has %d links and is owned by uid %d, not by the directory's previous owner %d; "+
			"refusing to hand a file linked in from elsewhere to the service", path, st.Nlink, st.Uid, prev)
	}
	if err := unix.Fchownat(pfd, "", int(uid), int(gid), unix.AT_EMPTY_PATH); err != nil {
		return fmt.Errorf("%s: chown: %w", path, err)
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
// The GID is kept as a marker when the directory is still uid:gid, the
// identity this start gave it: a start under the same UID then knows
// the contents are already its own and skips the walk. A directory
// owned by anyone else loses the marker (root:root), and the next
// start walks it. A directory that does not exist is no error, nor is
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
	if (st.Uid == uid && st.Gid == gid) || lockedForGID(&st, gid) {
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
