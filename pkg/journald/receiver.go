// Package journald implements the persistent slinit-journald daemon
// side of the journal pipeline: bind the events.sock DGRAM listener,
// read datagrams with SO_PASSCRED ancillary data so external client
// PID/UID/GID are trustworthy, snapshot /proc/PID/{comm,exe,cmdline}
// for external senders, then hand each event to a Sink for
// persistence.
//
// Phase 3 splits into small, composable pieces:
//   - 3a (this file) — receiver + SCM_CREDENTIALS + Sink interface
//   - 3b — JSONL file writer sink
//   - 3c — .idx bisect companion
//   - 3d/3e — rotation + vacuum
//   - 3f — LZ4 on rotate
//   - 3g — /run fallback when /var unwritable
//
// Everything in this package is optional. slinit itself works whether
// or not slinit-journald is running; the daemon consumes what the
// emitter fans out and persists it. Non-listeners see ECONNREFUSED
// on emit and drop silently.
package journald

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/pkg/journal"
)

// Sink is the receiver-side handler for events. Phase 3b provides a
// JSONL file sink; other implementations (broadcast to N follower
// sockets, forward to remote syslog, …) can slot in without touching
// the Receiver code. Handle must be safe for concurrent use if the
// Receiver ever grows a worker pool; the current single-reader loop
// serializes calls.
type Sink interface {
	Handle(evt *journal.Event) error
	Close() error
}

// Receiver owns the events.sock listener and the recvmsg loop.
type Receiver struct {
	path string
	sink Sink

	// handle stores a datagram with its ancillary data and recvmsg's flags;
	// unlink and closeSink are what Stop does with the socket file and the
	// sink. The native socket (native.go) has its own of each.
	handle    func(data, oob []byte, flags int)
	unlink    func()
	closeSink func() error

	conn   *net.UnixConn
	stopCh chan struct{}
	wg     sync.WaitGroup

	received atomic.Uint64 // total datagrams parsed successfully
	dropped  atomic.Uint64 // parse/sink failures

	// limit is /dev/log's per-UID rate limit, applied to senders that
	// are neither root nor our own user. Touched only by the read loop.
	limit *journal.UIDLimiter

	closer unixsock.FDCloser // for what senders attach

	reader unixsock.Reader // a test changes its Recvmsg before Run
}

// NewReceiver binds path as a SOCK_DGRAM Unix socket with SO_PASSCRED
// enabled. Any pre-existing file at the path is removed first (stale
// socket from a prior daemon crash). The listener is inactive until
// Run is called.
//
// path defaults to journal.SocketPath when empty.
func NewReceiver(path string, sink Sink) (*Receiver, error) {
	if sink == nil {
		return nil, errors.New("journald: nil sink")
	}
	if path == "" {
		path = journal.SocketPath
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, fmt.Errorf("journald: mkdir %s: %w", filepath.Dir(path), err)
	}
	_ = os.Remove(path)

	conn, err := bindDatagram(path)
	if err != nil {
		return nil, err
	}
	unixsock.RefuseFDs(conn)
	if err := os.Chmod(path, 0666); err != nil {
		conn.Close()
		os.Remove(path)
		return nil, fmt.Errorf("journald: chmod: %w", err)
	}

	r := newReceiver(path, conn)
	r.sink = sink
	r.limit = journal.NewUIDLimiter()
	r.handle = func(data, oob []byte, _ int) { r.handleEvent(data, oob) }
	r.unlink = func() { _ = os.Remove(path) }
	r.closeSink = sink.Close
	return r, nil
}

// newReceiver returns a Receiver whose caller sets what it does with a
// datagram (handle) and at its end (unlink, closeSink).
func newReceiver(path string, conn *net.UnixConn) *Receiver {
	r := &Receiver{path: path, conn: conn, stopCh: make(chan struct{})}
	r.reader = unixsock.Reader{Closer: &r.closer, BusyOOB: journal.SenderBusyOOB}
	return r
}

// bindDatagram binds path as a datagram socket that says who sends.
func bindDatagram(path string) (*net.UnixConn, error) {
	// Enable SO_PASSCRED so each recvmsg returns SCM_CREDENTIALS in
	// ancillary data. Without this we'd have no way to trust the
	// external client's claimed PID/UID/GID. Before the bind: a datagram
	// carries them only if the socket asked when it was sent, and one that
	// slipped in between was stored as an unknown sender's.
	lc := net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
		var setErr error
		if err := raw.Control(func(fd uintptr) {
			setErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PASSCRED, 1)
			journal.PassSenderPidfd(int(fd))
		}); err != nil {
			return err
		}
		if setErr != nil {
			return fmt.Errorf("SO_PASSCRED: %w", setErr)
		}
		return nil
	}}
	pc, err := lc.ListenPacket(context.Background(), "unixgram", path)
	if err != nil {
		return nil, fmt.Errorf("journald: bind %s: %w", path, err)
	}
	return pc.(*net.UnixConn), nil
}

