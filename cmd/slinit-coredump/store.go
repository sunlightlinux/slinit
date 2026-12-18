package main

import (
	"bufio"
	"compress/gzip"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/coredump"
)

// storageDir is where cores and records go; a variable for tests.
var storageDir = coredump.DefaultDir

// fsStat reports the size and the free space of the file system holding
// fd; a variable so vacuum tests can fix them.
var fsStat = func(fd int) (size, free uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil {
		return 0, 0, err
	}
	return st.Blocks * uint64(st.Bsize), st.Bavail * uint64(st.Bsize), nil
}

// escapeComm makes a process name safe for a file name and a log line,
// as systemd's xescape(comm, "./ ") does: '.', '/', ' ', '\', control
// characters and bytes outside ASCII become \xNN. No '/' and no '.'
// survive, so the name cannot leave the directory, cannot be hidden and
// cannot shift the dot-separated fields of the file name. The input is
// first cut to the kernel's 15-byte comm.
func escapeComm(comm string) string {
	if len(comm) > 15 {
		comm = comm[:15]
	}
	if comm == "" {
		return "unknown"
	}
	var b strings.Builder
	for i := 0; i < len(comm); i++ {
		c := comm[i]
		if c <= ' ' || c >= 0x7f || c == '.' || c == '/' || c == '\\' {
			fmt.Fprintf(&b, "\\x%02x", c)
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// coreName is systemd's scheme, core.COMM.UID.BOOTID.PID.USEC, without
// the compression suffix (the record adds RecordSuffix to the same stem).
func coreName(comm string, uid uint32, bootID string, pid int, usec uint64) string {
	return fmt.Sprintf("core.%s.%d.%s.%d.%d", escapeComm(comm), uid, bootID, pid, usec)
}

// openStorage creates the directory if missing and opens it without
// following a symlink. It must belong to us (root) and be writable by
// nobody else: every later write is relative to this descriptor, so a
// directory someone else controls would let them plant a link in it.
func openStorage(dir string) (int, error) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return -1, err
	}
	if err := unix.Mkdir(dir, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
		return -1, fmt.Errorf("mkdir %s: %w", dir, err)
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open %s: %w", dir, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return -1, err
	}
	if int(st.Uid) != os.Geteuid() || st.Mode&0o022 != 0 {
		unix.Close(fd)
		return -1, fmt.Errorf("%s is owned by uid %d with mode %04o; refusing to write into it",
			dir, st.Uid, st.Mode&0o7777)
	}
	return fd, nil
}

// tempPrefix starts the name of a file being written. vacuum removes
// leftovers, from a helper that was killed, once they are old.
const tempPrefix = ".#core."

// createTemp makes a new file in the directory: O_EXCL and O_NOFOLLOW,
// so nothing already there, link or not, is ever opened.
func createTemp(dirfd int) (*os.File, string, error) {
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, "", err
	}
	name := tempPrefix + hex.EncodeToString(rnd[:])
	fd, err := unix.Openat(dirfd, name,
		unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, "", fmt.Errorf("create %s: %w", name, err)
	}
	return os.NewFile(uintptr(fd), name), name, nil
}

// publish gives a written temp file its final mode and owner, grants the
// crashing user read access if allowed, and renames it into place
// without replacing anything.
func publish(dirfd int, f *os.File, tmp, final string, grantUID uint32, grant bool) error {
	fd := int(f.Fd())
	if os.Geteuid() == 0 {
		if err := unix.Fchown(fd, 0, 0); err != nil {
			return fmt.Errorf("chown: %w", err)
		}
	}
	if err := unix.Fchmod(fd, 0o640); err != nil {
		return fmt.Errorf("chmod: %w", err)
	}
	var aclErr error
	if grant {
		aclErr = setACL(fd, grantUID)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("fsync: %w", err)
	}
	err := unix.Renameat2(dirfd, tmp, dirfd, final, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		// A file system without RENAME_NOREPLACE: link fails on an
		// existing name just the same.
		if err = unix.Linkat(dirfd, tmp, dirfd, final, 0); err == nil {
			_ = unix.Unlinkat(dirfd, tmp, 0)
		}
	}
	if err != nil {
		return fmt.Errorf("rename to %s: %w", final, err)
	}
	if aclErr != nil {
		return fmt.Errorf("%w: %s stored, but uid %d cannot read it: %v", errACL, final, grantUID, aclErr)
	}
	return nil
}

