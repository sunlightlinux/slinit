package journal

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// SocketPath is the Unix SOCK_DGRAM address at which slinit-journald
// (or any consumer) receives events. Kept under /run/slinit/ so the
// path is tmpfs — no crash-recovery issue with a stale socket file
// surviving reboot.
const SocketPath = "/run/slinit/events.sock"

// Emitter routes events to (a) an in-process ring buffer that's
// always available to control-socket queries, (b) a Unix DGRAM
// socket that slinit-journald (or any listener) receives, and (c) a
// set of live in-process subscribers (used by slinit-journalctl -f
// via the CmdJournalSubscribe control opcode). When no listener is
// bound to the socket, send fails with ECONNREFUSED and is silently
// dropped — this matches sd_journal's fail-open behavior and prevents
// journald crashes from blocking the daemon.
//
// The Emitter is safe for concurrent use. Slinit installs one
// process-wide instance via SetGlobal at PID-1 startup; any package
// (config, service, process, control) can then call the top-level
// Emit function without threading a *Emitter through APIs.
type Emitter struct {
	// buffer is the in-process fallback path. Always populated.
	buffer *EventBuffer

	// conn writes to /run/slinit/events.sock. When nil, only the
	// buffer path is taken. lazily-initialized on first Emit to
	// avoid a bind-time chicken-and-egg with the journald daemon.
	connMu sync.Mutex
	conn   *net.UnixConn

	// dialErr is the last dial's failure when it found no listener
	// (ENOENT, ECONNREFUSED); until dialRetryAt, connect returns it
	// without dialing again. Both under connMu.
	dialErr     error
	dialRetryAt time.Time
	// dialNoFile is errors.Is(dialErr, unix.ENOENT), kept so the
	// check inside the backoff does not unwrap the error per emit.
	dialNoFile bool

	// probedAt is when connect last checked, inside the backoff, for
	// the socket file a dial found missing. Under connMu.
	probedAt time.Time

	// pid, uid and gid are this process's identity, stamped on every
	// event it emits itself. Read once: they cannot change under the
	// emitter (PID 1 never changes its credentials, and a re-exec
	// starts with a new Emitter), and three system calls per event
	// were a fifth of an emit's cost.
	pid, uid, gid int

	// userInstance: see SetUserInstance.
	userInstance bool

	// socketPath is the target address. Configurable so tests can
	// point at a fixture socket without touching /run/slinit.
	socketPath string

	// dropped counts events that couldn't be sent (marshal error,
	// oversized, socket-write failure). Exported via Stats so ops
	// can detect a broken listener.
	dropped atomic.Uint64
	sent    atomic.Uint64

	// stalledSince is when (UnixNano) a send first waited out its
	// deadline since one last went through; 0 while sends go through.
	// Events are emitted with the scheduling lock held, and waiting out
	// the deadline on every one cost every state transition 10 ms for as
	// long as a stopped listener (slinit-journald stopped) stayed
	// stopped. A send waits as it always did while the listener has
	// taken something within emitStallWindow - it pauses to fsync or
	// rotate - and after that is one non-blocking attempt until one goes
	// through. The ring buffer keeps the events either way.
	stalledSince atomic.Int64

	// lines holds one token while a line of a service's output is sent. All
	// sends take turns on the socket, in no order: with many services writing more than
	// slinit-journald takes, a state event, emitted with the scheduling lock
	// held, waited behind all their lines, some for a second. Now at most
	// one line is before it, and the lines have their turns in order. It is
	// a channel so that a wait can end early (Hurry).
	lines chan struct{}

	// waiting holds one token while a send waits for room in the listener's
	// queue. The deadline of a write is the connection's: each send that
	// found the queue full set it anew for the one already waiting, and with
	// many of them that one waited for many times emitSendTimeout.
	waiting chan struct{}

	// missed counts the events that did not get through to a listener that
	// is there, until it is told (noteMissed), be it the next daemon: the ring
	// may not have kept them all for that one. notedAt is when (UnixNano)
	// the last note was.
	missed  atomic.Uint64
	notedAt atomic.Int64

	// Live in-process subscribers. Every Emit fans a *pointer* to the
	// event out to each subscriber's channel. When a channel is full
	// the emit path drops the event for that subscriber (never
	// blocks) — the counter tracks per-subscriber overrun so slow
	// readers surface in Stats() without stalling the daemon.
	subsMu sync.RWMutex
	subs   map[*subscription]struct{}
}

