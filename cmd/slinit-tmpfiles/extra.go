package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/internal/safepath"
	"golang.org/x/sys/unix"
)

// Paths the specifiers read; variables for the tests.
var (
	machineIDPath = "/etc/machine-id"
	bootIDPath    = "/proc/sys/kernel/random/boot_id"
	osReleasePath = []string{"/etc/os-release", "/usr/lib/os-release"}
	factoryDir    = "/usr/share/factory"
)

// errUnresolvable is a specifier whose value does not exist yet (the
// machine ID before it is set up): the line is skipped, not failed.
type errUnresolvable struct{ spec byte }

func (e errUnresolvable) Error() string {
	return fmt.Sprintf("specifier %%%c cannot be resolved yet", e.spec)
}

// expandSpecifiers resolves tmpfiles.d(5)'s %-specifiers in a path or
// argument, as systemd-tmpfiles does for the system instance (so %u is
// root and %h /root). An unknown specifier is an error for the line, as
// there; "%%" is a percent sign.
func expandSpecifiers(s string) (string, error) {
	if !strings.Contains(s, "%") {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			b.WriteByte(s[i])
			continue
		}
		i++
		if i >= len(s) {
			return "", errors.New("a lone % at the end")
		}
		v, err := specifier(s[i])
		if err != nil {
			return "", err
		}
		b.WriteString(v)
	}
	return b.String(), nil
}

func specifier(c byte) (string, error) {
	switch c {
	case '%':
		return "%", nil
	case 'a':
		return architecture(), nil
	case 'b', 'm':
		path := bootIDPath
		if c == 'm' {
			path = machineIDPath
		}
		v, err := id128(path)
		if err != nil {
			return "", errUnresolvable{c}
		}
		return v, nil
	case 'q':
		// The pretty hostname, else the hostname, as systemd's %q.
		if v := machineInfo("PRETTY_HOSTNAME"); v != "" {
			return v, nil
		}
		return os.Hostname()
	case 'D':
		return "/usr/share", nil
	case 'H':
		return os.Hostname()
	case 'l':
		h, err := os.Hostname()
		h, _, _ = strings.Cut(h, ".")
		return h, err
	case 'v':
		var u unix.Utsname
		if err := unix.Uname(&u); err != nil {
			return "", err
		}
		return unix.ByteSliceToString(u.Release[:]), nil
	case 'o':
		return osRelease("ID"), nil
	case 'w':
		return osRelease("VERSION_ID"), nil
	case 'W':
		return osRelease("VARIANT_ID"), nil
	case 'B':
		return osRelease("BUILD_ID"), nil
	case 'M':
		return osRelease("IMAGE_ID"), nil
	case 'A':
		return osRelease("IMAGE_VERSION"), nil
	case 'T':
		return "/tmp", nil
	case 'V':
		return "/var/tmp", nil
	case 't':
		return "/run", nil
	case 'S':
		return "/var/lib", nil
	case 'C':
		return "/var/cache", nil
	case 'L':
		return "/var/log", nil
	case 'h':
		return "/root", nil
	case 'u', 'g':
		return "root", nil
	case 'U', 'G':
		return "0", nil
	}
	return "", fmt.Errorf("unknown specifier %%%c", c)
}

// id128 reads a 128-bit id file as the 32 hex digits systemd prints.
func id128(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	id := strings.ReplaceAll(strings.TrimSpace(string(b)), "-", "")
	if len(id) != 32 {
		return "", fmt.Errorf("%s: not a 128-bit id", path)
	}
	return id, nil
}

// machineInfoPath is /etc/machine-info; a variable for the tests.
var machineInfoPath = "/etc/machine-info"

func machineInfo(key string) string {
	return envFileValue([]string{machineInfoPath}, key)
}

// osRelease is one os-release field, unquoted; "" when absent.
func osRelease(key string) string { return envFileValue(osReleasePath, key) }

// envFileValue is KEY's value in the first of paths that exists.
func envFileValue(paths []string, key string) string {
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
			if ok && k == key {
				return strings.Trim(v, `"'`)
			}
		}
		return ""
	}
	return ""
}

// architecture is systemd's name for the machine's architecture.
func architecture() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x86-64"
	case "386":
		return "x86"
	case "ppc64le":
		return "ppc64-le"
	case "mips64le":
		return "mips64-le"
	case "mipsle":
		return "mips-le"
	case "loong64":
		return "loongarch64"
	}
	return runtime.GOARCH
}

// applyAdjust is e: adjust the mode and owner of an existing directory
// (and age-based cleanup, which this tool does not run). A missing path
// is not an error.
func applyAdjust(e entry) error {
	pfd, name, err := safepath.OpenParent(e.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	var st unix.Stat_t
	if err := unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if err == unix.ENOENT {
			return nil
		}
		return &os.PathError{Op: "stat", Path: e.path, Err: err}
	}
	return chownAt(pfd, name, e.path, e, false)
}

