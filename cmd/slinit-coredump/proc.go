package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// procRoot is /proc; a variable so tests can point it at a fake tree.
var procRoot = "/proc"

// crashArgs are the core_pattern specifiers, in the order the documented
// pattern passes them: %P %u %g %s %t %c %h %d %F, the last two optional.
type crashArgs struct {
	PID       int    // %P, in the initial PID namespace
	UID       uint32 // %u, real UID
	GID       uint32 // %g, real GID
	Signal    int    // %s
	Timestamp uint64 // %t, seconds since the epoch
	RLimit    uint64 // %c, RLIMIT_CORE soft limit in bytes
	Hostname  string // %h
	// Dumpable is %d, the process's dumpable mode; -1 when the pattern
	// does not pass it or the kernel did not expand it.
	Dumpable int
	// PidFD is %F, a pidfd of the process the kernel installed in this
	// helper; -1 when absent.
	PidFD int
}

// parseArgs reads the specifiers. A %d or %F that is not a number (a
// kernel that does not know the specifier) is treated as absent, which
// costs the crashing user read access, not the record. Arguments after
// the ninth are ignored.
func parseArgs(args []string) (crashArgs, error) {
	var a crashArgs
	if len(args) < 7 {
		return a, fmt.Errorf("need 7 arguments (%%P %%u %%g %%s %%t %%c %%h), got %d", len(args))
	}
	pid, err := strconv.Atoi(args[0])
	if err != nil || pid <= 0 {
		return a, fmt.Errorf("PID %q is not a positive number", args[0])
	}
	a.PID = pid
	uid, err := strconv.ParseUint(args[1], 10, 32)
	if err != nil {
		return a, fmt.Errorf("UID %q: %w", args[1], err)
	}
	gid, err := strconv.ParseUint(args[2], 10, 32)
	if err != nil {
		return a, fmt.Errorf("GID %q: %w", args[2], err)
	}
	a.UID, a.GID = uint32(uid), uint32(gid)
	sig, err := strconv.Atoi(args[3])
	if err != nil || sig <= 0 || sig > 64 {
		return a, fmt.Errorf("signal %q is not 1-64", args[3])
	}
	a.Signal = sig
	if a.Timestamp, err = strconv.ParseUint(args[4], 10, 64); err != nil {
		return a, fmt.Errorf("timestamp %q: %w", args[4], err)
	}
	if a.Timestamp > 1<<63/1000000 {
		return a, fmt.Errorf("timestamp %q is out of range", args[4])
	}
	// The kernel prints the limit unsigned, so unlimited arrives as
	// 18446744073709551615; "-1" is accepted for the same thing.
	if args[5] == "-1" {
		a.RLimit = 1<<64 - 1
	} else if a.RLimit, err = strconv.ParseUint(args[5], 10, 64); err != nil {
		return a, fmt.Errorf("RLIMIT_CORE %q: %w", args[5], err)
	}
	a.Hostname = args[6]
	a.Dumpable, a.PidFD = -1, -1
	if len(args) > 7 {
		if d, err := strconv.Atoi(args[7]); err == nil && d >= 0 && d <= 2 {
			a.Dumpable = d
		}
	}
	if len(args) > 8 {
		if fd, err := strconv.Atoi(args[8]); err == nil && fd > 2 {
			a.PidFD = fd
		}
	}
	return a, nil
}

// procInfo is what /proc says about the crashing process. Every field
// may be empty: a missing entry costs that field, not the record.
type procInfo struct {
	Comm, Exe, Cmdline, Cgroup, Cwd, Root string
	Status                                []byte
	Auxv                                  []byte
	ELFClass                              byte // 1 = 32-bit, 2 = 64-bit, 0 unknown
}

// Bounds on what is read from /proc. Each is far above what a real
// process has; they exist so a hostile one cannot make a root helper
// read without limit.
const (
	maxComm    = 64
	maxCmdline = 8 << 10
	maxCgroup  = 4 << 10
	maxStatus  = 16 << 10
	maxAuxv    = 4 << 10
	maxLink    = 4 << 10
)

// readProc gathers the metadata. It runs before the core is read.
//
// /proc/PID is opened once and everything is read relative to that
// descriptor, which stays bound to the process it was opened for. What
// remains is whether that was the crashing process: the PID could have
// been reused before the open if the kernel stopped waiting. trusted
// says it was not: either the pidfd the kernel passed (%F) still names
// this PID once the directory is open, or kernel.core_pipe_limit is set,
// so the kernel holds the process until this helper exits. A pidfd that
// no longer names the PID means the metadata may be another process's,
// and it is dropped.
func readProc(a crashArgs) (p procInfo, trusted bool, err error) {
	dirfd, err := unix.Open(filepath.Join(procRoot, strconv.Itoa(a.PID)),
		unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return p, false, nil // gone: the record has what the kernel said
	}
	defer unix.Close(dirfd)
	if b, err := readAt(dirfd, "comm", maxComm, true); err == nil {
		p.Comm = strings.TrimSuffix(string(b), "\n")
	}
	if b, err := readAt(dirfd, "cmdline", maxCmdline, true); err == nil {
		p.Cmdline = strings.TrimRight(strings.ReplaceAll(string(b), "\x00", " "), " ")
	}
	if b, err := readAt(dirfd, "cgroup", maxCgroup, true); err == nil {
		p.Cgroup = cgroupPath(string(b))
	}
	p.Exe = readLinkAt(dirfd, "exe")
	p.Cwd = readLinkAt(dirfd, "cwd")
	p.Root = readLinkAt(dirfd, "root")
	p.Status, _ = readAt(dirfd, "status", maxStatus, true)
	p.Auxv, _ = readAt(dirfd, "auxv", maxAuxv, true)
	// exe is a magic link to the executable; following it is the point.
	if b, err := readAt(dirfd, "exe", 5, false); err == nil && len(b) == 5 &&
		bytes.Equal(b[:4], []byte("\x7fELF")) {
		p.ELFClass = b[4]
	}

	if a.PidFD >= 0 {
		if pid := pidfdPid(a.PidFD); pid != a.PID {
			return procInfo{}, false, fmt.Errorf("pidfd %d names PID %d, not %d; /proc metadata dropped",
				a.PidFD, pid, a.PID)
		}
		return p, true, nil
	}
	b, _ := readBounded(filepath.Join(procRoot, "sys/kernel/core_pipe_limit"), 32)
	limit, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return p, limit > 0, nil
}