type subscription struct {
	ch      chan *Event
	dropped atomic.Uint64
}

// NewEmitter builds an emitter that pushes events into buf and
// attempts to write to socketPath. Neither is required — an emitter
// with nil buffer just publishes to the socket, and one with unbound
// socket path just fills the buffer. In practice slinit installs
// both, but tests may want one or the other.
func NewEmitter(buf *EventBuffer, socketPath string) *Emitter {
	if socketPath == "" {
		socketPath = SocketPath
	}
	return &Emitter{
		buffer:     buf,
		socketPath: socketPath,
		subs:       make(map[*subscription]struct{}),
		lines:      make(chan struct{}, 1),
		waiting:    make(chan struct{}, 1),
		pid:        os.Getpid(),
		uid:        os.Getuid(),
		gid:        os.Getgid(),
	}
}

// SetUserInstance marks every unit's events as a user instance's
// (Event.UserUnit). It is called before the first Emit.
func (e *Emitter) SetUserInstance(on bool) { e.userInstance = on }

// Emit publishes an event through both the in-process buffer and the
// Unix socket. Timestamps and daemon-injected metadata are stamped
// here; callers should NOT pre-populate _pid / _uid / _boot_id and
// friends — Emit will overwrite them with authoritative values.
//
// For slinit-internal callers (driver transport), Emit uses the
// current process's identity for _pid/_uid/_gid because there's no
// SO_PASSCRED ancillary data on an in-process publish. For external
// clients connecting to /run/slinit/events.sock, the server-side
// receiver derives the same metadata from SCM_CREDENTIALS ancillary
// data.
//
// Returns nil on success, or an error describing why publish failed.
// A non-nil return does NOT necessarily mean the event was fully
// lost — the buffer path may have succeeded even if the socket
// write did not.
func (e *Emitter) Emit(evt *Event) error { return e.EmitHurry(evt, nil) }

// EmitHurry is Emit for a sender that h may tell to hurry; nil never does.
func (e *Emitter) EmitHurry(evt *Event, h *Hurry) error {
	if evt == nil {
		return errors.New("journal: emit nil event")
	}

	// Stamp trusted metadata authoritatively; whatever the caller had
	// set is overwritten. Do this before Validate so validation
	// reflects the final on-wire form.
	e.stampTrusted(evt)

	// Populate timestamps if the caller didn't already (some paths
	// pre-Now to preserve original event time when re-emitting from
	// a buffer).
	// One clock reading serves the timestamp and connect's redial
	// backoff: reading it twice was a sixth of an emit while no
	// listener is bound.
	now := time.Now()
	if evt.Ts == 0 {
		evt.setTime(now)
	}
	// Default priority to Info if the caller left it at the zero
	// value AND didn't say "please, emerg". Distinguishing between
	// "didn't set" and "explicitly 0" requires a separate sentinel;
	// leaving 0 = emerg loses too many bug reports to be worthwhile,
	// so we treat 0 as info-by-default. Emerg callers can pass
	// PriorityEmergency explicitly and the receiver will trust it.
	// The trade-off is documented on Event.Prio.
	if evt.Prio == 0 {
		evt.Prio = PriorityInfo
	}

	// Bound the message before it reaches the ring. MaxMessageLen used
	// to be enforced only on /dev/log, so a service log line of any
	// size was kept in a buffer slot, then refused by MarshalJSONL after
	// a full marshal.
	evt.Msg = truncateMsg(evt.Msg, MaxMessageLen)
	fitEvent(evt)

	if err := evt.Validate(); err != nil {
		e.dropped.Add(1)
		return fmt.Errorf("journal: emit: %w", err)
	}

	// Fan out. Buffer first (never fails), then subscribers (never
	// blocks — full channel drops), then socket (best-effort).
	if e.buffer != nil {
		e.buffer.Push(evt)
	}
	e.fanoutSubs(evt)

	if err := e.publishToSocket(evt, now, h); err != nil {
		e.dropped.Add(1)
		// Socket-drop is expected when journald isn't running; don't
		// surface as a hard error unless the caller cares. But we do
		// return it so a caller that wants confirmation can check.
		return err
	}

	e.sent.Add(1)
	return nil
}

