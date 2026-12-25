package journald

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// systemd-journald's two client sockets: the native one (native.go), which
// sd_journal_send and everything built on it writes to, and the stdout one
// (stream.go), which sd_journal_stream_fd and systemd-cat connect to. Both
// are open to every local user, and what comes on them is untrusted: the
// sender is the kernel's word, everything has a limit, and nothing waits
// for a client. They are served here, in a daemon that may die, and never
// in PID 1.
//
// Only a program that looks for the sockets finds them. Nothing here makes
// /run/systemd/system, by which sd_booted() tells that systemd runs.

// The paths the clients of systemd-journald have built in.
const (
	SystemdNativeSocket = "/run/systemd/journal/socket"
	SystemdStdoutSocket = "/run/systemd/journal/stdout"
)

// ErrSocketServed is returned for a socket path that something answers on:
// systemd-journald, or another slinit-journald.
var ErrSocketServed = errors.New("another daemon serves it")

// Clients is what the two sockets share: where the entries go, and the
// limit on how many a user may send.
type Clients struct {
	sink Sink

	mu    sync.Mutex // for limit
	limit *journal.UIDLimiter

	received, dropped atomic.Uint64
}

// NewClients returns a Clients that hands the entries to sink, which it
// never closes.
func NewClients(sink Sink) *Clients {
	return &Clients{sink: sink, limit: journal.NewUIDLimiter()}
}

// Stats returns how many entries were stored and how many were not.
func (c *Clients) Stats() (received, dropped uint64) {
	return c.received.Load(), c.dropped.Load()
}

// allow applies /dev/log's rate limit to one entry of uid.
func (c *Clients) allow(uid uint32) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.limit.Allow(uid, c.reportSuppressed) {
		return true
	}
	c.dropped.Add(1)
	return false
}

// deny counts n entries of uid that came after one allow refused.
func (c *Clients) deny(uid uint32, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.limit.Suppressed(uid, n)
	c.dropped.Add(uint64(n))
}

// reportSuppressed stores the note that n entries of uid were dropped.
// Caller holds c.mu.
func (c *Clients) reportSuppressed(uid uint32, n int) {
	if c.sink.Handle(suppressedEvent(c.limit.Notice("systemd journal sockets", uid, n))) != nil {
		c.dropped.Add(1)
	}
}

// sender is who sent an entry, as the kernel says.
type sender struct {
	uc                 unix.Ucred
	comm, exe, cmdline string
}

// newSender reads what /proc says of the process in uc. oob is what came
// with its message.
func newSender(uc unix.Ucred, oob []byte) sender {
	evt := journal.Event{Pid: int(uc.Pid)}
	if uc.Pid > 0 { // 0: in a PID namespace that is not below ours
		snapshotProc(&evt)
		if journal.SenderGone(oob) { // the pid may be another's now
			evt = journal.Event{}
		}
	}
	return sender{uc, evt.Comm, evt.Exe, evt.Cmdline}
}

// store stamps evt, which holds only what the client may say, and stores
// it.
func (c *Clients) store(evt *journal.Event, s *sender) {
	evt.Pid, evt.Uid, evt.Gid = int(s.uc.Pid), int(s.uc.Uid), int(s.uc.Gid)
	evt.Comm, evt.Exe, evt.Cmdline = s.comm, s.exe, s.cmdline
	if !ucredTrusted(&s.uc) {
		dropReserved(evt)
	}
	evt.Now()
	evt.BootID, evt.MachineID, evt.Hostname = journal.CachedIDs()
	if evt.Validate() != nil || c.sink.Handle(evt) != nil {
		c.dropped.Add(1)
		return
	}
	c.received.Add(1)
}

// ownedSocket is a socket file this daemon made.
type ownedSocket struct {
	path string
	info fs.FileInfo
}

// claimSocket makes path free to bind: its directory is made, and a socket
// nobody answers on, left by a daemon that died, is removed. Anything else
// there stays, and is an error.
func claimSocket(network, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if st.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%s exists and is no socket", path)
	}
	conn, err := net.DialTimeout(network, path, time.Second)
	if err == nil {
		conn.Close()
		return fmt.Errorf("%s: %w", path, ErrSocketServed)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		// Of another type, or too busy to answer: there is somebody.
		return fmt.Errorf("%w (%w)", ErrSocketServed, err)
	}
	return os.Remove(path)
}

// ownSocket opens the socket just bound at path to every user.
func ownSocket(path string) (ownedSocket, error) {
	if err := os.Chmod(path, 0o666); err != nil {
		return ownedSocket{}, err
	}
	st, err := os.Lstat(path)
	return ownedSocket{path, st}, err
}

// remove removes the socket file, unless another daemon has put its own
// there since.
func (o ownedSocket) remove() {
	if st, err := os.Lstat(o.path); err == nil && o.info != nil && os.SameFile(st, o.info) {
		os.Remove(o.path)
	}
}

// cutText is s cut to at most n bytes, not inside a UTF-8 sequence.
func cutText(s []byte, n int) string {
	if len(s) <= n {
		return string(s)
	}
	cut := n
	for cut > 0 && cut > n-utf8.UTFMax && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return string(s[:cut])
}
