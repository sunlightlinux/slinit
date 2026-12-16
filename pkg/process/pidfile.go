package process

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// PIDResult represents the outcome of reading a PID file.
// ErrPIDFileEmpty reports a pid file that exists but has no content yet —
// the normal intermediate state while a daemon is writing it. Callers tell
// it apart from unparseable content, which is a real error rather than
// something that will resolve itself.
var ErrPIDFileEmpty = errors.New("PID file is empty")

type PIDResult int

const (
	// PIDResultOK means the PID was read successfully and the process exists.
	PIDResultOK PIDResult = iota
	// PIDResultFailed means the PID file could not be read or parsed.
	PIDResultFailed
	// PIDResultTerminated means the PID was valid but the process no longer exists.
	PIDResultTerminated
)

// ReadPIDFile reads a process ID from the given file path.
// It validates that the PID is a positive integer and checks if the process
// is still alive using kill(pid, 0).
//
// O_NOFOLLOW: services often write their pid-file into world-writable
// locations (/tmp, /var/run when shared across users). Without it a local
// user could pre-create the path as a symlink to /proc/1/status etc. and
// trick slinit into reading the wrong PID — which then drives signal
// targets and "process alive?" decisions.
//
// O_NONBLOCK plus the regular-file check: this runs under the service
// set's lock, and opening a FIFO left at the path would block PID 1
// until someone opened the other end.
func ReadPIDFile(path string) (int, PIDResult, error) {
	pid, result, _, err := ReadPIDFileOwner(path)
	return pid, result, err
}

// ReadPIDFileOwner is ReadPIDFile, also returning the uid that owns the
// file read (from an Fstat of the open file, so it is the file read).
// Whoever owns it chose the pid.
func ReadPIDFileOwner(path string) (int, PIDResult, uint32, error) {
	pid, result, info, err := ReadPIDFileInfo(path)
	return pid, result, info.Owner, err
}

// kernelAPIFS reports a filesystem whose files are a kernel interface:
// systemd's is_regular_fs says no for these (its basic, auxiliary and
// privileged API groups, the security and anonymous ones, nsfs and
// pidfs). tmpfs, which devtmpfs reports as, is a regular one there too.
func kernelAPIFS(magic int64) bool {
	switch magic {
	case unix.PROC_SUPER_MAGIC, unix.SYSFS_MAGIC, unix.CGROUP_SUPER_MAGIC,
		unix.CGROUP2_SUPER_MAGIC, unix.DEVPTS_SUPER_MAGIC,
		unix.HUGETLBFS_MAGIC, unix.DEBUGFS_MAGIC, unix.TRACEFS_MAGIC,
		unix.SECURITYFS_MAGIC, unix.SELINUX_MAGIC, unix.SMACK_MAGIC,
		unix.BPF_FS_MAGIC, unix.PSTOREFS_MAGIC, unix.EFIVARFS_MAGIC,
		unix.BINFMTFS_MAGIC, unix.BINDERFS_SUPER_MAGIC, unix.NSFS_MAGIC,
		unix.ANON_INODE_FS_MAGIC, unix.PIPEFS_MAGIC, unix.SOCKFS_MAGIC,
		0x19800202, // mqueue
		0x62656570, // configfs
		0x65735543, // fusectl
		0x50494446: // pidfs
		return true
	}
	return false
}

// PIDFileInfo describes the pid file ReadPIDFileInfo read.
type PIDFileInfo struct {
	// Owner is the uid owning the file read.
	Owner uint32
	// Nlink is its link count.
	Nlink uint64
	// NoSymlinks is true when the path was resolved, atomically, without
	// following a single symlink (openat2 RESOLVE_NO_SYMLINKS): the file
	// read is then the one at that name, which whoever owns a directory
	// on the way can replace only with a file of their own.
	NoSymlinks bool
}

// openat2 is a variable so a test can have it fail for want of a
// descriptor.
var openat2 = unix.Openat2