// pidfdPid is the PID a pidfd of ours refers to, from its fdinfo; -1
// for a process already reaped, 0 when it cannot be read.
func pidfdPid(fd int) int {
	b, err := readBounded(filepath.Join(procRoot, "self/fdinfo", strconv.Itoa(fd)), 4096)
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "Pid:"); ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return 0
			}
			return n
		}
	}
	return 0
}

// readAt reads at most max bytes of a file in the /proc/PID directory.
func readAt(dirfd int, name string, max int64, nofollow bool) ([]byte, error) {
	flags := unix.O_RDONLY | unix.O_CLOEXEC
	if nofollow {
		flags |= unix.O_NOFOLLOW
	}
	fd, err := unix.Openat(dirfd, name, flags, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, max))
}

func readLinkAt(dirfd int, name string) string {
	buf := make([]byte, maxLink+1)
	n, err := unix.Readlinkat(dirfd, name, buf)
	if err != nil || n > maxLink {
		return ""
	}
	return string(buf[:n])
}

// cgroupPath picks the unified hierarchy's path ("0::/path") out of
// /proc/PID/cgroup, or the first line on a v1-only system.
func cgroupPath(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for _, l := range lines {
		if p, ok := strings.CutPrefix(l, "0::"); ok {
			return p
		}
	}
	return lines[0]
}

// readBounded reads at most max bytes of a file.
func readBounded(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, max))
}

// userMayRead decides whether the crashing user gets read access to its
// core and record. It is the CVE-2022-4415 rule systemd adopted: no
// access when the process gained privileges at exec (AT_SECURE in its
// auxiliary vector, set for setuid, setgid and file capabilities), when
// any of its real, effective, saved or filesystem IDs differ from the
// ones the kernel reported, or when the kernel says it was not plainly
// dumpable. A core of such a process can hold secrets its user must not
// see. A missing %d, or anything that cannot be read or parsed, denies
// access: the cost of a wrong "no" is that root has to hand the core
// over.
func userMayRead(a crashArgs, p procInfo) bool {
	if a.UID == 0 {
		return false // root reads it anyway; there is nobody to grant
	}
	// The kernel's own verdict: 1 is a process that never changed
	// credentials (or chose to be dumpable again). A process that began
	// as root and dropped to the user entirely passes every check below,
	// so without %d there is no grant.
	if a.Dumpable != 1 {
		return false
	}
	if !idsAll(p.Status, "Uid:", a.UID) || !idsAll(p.Status, "Gid:", a.GID) {
		return false
	}
	secure, ok := atSecure(p.Auxv, p.ELFClass)
	return ok && !secure
}

// idsAll reports whether the status line with the given key lists want
// as all four of real, effective, saved and filesystem ID.
func idsAll(status []byte, key string, want uint32) bool {
	for _, line := range strings.Split(string(status), "\n") {
		rest, ok := strings.CutPrefix(line, key)
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) != 4 {
			return false
		}
		for _, s := range f {
			v, err := strconv.ParseUint(s, 10, 32)
			if err != nil || uint32(v) != want {
				return false
			}
		}
		return true
	}
	return false
}

const (
	auxvNull   = 0
	auxvSecure = 23
)

// atSecure finds AT_SECURE in an auxiliary vector laid out for the given
// ELF class (a 32-bit process on a 64-bit kernel has 32-bit entries).
// ok is false unless the vector is well formed, ends in AT_NULL and
// holds AT_SECURE.
func atSecure(auxv []byte, class byte) (secure, ok bool) {
	var word int
	switch class {
	case 1:
		word = 4
	case 2:
		word = 8
	default:
		return false, false
	}
	get := func(b []byte) uint64 {
		if word == 4 {
			return uint64(binary.NativeEndian.Uint32(b))
		}
		return binary.NativeEndian.Uint64(b)
	}
	found := false
	for i := 0; i+2*word <= len(auxv); i += 2 * word {
		typ, val := get(auxv[i:]), get(auxv[i+word:])
		switch typ {
		case auxvNull:
			return secure, found
		case auxvSecure:
			if found {
				return false, false // twice is not a vector the kernel wrote
			}
			found, secure = true, val != 0
		}
	}
	return false, false
}
