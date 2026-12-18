package safepath

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// RemoveAllAt removes name in dirfd and everything below it, as
// systemd's rm_rf: by descriptor, a symlink removed and never followed,
// and a directory that is a mount point, or on another device than name,
// left with all that is in it (the directories above it then stay too,
// not empty, and that is reported). os.Root.RemoveAll, which this
// replaces in the tools, goes into a mount below the directory and
// empties the file system mounted there.
func RemoveAllAt(dirfd int, name string) error {
	w := remover{sameDev: true}
	return w.all(dirfd, name)
}

// RemoveTreeAt is RemoveAllAt for a service's directory: only a mount
// point stops it, not a btrfs subvolume, which has a device number of
// its own and which a service may well have made (where the kernel
// cannot tell the two apart, before Linux 5.8, both do). mounted is the
// name of the first mount point left, if any.
func RemoveTreeAt(dirfd int, name string) (mounted string, err error) {
	w := remover{}
	err = w.all(dirfd, name)
	return w.mounted, err
}

// RemoveContentsAt empties the directory name in dirfd, which stays, as
// RemoveAllAt removes what is below it. name may be "." for dirfd
// itself (an O_PATH descriptor will do).
func RemoveContentsAt(dirfd int, name string) error {
	var sx unix.Statx_t
	if err := statAt(dirfd, name, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, &sx); err != nil {
		return err
	}
	if sx.Mode&unix.S_IFMT != unix.S_IFDIR {
		return unix.ENOTDIR
	}
	w := remover{sameDev: true, major: sx.Dev_major, minor: sx.Dev_minor}
	return w.children(dirfd, name)
}

// maxOpenLevels is how many directories of the branch being removed are
// held open. Whoever made the tree chose its depth, and PID 1 removes
// trees too: one descriptor a level took all it had. A variable for
// tests.
var maxOpenLevels = 32

// maxLevels is how deep the removal goes. Somebody who owns the tree can
// move the part already passed below the part still ahead, again and
// again, and it would never end, with every level kept in memory. A
// variable for tests.
var maxLevels = 50000

var errTooDeep = errors.New("directories nested too deep")

// remover removes one tree, staying on the device major:minor.
type remover struct {
	major, minor uint32
	sameDev      bool   // another device stops it, as a mount point does
	mounted      string // the first mount point left
}

// level is one open directory on the way down.
type level struct {
	dir      *os.File // nil while closed, see maxOpenLevels
	name     string
	dev, ino uint64
	names    []string // what is left to remove in it
}

func (w *remover) all(dirfd int, name string) error {
	var sx unix.Statx_t
	if err := statAt(dirfd, name, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, &sx); err != nil {
		return err
	}
	if sx.Mode&unix.S_IFMT != unix.S_IFDIR {
		return w.file(dirfd, name)
	}
	w.major, w.minor = sx.Dev_major, sx.Dev_minor
	first := w.children(dirfd, name)
	if err := unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR); err != nil && first == nil {
		first = err
	}
	return first
}

// file removes what is not a directory; a file that something is mounted
// on is a mount point too, and the kernel keeps it.
func (w *remover) file(dirfd int, name string) error {
	err := unix.Unlinkat(dirfd, name, 0)
	if err == unix.EBUSY {
		w.left(name)
	}
	return err
}

// statx is statx(2); a variable for the tests.
var statx = unix.Statx

// statAt fills in the type, the device and the inode of name in dirfd, and
// whether it is the root of a mount. Without statx (a seccomp filter of a
// container denies it, say) the last is not known.
func statAt(dirfd int, name string, flags int, sx *unix.Statx_t) error {
	// DONT_SYNC: a mount whose server is gone is recognised, not asked.
	if statx(dirfd, name, flags|unix.AT_STATX_DONT_SYNC, unix.STATX_TYPE|unix.STATX_INO, sx) == nil {
		return nil
	}
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &st, flags); err != nil {
		return err
	}
	*sx = unix.Statx_t{
		Mode: uint16(st.Mode), Ino: st.Ino,
		Dev_major: unix.Major(uint64(st.Dev)), Dev_minor: unix.Minor(uint64(st.Dev)),
	}
	return nil
}

// foreign reports whether the directory of sx is not the tree's: a
// mount point, or a directory of another device where that counts.
func (w *remover) foreign(sx *unix.Statx_t) bool {
	if isMountRoot(sx) {
		return true
	}
	if sx.Dev_major == w.major && sx.Dev_minor == w.minor {
		return false
	}
	return w.sameDev || sx.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT == 0
}

