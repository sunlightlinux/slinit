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
)

// procRoot is /proc; a variable so tests can point it at a fake tree.
var procRoot = "/proc"

// crashArgs are the core_pattern specifiers, in the order the documented
// pattern passes them: %P %u %g %s %t %c %h, then optionally %d.
type crashArgs struct {
	PID       int    // %P, in the initial PID namespace
	UID       uint32 // %u, real UID
	GID       uint32 // %g, real GID
	Signal    int    // %s
	Timestamp uint64 // %t, seconds since the epoch
	RLimit    uint64 // %c, RLIMIT_CORE soft limit in bytes
	Hostname  string // %h
	// Dumpable is %d (Linux 5.6+), -1 when the pattern does not pass it.
	Dumpable int
}

// parseArgs reads the specifiers. Arguments after the eighth are
// ignored, so a pattern copied from systemd with %F on the end still
// works; the pidfd it names is not used.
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
	a.Dumpable = -1
	if len(args) > 7 {
		d, err := strconv.Atoi(args[7])
		if err != nil || d < 0 || d > 2 {
			return a, fmt.Errorf("dumpable %q is not 0, 1 or 2", args[7])
		}
		a.Dumpable = d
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

// readProc gathers the metadata. It runs before the core is read: the
// kernel keeps /proc/PID only while it waits on this helper, which it
// does only with kernel.core_pipe_limit set.
func readProc(pid int) procInfo {
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	var p procInfo
	if b, err := readBounded(filepath.Join(dir, "comm"), maxComm); err == nil {
		p.Comm = strings.TrimSuffix(string(b), "\n")
	}
	if b, err := readBounded(filepath.Join(dir, "cmdline"), maxCmdline); err == nil {
		p.Cmdline = strings.TrimRight(strings.ReplaceAll(string(b), "\x00", " "), " ")
	}
	if b, err := readBounded(filepath.Join(dir, "cgroup"), maxCgroup); err == nil {
		p.Cgroup = cgroupPath(string(b))
	}
	p.Exe = readLink(filepath.Join(dir, "exe"))
	p.Cwd = readLink(filepath.Join(dir, "cwd"))
	p.Root = readLink(filepath.Join(dir, "root"))
	p.Status, _ = readBounded(filepath.Join(dir, "status"), maxStatus)
	p.Auxv, _ = readBounded(filepath.Join(dir, "auxv"), maxAuxv)
	if b, err := readBounded(filepath.Join(dir, "exe"), 5); err == nil && len(b) == 5 &&
		bytes.Equal(b[:4], []byte("\x7fELF")) {
		p.ELFClass = b[4]
	}
	return p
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

func readLink(path string) string {
	s, err := os.Readlink(path)
	if err != nil || len(s) > maxLink {
		return ""
	}
	return s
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
// see. Anything that cannot be read or parsed denies access: the cost of
// a wrong "no" is that root has to hand the core over.
func userMayRead(a crashArgs, p procInfo) bool {
	if a.UID == 0 {
		return false // root reads it anyway; there is nobody to grant
	}
	if a.Dumpable >= 0 && a.Dumpable != 1 {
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