// applyCopy is C: copy the argument (by default the path under
// /usr/share/factory) to the path, recursively for a directory, when the
// path does not exist yet, or (as systemd's COPY_MERGE_EMPTY) is an empty
// directory; C+ merges into a directory that has content. A missing
// source skips the line, as systemd-tmpfiles skips it.
//
// Both trees go by descriptor: the source is opened O_NOFOLLOW from its
// parent and walked with openat, so a user who can write a source tree
// cannot swap a directory for a symlink to /root mid-copy, and files are
// opened O_NONBLOCK and checked on the descriptor, so a FIFO swapped in
// cannot hang the boot. The target side is below its safely opened
// parent, and only what this copy creates is given an owner and mode:
// an existing directory merged into keeps its own (systemd changes it
// only with COPY_MERGE_APPLY_STAT), and a name already taken is left
// alone, symlinks included. Ownership is the source's unless the line
// names one; a setuid or setgid bit is dropped when the owner changes,
// so a user's file never becomes root's setuid program. The line's mode
// is then set on the top entry, with the :MODE and ~MODE rules.
func applyCopy(e entry) error {
	src := e.arg
	if src == "" {
		src = filepath.Join(factoryDir, e.path)
	}
	sdir, sname := filepath.Split(filepath.Clean(src))
	sdfd, err := unix.Open(sdir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		if err == unix.ENOENT {
			return errSkipped{fmt.Sprintf("source %s does not exist", src)}
		}
		return &os.PathError{Op: "open", Path: sdir, Err: err}
	}
	defer unix.Close(sdfd)
	var sst unix.Stat_t
	if err := unix.Fstatat(sdfd, sname, &sst, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if err == unix.ENOENT {
			return errSkipped{fmt.Sprintf("source %s does not exist", src)}
		}
		return &os.PathError{Op: "stat", Path: src, Err: err}
	}
	pfd, name, err := safepath.MkdirParent(e.path, 0o755)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)

	var tst unix.Stat_t
	exists := unix.Fstatat(pfd, name, &tst, unix.AT_SYMLINK_NOFOLLOW) == nil
	if exists {
		if tst.Mode&unix.S_IFMT != sst.Mode&unix.S_IFMT {
			return nil // something of another type is there: leave it
		}
		if tst.Mode&unix.S_IFMT == unix.S_IFDIR && (e.plus || emptyDirAt(pfd, name)) {
			if err := copyAt(sdfd, sname, &sst, pfd, name, e.path, e, true); err != nil {
				return err
			}
		}
	} else if err := copyAt(sdfd, sname, &sst, pfd, name, e.path, e, false); err != nil {
		return err
	}
	if !e.modeSet && e.uid < 0 && e.gid < 0 {
		return nil
	}
	// The line's owner and mode on the top entry, as systemd applies them
	// to an existing target of the same type too.
	fd, err := unix.Openat(pfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: e.path, Err: err}
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return err
	}
	if !exists {
		// Created now: :MODE and :USER apply, ~MODE masks as for a new
		// inode.
		ne := e
		ne.modeOnCreate, ne.uidOnCreate, ne.gidOnCreate, ne.maskMode = false, false, false, false
		if e.maskMode && !e.keepMode {
			ne.mode = maskedMode(e.mode, st.Mode)
		}
		return chownChmodNew(fd, &st, e.path, ne)
	}
	return chownChmod(fd, &st, e.path, e)
}

func emptyDirAt(dirfd int, name string) bool {
	fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	d := os.NewFile(uintptr(fd), name)
	defer d.Close()
	names, err := d.Readdirnames(1)
	return err == io.EOF && len(names) == 0
}

// copyPerm is the mode a copied inode gets: the source's, without setuid
// and setgid when the copy's owner is not the source's.
func copyPerm(sst *unix.Stat_t, uid, gid int) uint32 {
	perm := sst.Mode & 0o7777
	if uint32(uid) != sst.Uid || uint32(gid) != sst.Gid {
		perm &^= 0o6000
	}
	return perm
}