// fanoutSubs pushes evt to every live subscriber. Non-blocking: when
// a channel is full the event is skipped for that subscriber (dropped
// counter incremented). Uses RLock so multiple emits can fan out
// concurrently — the map is only written by Subscribe/Unsubscribe.
func (e *Emitter) fanoutSubs(evt *Event) {
	e.subsMu.RLock()
	defer e.subsMu.RUnlock()
	for s := range e.subs {
		select {
		case s.ch <- evt:
		default:
			s.dropped.Add(1)
		}
	}
}

// Subscribe registers a channel that receives every subsequent Emit.
// The returned channel is buffered with `bufferSize` slots; when the
// buffer fills, further events are silently dropped for this
// subscriber (each drop is counted internally). Zero or negative
// bufferSize is clamped to 64 — smaller than that risks storm loss
// during boot when hundreds of state transitions fire back-to-back.
//
// The returned cancel function unsubscribes and closes the channel;
// call it (typically deferred) when the subscriber is done. It is
// safe to call cancel more than once.
func (e *Emitter) Subscribe(bufferSize int) (<-chan *Event, func()) {
	if bufferSize <= 0 {
		bufferSize = 64
	}
	sub := &subscription{ch: make(chan *Event, bufferSize)}
	e.subsMu.Lock()
	e.subs[sub] = struct{}{}
	e.subsMu.Unlock()

	var cancelOnce sync.Once
	cancel := func() {
		cancelOnce.Do(func() {
			e.subsMu.Lock()
			delete(e.subs, sub)
			e.subsMu.Unlock()
			close(sub.ch)
		})
	}
	return sub.ch, cancel
}

// SubscriberCount returns the number of active subscribers. Diagnostic
// only — surfaced by tests and future stats reporting to detect
// stuck subscriptions.
func (e *Emitter) SubscriberCount() int {
	e.subsMu.RLock()
	defer e.subsMu.RUnlock()
	return len(e.subs)
}

// stampTrusted overwrites the daemon-injected fields on evt with the
// authoritative values for the current process context.
//
// Kernel-transport events are a special case: they originate in the
// kernel, not in a userspace process, so stamping slinit's own PID/
// UID/GID/Comm/Exe/Cmdline onto them would be a lie. Consumers seeing
// `_pid=1` on a kmsg event would reasonably conclude PID 1 emitted
// it — misleading. For TransportKernel we leave the userspace-
// identity fields at their zero values so renderers (which already
// omit empty fields) hide them.
func (e *Emitter) stampTrusted(evt *Event) {
	// Default Transport = driver for in-process emits. Callers that
	// know better (kmsg reader → kernel, stdout reader → stdout) set
	// it explicitly before calling Emit; we don't overwrite a
	// non-empty value. Resolved before the identity block so the
	// kernel-transport branch sees the caller's choice.
	if evt.Transport == "" {
		evt.Transport = TransportDriver
	}

	// Userspace identity: skip for kernel-origin events (see doc), and
	// for syslog ones, whose sender's pid/uid/gid the syslog reader took
	// from SCM_CREDENTIALS. Stamping ours would claim PID 1 wrote what
	// sudo did.
	if evt.Transport != TransportKernel && evt.Transport != TransportSyslog {
		evt.Pid = e.pid
		evt.Uid = e.uid
		evt.Gid = e.gid
	}

	evt.UserUnit = ""
	if e.userInstance {
		evt.UserUnit = evt.Unit
	}

	// Boot ID + machine ID + hostname always come from the cache
	// populated at InitIDs time. If InitIDs was never called, these
	// will panic — that's a programming error (main should always
	// Init before any Emit). Kernel events still carry them; they're
	// per-boot / per-host metadata, not per-process identity.
	evt.BootID, evt.MachineID, evt.Hostname = trustedIDs()
}

