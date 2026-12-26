package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/internal/safepath"
	"github.com/sunlightlinux/slinit/pkg/envfile"
	"github.com/sunlightlinux/slinit/pkg/hostname"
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

// emptySpecifier reports a specifier in s that expands to nothing, such
// as %W where os-release has no VARIANT_ID.
func emptySpecifier(s string) bool {
	for i := 0; i+1 < len(s); i++ {
		if s[i] != '%' {
			continue
		}
		i++
		if v, err := specifier(s[i]); err == nil && v == "" {
			return true
		}
	}
	return false
}

func specifier(c byte) (string, error) {
	switch c {
	case '%':
		return "%", nil
	case 'a':
		return hostname.Architecture(), nil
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
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		return envfile.Map(b)[key]
	}
	return ""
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
	typ, err := adjustType(pfd, name, e, unix.S_IFDIR)
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil
	case err != nil || typ == unix.S_IFDIR || typ == unix.S_IFLNK:
		return err
	}
	return errSkipped{"it exists and is not a directory"}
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
	src := copySource(e)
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
			if err := copyAt(sdfd, sname, &sst, pfd, name, e.path, e, true, nil); err != nil {
				return err
			}
		}
	} else if err := copyAt(sdfd, sname, &sst, pfd, name, e.path, e, false, nil); err != nil {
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
	if err := checkHardlinkAt(pfd, name, &st, e.path); err != nil {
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

// copySource is what a C line copies: its argument, else the path under
// /usr/share/factory.
func copySource(e entry) string {
	if e.arg == "" {
		return filepath.Join(factoryDir, e.path)
	}
	return e.arg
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

// canChown says whether this process may give files to other owners
// (CAP_CHOWN effective); a variable so tests can run as any user.
var canChown = func() bool {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return os.Geteuid() == 0
	}
	return data[0].Effective&(1<<unix.CAP_CHOWN) != 0
}

// copyOwner is the owner a copy of st gets: the line's User and Group,
// else the source's. Without CAP_CHOWN the source's owner cannot be kept
// (the chown would fail and the copy stop half-way), so the copy is the
// invoking user's, as systemd-tmpfiles does since v261.
func copyOwner(st *unix.Stat_t, e entry) (uid, gid int) {
	uid, gid = int(st.Uid), int(st.Gid)
	if !canChown() {
		uid, gid = os.Geteuid(), os.Getegid()
	}
	if e.uid >= 0 {
		uid = e.uid
	}
	if e.gid >= 0 {
		gid = e.gid
	}
	return uid, gid
}

// copyHook, when set, runs when copyAt has found a name in the source and
// when it has opened a directory of it: tests remove it there.
var copyHook func(step, name string)

// copyAt copies sname in sdirfd (lstat'ed as sst) to name in dirfd.
// merging says name is an existing directory to copy into, which keeps
// its own owner and mode. into is the directory the whole copy goes to,
// nil at the top of it: where it lies below the source, it is not copied
// into itself.
func copyAt(sdirfd int, sname string, sst *unix.Stat_t, dirfd int, name, path string, e entry, merging bool, into *unix.Stat_t) error {
	uid, gid := copyOwner(sst, e)
	perm := copyPerm(sst, uid, gid)
	switch sst.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		ifd, err := unix.Openat(sdirfd, sname, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err == unix.ENOENT && into != nil {
			return nil // removed since its directory was read
		}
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
		uid, gid = copyOwner(fst, e)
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
		sfd, err := unix.Openat(sdirfd, sname, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.ENOENT && into != nil {
			return nil
		}
		if err != nil {
			return &os.PathError{Op: "open", Path: sname, Err: err}
		}
		defer unix.Close(sfd)
		if copyHook != nil {
			copyHook("opened", sname)
		}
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
		if into == nil {
			into = new(unix.Stat_t)
			if err := unix.Fstat(fd, into); err != nil {
				return &os.PathError{Op: "stat", Path: path, Err: err}
			}
		}
		var dst unix.Stat_t
		if err := unix.Fstat(sfd, &dst); err != nil || dst.Dev != sst.Dev || dst.Ino != sst.Ino {
			return fmt.Errorf("%s changed while being copied", path)
		}
		names, first := []string(nil), tooDeep(path)
		if first == nil {
			names, first = readNames(sfd, sname, 0)
		}
		for _, n := range names {
			var cst unix.Stat_t
			if err := unix.Fstatat(sfd, n, &cst, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				if err != unix.ENOENT && first == nil {
					first = err
				}
				continue
			}
			if copyHook != nil {
				copyHook("found", n)
			}
			if cst.Dev == into.Dev && cst.Ino == into.Ino {
				continue
			}
			sub := false
			if cst.Mode&unix.S_IFMT == unix.S_IFDIR {
				var t unix.Stat_t
				sub = unix.Fstatat(fd, n, &t, unix.AT_SYMLINK_NOFOLLOW) == nil && t.Mode&unix.S_IFMT == unix.S_IFDIR
			}
			if err := copyAt(sfd, n, &cst, fd, n, filepath.Join(path, n), e, sub, into); err != nil && first == nil {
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
		if err == unix.ENOENT && into != nil {
			return nil
		}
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
// does, missing parents included. An existing node of the same kind (and
// device) is kept and gets the line's owner and mode; with + something
// of another kind is replaced (never a directory), without it reported.
// The inode the owner and mode go to is opened and checked to be that
// node, so a file renamed onto the name in between is not re-owned. A
// privilege error (no CAP_MKNOD, a device cgroup) skips the line, as in
// systemd.
func applyNode(e entry, typ uint32, dev uint64) error {
	pfd, name, err := safepath.MkdirParent(e.path, 0o755)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	matches := func(st *unix.Stat_t) bool {
		return st.Mode&unix.S_IFMT == typ && (typ == unix.S_IFIFO || st.Rdev == dev)
	}
	mknod := func() error {
		err := unix.Mknodat(pfd, name, typ|e.mode&0o777, int(dev))
		if err == unix.EPERM || err == unix.EACCES {
			return errSkipped{fmt.Sprintf("%s: no permission to make the node (%v)", e.path, err)}
		}
		if err != nil {
			return &os.PathError{Op: "mknod", Path: e.path, Err: err}
		}
		return nil
	}
	created := true
	var existing unix.Stat_t
	err = mknod()
	var pe *os.PathError
	if errors.As(err, &pe) && pe.Err == unix.EEXIST {
		created = false
		if serr := unix.Fstatat(pfd, name, &existing, unix.AT_SYMLINK_NOFOLLOW); serr != nil {
			return &os.PathError{Op: "stat", Path: e.path, Err: serr}
		}
		switch {
		case matches(&existing):
			err = nil // what the line asks for is there: keep it, + or not
		case e.plus && existing.Mode&unix.S_IFMT != unix.S_IFDIR:
			if uerr := unix.Unlinkat(pfd, name, 0); uerr != nil {
				return &os.PathError{Op: "unlink", Path: e.path, Err: uerr}
			}
			err = mknod()
			created = err == nil
		default:
			return fmt.Errorf("%s exists and is not the %s node the line asks for", e.path, e.kind)
		}
	}
	if err != nil {
		return err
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
	if !matches(&st) || (!created && (st.Dev != existing.Dev || st.Ino != existing.Ino)) {
		return fmt.Errorf("%s changed under us; not changing its owner or mode", e.path)
	}
	if err := checkHardlinkAt(pfd, name, &st, e.path); err != nil {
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

// File attributes for h and H, systemd-tmpfiles' table (linux/fs.h).
var attrFlags = map[byte]uint32{
	'A': 0x00000080, // FS_NOATIME_FL
	'S': 0x00000008, // FS_SYNC_FL
	'D': 0x00010000, // FS_DIRSYNC_FL
	'a': 0x00000020, // FS_APPEND_FL
	'c': 0x00000004, // FS_COMPR_FL
	'd': 0x00000040, // FS_NODUMP_FL
	'e': 0x00080000, // FS_EXTENT_FL
	'i': 0x00000010, // FS_IMMUTABLE_FL
	'j': 0x00004000, // FS_JOURNAL_DATA_FL
	's': 0x00000001, // FS_SECRM_FL
	'u': 0x00000002, // FS_UNRM_FL
	't': 0x00008000, // FS_NOTAIL_FL
	'T': 0x00020000, // FS_TOPDIR_FL
	'C': 0x00800000, // FS_NOCOW_FL
	'P': 0x20000000, // FS_PROJINHERIT_FL
}

const fsDirsyncFL = 0x00010000

// parseAttrs reads h's argument: +LETTERS adds (the default), -LETTERS
// removes, =LETTERS sets exactly (every known attribute is in the mask).
func parseAttrs(arg string) (value, mask uint32, err error) {
	mode := byte('+')
	if arg != "" && strings.ContainsRune("+-=", rune(arg[0])) {
		mode, arg = arg[0], arg[1:]
	}
	if arg == "" && mode != '=' {
		return 0, 0, fmt.Errorf("needs an attribute specification")
	}
	for i := 0; i < len(arg); i++ {
		f, ok := attrFlags[arg[i]]
		if !ok {
			return 0, 0, fmt.Errorf("unknown file attribute %q", arg[i])
		}
		if mode != '-' {
			value |= f
		}
		mask |= f
	}
	if mode == '=' {
		for _, f := range attrFlags {
			mask |= f
		}
	}
	return value, mask, nil
}

// applyAttrs is h (this path) and H (with everything below a
// directory): set or clear file attributes, through a descriptor opened
// without following a symlink. As systemd, only regular files and
// directories are touched (the ioctl on a device node would reach its
// driver), FS_DIRSYNC_FL only on a directory, and a file system that
// cannot take an attribute (C on ext4, say) skips the line rather than
// failing it.
func applyAttrs(e entry, recursive bool) error {
	value, mask, err := parseAttrs(e.arg)
	if err != nil {
		return err
	}
	pfd, name, err := safepath.OpenParent(e.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	return attrsAt(pfd, name, e.path, value, mask, recursive)
}

func attrsAt(dirfd int, name, path string, value, mask uint32, recursive bool) error {
	// O_PATH first and the type from fstat, as systemd: opening a FIFO,
	// a socket or a device for real has effects (a blocked writer let
	// go, ENXIO, a watchdog armed). Only a regular file or a directory is
	// then reopened, through /proc/self/fd, for the ioctl.
	pfd, err := unix.Openat(dirfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		return nil
	}
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer unix.Close(pfd)
	var st unix.Stat_t
	if err := fstat(pfd, &st); err != nil {
		return err
	}
	isDir := st.Mode&unix.S_IFMT == unix.S_IFDIR
	if !isDir && st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil // a symlink, FIFO, socket or device: nothing to set
	}
	// Nor +i on a hard link to /etc/shadow planted under an H tree.
	if err := checkHardlinkAt(dirfd, name, &st, path); err != nil {
		return err
	}
	fd, err := unix.Open("/proc/self/fd/"+strconv.Itoa(pfd), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "reopen", Path: path, Err: err}
	}
	defer unix.Close(fd)
	v, m := value, mask
	if !isDir {
		v, m = v&^fsDirsyncFL, m&^fsDirsyncFL
	}
	cur, err := unix.IoctlGetUint32(fd, unix.FS_IOC_GETFLAGS)
	if err == nil {
		next := cur&^m | v&m
		if next != cur && unix.IoctlSetPointerInt(fd, unix.FS_IOC_SETFLAGS, int(next)) != nil {
			// All at once refused (ext4 will not clear e, say): bit by
			// bit, as systemd's CHATTR_FALLBACK_BITWISE, so the rest
			// still lands; a bit refused is reported.
			err = nil
			for bit := uint32(1); bit != 0; bit <<= 1 {
				if (cur^next)&bit == 0 {
					continue
				}
				try := cur ^ bit
				if serr := unix.IoctlSetPointerInt(fd, unix.FS_IOC_SETFLAGS, int(try)); serr != nil {
					err = fmt.Errorf("attribute %#x: %w", bit, serr)
					continue
				}
				cur = try
			}
		}
	}
	var first error
	if err != nil {
		first = errSkipped{fmt.Sprintf("cannot set file attributes on %s: %v", path, err)}
	}
	if !recursive || !isDir {
		return first
	}
	names, err := listDir(fd, path)
	if err != nil && first == nil {
		first = err
	}
	for _, n := range names {
		if err := attrsAt(fd, n, filepath.Join(path, n), value, mask, true); err != nil && first == nil {
			first = err
		}
	}
	return first
}
