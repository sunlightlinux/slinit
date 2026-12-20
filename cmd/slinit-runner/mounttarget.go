package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// The sandbox mounts on paths an administrator wrote into a service's
// configuration, as root, while a component of such a path may belong
// to the service's own user (a temporary-filesystem below its state
// directory). That user could replace the component with a symbolic
// link, and the next start mounted where the link led: an empty tmpfs
// over /etc, the service's own directory bound over it, a directory
// created in it. So no mount here is made on a path as written.
//
// A configured path is resolved once, by resolvePath: one component at
// a time, by descriptor, under this rule.
//
//	R1. A component that is not a link is entered, or used, whoever
//	    owns it, as mount(2) given the path would.
//	R2. A link is followed only when root owns the link and root owns
//	    the directory holding it, and that directory is not writable by
//	    group or others unless it is sticky (/tmp). Any other link
//	    fails the start, with an error naming it.
//	R3. On a FUSE file system a user other than root mounted, and from
//	    there on, no link is followed: its daemon reports whatever
//	    owner it likes.
//
// "Root" is uid 0 and, in a user namespace, an owner outside the
// namespace's id map, shown as the overflow uid: the host's root, who
// owns /, /var and /proc in a container (hostOwned), where every
// directory from "/" down is such an owner's or root's (hostChain).
// Not in a namespace slinit made for the service alone (ownUserNS):
// there an owner outside the map can be any user of slinit's own.
//
// What comes back is the path without links. Every mount is then made
// by mountOn/bindOn, which open that path again without following any
// link at all and hand mount(2) the descriptor (/proc/self/fd/N): a
// component replaced since by a link is refused, and one replaced by a
// directory is entered as R1 enters any.
//
// What the sandbox needs from /proc is opened once and held (heldProc):
// a setting that hides /proc does not take the runner's way to its
// descriptors with it.

// errNoProc fails a start whose sandbox has no /proc to work with. It
// wraps no errno: a missing /proc must never be taken for a missing
// path, which several settings skip.
var errNoProc = errors.New("/proc is not mounted, and the sandbox needs it " +
	"(mounts are made on /proc/self/fd/N, and the mount table is read there): " +
	"the service is not started without the protection it asks for")

// heldProc is what the sandbox takes from /proc, opened once before
// the first mount and held: the service's settings may hide /proc
// (inaccessible-paths = /proc, a tmpfs or a bind on it, on
// /proc/self/fd or on a file there), and the mounts that follow still
// need the runner's descriptors named to the kernel and the mount table
// read. A descriptor keeps naming the directory or file it was opened
// on, whatever is mounted over that later.
type heldProc struct {
	fd        int // /proc/self/fd
	fdinfo    int // /proc/self/fdinfo
	mountinfo int // /proc/self/mountinfo, read from the start each time
}

var procHeld *heldProc