// ReadPIDFileInfo is ReadPIDFile, also describing the file read (from an
// Fstat of the open file, so it is the file read).
func ReadPIDFileInfo(path string) (int, PIDResult, PIDFileInfo, error) {
	var info PIDFileInfo
	const flags = os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	var f *os.File
	if fd, err := openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags: uint64(flags), Resolve: unix.RESOLVE_NO_SYMLINKS,
	}); err == nil {
		f = os.NewFile(uintptr(fd), path)
		info.NoSymlinks = true
	} else if IsShortage(err) {
		// Not a symlink: opened below once a descriptor came free, the
		// file would count as reached through one.
		return 0, PIDResultFailed, info, fmt.Errorf("reading PID file: %w", err)
	} else {
		// ELOOP: a symlink on the way (or the kernel has no openat2).
		var oerr error
		if f, oerr = os.OpenFile(path, flags, 0); oerr != nil {
			return 0, PIDResultFailed, info, fmt.Errorf("reading PID file: %w", oerr)
		}
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return 0, PIDResultFailed, info, fmt.Errorf("reading PID file: %w", err)
	} else if !fi.Mode().IsRegular() {
		return 0, PIDResultFailed, info, fmt.Errorf("reading PID file %s: not a regular file (%s)", path, fi.Mode().Type())
	} else if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		info.Owner = st.Uid
		info.Nlink = uint64(st.Nlink)
	}
	// A regular file on procfs, tracefs and the like is the kernel's
	// interface, not a file a daemon wrote: reading /proc/kmsg takes the
	// messages from whoever else reads it, trace_pipe likewise. systemd
	// refuses them for PIDFile= (CHASE_MUST_BE_REGULAR_FS).
	var sfs unix.Statfs_t
	if err := unix.Fstatfs(int(f.Fd()), &sfs); err != nil {
		return 0, PIDResultFailed, info, fmt.Errorf("reading PID file: %w", err)
	} else if kernelAPIFS(int64(sfs.Type)) {
		return 0, PIDResultFailed, info, fmt.Errorf("reading PID file %s: on a kernel API filesystem (type %#x), not a file a daemon wrote", path, int64(sfs.Type))
	}
	// Cap the read so a hostile/junk file can't drive an unbounded
	// allocation. A real PID file is < 64 bytes; 4 KiB is generous.
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return 0, PIDResultFailed, info, fmt.Errorf("reading PID file: %w", err)
	}

	content := strings.TrimSpace(string(data))
	if content == "" {
		return 0, PIDResultFailed, info, ErrPIDFileEmpty
	}

	// PID file may contain PID on first line followed by other data
	if idx := strings.IndexByte(content, '\n'); idx >= 0 {
		content = content[:idx]
	}

	pid, err := strconv.Atoi(strings.TrimSpace(content))
	if err != nil {
		return 0, PIDResultFailed, info, fmt.Errorf("invalid PID in file: %w", err)
	}

	if pid <= 0 {
		return 0, PIDResultFailed, info, fmt.Errorf("invalid PID value: %d", pid)
	}
	// Init and slinit itself are never a service's daemon, and the pid
	// read here is what stop signals: a file naming 1 (or us) would turn
	// a service stop into a SIGTERM to PID 1, which is a reboot request.
	// systemd refuses the same two.
	if pid == 1 || pid == os.Getpid() {
		return 0, PIDResultFailed, info, fmt.Errorf("refusing PID %d from PID file: "+
			"it is init or the service manager itself", pid)
	}

	// Check if process exists
	err = syscall.Kill(pid, 0)
	if err == nil {
		return pid, PIDResultOK, info, nil
	}

	if errors.Is(err, syscall.ESRCH) {
		return pid, PIDResultTerminated, info, nil
	}

	// EPERM means the process exists but we don't have permission to signal it
	if errors.Is(err, syscall.EPERM) {
		return pid, PIDResultOK, info, nil
	}

	return pid, PIDResultFailed, info, fmt.Errorf("checking process %d: %w", pid, err)
}

// PIDFileInsecure says why a pidfile cannot be trusted to name the
// process to signal, or "" if it can. Whoever can write it picks the
// pid: refused when world-writable, and — with nothing else matched —
// when someone other than root or us owns it or, through a group
// write bit, can write it. The checks are Debian start-stop-daemon's
// (dpkg 1.19.3); st must come from an Fstat of the open file, so the
// file checked is the file read.
func PIDFileInsecure(st *syscall.Stat_t, uid, gid int, pidfileOnly bool) string {
	if st.Mode&0o002 != 0 {
		return "matching on world-writable"
	}
	if pidfileOnly &&
		((st.Uid != uint32(uid) && st.Uid != 0) ||
			(st.Gid != uint32(gid) && st.Gid != 0 && st.Mode&0o020 != 0)) {
		return "matching only on non-root"
	}
	return ""
}