// emitSendTimeout is how long one send waits for the listener;
// emitStallWindow, how long the listener may take nothing before sends
// stop waiting for it.
const (
	emitSendTimeout = 10 * time.Millisecond
	emitStallWindow = 100 * time.Millisecond
)

// fitEvent cuts the message of an event whose encoding is larger than
// MaxEventSize: JSON writes some characters as six, and neither the socket
// nor a query of the ring takes such an event, so it was nowhere to be seen.
func fitEvent(evt *Event) {
	if len(evt.Msg) < MaxEventSize/12 {
		return // at most half of it, and the rest is small
	}
	// slinit-journald adds a little of its own before it stores the event.
	const limit = MaxEventSize - 16*1024
	for evt.Msg != "" {
		over := len(evt.appendJSON(nil)) - limit
		if over <= 0 {
			return
		}
		// Back from the end, by what each character takes: encoding it all
		// again after each guess cost 30 ms for one line of a service.
		var buf [16]byte
		cut := len(evt.Msg)
		for over > 0 && cut > 0 {
			_, size := utf8.DecodeLastRuneInString(evt.Msg[:cut])
			over -= len(appendJSONString(buf[:0], evt.Msg[cut-size:cut])) - 2
			cut -= size
		}
		evt.Msg = evt.Msg[:cut]
	}
}

// publishToSocket attempts to send the event as a JSONL datagram.
// Returns nil on success, an error on marshal failure or socket-write
// failure. A "no such file or directory" or "connection refused"
// error is normal (no listener bound) — the caller should treat it
// as a soft failure worth counting but not logging.
//
// now is the emit's clock reading, for connect's redial backoff.
func (e *Emitter) publishToSocket(evt *Event, now time.Time, h *Hurry) error {
	err := e.deliver(evt, now, h)
	switch {
	case err == nil:
		if e.missed.Load() != 0 {
			e.noteMissed(now)
		}
	case errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, unix.EAGAIN),
		errors.Is(err, unix.ENOBUFS), errors.Is(err, unix.EMSGSIZE):
		// The last two are for long messages: the kernel wants most of a
		// datagram in one piece of memory and may have none that large, or
		// the send buffer could not be grown.
		e.missed.Add(1)
	}
	return err
}

// missedNoteInterval is how often at most noteMissed writes a note.
const missedNoteInterval = time.Second

// noteMissed logs how many events did not get through to slinit-journald,
// once one does again: nothing in the journal said so. They may be there all the
// same, if it has read the ring since. One attempt that does not wait;
// failing that, after a later event.
func (e *Emitter) noteMissed(now time.Time) {
	last := e.notedAt.Load()
	since := now.UnixNano() - last // far below zero once the clock was set back
	// now is from when the emit began, so a little less than last is an
	// emit that overlapped the one that wrote the note.
	if max(since, -since) < int64(missedNoteInterval) || !e.notedAt.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	e.connMu.Lock()
	conn := e.conn
	e.connMu.Unlock()
	n := e.missed.Swap(0)
	if conn == nil || n == 0 {
		return
	}
	note := &Event{
		Prio: PriorityWarning,
		Msg:  fmt.Sprintf("%d events did not get through to slinit-journald in time; it stores those still in slinit's memory when it starts", n),
	}
	e.stampTrusted(note)
	note.Now()
	if sendNoWait(conn, note.appendJSON(nil)) != nil {
		e.missed.Add(n)
		return
	}
	if e.buffer != nil {
		e.buffer.Push(note)
	}
	e.fanoutSubs(note)
}