// procSelf returns procHeld, opening it at the first call: errNoProc
// when what is at /proc/self is not a directory of a proc file system.
func procSelf() (*heldProc, error) {
	if procHeld != nil {
		return procHeld, nil
	}
	self, err := unix.Open("/proc/self", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errNoProc
	}
	defer unix.Close(self)
	var sfs unix.Statfs_t
	if err := unix.Fstatfs(self, &sfs); err != nil || sfs.Type != unix.PROC_SUPER_MAGIC {
		return nil, errNoProc
	}
	h := &heldProc{fd: -1, fdinfo: -1, mountinfo: -1}
	fail := func() (*heldProc, error) {
		for _, fd := range []int{h.fd, h.fdinfo, h.mountinfo} {
			if fd >= 0 {
				unix.Close(fd)
			}
		}
		return nil, errNoProc
	}
	if h.fd, err = unix.Openat(self, "fd", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err != nil {
		return fail()
	}
	if h.fdinfo, err = unix.Openat(self, "fdinfo", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err != nil {
		return fail()
	}
	if h.mountinfo, err = unix.Openat(self, "mountinfo", unix.O_RDONLY|unix.O_CLOEXEC, 0); err != nil {
		return fail()
	}
	procHeld = h
	overflowUID() // read now, while /proc/sys is the kernel's
	overflowUIDMapped()
	return h, nil
}

// requireProc reports errNoProc when the runner has no /proc/self.
func requireProc() error {
	_, err := procSelf()
	return err
}

// readMountinfo is the runner's mount table, as it is now.
// mountinfoRead, when set, is given each reading of the mount table
// and returns what the runner is to see of it: a test's stand-in for a
// table read while directories are renamed.
var mountinfoRead func(table string) string

func readMountinfo() (string, error) {
	h, err := procSelf()
	if err != nil {
		return "", err
	}
	// A seek to the start makes the kernel list the mounts again.
	if _, err := unix.Seek(h.mountinfo, 0, 0); err != nil {
		return "", fmt.Errorf("/proc/self/mountinfo: %w", err)
	}
	var out []byte
	buf := make([]byte, 64<<10)
	for {
		n, err := unix.Read(h.mountinfo, buf)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("/proc/self/mountinfo: %w", err)
		}
		if n == 0 {
			if mountinfoRead != nil {
				return mountinfoRead(string(out)), nil
			}
			return string(out), nil
		}
		out = append(out, buf[:n]...)
	}
}

// fdPath is the path the kernel gives for an open descriptor.
func fdPath(fd int) (string, error) {
	h, err := procSelf()
	if err != nil {
		return "", err
	}
	return readlinkAt(h.fd, strconv.Itoa(fd))
}

// inProcFD runs f with the held /proc/self/fd as the working
// directory, so that f can name a descriptor to mount(2) and
// umount2(2), which take paths only, as "N" whatever is mounted on
// /proc by now. The working directory is put back before it returns.
// The runner is one locked thread (main.go), so nothing else sees the
// detour.
//
// Putting it back can fail: fchdir(2) asks for search permission, and
// root does not have it in a directory of a user's FUSE mount, nor,
// in a user namespace, in a mode-0700 directory of a user who is not
// mapped. (A directory the sandbox has just mounted over is not that
// case: the descriptor still enters it, and reenterWorkingDir deals
// with it afterwards, by path.) The working directory is then "/",
// which is where reenterWorkingDir puts a service whose directory
// cannot be entered, and lostWorkingDir keeps the error: a relative
// --chdir is not resolved against "/" in its place
// (enterServiceDir). The same when the working directory cannot be
// opened to begin with, which is what root gets in a directory of a
// user's FUSE mount. When not even "/" can be entered the call fails,
// and with it the start: the service is not left in /proc/self/fd.
func inProcFD(f func() error) error {
	h, err := procSelf()
	if err != nil {
		return err
	}
	back, berr := openWorkingDir()
	if berr == nil {
		defer unix.Close(back)
	}
	if err := fchdir(h.fd); err != nil {
		return fmt.Errorf("enter /proc/self/fd: %w", err)
	}
	err = f()
	rerr := berr
	if rerr == nil {
		rerr = fchdir(back)
	}
	if rerr != nil {
		if cerr := chdirRoot(); cerr != nil {
			return fmt.Errorf("the working directory cannot be entered again (%v), nor / (%v)", rerr, cerr)
		}
		if lostWorkingDir == nil {
			lostWorkingDir = rerr
		}
	}
	return err
}

// lostWorkingDir is why the working directory the runner was started
// in is no longer its working directory (inProcFD), nil when it is.
var lostWorkingDir error

// openWorkingDir, fchdir and chdirRoot are open("."), fchdir(2) and
// chdir("/"); tests make them fail.
var (
	openWorkingDir = func() (int, error) {
		return unix.Open(".", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	}
	fchdir    = unix.Fchdir
	chdirRoot = func() error { return unix.Chdir("/") }
)

// enterServiceDir enters the service's working directory (--chdir). A
// relative one is relative to the directory the runner was started
// in, and fails when that one was lost on the way.
func enterServiceDir(dir string) error {
	if !strings.HasPrefix(dir, "/") && lostWorkingDir != nil {
		return fmt.Errorf("chdir %s: the working directory it is relative to could not be entered again after a mount: %v",
			dir, lostWorkingDir)
	}
	if err := unix.Chdir(dir); err != nil {
		return fmt.Errorf("chdir %s: %w", dir, err)
	}
	return nil
}

// mountSyscall is mount(2); tests count and fail its calls.
var mountSyscall = unix.Mount

// mountFD is mount(2) on the object open at dst. source is passed as it
// is, unless src is an open descriptor (>= 0), which is then the
// source.
func mountFD(src int, source string, dst int, fstype string, flags uintptr, data string) error {
	return inProcFD(func() error {
		if src >= 0 {
			source = strconv.Itoa(src)
		}
		return mountSyscall(source, strconv.Itoa(dst), fstype, flags, data)
	})
}

// mountIDOf is the id, as mountinfo lists it, of the mount the object
// open at fd lies on, from fdinfo: no stat of an object whose file
// system may refuse one to root.
func mountIDOf(fd int) (int, error) {
	h, err := procSelf()
	if err != nil {
		return -1, err
	}
	f, err := unix.Openat(h.fdinfo, strconv.Itoa(fd), unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("/proc/self/fdinfo/%d: %w", fd, err)
	}
	file := os.NewFile(uintptr(f), "fdinfo")
	defer file.Close()
	info, err := io.ReadAll(file)
	if err != nil {
		return -1, err
	}
	return parseFdinfoMountID(string(info))
}

func parseFdinfoMountID(info string) (int, error) {
	for _, line := range strings.Split(info, "\n") {
		if v, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
				return n, nil
			}
		}
	}
	return -1, errors.New("no mnt_id in fdinfo")
}

