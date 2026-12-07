package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/dirtrust"
)

// serviceDir is a --service-dir entry: one of the directories slinit
// made for the service (runtime-, state-, cache- or logs-directory),
// which protect-system leaves writable. depth counts the components of
// path below its base (/var/lib): those are the service's own, and it
// may have left a symlink there.
type serviceDir struct {
	path  string
	depth int
}

// parseServiceDirs reads the DEPTH:PATH values of --service-dir.
func parseServiceDirs(args []string) ([]serviceDir, error) {
	var out []serviceDir
	for _, a := range args {
		n, path, ok := strings.Cut(a, ":")
		depth, err := strconv.Atoi(n)
		if !ok || err != nil || depth < 1 || !filepath.IsAbs(path) {
			return nil, fmt.Errorf("--service-dir %q: want DEPTH:PATH", a)
		}
		if comps := strings.Split(strings.Trim(filepath.Clean(path), "/"), "/"); depth > len(comps) {
			return nil, fmt.Errorf("--service-dir %q: depth beyond the path", a)
		}
		out = append(out, serviceDir{filepath.Clean(path), depth})
	}
	return out, nil
}

// boundServiceDir is a service directory made a mount point of its own.
type boundServiceDir struct {
	serviceDir
	fd       int    // the directory, as opened before the bind
	real     string // its path, symlinks above the base resolved
	dev, ino uint64
}

