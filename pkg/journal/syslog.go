package journal

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/unixsock"
)

// SyslogPath is where syslog(3), logger(1) and every other syslog
// client send their messages: a SOCK_DGRAM Unix socket.
const SyslogPath = "/dev/log"

// ErrSyslogActive is returned by NewSyslogReader when something already
// answers on the socket path: another syslog daemon owns it, and taking
// the path over would cut it off from its clients.
var ErrSyslogActive = errors.New("journal: syslog socket is already served by another daemon")

// Rate limit for syslog messages, per sending UID, over a fixed window.
// The ring the journal keeps in PID 1 holds 4096 events, and /dev/log is
// writable by every local user: without a limit one of them could push
// every service's log out of the ring in a fraction of a second. Root
// gets more room because the system's own daemons (sudo, login, dhcpcd)
// log as root, and a burst from them at boot is normal.
const (
	syslogRateWindow    = 10 * time.Second
	syslogRateRoot      = 1000
	syslogRateNonRoot   = 200
	syslogMaxRateTracks = 256 // distinct UIDs tracked per window
)

// syslogMaxDatagram bounds one message. The kernel truncates a longer
// datagram to the buffer; the message is kept, cut short.
const syslogMaxDatagram = 64 * 1024

// syslogMaxNonRootMessage bounds the message a non-root sender gets into
// the journal; longer ones are cut. The rate limit counts messages, not
// bytes, and /dev/log is writable by every local user: at full datagram
// size one of them could fill all 4096 ring slots with 64 KiB messages
// and pin about 256 MiB in PID 1. 8 KiB is far beyond any ordinary
// syslog(3) line and bounds that to 32 MiB. Root's messages keep
// MaxMessageLen.
const syslogMaxNonRootMessage = 8 * 1024

// SyslogReader serves the syslog socket and emits each message into the
// journal with Transport=syslog, so `slinit-journalctl -t sudo` finds
// what sudo, login, dhcpcd and the like log through syslog(3). Without
// it a system with no syslog daemon drops those messages: the socket
// does not exist, and syslog(3) discards silently.
//
// The sender's identity (_pid, _uid, _gid, _comm, _exe) comes from the
// kernel, through SO_PASSCRED, never from the message: the identifier
// and pid in "sudo[123]:" are whatever the sender wrote, and any local
// user can write "sudo".
type SyslogReader struct {
	emitter *Emitter
	conn    *net.UnixConn
	self    int // our own pid: messages from it are dropped (see handle)

	stopOnce sync.Once
	done     chan struct{}

	// Rate limiting, touched only by the read loop.
	limit *UIDLimiter

	closer unixsock.FDCloser // for what senders attach

	reader unixsock.Reader
	// read is reader.Recv on conn; a test changes it before Run.
	read func(b, oob []byte) (n, oobn, flags int, err error)
}

// ReadRetryDelay is how long a reader of a log socket waits after a read
// failed.
const ReadRetryDelay = 100 * time.Millisecond

// NewSyslogReader binds path as the syslog socket. A socket file nobody
// answers on is stale (left by a previous boot or a slinit that re-
// executed) and is replaced. One something answers on is left alone and
// ErrSyslogActive returned.
func NewSyslogReader(emitter *Emitter, path string) (*SyslogReader, error) {
	if emitter == nil {
		return nil, errors.New("journal: syslog reader needs emitter")
	}
	if path == "" {
		path = SyslogPath
	}
	if unixsock.Active("unixgram", path) {
		return nil, ErrSyslogActive
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("journal: remove stale %s: %w", path, err)
	}
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		return nil, fmt.Errorf("journal: bind %s: %w", path, err)
	}
	// Closing a datagram socket leaves its file, and Stop does not remove
	// it: by then another daemon may own the path, and the file lives on
	// /dev, which the next boot starts afresh.
	fail := func(err error) (*SyslogReader, error) {
		conn.Close()
		os.Remove(path)
		return nil, err
	}
	unixsock.RefuseFDs(conn)
	// Every local user may log, as with any syslog daemon.
	if err := os.Chmod(path, 0666); err != nil {
		return fail(fmt.Errorf("journal: chmod %s: %w", path, err))
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return fail(fmt.Errorf("journal: %s: %w", path, err))
	}
	var setErr error
	if err := raw.Control(func(fd uintptr) {
		setErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PASSCRED, 1)
		PassSenderPidfd(int(fd))
	}); err != nil {
		return fail(fmt.Errorf("journal: %s: %w", path, err))
	}
	if setErr != nil {
		return fail(fmt.Errorf("journal: SO_PASSCRED on %s: %w", path, setErr))
	}
	r := &SyslogReader{
		emitter: emitter,
		conn:    conn,
		self:    os.Getpid(),
		done:    make(chan struct{}),
		limit:   NewUIDLimiter(),
	}
	r.reader = unixsock.Reader{Closer: &r.closer, BusyOOB: SenderBusyOOB}
	r.read = func(b, oob []byte) (int, int, int, error) { return r.reader.Recv(raw, b, oob) }
	return r, nil
}