// missingError is the one error that means "the configured path does
// not exist": a component of it, or of a link followed on the way, was
// not there (ENOENT from the lookup of that component and from nothing
// else). Settings documented to skip a missing path skip on this and
// on no other error. It wraps no errno.
type missingError struct{ dir, comp string }

func (e *missingError) Error() string {
	return fmt.Sprintf("%q does not exist in %s", e.comp, e.dir)
}

// walkError is a failure to open a component of a path, as opposed to
// a failure of the mount made on it.
type walkError struct {
	comp string
	err  error
}

func (e *walkError) Error() string { return fmt.Sprintf("%s: %v", e.comp, e.err) }
func (e *walkError) Unwrap() error { return e.err }

// maxFollow bounds link expansions, as the kernel's 40 does.
const maxFollow = 40

// walkOpts says how walk treats what it meets.
type walkOpts struct {
	follow bool // follow links under R2 and R3; else none
	mkdir  bool // make missing components, directories (0755)
	track  bool // remember what mkdir made, for removeCreatedDirs
	dir    bool // the last component must be a directory
}

const openDir = unix.O_PATH | unix.O_NOFOLLOW | unix.O_DIRECTORY | unix.O_CLOEXEC

// walk opens rel below root (opened as given) one component at a time,
// O_NOFOLLOW each, and returns an O_PATH descriptor with the path of
// what it found, free of links. A directory is opened O_DIRECTORY and
// never stat()ed: the root of a FUSE mount that lets only its owner in
// (/run/user/UID/doc) refuses fstat to root, and must still be
// remounted.
func walk(root, rel string, o walkOpts) (int, string, error) {
	fd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, "", &walkError{root, err}
	}
	// above holds the directories passed on the way to fd, the first
	// one first, open: ".." steps back onto the last of them, and the
	// rule for the host's links (hostChain) looks at each.
	var above []int
	closeAll := func() {
		for _, d := range above {
			unix.Close(d)
		}
		above = nil
		unix.Close(fd)
	}
	fail := func(comp string, err error) (int, string, error) {
		closeAll()
		return -1, "", &walkError{comp, err}
	}
	var real []string
	if root != "/" {
		real = strings.Split(strings.Trim(root, "/"), "/")
	}
	at := func() string { return "/" + strings.Join(real, "/") }
	noLinks := !o.follow || untrustedFUSE(fd)
	todo := strings.Split(rel, "/")
	follows, retried := 0, false
	for len(todo) > 0 {
		c := todo[0]
		todo = todo[1:]
		if c == "" || c == "." {
			continue
		}
		if c == ".." {
			// Only a link's target brings one here: the parser takes no
			// ".." in a configured path, and a link-free path has none.
			if !o.follow {
				return fail(c, unix.EINVAL)
			}
			if n := len(above); n > 0 {
				unix.Close(fd)
				fd, above = above[n-1], above[:n-1]
				real = real[:len(real)-1]
			}
			continue
		}
		nfd, err := walkOpenat(fd, c, openDir, 0)
		if err == unix.ENOENT && o.mkdir {
			switch err = unix.Mkdirat(fd, c, 0o755); {
			case err == nil:
				if o.track {
					trackCreated(fd, c, strings.TrimSuffix(at(), "/")+"/"+c)
				}
				nfd, err = walkOpenat(fd, c, openDir, 0)
			case err == unix.EEXIST && !retried:
				// Made by someone else just now: look at it again.
				retried = true
				todo = append([]string{c}, todo...)
				continue
			}
		}
		switch err {
		case nil:
			above = append(above, fd)
			fd = nfd
			real = append(real, c)
			noLinks = noLinks || untrustedFUSE(fd)
			continue
		case unix.ENOENT:
			dir := at()
			closeAll()
			return -1, "", &missingError{dir, c}
		case unix.ENOTDIR:
			// A link, or something that is no directory: below.
		default:
			return fail(c, err)
		}
		nfd, err = walkOpenat(fd, c, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return fail(c, err)
		}
		var st unix.Stat_t
		if err := unix.Fstat(nfd, &st); err != nil {
			unix.Close(nfd)
			return fail(c, err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFLNK {
			if o.dir || len(todo) > 0 {
				unix.Close(nfd)
				return fail(c, unix.ENOTDIR)
			}
			path := strings.TrimSuffix(at(), "/") + "/" + c
			closeAll()
			return nfd, path, nil
		}
		unix.Close(nfd)
		if !o.follow {
			return fail(c, fmt.Errorf("%w: a symbolic link is there now, and is not followed", unix.ELOOP))
		}
		target, err := readlinkAt(fd, c)
		if err != nil {
			return fail(c, err)
		}
		if err := linkFollowed(fd, above, &st, noLinks); err != nil {
			return fail(c, fmt.Errorf("symbolic link %q -> %q in %s is not followed: %w; "+
				"name the path it leads to in the configuration", c, target, at(), err))
		}
		if follows++; follows > maxFollow {
			return fail(c, unix.ELOOP)
		}
		if strings.HasPrefix(target, "/") {
			closeAll()
			if fd, err = unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err != nil {
				return -1, "", &walkError{"/", err}
			}
			real = nil
			noLinks = untrustedFUSE(fd)
		}
		todo = append(strings.Split(target, "/"), todo...)
	}
	for _, d := range above {
		unix.Close(d)
	}
	return fd, at(), nil
}

// walkOpenat is openat(2) for a component of a path; tests make it
// fail.
var walkOpenat = unix.Openat

// errLinkRefused marks a link R2 or R3 does not follow.
var errLinkRefused = errors.New("link not followed")

// linkFollowed is R2 and R3 for the link st in the directory dirfd,
// reached through the directories above: nil when it may be followed.
func linkFollowed(dirfd int, above []int, st *unix.Stat_t, noLinks bool) error {
	if noLinks {
		return linkRule(0, 0, 0, false, true)
	}
	var dir unix.Stat_t
	if err := unix.Fstat(dirfd, &dir); err != nil {
		return fmt.Errorf("%w: the directory holding it cannot be examined (%v)", errLinkRefused, err)
	}
	host := dir.Uid != 0 && dir.Uid == overflowUID() && hostOwned(dirfd) && hostChain(above)
	return linkRule(st.Uid, dir.Uid, dir.Mode, host, false)
}

// linkRule is the decision of R2 and R3 for a link owned by linkUID in
// a directory owned by dirUID with mode dirMode. host says that the
// directory, shown as the overflow uid, belongs to an owner outside
// this user namespace's map (hostOwned), as does every directory above
// it or to root (hostChain); noLinks that the walk is on, or past, a
// FUSE file system a user mounted.
//
// With host the directory counts as root's. The links of the same
// outside owner show the overflow uid too, and so would a link of a
// user nobody the namespace maps: they are followed only where nobody
// but the directory's owner can make one, which a sticky directory
// that others can write is not.
func linkRule(linkUID, dirUID, dirMode uint32, host, noLinks bool) error {
	refuse := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{errLinkRefused}, a...)...)
	}
	switch {
	case noLinks:
		return refuse("it lies on, or past, a FUSE file system a user mounted, where an owner proves nothing")
	case dirUID != 0 && !host:
		return refuse("the directory holding it is owned by uid %d, not by root", dirUID)
	case dirMode&0o022 != 0 && dirMode&unix.S_ISVTX == 0:
		return refuse("the directory holding it is writable by others (mode %04o) and not sticky", dirMode&0o7777)
	case linkUID != 0 && !(host && linkUID == dirUID && dirMode&0o022 == 0):
		return refuse("it is owned by uid %d, not by root", linkUID)
	}
	return nil
}