// openBeneath opens the directory at path, following a symlink in the
// base (the system's: /var/log may point at another disk) but in none
// of the last depth components, which belong to the service. Each of
// those is opened by descriptor, O_NOFOLLOW, so neither a symlink the
// service left there nor one raced in while this runs is followed.
// It returns an O_PATH descriptor and the resolved path.
func openBeneath(d serviceDir) (int, string, error) {
	comps := strings.Split(strings.Trim(d.path, "/"), "/")
	base := "/" + strings.Join(comps[:len(comps)-d.depth], "/")
	fd, err := unix.Open(base, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, "", fmt.Errorf("service directory %s: open %s: %w", d.path, base, err)
	}
	for i, c := range comps[len(comps)-d.depth:] {
		nfd, err := unix.Openat(fd, c, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil && dirtrust.FollowBelowBase(fd, c, i, 0, i == d.depth-1) {
			// An admin's link directly in the base: followed, by
			// descriptor, the rest of the walk below its target.
			nfd, err = unix.Openat(fd, c, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		}
		if err != nil {
			var st unix.Stat_t
			if unix.Fstatat(fd, c, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
				err = fmt.Errorf("%s is a symbolic link, in the service's own part of the path", c)
			}
			unix.Close(fd)
			return -1, "", fmt.Errorf("service directory %s: %w", d.path, err)
		}
		unix.Close(fd)
		fd = nfd
	}
	real, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil {
		unix.Close(fd)
		return -1, "", fmt.Errorf("service directory %s: %w", d.path, err)
	}
	return fd, real, nil
}

// bindServiceDirs makes each service directory a mount point of its
// own: a recursive bind of the directory onto itself, both named by the
// descriptor openBeneath returned, so the bind is of the directory that
// was checked and lands where it is, whatever the path names by then.
// A failure fails the start: the service must not run under
// protect-system without the directory it was given.
func bindServiceDirs(dirs []serviceDir) ([]boundServiceDir, error) {
	var out []boundServiceDir
	fail := func(err error) ([]boundServiceDir, error) {
		for _, d := range out {
			unix.Close(d.fd)
		}
		return nil, err
	}
	for _, d := range dirs {
		fd, real, err := openBeneath(d)
		if err != nil {
			return fail(err)
		}
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			unix.Close(fd)
			return fail(fmt.Errorf("service directory %s: %w", d.path, err))
		}
		out = append(out, boundServiceDir{serviceDir: d, fd: fd, real: real, dev: st.Dev, ino: st.Ino})
		serviceDirOpened(d)
		if err := bindFDOntoItself(fd); err != nil {
			return fail(fmt.Errorf("service directory %s: %w", d.path, err))
		}
	}
	return out, nil
}

// serviceDirOpened is called between the open and the bind; a test
// races the path there.
var serviceDirOpened = func(serviceDir) {}

// bindFDOntoItself bind-mounts the directory open at fd onto itself,
// recursively, through its /proc/self/fd link.
func bindFDOntoItself(fd int) error {
	p := "/proc/self/fd/" + strconv.Itoa(fd)
	if err := unix.Mount(p, p, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind onto itself: %w", err)
	}
	return nil
}

// serviceDirVisible reports whether the path of d still leads to the
// directory bound.
func serviceDirVisible(d boundServiceDir) bool {
	fd, _, err := openBeneath(d.serviceDir)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	return unix.Fstat(fd, &st) == nil && st.Dev == d.dev && st.Ino == d.ino
}

// rebindHiddenServiceDirs binds each service directory that a covering
// mount made since hides (covers: the temporary-filesystem and
// bind-paths destinations; one strictly above it) again inside that
// mount, as systemd mounts the directory on top of them. The directory
// is the one opened at the start (fd); the mount point is the configured
// path's part below the covering mount, walked from that mount's root
// one component at a time, O_NOFOLLOW, creating what is missing, so
// nothing in what covers it can redirect the bind. A directory hidden
// otherwise (removed from outside since it was opened) is left to
// checkServiceDirVisible, which refuses it; a mount on its exact path is
// the admin's and wins.
func rebindHiddenServiceDirs(own []boundServiceDir, covers []string) error {
	for _, d := range own {
		if serviceDirVisible(d) {
			continue
		}
		root, rel, ok := coveringMount(d, covers)
		if !ok {
			continue
		}
		mp, err := makeMountPoint(root, rel)
		if err != nil {
			return fmt.Errorf("service directory %s: hidden by a mount above it, and no mount point there: %w", d.path, err)
		}
		src := "/proc/self/fd/" + strconv.Itoa(d.fd)
		dst := "/proc/self/fd/" + strconv.Itoa(mp)
		err = unix.Mount(src, dst, "", unix.MS_BIND|unix.MS_REC, "")
		unix.Close(mp)
		if err != nil {
			return fmt.Errorf("service directory %s: bind inside the mount above it: %w", d.path, err)
		}
	}
	return nil
}

// coveringMount is the deepest of covers strictly above d, and d's path
// below it: the configured path where it is under the cover as written,
// else the path resolved at the start (a symlink in the base), never one
// read back as " (deleted)".
func coveringMount(d boundServiceDir, covers []string) (root, rel string, ok bool) {
	for _, c := range covers {
		c = filepath.Clean(c)
		var r string
		if under(d.path, c) {
			r, _ = filepath.Rel(c, d.path)
		} else if rc, err := filepath.EvalSymlinks(c); err == nil && under(d.real, rc) &&
			!strings.HasSuffix(d.real, " (deleted)") {
			r, _ = filepath.Rel(rc, d.real)
		} else {
			continue
		}
		if !ok || len(c) > len(root) {
			root, rel, ok = c, r, true
		}
	}
	return root, rel, ok
}

// under reports whether p is strictly below dir.
func under(p, dir string) bool {
	return dir != p && strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// makeMountPoint opens the directory rel below root (opened as given:
// the covering mount's path, the admin's), creating the components that
// are missing (0755), following no symlink below root.
func makeMountPoint(root, rel string) (int, error) {
	fd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	for _, c := range strings.Split(rel, "/") {
		nfd, err := unix.Openat(fd, c, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.ENOENT {
			if err = unix.Mkdirat(fd, c, 0o755); err == nil || err == unix.EEXIST {
				nfd, err = unix.Openat(fd, c, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			}
		}
		unix.Close(fd)
		if err != nil {
			return -1, fmt.Errorf("%s: %w", c, err)
		}
		fd = nfd
	}
	return fd, nil
}

// checkServiceDirVisible reports a service directory that a later mount
// above it hid: the path no longer leads to the directory bound. A
// mount made on the very same path is not that; it is the admin's
// choice for that path (a read-only-paths entry on it).
func checkServiceDirVisible(d boundServiceDir, exact []string) error {
	for _, e := range exact {
		if e == d.path || e == d.real {
			return nil
		}
	}
	fd, _, err := openBeneath(d.serviceDir)
	if err != nil {
		return fmt.Errorf("%w (hidden by a mount above it?)", err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("service directory %s: %w", d.path, err)
	}
	if st.Dev != d.dev || st.Ino != d.ino {
		return fmt.Errorf("service directory %s: hidden by a mount above it", d.path)
	}
	return nil
}