// Run reads messages until Stop is called or ctx is done.
func (r *SyslogReader) Run(ctx context.Context) {
	defer close(r.done)
	defer r.reader.Release()
	crashguard.Go("journal.Run", func() {
		select {
		case <-ctx.Done():
			r.Stop()
		case <-r.done:
		}
	})

	buf := make([]byte, syslogMaxDatagram)
	oob := make([]byte, SenderOOBSize)
	failing := false
	for {
		n, oobn, _, err := r.read(buf, oob)
		if err != nil {
			if unixsock.Ended(err) {
				return
			}
			// The kernel had no memory, say. Ending here lost every
			// later message of the boot.
			if !failing {
				failing = true
				fmt.Fprintf(os.Stderr, "journal: syslog read: %v; trying again\n", err)
			}
			time.Sleep(ReadRetryDelay)
			continue
		}
		failing = false
		r.handle(buf[:n], oob[:oobn])
	}
}

// readerStopWait is how long Stop waits.
const readerStopWait = 2 * time.Second

// Stop ends Run and closes the socket. Idempotent.
func (r *SyslogReader) Stop() {
	r.stopOnce.Do(func() {
		_ = r.conn.SetReadDeadline(time.Unix(1, 0)) // Run returns
		if !unixsock.CloseWithin(r.conn, func() { <-r.done }, readerStopWait) {
			fmt.Fprintln(os.Stderr, "journal: the syslog socket is not closed yet, going on")
		}
	})
}

// handle turns one datagram into an event. It runs in PID 1 on bytes any
// local user can send, so a panic here would take the machine down: the
// parser is fuzzed (FuzzParseSyslog), and this recover is the second
// line, dropping the message rather than the system.
func (r *SyslogReader) handle(data, oob []byte) {
	defer func() {
		if p := recover(); p != nil {
			fmt.Fprintf(os.Stderr, "journal: syslog message dropped, parser panic: %v\n", p)
		}
	}()
	defer CloseSentFDs(oob, &r.closer)

	cred, ok := parseCred(oob)
	if !ok {
		return // SO_PASSCRED is set, so the kernel always attaches one
	}
	// slinit's own main log goes to syslog in system mode. It is
	// already in the journal; reading it back would duplicate it.
	if int(cred.Pid) == r.self {
		return
	}
	if !r.allow(cred.Uid) {
		return
	}

	evt := parseSyslog(data, int(cred.Pid))
	if evt == nil {
		return
	}
	if cred.Uid != 0 {
		evt.Msg = truncateMsg(evt.Msg, syslogMaxNonRootMessage)
	}
	evt.Transport = TransportSyslog
	evt.Pid, evt.Uid, evt.Gid = int(cred.Pid), int(cred.Uid), int(cred.Gid)
	evt.Comm, evt.Exe = procIdentity(int(cred.Pid))
	if SenderGone(oob) { // the pid, and the names, may be another's now
		evt.Comm, evt.Exe = "", ""
	}
	_ = r.emitter.Emit(evt)
}

// allow applies the per-UID rate limit. The first message after a
// window in which some were suppressed emits one event saying how many,
// so the gap in the log is visible instead of silent.
func (r *SyslogReader) allow(uid uint32) bool {
	return r.limit.Allow(uid, func(u uint32, n int) {
		_ = r.emitter.Emit(&Event{
			Msg:              r.limit.Notice("syslog", u, n),
			Prio:             PriorityWarning,
			SyslogIdentifier: "slinit",
		})
	})
}

// UIDLimiter is the per-UID message rate limit of /dev/log (the
// syslogRate* constants), also applied by slinit-journald to the
// unprivileged senders on events.sock. Not safe for concurrent use: each
// reader loop owns one.
type UIDLimiter struct {
	windowStart time.Time
	counts      map[uint32]int
	suppressed  map[uint32]int
	now         func() time.Time
}

// NewUIDLimiter returns a limiter whose first window starts with the
// first message.
func NewUIDLimiter() *UIDLimiter {
	return &UIDLimiter{
		counts:     make(map[uint32]int),
		suppressed: make(map[uint32]int),
		now:        time.Now,
	}
}