// deliver sends evt to the listener, dialing it if need be.
func (e *Emitter) deliver(evt *Event, now time.Time, h *Hurry) error {
	if h.hurrying() {
		return e.deliverHurry(evt, h)
	}
	conn, err := e.connectAt(now)
	if err != nil {
		return err
	}
	if err = e.send(conn, evt, h); !listenerGone(err) {
		return err
	}
	// The listener's socket is gone. When slinit-journald restarts it binds
	// a new one at the same path, which this connection will never reach:
	// every later event failed until PID 1 restarted. The new one may be
	// there already, so this event is sent again, once.
	e.resetConn(conn)
	if conn, err = e.connectAt(now); err != nil {
		// Nobody yet. The next emit dials again, backoff or not: a
		// restart is short.
		e.ExpectListener()
		return err
	}
	if err = e.send(conn, evt, h); listenerGone(err) {
		e.resetConn(conn)
	}
	return err
}

// deliverHurry is deliver for a sender told to hurry: it does not dial. One or
// two dials for each of thousands of lines, with a listener that is there but
// takes nothing, added up to most of a second. The next event of anybody else
// dials.
func (e *Emitter) deliverHurry(evt *Event, h *Hurry) error {
	e.connMu.Lock()
	conn := e.conn
	e.connMu.Unlock()
	if conn == nil {
		return unix.ENOTCONN
	}
	err := e.send(conn, evt, h)
	if listenerGone(err) {
		e.resetConn(conn)
	}
	return err
}

// listenerGone reports whether a send failed because nobody has the
// connection's other end any more, or because another emit found that out
// first and closed it (resetConn).
func listenerGone(err error) bool {
	return errors.Is(err, net.ErrClosed) || errors.Is(err, unix.ECONNREFUSED) || errors.Is(err, unix.ENOTCONN) ||
		errors.Is(err, unix.ECONNRESET) || // closed with events it had not read
		errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EPIPE)
}

// send writes evt to conn as one datagram.
func (e *Emitter) send(conn *net.UnixConn, evt *Event, h *Hurry) (err error) {
	// Marshal only once there is somewhere to send it, into a pooled
	// buffer: the write copies it into the socket.
	bp := sendBufPool.Get().(*[]byte)
	data := evt.appendJSON((*bp)[:0])
	defer func() {
		if cap(data) <= maxPooledSendBuf {
			*bp = data[:0]
			sendBufPool.Put(bp)
		}
	}()
	if len(data) > MaxEventSize {
		return ErrEventTooLarge
	}

	if evt.Transport == TransportStdout {
		if h.hurrying() {
			return e.sendHurry(conn, data, h)
		}
		select {
		case e.lines <- struct{}{}:
			defer func() { <-e.lines }()
		case <-h.begun():
			return e.sendHurry(conn, data, h)
		}
	}

	// One datagram per event. UDP-like semantics: the receiver either
	// gets the whole packet or nothing, no partial writes to worry
	// about.
	now := time.Now()
	deadline := now.Add(emitSendTimeout)
	if since := e.stalledSince.Load(); since != 0 {
		if end := time.Unix(0, since).Add(emitStallWindow); end.Before(deadline) {
			deadline = end
		}
	}
	err = sendNoWait(conn, data)
	if errors.Is(err, unix.EAGAIN) && deadline.After(now) {
		err = e.sendBy(conn, data, deadline)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			e.stalledSince.CompareAndSwap(0, now.UnixNano())
		}
	}
	if err == nil {
		e.stalledSince.Store(0)
	}
	return err
}

// sendBy waits for room in the listener's queue until deadline, so a stuck
// listener can't block emit-side callers indefinitely.
func (e *Emitter) sendBy(conn *net.UnixConn, data []byte, deadline time.Time) error {
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case e.waiting <- struct{}{}:
		defer func() { <-e.waiting }()
	case <-t.C:
		return os.ErrDeadlineExceeded
	}
	_ = conn.SetWriteDeadline(deadline)
	_, err := conn.Write(data)
	return err
}

// sendHurry sends a line without a turn, once h has begun. While the
// listener's queue is full it tries again until the time of h is up; after
// that, or with a listener that has stalled (stalledSince), just once.
func (e *Emitter) sendHurry(conn *net.UnixConn, data []byte, h *Hurry) error {
	for {
		err := sendNoWait(conn, data)
		if err == nil {
			e.stalledSince.Store(0)
		}
		now, since := time.Now(), e.stalledSince.Load()
		if !errors.Is(err, unix.EAGAIN) || !now.Before(h.until) ||
			since != 0 && now.UnixNano()-since >= int64(emitStallWindow) {
			return err
		}
		time.Sleep(hurryRetry)
	}
}