// hostChain reports whether every directory in dirs, the ones a path
// passed on its way, is root's or an outside owner's (hostOwned) and
// not writable by group or others. An outside owner need not be the
// host's root: a subordinate uid, the host's nobody or the owner of a
// volume bound into a container are shown the same way. Such an owner
// counts only where the whole way down from "/" is the host's or
// root's: a volume of an outside user mounted below a directory a
// user of the namespace owns does not.
func hostChain(dirs []int) bool {
	for _, d := range dirs {
		var st unix.Stat_t
		if err := unix.Fstat(d, &st); err != nil {
			return false
		}
		if st.Mode&0o022 != 0 {
			return false
		}
		if st.Uid != 0 && !(st.Uid == overflowUID() && hostOwned(d)) {
			return false
		}
	}
	return true
}

// overflowUID is the uid the kernel shows for an owner it cannot map.
var overflowUID = func() func() uint32 {
	uid, done := uint32(65534), false
	return func() uint32 {
		if !done {
			done = true
			if b, err := os.ReadFile("/proc/sys/kernel/overflowuid"); err == nil {
				if n, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 32); err == nil {
					uid = uint32(n)
				}
			}
		}
		return uid
	}
}()

// overflowUIDMapped reports whether this user namespace maps the overflow
// uid too, to a user nobody: an owner shown as it may then be that user.
// What cannot be told is taken for mapped.
var overflowUIDMapped = sync.OnceValue(func() bool {
	b, err := os.ReadFile("/proc/self/uid_map")
	if err != nil {
		return true
	}
	id := uint64(overflowUID())
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var first, outside, count uint64
		if _, err := fmt.Sscan(line, &first, &outside, &count); err != nil || id >= first && id-first < count {
			return true
		}
	}
	return false
})

