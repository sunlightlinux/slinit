// Package ipcclean removes the IPC objects a user leaves behind: System V
// shared memory, semaphores and message queues, POSIX shared memory and
// POSIX message queues, as systemd's clean_ipc_by_uid. It serves
// remove-ipc of a service (in PID 1) and RemoveIPC= of slinit-logind.
package ipcclean

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// sysvIPCDir and posixIPCDirs are where the objects are listed.
// Variables for the tests.
var (
	sysvIPCDir   = "/proc/sysvipc"
	posixIPCDirs = []string{"/dev/shm", "/dev/mqueue"}
)

// maxDepth is how many directories below /dev/shm are entered: a
// descriptor is held for each.
const maxDepth = 64

// sysvKind is one /proc/sysvipc table: the columns of the owner's uid
// and of the number of attached processes (0: the table has none; that
// is the column of the key, never read), and the call that removes one.
// The id is column 1 in all three. The columns differ: 4 is the uid in
// sem only, in shm it is the creator's pid and in msg the number of
// messages.
type sysvKind struct {
	file          string
	uid, attached int
	remove        func(id int) error
}

var sysvKinds = []sysvKind{
	{"shm", 7, 6, func(id int) error { _, err := unix.SysvShmCtl(id, unix.IPC_RMID, nil); return err }},
	{"sem", 4, 0, func(id int) error {
		_, _, e := unix.Syscall6(unix.SYS_SEMCTL, uintptr(id), 0, unix.IPC_RMID, 0, 0, 0)
		return errnoErr(e)
	}},
	{"msg", 7, 0, func(id int) error {
		_, _, e := unix.Syscall(unix.SYS_MSGCTL, uintptr(id), unix.IPC_RMID, 0)
		return errnoErr(e)
	}},
}

func errnoErr(e syscall.Errno) error {
	if e == 0 {
		return nil
	}
	return e
}

// RemoveUID removes what uid owns. An object that will not go is no
// reason to leave the others: every failure is returned. maxEntries, if
// positive, bounds how many entries of each POSIX directory are looked
// at, for a caller that others wait for: the user chose how many there
// are. uid 0 is refused: root's are the system's own.
func RemoveUID(uid uint32, maxEntries int) []error {
	if uid == 0 {
		return []error{errors.New("not removing the IPC objects of root")}
	}
	var errs []error
	for _, k := range sysvKinds {
		ids, err := sysvOwned(filepath.Join(sysvIPCDir, k.file), k, uid)
		if err != nil {
			errs = append(errs, err)
		}
		for _, id := range ids {
			if err := k.remove(id); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.EIDRM) {
				errs = append(errs, fmt.Errorf("%s %d: %w", k.file, id, err))
			}
		}
	}
	for _, dir := range posixIPCDirs {
		if err := removeOwnedUnder(dir, uid, maxEntries); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", dir, err))
		}
	}
	return errs
}

// sysvOwned lists the ids in a /proc/sysvipc table that uid owns, less
// the shared memory some process still has attached, which systemd
// leaves too. A kernel without System V IPC has no table.
func sysvOwned(path string, k sysvKind, uid uint32) ([]int, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	want := strconv.FormatUint(uint64(uid), 10)
	var ids []int
	sc := bufio.NewScanner(f)
	sc.Scan() // header
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) <= k.uid || fields[k.uid] != want {
			continue
		}
		if k.attached != 0 && fields[k.attached] != "0" {
			continue
		}
		if id, err := strconv.Atoi(fields[1]); err == nil {
			ids = append(ids, id)
		}
	}
	return ids, sc.Err()
}

// walk is one pass over a POSIX IPC directory.
type walk struct {
	uid          uint32
	major, minor uint32
	bounded      bool
	left         int // entries that may still be looked at, if bounded
}

var errTooMany = errors.New("too many entries; the rest is left")

// removeOwnedUnder removes everything under dir that uid owns: files,
// and directories once emptied, as systemd's clean_posix_shm does.
//
// /dev/shm is world-writable, so the user being cleaned up chose every
// name in it and may have left a symlink where a directory was. The walk
// is therefore by descriptor — openat with O_NOFOLLOW, statx without
// following, unlinkat — and never resolves a path a user could have
// swapped under it. A file system mounted below is not shared memory and
// is left.
func removeOwnedUnder(dir string, uid uint32, maxEntries int) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return err
	}
	var sx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_TYPE, &sx); err != nil {
		unix.Close(fd)
		return err
	}
	w := walk{uid: uid, major: sx.Dev_major, minor: sx.Dev_minor, bounded: maxEntries > 0, left: maxEntries}
	return w.dir(fd, 0)
}

// names reads the entries of d, no more than are left to look at.
func (w *walk) names(d *os.File) ([]string, error) {
	if !w.bounded {
		return d.Readdirnames(-1)
	}
	names, err := d.Readdirnames(w.left + 1)
	if err == io.EOF {
		err = nil
	}
	if len(names) > w.left {
		names, err = names[:w.left], errTooMany
	}
	w.left -= len(names)
	return names, err
}

// foreign reports an entry that lies on another file system, or is the
// root of a mount.
func (w *walk) foreign(sx *unix.Statx_t) bool {
	return sx.Dev_major != w.major || sx.Dev_minor != w.minor ||
		sx.Attributes_mask&sx.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0
}

// dir works through the directory open at fd, and closes it.
func (w *walk) dir(fd, depth int) error {
	d := os.NewFile(uintptr(fd), "")
	defer d.Close()
	if depth > maxDepth {
		return errors.New("directories nested too deep")
	}
	var firstErr error
	note := func(err error) {
		if err != nil && firstErr == nil && !errors.Is(err, unix.ENOENT) {
			firstErr = err
		}
	}
	names, err := w.names(d)
	note(err)
	for _, name := range names {
		// DONT_SYNC: what a user mounted here (FUSE) is not asked.
		const flags = unix.AT_SYMLINK_NOFOLLOW | unix.AT_NO_AUTOMOUNT | unix.AT_STATX_DONT_SYNC
		var sx unix.Statx_t
		if err := unix.Statx(fd, name, flags, unix.STATX_TYPE|unix.STATX_UID, &sx); err != nil {
			note(err)
			continue
		}
		if w.foreign(&sx) {
			continue
		}
		if sx.Mode&unix.S_IFMT != unix.S_IFDIR {
			if sx.Uid == w.uid {
				note(unix.Unlinkat(fd, name, 0))
			}
			continue
		}
		sub, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			note(err)
			continue
		}
		note(w.dir(sub, depth+1))
		if sx.Uid == w.uid {
			// Fails, rightly, while someone else's file is still in it.
			if err := unix.Unlinkat(fd, name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOTEMPTY) && !errors.Is(err, unix.EBUSY) {
				note(err)
			}
		}
	}
	return firstErr
}
