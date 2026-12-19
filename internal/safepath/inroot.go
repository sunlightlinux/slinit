package safepath

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// openat2 is unix.Openat2; a var so tests can take the fallback walk.
var openat2 = unix.Openat2

// inRootRetries bounds the openat2 retries on EAGAIN before the walk.
const inRootRetries = 16

// inRootMaxDepth bounds how many directories below the root walkInRoot
// may be at once: it holds a descriptor for each. Without a bound, a path
// of 2047 components, longer still through symlinks, in a tree someone
// else made could take every descriptor of the process. No real path
// comes near it.
const inRootMaxDepth = 128

// OpenInRoot opens path as if root were "/": "..", and absolute symlinks
// and their targets, resolve inside root and never reach the host's
// files. A container's or an image's tree is someone else's, and its
// /run/slinit.socket -> /run/slinit.socket otherwise named the host's.
// It is openat2's RESOLVE_IN_ROOT, magic links refused; where the
// kernel lacks openat2 (before 5.6), a component walk that resolves the
// same way. flags are open(2) flags, O_CREAT not among them; O_CLOEXEC
// is added. The caller owns the returned descriptor.
func OpenInRoot(root, path string, flags int) (int, error) {
	rfd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: root, Err: err}
	}
	defer unix.Close(rfd)
	how := &unix.OpenHow{
		Flags:   uint64(flags | unix.O_CLOEXEC),
		Resolve: unix.RESOLVE_IN_ROOT | unix.RESOLVE_NO_MAGICLINKS,
	}
	fd, err := openat2(rfd, path, how)
	// EAGAIN: a rename or mount anywhere on the system raced the
	// kernel's ".." check, and openat2(2) says to retry. Under steady
	// churn that may never settle, so after a few tries the walk —
	// which takes no such global sequence — resolves it instead.
	for i := 0; err == unix.EAGAIN && i < inRootRetries; i++ {
		fd, err = openat2(rfd, path, how)
	}
	if err == unix.ENOSYS || err == unix.EAGAIN {
		fd, err = walkInRoot(rfd, path, flags)
	}
	if err != nil {
		return -1, &os.PathError{Op: "open in root", Path: filepath.Join(root, path), Err: err}
	}
	return fd, nil
}

// walkInRoot resolves path under rfd one component at a time, as
// RESOLVE_IN_ROOT does: ".." at the root stays there, and an absolute
// symlink target starts again from the root. A descriptor is kept for
// every directory on the way, so that ".." goes back to the one the walk
// came from wherever it has been moved since; a path deeper than
// inRootMaxDepth is therefore refused with ENAMETOOLONG. The result is
// reopened with flags through its /proc/self/fd link.
func walkInRoot(rfd int, path string, flags int) (int, error) {
	root, err := unix.FcntlInt(uintptr(rfd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	stack := []int{root} // stack[i] is the directory at depth i
	defer func() {
		for _, fd := range stack {
			unix.Close(fd)
		}
	}()
	if path == "" {
		return -1, unix.ENOENT
	}
	if len(path) >= unix.PathMax {
		return -1, unix.ENAMETOOLONG // as in the kernel
	}
	todo := strings.Split(path, "/")
	follows := 0
	topDir := true // the last descriptor on the stack is a directory
	for len(todo) > 0 {
		comp := todo[0]
		todo = todo[1:]
		// ".", ".." and a trailing slash need a directory, as in the
		// kernel; a component below a file is refused by openat.
		if (comp == "" || comp == "." || comp == "..") && !topDir {
			return -1, unix.ENOTDIR
		}
		switch comp {
		case "", ".":
			continue
		case "..":
			if len(stack) > 1 {
				unix.Close(stack[len(stack)-1])
				stack = stack[:len(stack)-1]
			}
			continue
		}
		if len(stack) > inRootMaxDepth {
			return -1, unix.ENAMETOOLONG
		}
		child, err := unix.Openat(stack[len(stack)-1], comp, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return -1, err
		}
		var st unix.Stat_t
		if err := unix.Fstat(child, &st); err != nil {
			unix.Close(child)
			return -1, err
		}
		if st.Mode&unix.S_IFMT == unix.S_IFLNK {
			unix.Close(child)
			if follows++; follows > maxFollow {
				return -1, unix.ELOOP
			}
			target, err := readlinkat(stack[len(stack)-1], comp)
			if err != nil {
				return -1, err
			}
			if filepath.IsAbs(target) {
				for _, fd := range stack[1:] {
					unix.Close(fd)
				}
				stack = stack[:1]
				topDir = true
			}
			todo = append(strings.Split(target, "/"), todo...)
			continue
		}
		stack = append(stack, child)
		topDir = st.Mode&unix.S_IFMT == unix.S_IFDIR
	}
	last := stack[len(stack)-1]
	if flags&unix.O_PATH != 0 && flags&unix.O_DIRECTORY == 0 {
		return unix.FcntlInt(uintptr(last), unix.F_DUPFD_CLOEXEC, 0)
	}
	return unix.Open("/proc/self/fd/"+strconv.Itoa(last), flags|unix.O_CLOEXEC, 0)
}