// setACL grants uid read access to the open file; a variable so tests
// see every grant, also on a file system without ACLs.
var setACL = func(fd int, uid uint32) error {
	return unix.Fsetxattr(fd, "system.posix_acl_access", userReadACL(uid), 0)
}

// errACL marks a file that was stored but whose ACL could not be set.
var errACL = errors.New("acl")

// userReadACL is the system.posix_acl_access value for owner rw, the
// named user r, group r and others nothing: mode 0640 plus read for one
// user, which is what systemd sets on a core. The kernel's xattr format
// is a version word and then entries sorted by tag.
func userReadACL(uid uint32) []byte {
	const undefinedID = math.MaxUint32
	entries := []struct {
		tag, perm uint16
		id        uint32
	}{
		{0x01, 6, undefinedID}, // ACL_USER_OBJ
		{0x02, 4, uid},         // ACL_USER
		{0x04, 4, undefinedID}, // ACL_GROUP_OBJ
		{0x10, 4, undefinedID}, // ACL_MASK
		{0x20, 0, undefinedID}, // ACL_OTHER
	}
	b := binary.LittleEndian.AppendUint32(nil, 2) // POSIX_ACL_XATTR_VERSION
	for _, e := range entries {
		b = binary.LittleEndian.AppendUint16(b, e.tag)
		b = binary.LittleEndian.AppendUint16(b, e.perm)
		b = binary.LittleEndian.AppendUint32(b, e.id)
	}
	return b
}

// coreResult is what writeCore did.
type coreResult struct {
	Size      uint64 // uncompressed bytes read
	Truncated bool
	TooLarge  bool // over ExternalSizeMax: read, then discarded
}

// writeCore streams the core from in into w, gzip-compressed, reading at
// most limit bytes. A core cut at the limit is kept, marked truncated, as
// systemd keeps it. A core larger than externalMax is not kept, and
// reading stops as soon as that is known.
func writeCore(w io.Writer, in io.Reader, limit, externalMax uint64) (coreResult, error) {
	var res coreResult
	limit = min(limit, math.MaxInt64-1)
	externalMax = min(externalMax, math.MaxInt64-1)
	bw := bufio.NewWriterSize(w, 1<<20)
	gz, err := gzip.NewWriterLevel(bw, gzip.BestSpeed)
	if err != nil {
		return res, err
	}
	n, err := io.Copy(gz, io.LimitReader(in, int64(min(limit, externalMax+1))))
	res.Size = uint64(n)
	if err != nil {
		return res, fmt.Errorf("copying core: %w", err)
	}
	if res.Size > externalMax {
		res.TooLarge = true
		return res, nil
	}
	if res.Size == limit {
		var probe [1]byte
		if m, _ := io.ReadFull(in, probe[:]); m == 1 {
			res.Truncated = true
		}
	}
	if err := gz.Close(); err != nil {
		return res, err
	}
	return res, bw.Flush()
}

// errNoSpace stops a core that would break MaxUse= or KeepFree=.
var errNoSpace = errors.New("not enough space: the core would exceed MaxUse= or leave less than KeepFree= free")

// spaceRecheck is how many compressed bytes are written between two
// looks at the file system's free space.
const spaceRecheck = 8 << 20

// spaceWriter refuses to write past a budget it re-reads every
// spaceRecheck bytes, and past maxTotal bytes in all (0: no cap).
// systemd caps the core at the free space once, before copying; this
// also minds KeepFree= (see writeBudget) and follows other writers on
// the disk.
type spaceWriter struct {
	w        io.Writer
	budget   func() (uint64, error)
	maxTotal uint64
	left     uint64
	since    uint64
	total    uint64
}

func newSpaceWriter(w io.Writer, budget func() (uint64, error), maxTotal uint64) (*spaceWriter, error) {
	left, err := budget()
	if err != nil {
		return nil, err
	}
	return &spaceWriter{w: w, budget: budget, maxTotal: maxTotal, left: left}, nil
}

