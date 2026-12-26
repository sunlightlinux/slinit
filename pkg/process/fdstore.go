package process

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
)

// FDStoreEntry is one file descriptor preserved across a service
// restart. systemd's sd_notify protocol associates each fd with a
// human name (FDNAME=foo) so the service can find specific listening
// sockets after re-exec.
type FDStoreEntry struct {
	Name string
	File *os.File
	// NoPoll is FDPOLL=0: the descriptor is kept even once its other end
	// is gone (see dropEnded).
	NoPoll bool
}

// FDStore holds the file descriptors a service has stashed via the
// sd_notify FDSTORE=1 protocol. The store is per-service and lives
// in slinit's memory only; a soft reboot hands over the stores that are
// preserved (fdcarry.go).
//
// All operations are mutex-protected because the receiver runs in
// its own goroutine.
type FDStore struct {
	mu      sync.Mutex
	max     int
	entries []FDStoreEntry
	closer  *unixsock.FDCloser
}

// NewFDStore creates an empty store with the given capacity (0 means
// disabled — no fds will be accepted).
func NewFDStore(max int) *FDStore {
	return &FDStore{max: max, closer: &unixsock.FDCloser{}}
}

// ShareCloser makes the store close its descriptors with c, the
// service's.
func (s *FDStore) ShareCloser(c *unixsock.FDCloser) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closer = c
}

// SetMax changes the capacity. What is stored beyond it is dropped, the
// newest first.
func (s *FDStore) SetMax(max int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.max = max
	keep := min(len(s.entries), s.max)
	for _, e := range s.entries[keep:] {
		s.closer.Close(e.File)
	}
	clear(s.entries[keep:])
	s.entries = s.entries[:keep]
}

// Add inserts an entry. When the store is full or max == 0 the new
// fd is closed and ErrFDStoreFull is returned so the receiver does
// not leak a descriptor on rejection.
func (s *FDStore) Add(e FDStoreEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.max <= 0 {
		s.closer.Close(e.File)
		return fmt.Errorf("fd-store disabled (max=0)")
	}
	// A descriptor that is already stored does not take a second place,
	// as in systemd: a daemon may send its listeners again at each reload.
	if e.File != nil {
		for _, have := range s.entries {
			if have.File != nil && sameFile(int(have.File.Fd()), int(e.File.Fd())) {
				s.closer.Close(e.File)
				return nil
			}
		}
	}
	if len(s.entries) >= s.max {
		s.dropEnded()
	}
	if len(s.entries) >= s.max {
		s.closer.Close(e.File)
		return fmt.Errorf("fd-store full (max=%d)", s.max)
	}
	s.entries = append(s.entries, e)
	return nil
}

// pollFunc is poll(2). For tests.
var pollFunc = unix.Poll

// isSocketOrPipe asks nobody but the kernel; an fstat(2) can wait for the
// server of a FUSE mount as well.
func isSocketOrPipe(fd int) bool {
	if _, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE); err == nil {
		return true
	}
	_, err := unix.FcntlInt(uintptr(fd), unix.F_GETPIPE_SZ, 0)
	return err == nil
}

// dropEnded drops the entries whose other end is gone, a connection that
// was closed or a pipe nobody reads: poll(2) says POLLHUP or POLLERR of
// them, and systemd drops one as soon as it does. Here they only make room
// in a full store. Not those stored with FDPOLL=0. Called with mu held.
//
// Only sockets and pipes are asked. Even with no time to wait, poll(2) calls
// the file's own handler, and that of a file on a FUSE mount waits for its
// server: with mu held, a service that sends such a file would hold up its
// own start and stop, and PID 1 with them.
func (s *FDStore) dropEnded() {
	pfds := make([]unix.PollFd, len(s.entries))
	for i, e := range s.entries {
		pfds[i].Fd = -1 // poll skips it
		if e.File != nil && !e.NoPoll && isSocketOrPipe(int(e.File.Fd())) {
			pfds[i].Fd = int32(e.File.Fd())
		}
	}
	n, err := pollFunc(pfds, 0)
	for err == unix.EINTR {
		n, err = pollFunc(pfds, 0)
	}
	if n <= 0 {
		return
	}
	kept := s.entries[:0]
	for i, e := range s.entries {
		if pfds[i].Revents&(unix.POLLHUP|unix.POLLERR) != 0 {
			s.closer.Close(e.File)
			continue
		}
		kept = append(kept, e)
	}
	clear(s.entries[len(kept):])
	s.entries = kept
}