// copyAt copies sname in sdirfd (lstat'ed as sst) to name in dirfd.
// merging says name is an existing directory to copy into, which keeps
// its own owner and mode.
func copyAt(sdirfd int, sname string, sst *unix.Stat_t, dirfd int, name, path string, e entry, merging bool) error {
	uid, gid := int(sst.Uid), int(sst.Gid)
	if e.uid >= 0 {
		uid = e.uid
	}
	if e.gid >= 0 {
		gid = e.gid
	}
	perm := copyPerm(sst, uid, gid)
	switch sst.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		ifd, err := unix.Openat(sdirfd, sname, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err != nil {
			return &os.PathError{Op: "open", Path: sname, Err: err}
		}
		in, fst, err := regularFile(ifd, sname)
		if err != nil {
			return err
		}
		defer in.Close()
		// The inode opened must be the one stat'ed: a file swapped in
		// between (a user renaming their own file over a hard link to a
		// root setuid binary, with fs.protected_hardlinks off) would
		// otherwise be copied with the old one's owner and mode.
		if fst.Dev != sst.Dev || fst.Ino != sst.Ino {
			return fmt.Errorf("%s changed while being copied", path)
		}
		uid, gid = int(fst.Uid), int(fst.Gid)
		if e.uid >= 0 {
			uid = e.uid
		}
		if e.gid >= 0 {
			gid = e.gid
		}
		perm = copyPerm(fst, uid, gid)
		fd, err := unix.Openat(dirfd, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if err == unix.EEXIST {
			return nil // merging: an existing file is kept
		}
		if err != nil {
			return &os.PathError{Op: "create", Path: path, Err: err}
		}
		out := os.NewFile(uintptr(fd), path)
		_, err = io.Copy(out, in)
		if err == nil {
			err = out.Chown(uid, gid)
		}
		if err == nil {
			err = syscall.Fchmod(fd, perm)
		}
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		return err
	case unix.S_IFDIR:
		created := false
		if !merging {
			if err := unix.Mkdirat(dirfd, name, 0o700); err == nil {
				created = true
			} else if err != unix.EEXIST {
				return &os.PathError{Op: "mkdir", Path: path, Err: err}
			}
		}
		fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return &os.PathError{Op: "open", Path: path, Err: err}
		}
		defer unix.Close(fd)
		sfd, err := unix.Openat(sdirfd, sname, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return &os.PathError{Op: "open", Path: sname, Err: err}
		}
		sd := os.NewFile(uintptr(sfd), sname)
		defer sd.Close()
		var dst unix.Stat_t
		if err := unix.Fstat(sfd, &dst); err != nil || dst.Dev != sst.Dev || dst.Ino != sst.Ino {
			return fmt.Errorf("%s changed while being copied", path)
		}
		names, err := sd.Readdirnames(-1)
		if err != nil {
			return err
		}
		var first error
		for _, n := range names {
			var cst unix.Stat_t
			if err := unix.Fstatat(sfd, n, &cst, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				if first == nil {
					first = err
				}
				continue
			}
			sub := false
			if cst.Mode&unix.S_IFMT == unix.S_IFDIR {
				var t unix.Stat_t
				sub = unix.Fstatat(fd, n, &t, unix.AT_SYMLINK_NOFOLLOW) == nil && t.Mode&unix.S_IFMT == unix.S_IFDIR
			}
			if err := copyAt(sfd, n, &cst, fd, n, filepath.Join(path, n), e, sub); err != nil && first == nil {
				first = err
			}
		}
		if !created {
			return first // an existing directory keeps its owner and mode
		}
		if err := syscall.Fchown(fd, uid, gid); err != nil && first == nil {
			first = err
		}
		if err := syscall.Fchmod(fd, perm); err != nil && first == nil {
			first = err
		}
		return first
	case unix.S_IFLNK:
		buf := make([]byte, unix.PathMax)
		n, err := unix.Readlinkat(sdirfd, sname, buf)
		if err != nil {
			return err
		}
		if err := unix.Symlinkat(string(buf[:n]), dirfd, name); err != nil {
			if err == unix.EEXIST {
				return nil // a name already taken is left alone, never re-owned
			}
			return &os.PathError{Op: "symlink", Path: path, Err: err}
		}
		_ = unix.Fchownat(dirfd, name, uid, gid, unix.AT_SYMLINK_NOFOLLOW)
		return nil
	}
	return nil // a device, FIFO or socket is not copied
}

// applyNode is p, c and b: make a FIFO, character or block device node
// (typ, with dev for a device) if nothing is there, as systemd-tmpfiles
// does, missing parents included. With + an existing file or node of
// another kind is replaced (a directory never is); without, an existing
// node of the same kind gets the line's owner and mode, and anything
// else is left alone and reported.
func applyNode(e entry, typ uint32, dev uint64) error {
	pfd, name, err := safepath.MkdirParent(e.path, 0o755)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	created := true
	err = unix.Mknodat(pfd, name, typ|e.mode&0o777, int(dev))
	if err == unix.EEXIST {
		created = false
		var st unix.Stat_t
		if serr := unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); serr != nil {
			return &os.PathError{Op: "stat", Path: e.path, Err: serr}
		}
		same := st.Mode&unix.S_IFMT == typ && (typ == unix.S_IFIFO || st.Rdev == dev)
		switch {
		case same && !e.plus:
			err = nil
		case e.plus && st.Mode&unix.S_IFMT != unix.S_IFDIR:
			if uerr := unix.Unlinkat(pfd, name, 0); uerr != nil {
				return &os.PathError{Op: "unlink", Path: e.path, Err: uerr}
			}
			err = unix.Mknodat(pfd, name, typ|e.mode&0o777, int(dev))
			created = err == nil
		default:
			return fmt.Errorf("%s exists and is not the %s node the line asks for", e.path, e.kind)
		}
	}
	if err != nil {
		return &os.PathError{Op: "mknod", Path: e.path, Err: err}
	}
	fd, err := unix.Openat(pfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: e.path, Err: err}
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if created {
		ne := e
		if e.maskMode {
			ne.mode = maskedMode(e.mode, st.Mode)
		}
		return chownChmodNew(fd, &st, e.path, ne)
	}
	return chownChmod(fd, &st, e.path, e)
}