func (s *spaceWriter) Write(p []byte) (int, error) {
	if s.since >= spaceRecheck {
		left, err := s.budget()
		if err != nil {
			return 0, err
		}
		s.left, s.since = left, 0
	}
	n := uint64(len(p))
	if n > s.left || (s.maxTotal > 0 && s.total+n > s.maxTotal) {
		return 0, errNoSpace
	}
	s.left -= n
	s.since += n
	s.total += n
	return s.w.Write(p)
}

// writeBudget is how much more of a core may be written with free bytes
// free and stored bytes of finished cores in the directory.
//
// Old cores make room for a new one, but only vacuum removes them, once
// the new core is whole. So the core may grow as long as removing them
// would bring KeepFree= back, vacuum's own test for a core it keeps.
// Without counting them, a directory that had once grown to KeepFree=
// took no further core: nothing was free to write to, and nothing was
// over the limit for vacuum to remove. Half of KeepFree= stays free even
// while the core is being written.
func writeBudget(free, stored, keepFree uint64) uint64 {
	sub := func(a, b uint64) uint64 {
		if a < b {
			return 0
		}
		return a - b
	}
	return min(sub(free, keepFree/2), sub(free+stored, keepFree))
}

// storedCores is the disk space the finished cores take.
func storedCores(dirfd int) (uint64, error) {
	// A fresh open, not a dup; see vacuum.
	fd, err := unix.Openat(dirfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	f := os.NewFile(uintptr(fd), storageDir)
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return 0, err
	}
	var sum uint64
	for _, name := range names {
		var st unix.Stat_t
		if !strings.HasPrefix(name, "core.") || strings.HasSuffix(name, coredump.RecordSuffix) ||
			unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil ||
			st.Mode&unix.S_IFMT != unix.S_IFREG {
			continue
		}
		sum += uint64(st.Blocks) * 512
	}
	return sum, nil
}

// limits resolves MaxUse= and KeepFree= for a file system of fsSize
// bytes, with systemd's defaults when unset: 10% of it within [1M, 4G],
// and 15% of it at most 4G.
func limits(cfg coreConfig, fsSize uint64) (maxUse, keepFree uint64) {
	maxUse, keepFree = cfg.MaxUse, cfg.KeepFree
	if maxUse == autoSize {
		maxUse = min(max(pageAlign(fsSize/10), 1<<20), 4<<30)
	}
	if keepFree == autoSize {
		keepFree = min(pageAlign(fsSize*15/100), 4<<30)
	}
	return maxUse, keepFree
}