// ownUserNS (--user-namespace): the user namespace this process is in
// was made by slinit for this service (namespace-user, private-users), and is
// not the one slinit and the machine's users are in. Its map leaves out most or
// all of those users, and the kernel shows each of them as it shows the
// host's root in a container. What the runner concludes in a container
// is wrong here: hostOwned took a local user for the host's root and
// followed the links that user had planted, and proveUnreachable took
// a directory root may not enter for one the service cannot.
var ownUserNS bool

// hostOwned reports whether the directory open at dirfd, which shows
// the overflow uid as its owner, belongs to an owner outside this user
// namespace's id map: in a container, the host's root, who owns /,
// /var, /proc and /dev there (or another user of the host's: see
// hostChain). The uid alone does not tell: a namespace that maps
// 0-65535 has a user nobody with the same number. The kernel does:
// O_NOATIME is for a file's owner, or for CAP_FOWNER over it, which
// the namespace's root has over every inode whose owner is mapped and
// over no other (inode_owner_or_capable). EPERM is therefore an owner
// from outside; it comes from the VFS, the same on a read-only file
// system, on procfs and on a network one. No process of the namespace
// can be that owner, so none made a link in such a directory unless
// its mode lets others write, which linkRule rules out.
//
// It is false in the initial namespace, where every owner is mapped,
// and for a runner without CAP_FOWNER, to whom EPERM proves nothing.
// It is false under ownUserNS too: the kernel tells an outside owner
// there as well, but not which one.
// Tests replace it.
var hostOwned = func(dirfd int) bool {
	if ownUserNS || !haveFowner() {
		return false
	}
	fd, err := unix.Openat(dirfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NOATIME|unix.O_CLOEXEC, 0)
	if err == nil {
		unix.Close(fd)
	}
	return err == unix.EPERM
}