// Allow reports whether one more message from uid fits in the current
// window. When a new window starts, report is called once for each uid
// that had messages suppressed in the one before, with their number.
func (l *UIDLimiter) Allow(uid uint32, report func(uid uint32, n int)) bool {
	now := l.now()
	if now.Sub(l.windowStart) >= syslogRateWindow {
		for u, n := range l.suppressed {
			report(u, n)
		}
		l.windowStart = now
		clear(l.counts)
		clear(l.suppressed)
	}
	if _, seen := l.counts[uid]; !seen && uid != 0 && len(l.counts) >= syslogMaxRateTracks {
		// More distinct senders than the table holds in one window;
		// treat the overflow as one more suppression. One user can
		// send as many uids as it has subordinate ones, mapped into a
		// user namespace, so root is tracked whatever the table holds,
		// and the overflow shares one count and one notice.
		l.suppressed[uidOverflow]++
		return false
	}
	l.counts[uid]++
	if l.counts[uid] > UIDRateLimit(uid) {
		l.suppressed[uid]++
		return false
	}
	return true
}

// Suppressed counts n more messages of uid as suppressed, those that came
// with one Allow has just refused.
func (l *UIDLimiter) Suppressed(uid uint32, n int) {
	if _, tracked := l.counts[uid]; !tracked {
		uid = uidOverflow
	}
	l.suppressed[uid] += n
}

// uidOverflow is the key the senders past syslogMaxRateTracks are
// counted under: (uid_t)-1, which no process can have.
const uidOverflow = ^uint32(0)

// Notice is the text of the event that reports n messages from uid
// suppressed on source in one window.
func (l *UIDLimiter) Notice(source string, uid uint32, n int) string {
	if uid == uidOverflow {
		return fmt.Sprintf("%s: suppressed %d messages from senders past the first %d in %s",
			source, n, syslogMaxRateTracks, syslogRateWindow)
	}
	return fmt.Sprintf("%s: suppressed %d messages from uid %d in %s (limit %d)",
		source, n, uid, syslogRateWindow, UIDRateLimit(uid))
}

// UIDRateLimit is how many messages uid may send per window.
func UIDRateLimit(uid uint32) int {
	if uid == 0 {
		return syslogRateRoot
	}
	return syslogRateNonRoot
}

func parseCred(oob []byte) (*unix.Ucred, bool) {
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil, false
	}
	for i := range msgs {
		if cred, err := unix.ParseUnixCredentials(&msgs[i]); err == nil {
			return cred, true
		}
	}
	return nil, false
}

// procIdentity reads /proc/<pid>/comm and exe. A sender that has exited
// already leaves them empty: the kernel's pid is still recorded, and an
// empty field is better than a guessed one.
func procIdentity(pid int) (comm, exe string) {
	if pid <= 0 {
		return "", ""
	}
	p := "/proc/" + strconv.Itoa(pid)
	if b, err := os.ReadFile(p + "/comm"); err == nil {
		comm = strings.TrimRight(string(b), "\n")
	}
	exe, _ = os.Readlink(p + "/exe")
	return comm, exe
}

// ParseSyslog parses one syslog datagram:
//
//	<PRI>Mmm dd hh:mm:ss IDENT[PID]: MESSAGE
//
// which is what glibc and musl syslog(3) and util-linux logger(1) send
// to a local socket. Each part is optional, in the order systemd-
// journald accepts them: a missing <PRI> means user.info, a missing or
// malformed timestamp is left in the message, and without an "IDENT:" or
// "IDENT[PID]:" word there is no identifier. The timestamp is discarded:
// it is the sender's clock, and the event is stamped on arrival.
//
// Returns nil for a message that is empty once whitespace is trimmed.
func ParseSyslog(data []byte) *Event { return parseSyslog(data, 0) }

// SyslogPIDField is the pid a message says it is from, in "name[123]: ".
// It is the sender's word; _PID is the kernel's.
const SyslogPIDField = "SYSLOG_PID"

