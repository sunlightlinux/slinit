package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/internal/safepath"
	"github.com/sunlightlinux/slinit/pkg/process"
	"golang.org/x/sys/unix"
)

// File capabilities for k/K, written as the kernel's security.capability
// xattr (struct vfs_cap_data) without libcap.

const (
	xattrCaps        = "security.capability"
	vfsCapRevision2  = 0x02000000
	vfsCapRevision3  = 0x03000000
	vfsCapRevMask    = 0xFF000000
	vfsCapEffective  = 0x000001
	lastCapNumber    = 40 // CAP_CHECKPOINT_RESTORE
	noRootUID        = -1
	capRevision3Size = 24
	capRevision2Size = 20
)

// fileCaps are a file's permitted, inheritable and effective sets, and the
// user namespace root a revision-3 xattr names (noRootUID for none).
type fileCaps struct {
	p, i, e uint64
	rootUID int64
}

// applyCapsText edits c by a cap_text_formats(7) text: whitespace-separated
// clauses, each a comma list of names (empty, or "all", for every
// capability) followed by one or more operations, =, + or -, each with
// flags from e, i, p ("cap_net_raw+ep", "cap_a,cap_b=eip", "all=",
// "cap_x-e"); and tmpfiles.d(5)'s rootuid=N.
func applyCapsText(c *fileCaps, text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("k needs a capability text")
	}
	all := uint64(1)<<(lastCapNumber+1) - 1
	for _, clause := range strings.Fields(text) {
		if v, ok := strings.CutPrefix(clause, "rootuid="); ok {
			n, err := strconv.ParseUint(v, 10, 32)
			if err != nil || n == 1<<32-1 {
				return fmt.Errorf("bad rootuid %q", v)
			}
			c.rootUID = int64(n)
			continue
		}
		i := strings.IndexAny(clause, "=+-")
		if i < 0 {
			return fmt.Errorf("capability clause %q has no =, + or -", clause)
		}
		names, ops := clause[:i], clause[i:]
		var set uint64
		for _, name := range strings.Split(names, ",") {
			switch {
			case name == "" && names == "", strings.EqualFold(name, "all"):
				set = all
			case name == "":
				return fmt.Errorf("empty capability name in %q", clause)
			default:
				nums, err := process.ParseCapabilities(name)
				if err != nil {
					return err
				}
				for _, n := range nums {
					if n > lastCapNumber {
						return fmt.Errorf("capability %d out of range", n)
					}
					set |= 1 << n
				}
			}
		}
		first := true
		for len(ops) > 0 {
			op := ops[0]
			j := 1
			for j < len(ops) && strings.IndexByte("=+-", ops[j]) < 0 {
				j++
			}
			flags := ops[1:j]
			ops = ops[j:]
			// As systemd's parser: = only as the first operation, and +
			// or - with nothing after them is an error, not a no-op.
			if op == '=' && !first {
				return fmt.Errorf("capability clause %q: = may only come first", clause)
			}
			if op != '=' && flags == "" {
				return fmt.Errorf("capability clause %q: %c needs flags", clause, op)
			}
			first = false
			if op == '=' {
				c.p, c.i, c.e = c.p&^set, c.i&^set, c.e&^set
			}
			for _, f := range flags {
				var dst *uint64
				switch f {
				case 'p':
					dst = &c.p
				case 'i':
					dst = &c.i
				case 'e':
					dst = &c.e
				default:
					return fmt.Errorf("capability flag %q is not e, i or p", f)
				}
				if op == '-' {
					*dst &^= set
				} else {
					*dst |= set
				}
			}
		}
	}
	if c.e != 0 && c.e != c.p|c.i {
		return errors.New("inconsistent effective bits: a file's effective set is all of its permitted and inheritable sets, or empty")
	}
	return nil
}

func decodeCaps(b []byte) (fileCaps, error) {
	c := fileCaps{rootUID: noRootUID}
	if len(b) < capRevision2Size {
		return c, errors.New("short security.capability")
	}
	magic := binary.LittleEndian.Uint32(b)
	switch magic & vfsCapRevMask {
	case vfsCapRevision2:
	case vfsCapRevision3:
		if len(b) < capRevision3Size {
			return c, errors.New("short revision-3 security.capability")
		}
		c.rootUID = int64(binary.LittleEndian.Uint32(b[20:]))
	default:
		return c, fmt.Errorf("security.capability revision %#x", magic&vfsCapRevMask)
	}
	c.p = uint64(binary.LittleEndian.Uint32(b[4:])) | uint64(binary.LittleEndian.Uint32(b[12:]))<<32
	c.i = uint64(binary.LittleEndian.Uint32(b[8:])) | uint64(binary.LittleEndian.Uint32(b[16:]))<<32
	if magic&vfsCapEffective != 0 {
		c.e = c.p | c.i
	}
	return c, nil
}