// haveFowner reports whether the calling thread holds CAP_FOWNER.
func haveFowner() bool {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if unix.Capget(&hdr, &data[0]) != nil {
		return false
	}
	return data[0].Effective&(1<<unix.CAP_FOWNER) != 0
}

// untrustedFUSE is R3 for the directory open at fd: whether it lies on
// a FUSE file system mounted by a user other than root. statfs answers
// without asking the daemon; the mount is then looked up by the mount
// id fdinfo gives, which needs no stat of a directory its daemon may
// refuse to root. What cannot be told is not trusted.
func untrustedFUSE(fd int) bool {
	var sfs unix.Statfs_t
	err := unix.Fstatfs(fd, &sfs)
	if err == nil && sfs.Type != unix.FUSE_SUPER_MAGIC {
		return false
	}
	id, iderr := mountIDOf(fd)
	table, terr := readMountinfo()
	return fuseUntrusted(err, id, iderr, table, terr)
}

// fuseUntrusted is untrustedFUSE's decision for a descriptor that is
// on FUSE or could not be asked (statfsErr): untrusted, unless its
// mount id and the mount table could be read and the table lists the
// mount as root's.
func fuseUntrusted(statfsErr error, id int, idErr error, mountinfo string, tableErr error) bool {
	if statfsErr != nil || idErr != nil || tableErr != nil || id < 0 {
		return true
	}
	return fuseMountUntrusted(mountinfo, id)
}

// fuseMountUntrusted reports, from the text of a mountinfo file,
// whether the mount with that id is a FUSE file system a user other
// than root mounted: type fuse, fuse.* or fuseblk with a user_id= that
// is not 0. virtiofs, which shares FUSE's statfs magic, and a FUSE
// mount of root's (a fuse-overlayfs or fuse2fs root) are trusted. A
// mount that is not listed is not.
func fuseMountUntrusted(mountinfo string, id int) bool {
	want := strconv.Itoa(id)
	for _, line := range strings.Split(mountinfo, "\n") {
		f := strings.Split(line, " ") // other white space can be in a name
		if len(f) < 7 || f[0] != want {
			continue
		}
		sep := -1
		for i := 6; i < len(f); i++ {
			if f[i] == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+1 >= len(f) {
			return true
		}
		fstype := f[sep+1]
		if fstype != "fuse" && fstype != "fuseblk" && !strings.HasPrefix(fstype, "fuse.") {
			return false
		}
		if sep+3 < len(f) {
			for _, o := range strings.Split(f[sep+3], ",") {
				if o == "user_id=0" {
					return false
				}
			}
		}
		return true
	}
	return true
}

func readlinkAt(dirfd int, name string) (string, error) {
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(dirfd, name, buf)
	if err != nil {
		return "", err
	}
	if n == 0 || n >= len(buf) {
		return "", unix.EINVAL
	}
	return string(buf[:n]), nil
}

// resolvePath returns the path of the object a configured path names,
// free of symbolic links, resolved under the rule above. With mkdir the
// directories missing on the way are made (0755), each by mkdirat in
// the one before it, and remembered for removeCreatedDirs. A path that
// does not exist is a *missingError; a link the rule refuses is an
// error naming the link.
func resolvePath(path string, mkdir bool) (string, error) {
	if !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("%q is not an absolute path", path)
	}
	if err := requireProc(); err != nil {
		return "", err
	}
	// Nothing is looked up through the path before the rule has judged
	// its components: a stat of the path would follow every link as
	// root, a user's too, trigger an automount where such a link led
	// and wait on a FUSE daemon of the user's. An automount point on
	// the way is triggered by the walk itself: each directory is opened
	// O_DIRECTORY, and the kernel mounts what is due there for a lookup
	// that asks for a directory, O_PATH or not (LOOKUP_DIRECTORY in
	// follow_automount), then carries on onto the new mount.
	fd, real, err := walk("/", path, walkOpts{follow: true, mkdir: mkdir, track: mkdir})
	if err != nil {
		return "", err
	}
	unix.Close(fd)
	return real, nil
}

// resolveExisting is resolvePath for a path a setting skips when it is
// missing: ok is false, with no error, for a *missingError and for
// nothing else.
func resolveExisting(path string) (real string, ok bool, err error) {
	real, err = resolvePath(path, false)
	var missing *missingError
	if errors.As(err, &missing) {
		return "", false, nil
	}
	return real, err == nil, err
}