// ExpectListener ends the wait after a dial that found no listener: the
// next emit dials at once.
func (e *Emitter) ExpectListener() {
	e.connMu.Lock()
	e.dialErr = nil
	e.connMu.Unlock()
}

// sendNoWait makes one non-blocking attempt to send data on conn. A
// deadline cannot do it: one already past fails the write without trying
// it. Control runs the write without consulting the deadline, or waiting
// for the socket, and leaves the deadline alone for a concurrent send.
func sendNoWait(conn *net.UnixConn, data []byte) error {
	rc, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var werr error
	if err := rc.Control(func(fd uintptr) {
		_, werr = unix.Write(int(fd), data)
	}); err != nil {
		return err
	}
	return werr
}

// emitRedialBackoff is how long connect waits after a dial found no
// listener before dialing again. Emit runs on every state transition,
// and on a system without slinit-journald a dial per event cost some 20
// times the ring push itself; the ring keeps the events meanwhile.
const emitRedialBackoff = time.Second

// emitProbeInterval is how often, inside the backoff, connect checks
// whether the socket file a dial found missing has appeared. Checking
// on every emit cost an access(2) per state transition on a system
// without slinit-journald.
const emitProbeInterval = 50 * time.Millisecond

// connect returns the cached socket connection, dialing on first use
// and after ECONNREFUSED / ENOENT (journald not yet up, or was
// restarted), at most once per emitRedialBackoff while the dial keeps
// failing. We keep the conn open across calls to avoid the per-emit
// connect cost on a high-traffic system.
func (e *Emitter) connect() (*net.UnixConn, error) {
	return e.connectAt(time.Now())
}

// connectAt is connect with the current time supplied by the caller.
func (e *Emitter) connectAt(now time.Time) (*net.UnixConn, error) {
	e.connMu.Lock()
	defer e.connMu.Unlock()

	if e.conn != nil {
		return e.conn, nil
	}
	if e.dialErr != nil && now.Before(e.dialRetryAt) {
		// Inside the backoff, but a socket file that has appeared is
		// slinit-journald having just bound it: dial at once, or the
		// events between its backlog replay and our next dial would
		// never reach its disk. Checking costs a syscall, not a dial,
		// and is done at most once per emitProbeInterval.
		if !e.dialNoFile || now.Sub(e.probedAt) < emitProbeInterval {
			return nil, e.dialErr
		}
		e.probedAt = now
		if unix.Access(e.socketPath, unix.F_OK) != nil {
			return nil, e.dialErr
		}
	}

	addr := &net.UnixAddr{Name: e.socketPath, Net: "unixgram"}
	// DialUnix on unixgram takes a nil laddr — the kernel assigns an
	// autobind address for our end.
	conn, err := net.DialUnix("unixgram", nil, addr)
	if err != nil {
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ECONNREFUSED) {
			e.dialErr, e.dialRetryAt, e.probedAt = err, now.Add(emitRedialBackoff), now
			e.dialNoFile = errors.Is(err, unix.ENOENT)
		}
		return nil, err
	}
	growSendBuffer(conn)
	e.dialErr = nil
	e.conn = conn
	return conn, nil
}

// growSendBuffer makes room for the largest event: a datagram has to fit the
// send buffer, which by default holds 208 KB. Root may go past
// net.core.wmem_max, unless it is that of a user namespace; anyone else gets
// what that allows.
func growSendBuffer(conn *net.UnixConn) {
	forced := false
	if rc, err := conn.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) {
			forced = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_SNDBUFFORCE, MaxEventSize) == nil
		})
	}
	if !forced {
		_ = conn.SetWriteBuffer(MaxEventSize)
	}
}

// resetConn drops the cached socket, forcing the next Emit to dial
// again. Called when a send finds the listener gone (it died, or was
// restarted). conn is the connection that failed: one a concurrent emit
// has already dialed in its place is left alone.
func (e *Emitter) resetConn(conn *net.UnixConn) {
	e.connMu.Lock()
	if e.conn != nil && e.conn == conn {
		_ = e.conn.Close()
		e.conn = nil
	}
	e.connMu.Unlock()
}