// Remove closes and drops every entry whose name match accepts, and
// returns how many it dropped. Backs FDSTOREREMOVE=1 (exact name) and
// FDSTOREWIPE= (glob).
func (s *FDStore) Remove(match func(name string) bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.entries[:0]
	n := 0
	for _, e := range s.entries {
		if !match(e.Name) {
			kept = append(kept, e)
			continue
		}
		s.closer.Close(e.File)
		n++
	}
	clear(s.entries[len(kept):]) // no stale *os.File left in the backing array
	s.entries = kept
	return n
}

// ValidFDName reports whether name may name a stored fd, or (as a
// pattern) select them: 1 to 255 printable ASCII characters, no ':'.
// systemd's rule for FDNAME= and FDSTOREWIPE= alike.
func ValidFDName(name string) bool {
	if name == "" || len(name) > 255 {
		return false
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; c < 0x20 || c > 0x7e || c == ':' {
			return false
		}
	}
	return true
}

// MatchFDName reports whether name matches pattern as fnmatch(3) does
// with no flags, which is how systemd applies FDSTOREWIPE=: '*' and '?'
// also match '/' and a leading '.', "[...]" is a set ('!' or '^'
// negates), and a backslash makes the next character literal.
//
// The pattern comes from a service and is matched in PID 1, so this is
// the linear-time form: every element but '*' consumes exactly one
// character, so only the last '*' needs a resume point, and the work is
// bounded by len(pattern) * len(name). A recursive '*' is exponential
// on "*a*a*a...b".
func MatchFDName(pattern, name string) bool {
	p, n := 0, 0
	starP, starN := -1, 0
	for n < len(name) {
		if p < len(pattern) {
			if pattern[p] == '*' {
				starP, starN = p, n
				p++
				continue
			}
			if next, ok := matchFDNameOne(pattern, p, name[n]); ok {
				p, n = next, n+1
				continue
			}
		}
		if starP < 0 {
			return false
		}
		// Let the last '*' take one more character and retry after it.
		starN++
		p, n = starP+1, starN
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}

// matchFDNameOne matches the single-character element at pattern[p]
// (anything but '*') against c, returning the index past the element.
func matchFDNameOne(pattern string, p int, c byte) (int, bool) {
	switch pattern[p] {
	case '?':
		return p + 1, true
	case '[':
		rest, in, closed := matchFDNameSet(pattern[p+1:], c)
		if !closed {
			// No closing ']': fnmatch takes the '[' literally.
			return p + 1, c == '['
		}
		return len(pattern) - len(rest), in
	case '\\':
		if p+1 < len(pattern) {
			return p + 2, pattern[p+1] == c
		}
	}
	return p + 1, pattern[p] == c
}

// matchFDNameSet matches c against the set that starts at p (just past
// the '['): the pattern after the closing ']', whether c is in the set,
// and whether there was a closing ']' at all. A ']' first in the set is
// a member, not the end.
func matchFDNameSet(p string, c byte) (rest string, in, closed bool) {
	negate := false
	if p != "" && (p[0] == '!' || p[0] == '^') {
		negate, p = true, p[1:]
	}
	for i := 0; i < len(p); i++ {
		if p[i] == ']' && i > 0 {
			return p[i+1:], in != negate, true
		}
		lo := p[i]
		if lo == '\\' && i+1 < len(p) {
			i++
			lo = p[i]
		}
		hi := lo
		if i+2 < len(p) && p[i+1] == '-' && p[i+2] != ']' {
			hi = p[i+2]
			if hi == '\\' && i+3 < len(p) {
				i++
				hi = p[i+2]
			}
			i += 2
		}
		if lo <= c && c <= hi {
			in = true
		}
	}
	return "", false, false
}

// sameFile reports whether two descriptors are one open file, as two
// copies of a descriptor are; false when the kernel cannot tell.
func sameFile(a, b int) bool {
	const fDupfdQuery = 1024 + 3 // F_DUPFD_QUERY, Linux 6.10
	if r, err := unix.FcntlInt(uintptr(a), fDupfdQuery, b); err == nil {
		return r == 1
	}
	pid := uintptr(os.Getpid())
	const kcmpFile = 0
	r, _, errno := unix.Syscall6(unix.SYS_KCMP, pid, pid, kcmpFile, uintptr(a), uintptr(b), 0)
	return errno == 0 && r == 0
}

// Drain returns the current entries and resets the store. Used by
// StartProcess so each restart hands out the stashed fds exactly
// once — re-storing must come from the new child's sd_notify.
func (s *FDStore) Drain() []FDStoreEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.entries
	s.entries = nil
	return out
}