// Path returns the on-disk socket path.
func (r *Receiver) Path() string { return r.path }

// Stats returns cumulative (received, dropped) counters. Diagnostic;
// wired to slinit-journald status output in a later batch.
func (r *Receiver) Stats() (received, dropped uint64) {
	return r.received.Load(), r.dropped.Load()
}

// Run blocks reading datagrams until ctx is done or Stop is called.
// Each parsed event has its trusted metadata (Pid/Uid/Gid/Comm/Exe/
// Cmdline) stamped from SCM_CREDENTIALS + /proc lookups before being
// passed to the sink. Parse and sink failures are counted but do not
// stop the loop — one bad client cannot silence the daemon.
func (r *Receiver) Run(ctx context.Context) {
	r.wg.Add(1)
	crashguard.Go1("journald.Run/readLoop", r.readLoop, ctx)
}

// receiverStopWait is how long Stop waits for the socket.
const receiverStopWait = 2 * time.Second

// Stop signals the read loop to exit, closes the listener, removes
// the on-disk path, and closes the sink. Idempotent.
func (r *Receiver) Stop() error {
	select {
	case <-r.stopCh:
		return nil
	default:
		close(r.stopCh)
	}
	var firstErr error
	r.unlink()
	if r.conn != nil {
		_ = r.conn.SetReadDeadline(time.Unix(1, 0)) // the read loop ends
		if !unixsock.CloseWithin(r.conn, r.wg.Wait, receiverStopWait) {
			firstErr = fmt.Errorf("journald: %s is not closed yet, going on", r.path)
		}
	}
	// The sink is closed whatever the socket does: what it holds back would
	// be lost.
	if err := r.closeSink(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (r *Receiver) readLoop(ctx context.Context) {
	defer r.wg.Done()
	defer r.reader.Release()

	// Body: sized to MaxEventSize so an oversized JSON payload
	// still fits in one read; oversized datagrams get truncated by
	// the kernel and marshal-fail on parse, incrementing dropped.
	bodyBuf := make([]byte, journal.MaxEventSize)
	oobBuf := make([]byte, journal.SenderOOBSize)

	rawConn, err := r.conn.SyscallConn()
	if err != nil {
		return
	}

	failing := false
	for {
		select {
		case <-r.stopCh:
			return
		case <-ctx.Done():
			return
		default:
		}
		n, oobn, flags, recvErr := r.reader.Recv(rawConn, bodyBuf, oobBuf)
		if recvErr != nil {
			if unixsock.Ended(recvErr) {
				return // Stop
			}
			// The kernel had no memory, say. Ending here left a daemon
			// that ran on and recorded nothing.
			if !failing {
				failing = true
				fmt.Fprintf(os.Stderr, "slinit-journald: reading %s: %v; trying again\n", r.path, recvErr)
			}
			select {
			case <-r.stopCh:
				return
			case <-ctx.Done():
				return
			case <-time.After(journal.ReadRetryDelay):
			}
			continue
		}
		failing = false
		select {
		case <-r.stopCh: // which may have gone on without us
			journal.CloseSentFDs(oobBuf[:oobn], &r.closer)
			return
		default:
		}
		r.handle(bodyBuf[:n], oobBuf[:oobn], flags)
	}
}

// handleEvent parses, stamps, checks and stores one datagram with its
// ancillary data.
//
// The socket is 0666 and had no rate limit, so one local user could
// fill the journal as fast as it is written and vacuum would delete
// everyone's history to make room. Unprivileged senders get the limit
// /dev/log applies; root, which PID 1 relays as, is never limited.
func (r *Receiver) handleEvent(data, oob []byte) {
	defer journal.CloseSentFDs(oob, &r.closer)
	if len(data) == 0 {
		return
	}
	// An untrusted sender is rate-limited before its datagram is parsed:
	// parsing first made every datagram of a sender already over its
	// limit cost a full JSON decode (1.4 ms for a 420 KB one), so a local
	// user could keep a journald core busy with messages that were all
	// dropped anyway. The limit is per uid, and an untrusted event's uid
	// is the kernel's one stampFromSCM writes, so it is the same check.
	limited := false
	if uc := scmUcred(oob); uc != nil && !ucredTrusted(uc) {
		if !r.limit.Allow(uc.Uid, r.reportSuppressed) {
			r.dropped.Add(1)
			return
		}
		limited = true
	}
	evt, err := journal.UnmarshalEvent(data)
	if err != nil {
		r.dropped.Add(1)
		return
	}
	if !stampFromSCM(evt, oob) && !limited && !r.limit.Allow(uint32(evt.Uid), r.reportSuppressed) {
		r.dropped.Add(1)
		return
	}
	if err := evt.Validate(); err != nil {
		r.dropped.Add(1)
		return
	}
	if err := r.sink.Handle(evt); err != nil {
		r.dropped.Add(1)
		return
	}
	r.received.Add(1)
}

// scmUcred returns the SCM_CREDENTIALS in oob, or nil.
func scmUcred(oob []byte) *unix.Ucred {
	var ucred *unix.Ucred
	if cmsgs, err := unix.ParseSocketControlMessage(oob); err == nil {
		for _, cm := range cmsgs {
			if cm.Header.Level != unix.SOL_SOCKET || cm.Header.Type != unix.SCM_CREDENTIALS {
				continue
			}
			if len(cm.Data) < unix.SizeofUcred {
				continue
			}
			ucred = castUcred(cm.Data)
		}
	}
	return ucred
}

// ucredTrusted reports whether the sender is root or the daemon's own
// user, whose events keep a relayed identity (see stampFromSCM).
func ucredTrusted(uc *unix.Ucred) bool {
	return uc.Uid == 0 || int(uc.Uid) == os.Getuid()
}

// stampFromSCM overwrites the trusted metadata fields on evt using the
// SCM_CREDENTIALS ancillary buffer.
//
// The /proc snapshot fields (_comm, _exe, _cmdline) are refreshed from
// /proc/<pid>/ for external clients so stale rename-yourself games
// don't fool the log stream.
//
// One sender is not the author of what it sends: slinit relays kernel
// messages and syslog(3) messages, each with the identity it took from
// the kernel (none for the kernel, the syslog sender's from its own
// SCM_CREDENTIALS). Stamping the relay's credentials over that wrote
// _pid=1 _uid=0 _comm=slinit on every such entry on disk. So an event
// with a relayed transport keeps its identity when the socket says the
// sender is root or the daemon's own user, who could put any pid in
// SCM_CREDENTIALS anyway, so trusting them adds no forgery. Anyone else
// is stamped from the kernel as before, and may not claim a relayed
// transport: theirs becomes native.
//
// The socket is 0666, so "anyone else" is any local user, and nothing
// such a sender wrote may pass for the daemon's word: see
// stampUntrusted. A datagram without credentials (SO_PASSCRED makes the
// kernel always attach them) is treated the same way.
//
// It reports whether the sender was trusted.
func stampFromSCM(evt *journal.Event, oob []byte) bool {
	ucred := scmUcred(oob)
	trusted := ucred != nil && ucredTrusted(ucred)
	relayed := evt.Transport == journal.TransportKernel || evt.Transport == journal.TransportSyslog
	if relayed && trusted {
		return true
	}
	if !trusted {
		stampUntrusted(evt)
	}
	if ucred == nil {
		return false
	}
	evt.Pid = int(ucred.Pid)
	evt.Uid = int(ucred.Uid)
	evt.Gid = int(ucred.Gid)
	if evt.Pid > 0 {
		snapshotProc(evt)
		if journal.SenderGone(oob) { // the pid may be another's now
			evt.Comm, evt.Exe, evt.Cmdline = "", "", ""
		}
	}
	return trusted
}

// reportSuppressed stores the note that n events from uid were dropped
// by the rate limit, so the gap in the journal is visible.
func (r *Receiver) reportSuppressed(uid uint32, n int) {
	if err := r.sink.Handle(suppressedEvent(r.limit.Notice("events.sock", uid, n))); err != nil {
		r.dropped.Add(1)
	}
}

// suppressedEvent is the daemon's own warning that a rate limit left a gap.
func suppressedEvent(msg string) *journal.Event {
	evt := &journal.Event{
		Msg:              msg,
		Prio:             journal.PriorityWarning,
		SyslogIdentifier: "slinit-journald",
		Transport:        journal.TransportDriver,
		Pid:              os.Getpid(),
		Uid:              os.Getuid(),
		Gid:              os.Getgid(),
	}
	evt.Now()
	evt.BootID, evt.MachineID, evt.Hostname = journal.CachedIDs()
	return evt
}

// stampUntrusted replaces everything an unprivileged sender could forge
// with the receiver's own values: the trusted fields, its timestamps
// (an mts in the future would land in the persisted marker and hide the
// shutdown tail), the boot/machine IDs and hostname, the unit
// (_SLINIT_UNIT, which -u matches), the namespace (which daemon's
// journal an entry belongs to is the daemon's word, as systemd's
// namespaces are its sockets), and client fields named like trusted
// ones, which systemd's journald drops too.
func stampUntrusted(evt *journal.Event) {
	evt.StripTrusted()
	evt.Transport = journal.TransportNative
	evt.Unit = ""
	evt.Namespace = ""
	evt.Now()
	evt.BootID, evt.MachineID, evt.Hostname = journal.CachedIDs()
	for k := range evt.Fields {
		if strings.HasPrefix(k, "_") {
			delete(evt.Fields, k)
		}
	}
	dropReserved(evt)
}

// dropReserved removes the fields whose names slinit-journalctl prints its
// own values under, or reads as slinit's word (the process a line of a
// service comes from).
func dropReserved(evt *journal.Event) {
	for _, k := range []string{"UNIT", "TS_NSEC", "MTS_NSEC", "SLINIT_TARGET_PID"} {
		delete(evt.Fields, k)
	}
}

// snapshotProc reads /proc/<pid>/{comm,exe,cmdline} into the trusted
// _comm/_exe/_cmdline fields. Failures (process already gone, race
// with SIGKILL) leave the field empty rather than falling back to
// whatever the client claimed — trust the /proc snapshot or nothing,
// never the client's word.
//
// The fields are cleared first, which is the whole of that guarantee.
// Overwriting only on a successful read left the client's value in
// place whenever /proc was already gone, and a sender can arrange that
// simply by exiting right after emitting: a local user could then
// stamp any _comm/_exe they liked onto a log line. Clearing up front
// turns a forgeable field into a missing one.
//
// PID 1 sends most events, the output of all services, and its number is
// never another's: what was read of it holds for initSnapshotAge. A soft
// reboot can change it, seldom.
func snapshotProc(evt *journal.Event) {
	if evt.Pid != 1 {
		readProc(evt)
		return
	}
	now := time.Now()
	s := initSnapshot.Load()
	if s == nil || now.Sub(s.at) >= initSnapshotAge {
		readProc(evt)
		initSnapshot.Store(&procSnapshot{now, evt.Comm, evt.Exe, evt.Cmdline})
		return
	}
	evt.Comm, evt.Exe, evt.Cmdline = s.comm, s.exe, s.cmdline
}

// procSnapshot is what readProc read at a time.
type procSnapshot struct {
	at                 time.Time
	comm, exe, cmdline string
}

const initSnapshotAge = time.Second

var initSnapshot atomic.Pointer[procSnapshot]

// readProc is snapshotProc without what is remembered. Tests replace it.
var readProc = func(evt *journal.Event) {
	evt.Comm, evt.Exe, evt.Cmdline = "", "", ""

	pidStr := fmt.Sprintf("%d", evt.Pid)
	if b, err := os.ReadFile("/proc/" + pidStr + "/comm"); err == nil {
		evt.Comm = strings.TrimRight(string(b), "\n")
	}
	if link, err := os.Readlink("/proc/" + pidStr + "/exe"); err == nil {
		evt.Exe = link
	}
	if b, err := readMax("/proc/"+pidStr+"/cmdline", maxCmdline); err == nil {
		// cmdline is NUL-separated; join with space for display.
		evt.Cmdline = strings.TrimRight(strings.ReplaceAll(string(b), "\x00", " "), " ")
	}
}

// maxCmdline is how much of a sender's command line is kept. It can be
// megabytes long, and with one above journal.MaxEventSize the event was
// dropped, whatever the message.
const maxCmdline = 32 << 10

// readMax reads the first max bytes of the file at path.
func readMax(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, max))
}

// ---------- Stdout sink (debug / bootstrap) -----------------------------

// StdoutSink prints every received event as one JSON line to stdout.
// Used by `slinit-journald --dry-run` and as the default sink until 3b
// wires the JSONL file writer. Safe for concurrent use — Handle takes
// a pointer write which the runtime serializes at the OS layer.
type StdoutSink struct{}

// Handle marshals evt back to JSONL and writes it to os.Stdout. Errors
// from the write are surfaced so the receiver can bump its dropped
// counter (a broken pipe → parent process died → daemon should exit
// via SIGPIPE, which os.Stdout.Write propagates).
func (StdoutSink) Handle(evt *journal.Event) error {
	data, err := json.Marshal(evt)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(data, '\n'))
	return err
}

// Close is a no-op — os.Stdout is owned by the process.
func (StdoutSink) Close() error { return nil }