// Stats returns cumulative counts of successfully-sent and dropped
// events. Not authoritative for observability of buffer overrun
// (that's EventBuffer.Seq); this only tracks the socket path.
func (e *Emitter) Stats() (sent, dropped uint64) {
	return e.sent.Load(), e.dropped.Load()
}

// Close releases the cached socket connection. Safe to call
// multiple times.
func (e *Emitter) Close() error {
	e.connMu.Lock()
	defer e.connMu.Unlock()
	if e.conn != nil {
		err := e.conn.Close()
		e.conn = nil
		return err
	}
	return nil
}

// ---------- process-wide singleton --------------------------------------

// Slinit runs a single Emitter for the whole process. Rather than
// thread *Emitter through every callsite that wants to publish an
// event (pkg/config, pkg/service, pkg/process, pkg/control all
// have reasons to emit), we install a package-level default that
// SetGlobal populates at startup.
//
// Packages that don't set a global still work — Emit falls back to a
// no-op that returns nil silently. This preserves testability: a
// test can leave the global unset and just verify the code doesn't
// crash on emit calls.
var (
	globalMu sync.RWMutex
	global   *Emitter
)

// SetGlobal installs the process-wide default emitter. Typically
// called once at slinit startup after InitIDs. Passing nil clears
// the global (used by tests).
func SetGlobal(e *Emitter) {
	globalMu.Lock()
	global = e
	globalMu.Unlock()
}

// Emit publishes an event via the process-wide default emitter. If no
// global emitter has been set, the call is silently ignored so
// package code (pkg/service, pkg/config) can emit without worrying
// about init ordering.
//
// Errors from the underlying Emit are dropped here to keep call
// sites simple; use the Emitter method form when the caller cares
// about the outcome.
func Emit(evt *Event) { EmitHurry(evt, nil) }

// EmitHurry is Emit for a sender that h may tell to hurry; nil never does.
func EmitHurry(evt *Event, h *Hurry) {
	globalMu.RLock()
	e := global
	globalMu.RUnlock()
	if e == nil {
		return
	}
	_ = e.EmitHurry(evt, h)
}

// Enabled reports whether a process-wide emitter is installed, so a
// caller can skip building an event Emit would discard.
func Enabled() bool {
	globalMu.RLock()
	defer globalMu.RUnlock()
	return global != nil
}

// Buffer exposes the emitter's in-process ring buffer so external
// consumers (control-socket handlers replying to slinit-journalctl
// queries) can Query without threading the emitter through APIs. May
// be nil when the emitter was constructed without a buffer.
func (e *Emitter) Buffer() *EventBuffer { return e.buffer }

// GlobalBuffer returns the process-wide emitter's ring buffer, or
// nil when SetGlobal has not been called or the emitter has no
// buffer. Callers (pkg/control) use this to answer JournalQuery
// requests without an import cycle back to cmd/slinit/main.go.
func GlobalBuffer() *EventBuffer {
	globalMu.RLock()
	defer globalMu.RUnlock()
	if global == nil {
		return nil
	}
	return global.buffer
}

// GlobalExpectListener is ExpectListener on the process-wide emitter.
// slinit-journald binds its socket and then asks for the ring: called
// before the ring is read, it makes every event that is not in the answer
// go to that socket.
func GlobalExpectListener() {
	globalMu.RLock()
	e := global
	globalMu.RUnlock()
	if e != nil {
		e.ExpectListener()
	}
}

// GlobalSubscribe registers a follower against the process-wide
// emitter, returning the receive channel and the unsubscribe
// function. When no global emitter is installed (tests, embedded
// mode) the returned channel is nil and cancel is a no-op — callers
// should check the channel for nil before selecting on it.
func GlobalSubscribe(bufferSize int) (<-chan *Event, func()) {
	globalMu.RLock()
	e := global
	globalMu.RUnlock()
	if e == nil {
		return nil, func() {}
	}
	return e.Subscribe(bufferSize)
}