// Entries returns a copy of the list; the files stay the store's.
func (s *FDStore) Entries() []FDStoreEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.entries)
}

// Len reports the current entry count (for tests / introspection).
func (s *FDStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

// Max reports the configured capacity.
func (s *FDStore) Max() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.max
}

// Close closes every stored file. Called when the service is unloaded
// or the daemon is shutting down — otherwise the fds leak.
func (s *FDStore) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.entries {
		s.closer.Close(e.File)
	}
	s.entries = nil
}

// ParseNotifyMessage decodes one sd_notify packet body. systemd's
// wire format is one VAR=VAL per line; we extract the subset slinit
// understands (READY, STATUS, FDSTORE, FDSTOREREMOVE, FDSTOREWIPE,
// FDNAME, WATCHDOG (=1 and =trigger), WATCHDOG_USEC, STOPPING,
// EXTEND_TIMEOUT_USEC, RESTART_RESET, ERRNO, BUSERROR, RELOADING,
// MONOTONIC_USEC, MAINPID, MAINPIDFDID, MAINPIDFD, NOTIFYACCESS). Unknown keys are ignored.
type NotifyMessage struct {
	Ready         bool
	Stopping      bool
	FDStore       bool
	FDStoreRemove bool
	// FDStoreWipe is the FDSTOREWIPE= glob; HasFDStoreWipe tells an
	// empty one (invalid, and ignored) from none at all.
	FDStoreWipe    string
	HasFDStoreWipe bool
	FDName         string
	FDNoPoll       bool // FDPOLL=0
	Watchdog       bool
	// Status is STATUS=; HasStatus tells an empty one, which clears the
	// text shown, from none at all.
	Status    string
	HasStatus bool
	// ExtendTimeout is EXTEND_TIMEOUT_USEC=: the time from now the
	// service asks to be given before its start or stop timeout; 0 none.
	ExtendTimeout time.Duration
	// WatchdogTrigger is WATCHDOG=trigger: act as if the watchdog had
	// expired. WatchdogUSec is WATCHDOG_USEC=, the watchdog timeout from
	// now on (0 turns the watchdog off); HasWatchdogUSec says it came.
	WatchdogTrigger bool
	WatchdogUSec    time.Duration
	HasWatchdogUSec bool
	// RestartReset is RESTART_RESET=1: start the restart backoff over.
	RestartReset bool
	// Reloading is RELOADING=1; MonotonicUSec is MONOTONIC_USEC=, the
	// CLOCK_MONOTONIC time it was sent at (0 when absent).
	Reloading     bool
	MonotonicUSec uint64
	// Errno is ERRNO= (HasErrno: it came; 0 clears), BusError
	// BUSERROR=: the error the service reports it failed with.
	Errno    int
	HasErrno bool
	BusError string
	// MainPID is MAINPID=: the process the service names as its main
	// process from now on. HasMainPID says it came; MainPID is then -1
	// when the value is not a pid (a positive decimal number).
	MainPID    int
	HasMainPID bool
	// MainPIDFDID is MAINPIDFDID=, the pidfd inode id of the process
	// MAINPID= names (HasMainPIDFDID: it came; 0 when it is no number).
	// MainPIDFD is MAINPIDFD=1: the new main process is the one the pidfd
	// sent with the message refers to.
	MainPIDFDID    uint64
	HasMainPIDFDID bool
	MainPIDFD      bool
	// NotifyAccess is NOTIFYACCESS=, the notify-access the service sets
	// for itself until its next start; "" when absent.
	NotifyAccess string
	// SenderPID is the sending process, from the SCM_CREDENTIALS the
	// kernel attaches (SO_PASSCRED); 0 when the message carried none.
	SenderPID int
	// SenderGone says the sender had been reaped when the message was
	// read: a process that has SenderPID now is another one.
	SenderGone bool
	// FDsLost says not all the descriptors sent with the message arrived:
	// slinit had none left, or takes none now (FDCloser.Busy).
	FDsLost bool
}