// vacuum keeps the directory within MaxUse= and KeepFree=, after
// systemd-coredump-vacuum: while the cores use more than MaxUse or the
// file system has less than KeepFree free, delete the oldest core of the
// user whose cores take the most space, so one user's crash loop cannot
// evict everyone else's cores.
//
// newCore, the core just written, counts under its own user like any
// other, so a user whose cores already take the most space loses their
// own older ones first, and the new core itself when it is all they
// have left. A new core that alone breaks a limit — larger than MaxUse,
// or more than removing every other core would free — is removed at
// once instead of anyone else's. systemd leaves the new core out of the
// sum, and can delete every other core to make room for it.
// removedNew reports that it went.
//
// Temporary files of helpers still writing count toward MaxUse but are
// not removed until they are an hour old. Records are kept when their
// core goes (coredumpctl then shows it "missing", as with systemd's
// journal entry); beyond maxRecords-1, room for the one about to be
// written, the oldest record of the user with the most is removed.
func vacuum(dirfd int, newCore string, cfg coreConfig) (removedNew bool, err error) {
	type entry struct {
		name  string
		uid   string
		size  uint64
		mtime int64
	}
	// A fresh open of the directory, not a dup: a dup shares the read
	// offset, and a second listing through it would see nothing.
	lfd, err := unix.Openat(dirfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, err
	}
	f := os.NewFile(uintptr(lfd), storageDir)
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return false, err
	}
	uidOf := func(name string) string {
		if parts := strings.Split(name, "."); len(parts) >= 6 {
			return parts[2]
		}
		return ""
	}
	var cores, records []entry
	var pending, newSize uint64
	for _, name := range names {
		var st unix.Stat_t
		if unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil ||
			st.Mode&unix.S_IFMT != unix.S_IFREG {
			continue
		}
		e := entry{name: name, uid: uidOf(name), size: uint64(st.Blocks) * 512, mtime: st.Mtim.Nano()}
		switch {
		case strings.HasPrefix(name, tempPrefix):
			if now().Sub(time.Unix(0, e.mtime)) > time.Hour {
				_ = unix.Unlinkat(dirfd, name, 0)
			} else {
				pending += e.size
			}
		case !strings.HasPrefix(name, "core."):
		case strings.HasSuffix(name, coredump.RecordSuffix):
			records = append(records, e)
		default:
			if name == newCore {
				newSize = e.size
			}
			cores = append(cores, e)
		}
	}
	oldestFirst := func(s []entry) {
		sort.Slice(s, func(i, j int) bool {
			if s[i].mtime != s[j].mtime {
				return s[i].mtime < s[j].mtime
			}
			return s[i].name < s[j].name
		})
	}
	// heaviest picks, in s (oldest first), the oldest entry of the user
	// with the largest weight; on a tie, the user with the older entry.
	heaviest := func(s []entry, weight func(entry) uint64) int {
		per := map[string]uint64{}
		for _, e := range s {
			per[e.uid] += weight(e)
		}
		i := 0
		for j, e := range s {
			if per[e.uid] > per[s[i].uid] {
				i = j
			}
		}
		return i
	}
	remove := func(s []entry, i int) ([]entry, error) {
		if err := unix.Unlinkat(dirfd, s[i].name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return s, fmt.Errorf("vacuum %s: %w", s[i].name, err)
		}
		return append(s[:i], s[i+1:]...), nil
	}

	oldestFirst(records)
	for len(records) > maxRecords-1 {
		i := heaviest(records, func(entry) uint64 { return 1 })
		if records, err = remove(records, i); err != nil {
			return false, err
		}
	}

	fsSize, free, err := fsStat(dirfd)
	if err != nil {
		return false, err
	}
	maxUse, keepFree := limits(cfg, fsSize)
	sum := pending
	for _, c := range cores {
		sum += c.size
	}
	oldestFirst(cores)
	over := func() bool {
		return (maxUse > 0 && sum > maxUse) || (keepFree > 0 && free < keepFree)
	}
	// overStored is over() that deleting stored cores can still fix:
	// when other helpers' unfinished files alone exceed MaxUse and free
	// space is fine, deleting every core would not get under it, and
	// nothing is deleted.
	overStored := func() bool {
		hopeless := maxUse > 0 && pending > maxUse && !(keepFree > 0 && free < keepFree)
		return over() && !hopeless
	}
	// The new core alone breaks a limit — not together with what other
	// helpers are still writing, or a small core would pay for a large
	// one being written beside it.
	if newCore != "" && over() &&
		((maxUse > 0 && newSize > maxUse) || (keepFree > 0 && free+sum-pending-newSize < keepFree)) {
		for i := range cores {
			if cores[i].name == newCore {
				if cores, err = remove(cores, i); err != nil {
					return false, err
				}
				sum -= newSize
				free += newSize
				removedNew = true
				break
			}
		}
	}
	for len(cores) > 0 && overStored() {
		i := heaviest(cores, func(e entry) uint64 { return e.size })
		c := cores[i]
		if cores, err = remove(cores, i); err != nil {
			return removedNew, err
		}
		removedNew = removedNew || c.name == newCore
		sum -= c.size
		free += c.size
	}
	return removedNew, nil
}

// maxRecords bounds the records kept. A record is a few KiB; without a
// bound, a user crashing a process in a loop with Storage=none or
// RLIMIT_CORE=0 would fill the disk with them, since MaxUse= counts
// cores only, as systemd's does. The heaviest user loses records first,
// so that loop cannot erase the record of a daemon's crash.
const maxRecords = 1000

func pageAlign(n uint64) uint64 {
	const page = 4096
	return (n + page - 1) &^ (page - 1)
}