// parseSyslog is ParseSyslog for a message of the process sender. A pid in
// the message that is not that one is kept in SYSLOG_PID: logger --id and
// what logs for others name another process there. systemd-journald keeps
// each; one that only repeats _PID would be a map for every message in the
// ring PID 1 holds.
func parseSyslog(data []byte, sender int) *Event {
	s := strings.TrimRight(string(data), " \t\r\n\x00")
	s = strings.TrimLeft(s, " \t\r\n")

	pri := 1<<3 | int(PriorityInfo) // user.info, as syslog(3) means it
	if p, rest, ok := parseSyslogPRI(s); ok {
		pri, s = p, rest
	}
	s = skipSyslogTimestamp(s)
	ident, pid, s := parseSyslogIdent(s)
	if s == "" {
		return nil
	}
	s = truncateMsg(s, MaxMessageLen)
	e := &Event{Msg: s, Prio: Priority(pri & 7), SyslogIdentifier: ident}
	// systemd-journald records a facility other than kern.
	if fac := pri >> 3; fac != 0 {
		e.Fields = FacilityFields(fac)
	}
	if pid != "" && pid != strconv.Itoa(sender) {
		e.Fields = withSyslogPID(e.Fields, pid)
	}
	return e
}

// withSyslogPID is fields, which may be a shared map, with SYSLOG_PID.
func withSyslogPID(fields map[string]string, pid string) map[string]string {
	out := make(map[string]string, len(fields)+1)
	maps.Copy(out, fields)
	out[SyslogPIDField] = pid
	return out
}

// facilityFields holds one read-only Fields map per facility a <PRI> of
// up to three digits can name, so the events that carry one share it
// rather than each allocating its own.
var facilityFields = func() (m [1000 >> 3]map[string]string) {
	for i := range m {
		m[i] = map[string]string{"SYSLOG_FACILITY": strconv.Itoa(i)}
	}
	return m
}()

// FacilityFields is the Fields of an event from syslog facility fac,
// SYSLOG_FACILITY=fac, as journalctl --facility matches it. The map is
// shared: it must not be written to.
func FacilityFields(fac int) map[string]string {
	if fac < 0 || fac >= len(facilityFields) {
		return map[string]string{"SYSLOG_FACILITY": strconv.Itoa(fac)}
	}
	return facilityFields[fac]
}

// parseSyslogPRI reads "<N>" with N of one to three digits, facility and
// severity together, and returns N. Anything else is not a priority
// prefix and is left in place.
func parseSyslogPRI(s string) (int, string, bool) {
	if len(s) < 3 || s[0] != '<' {
		return 0, s, false
	}
	end := strings.IndexByte(s, '>')
	if end < 2 || end > 4 {
		return 0, s, false
	}
	n := 0
	for _, c := range s[1:end] {
		if c < '0' || c > '9' {
			return 0, s, false
		}
		n = n*10 + int(c-'0')
	}
	return n, s[end+1:], true
}

// skipSyslogTimestamp drops an RFC 3164 timestamp, "Mmm dd hh:mm:ss "
// with the day space-padded, when the text starts with exactly that
// shape. A partial match is not a timestamp and stays in the message.
func skipSyslogTimestamp(s string) string {
	const shape = "LLL _N _N:_N:_N " // L letter, N digit, _ digit or space
	if len(s) < len(shape) {
		return s
	}
	for i := 0; i < len(shape); i++ {
		c := s[i]
		switch shape[i] {
		case 'L':
			if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
				return s
			}
		case 'N':
			if c < '0' || c > '9' {
				return s
			}
		case '_':
			if c != ' ' && (c < '0' || c > '9') {
				return s
			}
		default:
			if c != shape[i] {
				return s
			}
		}
	}
	return s[len(shape):]
}

// parseSyslogIdent splits off a leading "IDENT:" or "IDENT[PID]:" word.
// The word runs to the first whitespace and must end in ':'; otherwise
// the message has no identifier and is returned whole. The bracketed pid
// is the sender's claim, "" when it is no pid. One space after the colon
// is the separator and is dropped.
func parseSyslogIdent(s string) (ident, pid, rest string) {
	end := strings.IndexAny(s, " \t\n")
	if end < 0 {
		end = len(s)
	}
	word := s[:end]
	if len(word) < 2 || word[len(word)-1] != ':' {
		return "", "", s
	}
	ident = word[:len(word)-1]
	if strings.HasSuffix(ident, "]") {
		if open := strings.LastIndexByte(ident, '['); open >= 0 {
			if n, err := strconv.ParseInt(ident[open+1:len(ident)-1], 10, 32); err == nil && n > 0 {
				pid = strconv.FormatInt(n, 10)
			}
			ident = ident[:open]
		}
	}
	rest = s[end:]
	if rest != "" {
		rest = rest[1:]
	}
	// An identifier longer than a file name is more likely a message
	// that happens to contain a colon than a program's name.
	if ident == "" || len(ident) > 255 {
		return "", pid, rest
	}
	return ident, pid, rest
}