// open opens the directory name in dirfd and reads its names. The
// directory opened is checked again: below the top, one swapped in after
// the stat that is a mount point, or on another device, is left (nil).
func (w *remover) open(dirfd int, name string, top bool) (*level, error) {
	fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	l := &level{dir: os.NewFile(uintptr(fd), name), name: name}
	var sx unix.Statx_t
	if err := statAt(fd, "", unix.AT_EMPTY_PATH, &sx); err != nil {
		l.dir.Close()
		return nil, err
	}
	if top {
		if sx.Dev_major != w.major || sx.Dev_minor != w.minor {
			l.dir.Close()
			return nil, nil
		}
	} else if w.foreign(&sx) {
		w.left(name)
		l.dir.Close()
		return nil, nil
	}
	l.dev, l.ino = unix.Mkdev(sx.Dev_major, sx.Dev_minor), sx.Ino
	if l.names, err = l.dir.Readdirnames(-1); err != nil {
		l.dir.Close()
		return nil, err
	}
	return l, nil
}

func (w *remover) left(name string) {
	if w.mounted == "" {
		w.mounted = name
	}
}

// reopen opens again the directory above child, closed on the way down:
// "..", and only if that is still the same directory. One moved away
// meanwhile ends the removal rather than taking it elsewhere. (ENOENT is
// one moved out of the bind mount the tree is seen through.)
func (l *level) reopen(child *level) error {
	fd, err := unix.Openat(int(child.dir.Fd()), "..", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		err = unix.ESTALE
	}
	if err != nil {
		return err
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err == nil && (uint64(st.Dev) != l.dev || st.Ino != l.ino) {
		err = unix.ESTALE
	}
	if err != nil {
		unix.Close(fd)
		return err
	}
	l.dir = os.NewFile(uintptr(fd), l.name)
	return nil
}

// children empties the directory name in dirfd. It goes on past an
// error and returns the first. Not recursive, and with at most
// maxOpenLevels+1 directories open, however deep the tree is.
func (w *remover) children(dirfd int, name string) error {
	top, err := w.open(dirfd, name, true)
	if top == nil {
		return err
	}
	var first error
	failed := func(err error) {
		if err != nil && !errors.Is(err, unix.ENOENT) && first == nil {
			first = err
		}
	}
	stack := []*level{top}
	defer func() {
		for _, l := range stack {
			if l.dir != nil {
				l.dir.Close()
			}
		}
	}()
	for {
		cur := stack[len(stack)-1]
		if len(cur.names) == 0 {
			if len(stack) == 1 {
				return first
			}
			up := stack[len(stack)-2]
			if up.dir == nil {
				if err := up.reopen(cur); err != nil {
					failed(err)
					return first
				}
			}
			cur.dir.Close()
			stack = stack[:len(stack)-1]
			failed(unix.Unlinkat(int(up.dir.Fd()), cur.name, unix.AT_REMOVEDIR))
			continue
		}
		n := cur.names[0]
		cur.names = cur.names[1:]
		fd := int(cur.dir.Fd())
		var sx unix.Statx_t
		if err := statAt(fd, n, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, &sx); err != nil {
			failed(err)
			continue
		}
		if sx.Mode&unix.S_IFMT != unix.S_IFDIR {
			failed(w.file(fd, n))
			continue
		}
		if w.foreign(&sx) {
			w.left(n) // rm_rf: "Stop at mount points"
			continue
		}
		if len(stack) >= maxLevels {
			failed(errTooDeep)
			return first
		}
		if beforeDescendHook != nil {
			beforeDescendHook(n)
		}
		l, err := w.open(fd, n, false)
		if l == nil {
			// An empty one goes also when it may not be read.
			if rm := unix.Unlinkat(fd, n, unix.AT_REMOVEDIR); rm != nil {
				failed(err)
				failed(rm)
			}
			continue
		}
		stack = append(stack, l)
		if i := len(stack) - 1 - maxOpenLevels; i >= 0 && stack[i].dir != nil {
			stack[i].dir.Close()
			stack[i].dir = nil
		}
	}
}

// beforeDescendHook, when set, runs between the stat that found a
// directory to descend into and its open: tests mount something there in
// exactly that window.
var beforeDescendHook func(name string)

// isMountRoot reports a statx result that is the root of a mount; a
// bind mount from the same file system included, which the device
// number alone does not show.
func isMountRoot(sx *unix.Statx_t) bool {
	return sx.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT != 0 && sx.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0
}