// createdDir is a directory resolvePath made, or an empty file bindTarget
// did: its name in the directory open at parent.
type createdDir struct {
	parent int
	name   string
	path   string
	file   bool
}

var createdDirs []createdDir

func trackCreated(parent int, name, path string) {
	fd, err := unix.FcntlInt(uintptr(parent), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return
	}
	createdDirs = append(createdDirs, createdDir{parent: fd, name: name, path: path})
}

// trackCreatedFile is trackCreated for an empty file.
func trackCreatedFile(parent int, name, path string) {
	n := len(createdDirs)
	trackCreated(parent, name, path)
	if len(createdDirs) > n {
		createdDirs[n].file = true
	}
}

// forgetCreatedDirs closes what trackCreated kept; the directories stay.
func forgetCreatedDirs() {
	for _, d := range createdDirs {
		unix.Close(d.parent)
	}
	createdDirs = nil
}

// removeCreatedDirs removes the directories this start made for its
// mount targets, deepest first, when the sandbox is then refused: a
// start that fails leaves no directory of root's behind in a directory
// of the service's user. Whatever this start mounted on one is detached
// first (the namespace is the runner's own). Best effort: a directory
// that got content, or that is gone, stays as it is.
func removeCreatedDirs() {
	for i := len(createdDirs) - 1; i >= 0; i-- {
		d := createdDirs[i]
		for range 8 {
			fd, err := openNoFollow(d.path)
			if err != nil {
				break
			}
			err = inProcFD(func() error { return unix.Unmount(strconv.Itoa(fd), unix.MNT_DETACH) })
			unix.Close(fd)
			if err != nil {
				break
			}
		}
		if !d.file {
			_ = unix.Unlinkat(d.parent, d.name, unix.AT_REMOVEDIR)
			continue
		}
		// Only the empty file made above, not what replaced it since.
		var st unix.Stat_t
		if unix.Fstatat(d.parent, d.name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil &&
			st.Mode&unix.S_IFMT == unix.S_IFREG && st.Size == 0 {
			_ = unix.Unlinkat(d.parent, d.name, 0)
		}
	}
	forgetCreatedDirs()
}

// openNoFollow opens the object at path, which must be free of symbolic
// links (a path resolvePath returned, or a mount point as mountinfo
// lists it), as an O_PATH descriptor: one component at a time, each
// O_NOFOLLOW. A link met on the way was put there since the path was
// resolved, and is refused (ELOOP).
func openNoFollow(path string) (int, error) {
	if !strings.HasPrefix(path, "/") {
		return -1, &walkError{path, unix.EINVAL}
	}
	fd, _, err := walk("/", path, walkOpts{})
	return fd, err
}

// mountOn is mount(2) with target, a path free of links, opened by
// openNoFollow and named to the kernel by descriptor.
func mountOn(source, target, fstype string, flags uintptr, data string) error {
	if err := requireProc(); err != nil {
		return err
	}
	fd, err := openNoFollow(target)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return mountFD(-1, source, fd, fstype, flags, data)
}

// bindOn binds src on dst with flags (MS_BIND, and MS_REC or not), both
// paths free of links and both named to the kernel by descriptor.
func bindOn(src, dst string, flags uintptr) error {
	if err := requireProc(); err != nil {
		return err
	}
	sfd, err := openNoFollow(src)
	if err != nil {
		return err
	}
	defer unix.Close(sfd)
	dfd, err := openNoFollow(dst)
	if err != nil {
		return err
	}
	defer unix.Close(dfd)
	return mountFD(sfd, "", dfd, "", flags, "")
}

// isDirAt reports whether the link-free path names a directory, without
// a stat of it.
func isDirAt(path string) (bool, error) {
	fd, _, err := walk("/", path, walkOpts{dir: true})
	if err == nil {
		unix.Close(fd)
		return true, nil
	}
	if !errors.Is(err, unix.ENOTDIR) {
		return false, err
	}
	if fd, err = openNoFollow(path); err != nil {
		return false, err
	}
	unix.Close(fd)
	return false, nil
}
