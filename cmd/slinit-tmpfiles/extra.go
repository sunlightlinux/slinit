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
	case 'b':
		return id128(bootIDPath)
	case 'm':
		return id128(machineIDPath)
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

// osRelease is one os-release field, unquoted; "" when absent.
func osRelease(key string) string {
	for _, p := range osReleasePath {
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
// source skips the line, as systemd-tmpfiles skips it. The target side
// goes by descriptor below its safely opened parent; the copied tree's
// symlinks are recreated, never followed, and devices, FIFOs and sockets
// are left out. Ownership is the source's unless the line names one; the
// mode, when the line gives one, is set on the top entry afterwards.
func applyCopy(e entry) error {
	src := e.arg
	if src == "" {
		src = filepath.Join(factoryDir, e.path)
	}
	var sst unix.Stat_t
	if err := unix.Lstat(src, &sst); err != nil {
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
		if tst.Mode&unix.S_IFMT != unix.S_IFDIR || sst.Mode&unix.S_IFMT != unix.S_IFDIR {
			return nil // something is there already: leave it
		}
		if !e.plus && !emptyDirAt(pfd, name) {
			return nil
		}
	}
	if err := copyAt(src, &sst, pfd, name, e.path, e); err != nil {
		return err
	}
	if !e.modeSet {
		return nil
	}
	fd, err := unix.Openat(pfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: e.path, Err: err}
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return err
	}
	only := e
	only.uid, only.gid = -1, -1 // ownership was set during the copy
	return chownChmod(fd, &st, e.path, only)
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

// copyAt copies src (lstat'ed as sst) to name in dirfd.
func copyAt(src string, sst *unix.Stat_t, dirfd int, name, path string, e entry) error {
	uid, gid := int(sst.Uid), int(sst.Gid)
	if e.uid >= 0 {
		uid = e.uid
	}
	if e.gid >= 0 {
		gid = e.gid
	}
	perm := sst.Mode & 0o7777
	switch sst.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		defer in.Close()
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
		if err := unix.Mkdirat(dirfd, name, 0o700); err != nil && err != unix.EEXIST {
			return &os.PathError{Op: "mkdir", Path: path, Err: err}
		}
		fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return &os.PathError{Op: "open", Path: path, Err: err}
		}
		defer unix.Close(fd)
		ents, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		var first error
		for _, ent := range ents {
			s := filepath.Join(src, ent.Name())
			var cst unix.Stat_t
			if err := unix.Lstat(s, &cst); err != nil {
				if first == nil {
					first = err
				}
				continue
			}
			if err := copyAt(s, &cst, fd, ent.Name(), filepath.Join(path, ent.Name()), e); err != nil && first == nil {
				first = err
			}
		}
		if err := syscall.Fchown(fd, uid, gid); err != nil && first == nil {
			first = err
		}
		if err := syscall.Fchmod(fd, perm); err != nil && first == nil {
			first = err
		}
		return first
	case unix.S_IFLNK:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := unix.Symlinkat(target, dirfd, name); err != nil && err != unix.EEXIST {
			return &os.PathError{Op: "symlink", Path: path, Err: err}
		}
		_ = unix.Fchownat(dirfd, name, uid, gid, unix.AT_SYMLINK_NOFOLLOW)
		return nil
	}
	return nil // a device, FIFO or socket is not copied
}
