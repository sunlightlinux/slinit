package main

import (
	"bytes"
	"encoding/binary"
	"errors"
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
	// SameUserNS is true when the process is in this helper's user
	// namespace, proven by both ns/user links reading the same.
	SameUserNS bool
	// TaskStatus is the status file of every thread; TasksOK says the
	// list is complete (the thread count is bounded).
	TaskStatus [][]byte
	TasksOK    bool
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
	maxThreads = 4096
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
	if ns := readLinkAt(dirfd, "ns/user"); ns != "" {
		p.SameUserNS = ns == readLinkAt(-1, filepath.Join(procRoot, "self/ns/user"))
	}
	p.TaskStatus, p.TasksOK = readTasks(dirfd)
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

// readTasks reads the status of every thread of the process: the kernel
// writes the core with the credentials of the crashing thread, which may
// differ from the main thread's. ok is false when the list could not be
// read whole.
//
// The list is taken while the process is being dumped: the crashing thread
// stays in the kernel's do_coredump until the dump is over and the kernel
// parks every other live one until then (coredump_task_exit). The dump may
// end early, by SIGKILL or because the core fits the pipe; but the kernel
// clears CoreDumping before it lets any of them go, so if that is still 1
// after the list was read, no thread with a part in the crash is missing
// from it. Otherwise the list is refused, whether a thread was seen to go
// or not: one may have left before the directory was listed.
//
// A thread that is gone by the time its status is read is then one that
// was already exiting when the process crashed. It is left out, and is no
// reason to keep the core from its user. A kernel without CoreDumping
// (before 4.15) does not say, and there it is one.
func readTasks(dirfd int) (list [][]byte, ok bool) {
	fd, err := unix.Openat(dirfd, "task", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, false
	}
	d := os.NewFile(uintptr(fd), "task")
	defer d.Close()
	names, err := d.Readdirnames(maxThreads + 1)
	if err != nil || len(names) == 0 || len(names) > maxThreads {
		return nil, false
	}
	gone := false
	for _, n := range names {
		if _, err := strconv.ParseUint(n, 10, 32); err != nil {
			return nil, false
		}
		tfd, err := unix.Openat(fd, n, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		var b []byte
		if err == nil {
			b, err = readAt(tfd, "status", maxStatus, true)
			unix.Close(tfd)
		}
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ESRCH) {
			gone = true
			continue
		}
		if err != nil {
			return nil, false
		}
		list = append(list, b)
	}
	st, err := readAt(dirfd, "status", maxStatus, true)
	if err != nil {
		return nil, false
	}
	if dumping, known := coreDumping(st); known && !dumping || !known && gone {
		return nil, false
	}
	return list, len(list) > 0
}

// coreDumping is whether a status file says the process is being dumped,
// and whether it says so at all (since Linux 4.15).
func coreDumping(status []byte) (dumping, known bool) {
	for _, line := range strings.Split(string(status), "\n") {
		if v, ok := strings.CutPrefix(line, "CoreDumping:"); ok {
			return strings.TrimSpace(v) == "1", true
		}
	}
	return false, false
}

func readLinkAt(dirfd int, name string) string {
	if dirfd < 0 {
		l, err := os.Readlink(name)
		if err != nil || len(l) > maxLink {
			return ""
		}
		return l
	}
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
	if uidForSystem(a.UID) || !p.SameUserNS || !p.TasksOK {
		return false
	}
	// The main thread and every other one: the same four IDs, and no
	// capabilities.
	for _, st := range append([][]byte{p.Status}, p.TaskStatus...) {
		if !idsAll(st, "Uid:", a.UID) || !idsAll(st, "Gid:", a.GID) || !noCaps(st) {
			return false
		}
	}
	// The identity it was started with is the one it crashed with.
	v, ok := parseAuxv(p.Auxv, p.ELFClass)
	return ok && !v.secure && v.uid == uint64(a.UID) && v.euid == uint64(a.UID) &&
		v.gid == uint64(a.GID) && v.egid == uint64(a.GID)
}

// The UID classes systemd's uid_for_system_journal() names, with its
// meson defaults (meson_options.txt); no configuration changes them here.
const (
	systemUIDMax    = 999        // below 1000 (SYS_UID_MAX of login.defs)
	greeterUIDMin   = 0xECA2     // 60578
	greeterUIDMax   = 0xED21     // 60705
	dynamicUIDMin   = 0xEF00     // 61184
	dynamicUIDMax   = 0xFFEF     // 65519
	nobodyUID       = 65534      // 0xFFFE
	containerUIDMin = 0x80000    // 524288
	containerUIDMax = 0x6FFFFFFF // base max 0x6FFF0000 + 0xFFFF
	foreignUIDMin   = 0x7FFE0000 // 2147352576
	foreignUIDMax   = 0x7FFEFFFF // base + 0xFFFF
)

// uidForSystem is a UID whose owner changes over time or is shared by
// many payloads, which never gets a grant: system (root included),
// greeter, dynamic, nobody, container and foreign UIDs. 65535 and
// 4294967295, the "no UID" values, never name a process.
func uidForSystem(uid uint32) bool {
	switch {
	case uid <= systemUIDMax,
		uid >= greeterUIDMin && uid <= greeterUIDMax,
		uid >= dynamicUIDMin && uid <= dynamicUIDMax,
		uid == nobodyUID, uid == 65535, uid == 0xFFFFFFFF,
		uid >= containerUIDMin && uid <= containerUIDMax,
		uid >= foreignUIDMin && uid <= foreignUIDMax:
		return true
	}
	return false
}

// noCaps reports whether the status file shows empty permitted and
// effective capability sets; a missing line is not "none".
func noCaps(status []byte) bool {
	seen := 0
	for _, line := range strings.Split(string(status), "\n") {
		for _, key := range []string{"CapPrm:", "CapEff:"} {
			if rest, ok := strings.CutPrefix(line, key); ok {
				v, err := strconv.ParseUint(strings.TrimSpace(rest), 16, 64)
				if err != nil || v != 0 {
					return false
				}
				seen++
			}
		}
	}
	return seen == 2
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
	auxvUID    = 11
	auxvEUID   = 12
	auxvGID    = 13
	auxvEGID   = 14
	auxvSecure = 23
)

type auxvIDs struct {
	secure               bool
	uid, euid, gid, egid uint64
}

// parseAuxv reads AT_SECURE and the exec-time IDs out of an auxiliary
// vector laid out for the given ELF class (a 32-bit process on a 64-bit
// kernel has 32-bit entries). ok is false unless the vector is well
// formed, ends in AT_NULL and holds each of the five entries once.
func parseAuxv(auxv []byte, class byte) (v auxvIDs, ok bool) {
	var word int
	switch class {
	case 1:
		word = 4
	case 2:
		word = 8
	default:
		return v, false
	}
	get := func(b []byte) uint64 {
		if word == 4 {
			return uint64(binary.NativeEndian.Uint32(b))
		}
		return binary.NativeEndian.Uint64(b)
	}
	seen := map[uint64]bool{}
	for i := 0; i+2*word <= len(auxv); i += 2 * word {
		typ, val := get(auxv[i:]), get(auxv[i+word:])
		switch typ {
		case auxvNull:
			return v, len(seen) == 5
		case auxvSecure, auxvUID, auxvEUID, auxvGID, auxvEGID:
			if seen[typ] {
				return auxvIDs{}, false // twice is not a vector the kernel wrote
			}
			seen[typ] = true
			switch typ {
			case auxvSecure:
				v.secure = val != 0
			case auxvUID:
				v.uid = val
			case auxvEUID:
				v.euid = val
			case auxvGID:
				v.gid = val
			case auxvEGID:
				v.egid = val
			}
		}
	}
	return auxvIDs{}, false
}