// encodeCaps is c as the kernel stores it. A file has one effective bit,
// for all of its permitted and inheritable capabilities or none, so an
// effective set that is neither is refused, as libcap refuses it.
func encodeCaps(c fileCaps) ([]byte, error) {
	if c.e != 0 && c.e != c.p|c.i {
		return nil, errors.New("the effective set must be all of the permitted and inheritable sets, or empty")
	}
	magic := uint32(vfsCapRevision2)
	size := capRevision2Size
	if c.rootUID != noRootUID {
		magic, size = vfsCapRevision3, capRevision3Size
	}
	if c.e != 0 {
		magic |= vfsCapEffective
	}
	b := make([]byte, size)
	binary.LittleEndian.PutUint32(b, magic)
	binary.LittleEndian.PutUint32(b[4:], uint32(c.p))
	binary.LittleEndian.PutUint32(b[8:], uint32(c.i))
	binary.LittleEndian.PutUint32(b[12:], uint32(c.p>>32))
	binary.LittleEndian.PutUint32(b[16:], uint32(c.i>>32))
	if size == capRevision3Size {
		binary.LittleEndian.PutUint32(b[20:], uint32(c.rootUID))
	}
	return b, nil
}

// applyCaps is k (this file) and K (every regular file below a
// directory): set file capabilities, k+ editing those the file has
// rather than starting from none. Only regular files, as systemd; never
// through a symlink, never on a hard-linked file while
// fs.protected_hardlinks is off; an empty result removes the xattr.
func applyCaps(e entry, recursive bool) error {
	probe := fileCaps{rootUID: noRootUID}
	if err := applyCapsText(&probe, e.arg); err != nil {
		return err // a bad text fails the line before anything is touched
	}
	pfd, name, err := safepath.OpenParent(e.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	var walk func(dirfd int, name, path string) error
	walk = func(dirfd int, name, path string) error {
		fd, err := unix.Openat(dirfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.ENOENT {
			return nil
		}
		if err != nil {
			return &os.PathError{Op: "open", Path: path, Err: err}
		}
		defer unix.Close(fd)
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return err
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFREG:
			return setCaps(fd, &st, path, e)
		case unix.S_IFDIR:
			if !recursive {
				return nil // systemd skips it too: capabilities are a regular file's
			}
		default:
			return nil
		}
		dfd, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return &os.PathError{Op: "open", Path: path, Err: err}
		}
		d := os.NewFile(uintptr(dfd), path)
		names, rerr := d.Readdirnames(-1)
		d.Close()
		if rerr != nil {
			return rerr
		}
		var first error
		for _, n := range names {
			if err := walk(fd, n, filepath.Join(path, n)); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
	return walk(pfd, name, e.path)
}

func setCaps(fd int, st *unix.Stat_t, path string, e entry) error {
	if err := checkHardlink(st, path); err != nil {
		return err
	}
	inode := "/proc/self/fd/" + strconv.Itoa(fd)
	c := fileCaps{rootUID: noRootUID}
	if e.plus {
		old, err := getxattrAll(inode, xattrCaps)
		switch {
		case err == unix.ENODATA:
		case err != nil:
			return &os.PathError{Op: "getxattr " + xattrCaps, Path: path, Err: err}
		default:
			if c, err = decodeCaps(old); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}
	}
	if err := applyCapsText(&c, e.arg); err != nil {
		return err
	}
	if c.p|c.i == 0 {
		if err := unix.Removexattr(inode, xattrCaps); err != nil && err != unix.ENODATA {
			return &os.PathError{Op: "removexattr", Path: path, Err: err}
		}
		return nil
	}
	b, err := encodeCaps(c)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := unix.Setxattr(inode, xattrCaps, b, 0); err != nil {
		if err == unix.EOPNOTSUPP || err == unix.ENOTSUP {
			return errSkipped{fmt.Sprintf("%s: the file system takes no file capabilities", path)}
		}
		return &os.PathError{Op: "setxattr " + xattrCaps, Path: path, Err: err}
	}
	return nil
}