// ParseNotifyMessage parses the text portion of a sd_notify datagram.
// The fds (if any) come from the SCM_RIGHTS cmsg; this function only
// looks at the body. Of a field that is there twice the first counts, and
// a flag is set by its "=1" anywhere, as systemd reads them.
func ParseNotifyMessage(body []byte) NotifyMessage {
	var m NotifyMessage
	seen := map[string]bool{}
	for _, line := range bytes.Split(body, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		key, val, ok := bytes.Cut(line, []byte{'='})
		if !ok {
			continue
		}
		name := strings.ToUpper(string(key))
		switch name {
		case "READY", "RELOADING", "STOPPING", "RESTART_RESET", "FDSTORE", "FDSTOREREMOVE", "MAINPIDFD":
			if string(val) != "1" {
				continue
			}
		default:
			if seen[name] {
				continue
			}
			// "status=" is slinit's; systemd does not know it.
			seen[name] = name == string(key)
		}
		switch name {
		case "READY":
			m.Ready = string(val) == "1"
		case "ERRNO":
			if n, err := strconv.Atoi(string(val)); err == nil && n >= 0 && n < 4096 {
				m.Errno, m.HasErrno = n, true
			}
		case "BUSERROR":
			m.BusError = string(val)
		case "RELOADING":
			m.Reloading = string(val) == "1"
		case "MONOTONIC_USEC":
			if us, err := strconv.ParseUint(string(val), 10, 64); err == nil {
				m.MonotonicUSec = us
			}
		case "RESTART_RESET":
			m.RestartReset = string(val) == "1"
		case "STOPPING":
			m.Stopping = string(val) == "1"
		case "FDSTORE":
			m.FDStore = string(val) == "1"
		case "FDSTOREREMOVE":
			m.FDStoreRemove = string(val) == "1"
		case "FDSTOREWIPE":
			m.FDStoreWipe, m.HasFDStoreWipe = string(val), true
		case "FDPOLL":
			m.FDNoPoll = string(val) == "0"
		case "FDNAME":
			m.FDName = string(val)
		case "WATCHDOG":
			m.Watchdog = string(val) == "1"
			m.WatchdogTrigger = string(val) == "trigger"
		case "WATCHDOG_USEC":
			if us, err := strconv.ParseUint(string(val), 10, 63); err == nil && us <= uint64(math.MaxInt64/int64(time.Microsecond)) {
				m.WatchdogUSec, m.HasWatchdogUSec = time.Duration(us)*time.Microsecond, true
			}
		case "STATUS":
			m.Status, m.HasStatus = string(val), true
		case "MAINPID":
			m.MainPID, m.HasMainPID = parseNotifyPID(string(val)), true
		case "MAINPIDFDID":
			m.MainPIDFDID, _ = strconv.ParseUint(string(val), 10, 64)
			m.HasMainPIDFDID = true
		case "MAINPIDFD":
			m.MainPIDFD = string(val) == "1"
		case "NOTIFYACCESS":
			m.NotifyAccess = string(val)
		case "EXTEND_TIMEOUT_USEC":
			if us, err := strconv.ParseUint(string(val), 10, 63); err == nil && us <= uint64(math.MaxInt64/int64(time.Microsecond)) {
				m.ExtendTimeout = time.Duration(us) * time.Microsecond
			}
		}
	}
	return m
}

// parseNotifyPID reads a MAINPID= value: a positive decimal pid, as
// systemd's parse_pid, else -1. No sign, no leading zeros or spaces, and
// at most what a pid_t holds.
func parseNotifyPID(v string) int {
	if v == "" || len(v) > 10 || v[0] < '1' || v[0] > '9' {
		return -1
	}
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil || n <= 0 {
		return -1
	}
	return int(n)
}
