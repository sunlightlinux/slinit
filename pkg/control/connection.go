package control

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/statefile"
	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/persist"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/rusage"
	"github.com/sunlightlinux/slinit/pkg/service"
)

var errConnClosed = errors.New("connection closed")

// replyPool provides reusable byte buffers for small reply packets.
// Most control replies are 4-16 bytes; cap=64 covers all common cases.
var replyPool = sync.Pool{
	New: func() interface{} {
		b := make([]byte, 0, 64)
		return &b
	},
}

// getReplyBuf returns a pooled buffer reset to the requested length.
func getReplyBuf(n int) []byte {
	bp := replyPool.Get().(*[]byte)
	b := *bp
	if cap(b) >= n {
		return b[:n]
	}
	// Rare: requested size exceeds pool cap, allocate fresh
	return make([]byte, n)
}

// putReplyBuf returns a buffer to the pool if it fits.
func putReplyBuf(b []byte) {
	if cap(b) <= 64 {
		replyPool.Put(&b)
	}
}

// Connection represents a single control client connection.
// It implements service.ServiceListener and service.EnvListener to receive
// push notifications about service state changes and environment changes.
type Connection struct {
	server     *Server
	conn       net.Conn
	handles    map[uint32]service.Service
	revHandles map[service.Service]uint32 // reverse map for O(1) service→handle lookup
	nextHandle uint32
	listenEnv  bool       // true if client subscribed to env events
	writeMu    sync.Mutex // serializes all writes to conn
	closeOnce  sync.Once
	closed     bool

	// peerAuthorized is set at construction time from SO_PEERCRED.
	// True iff the connecting client has UID 0 (root) or matches the
	// daemon's own UID (the typical case for --user mode where the
	// socket lives under the user's runtime dir).
	// The 0600 socket mode already restricts access at the FS layer;
	// this is defense-in-depth against perm/race mistakes and against
	// fds passed in by less trustworthy parents.
	peerAuthorized bool

	// handlesMu guards handles and revHandles. ServiceEvent reads them
	// from whatever goroutine drives the state machine, close() may run
	// from Server.Stop, and another connection's reload swaps a
	// replaced service in them (swapService), so every access locks.
	// Never hold it across AddListener/RemoveListener or a write: the
	// state machine calls ServiceEvent with its own locks held.
	handlesMu sync.RWMutex
	// restartHeld is set while this client is between the stop and the
	// start of a restart (a stop with StopFlagRestarting); see
	// holdRestart. One per connection: any start ends it, as does the
	// connection closing. How long it may keep a container with nothing
	// active from exiting is the event loop's to bound (checkInactive).
	restartMu     sync.Mutex
	restartHeld   bool
	restartClosed bool
	// restartSvc is the service the daemon restarts for this client,
	// whose start request is then only a question about that restart;
	// restartGen is RestartService's.
	restartSvc service.Service
	restartGen uint64
	// closing is set, under handlesMu, when close() starts. After it,
	// nothing subscribes this connection to a service again: close()
	// has taken its snapshot of the services to unsubscribe from, so a
	// listener added later would outlive the connection.
	closing bool
	// ended is closed once closing is set: the handles no longer count.
	ended chan struct{}

	// Events waiting to be written (eventqueue.go).
	evMu       sync.Mutex
	evBuf      []byte // framed packets, oldest first
	evFlushing bool   // a flushEvents goroutine is running
	evDead     bool   // nothing more is queued: the connection is closed
	evSpare    []byte // the last buffer written, for reuse; under writeMu
	// writesEnd is when the last write to the client must be over, once
	// the connection is closing (limitWrites).
	writesEnd atomic.Pointer[time.Time]
}

func newConnection(server *Server, conn net.Conn) *Connection {
	c := &Connection{
		server:     server,
		conn:       conn,
		handles:    make(map[uint32]service.Service, 8),
		revHandles: make(map[service.Service]uint32, 8),
		nextHandle: 1,
		ended:      make(chan struct{}),
	}
	if uid, ok := peerUID(conn); ok {
		ownUID := uint32(os.Getuid())
		c.peerAuthorized = (uid == 0 || uid == ownUID)
	}
	// If peerUID failed (non-Unix conn / kernel didn't return creds),
	// peerAuthorized stays false → all commands rejected. This is the
	// safe default; the only legitimate non-Unix path is unit tests
	// (net.Pipe) which exercise dispatch directly without going through
	// this constructor.
	return c
}

// writePacket writes a packet to the connection, protected by writeMu.
//
// A 5-second write deadline is armed on the underlying conn before
// each write so a slow-reader client (client stopped calling recv but
// hasn't closed its end — kernel socket buffer fills up) cannot wedge
// the state-machine goroutine that's firing a listener callback. Hangup
// is a distinct case: conn.Write returns EPIPE/ECONNRESET immediately,
// so this only kicks in for genuine backpressure. On timeout we mark
// the connection closed under writeMu so every subsequent writePacket
// from any goroutine short-circuits on c.closed instead of stacking
// another 5-second wedge; the serve() loop notices via ctx.Done or
// its next ReadPacket returning error and tears the connection down.
//
// 5s is deliberately generous — a healthy slinit-journalctl or event
// subscriber drains well within milliseconds even under a boot storm;
// only a wedged client hits this budget. `var` (not const) so tests
// can shorten it without dragging their runtime up to the timeout.
var writeDeadline = 5 * time.Second

func (c *Connection) writePacket(pktType uint8, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.drainEventsLocked(); err != nil {
		return err
	}
	if len(payload) > MaxPayloadSize {
		// Refused before a byte is out: the stream is whole, and the
		// client gets the reason, not a closed connection.
		payload = fmt.Appendf(nil, "the reply, %d bytes, is larger than one may be (%d)", len(payload), MaxPayloadSize)
		pktType = RplyNAK
	}
	c.armWriteDeadline()
	err := WritePacket(c.conn, pktType, payload)
	if err != nil {
		// A slow-reader timeout, or any failed write: part of a packet
		// may have gone out, so the stream can no longer be framed.
		// Mark closed so the state machine's next event on this
		// connection returns at once, and close the socket so serve()'s
		// read fails and c.close() unregisters the listeners. Marking
		// alone left the socket open: serve() only treats a read
		// timeout as idleness, so a client that resumed reading (a
		// `journalctl -f | less` scrolled back for a few seconds) got a
		// truncated packet and then waited for ever without an EOF.
		// Close does not block, so it is safe under writeMu and from a
		// state-machine callback.
		c.closed = true
		_ = c.conn.Close()
	}
	return err
}

// writeChunk bounds one write of writePackets, each with its own
// writeDeadline, as one packet's write had.
const writeChunk = 64 << 10

// writePackets writes buf, a run of packets framed by appendPacket, as
// writePacket writes one: under one hold of writeMu, so no other
// packet lands between them, and closing the connection on any failed
// write. It writes in chunks of at most writeChunk, each with a fresh
// writeDeadline, so a client reading a long reply gets the time per
// chunk that it used to get per packet.
func (c *Connection) writePackets(buf []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.drainEventsLocked(); err != nil {
		return err
	}
	return c.writeFramedLocked(buf)
}

// writeFramedLocked is writePackets' writing. Caller holds writeMu and
// has seen the connection open.
func (c *Connection) writeFramedLocked(buf []byte) error {
	for len(buf) > 0 {
		chunk := buf[:min(len(buf), writeChunk)]
		c.armWriteDeadline()
		if _, err := c.conn.Write(chunk); err != nil {
			// As in writePacket: the stream can no longer be framed.
			c.closed = true
			_ = c.conn.Close()
			return err
		}
		buf = buf[len(chunk):]
	}
	return nil
}

// armWriteDeadline gives the write that follows writeDeadline, or what
// is left of limitWrites' time. Caller holds writeMu.
func (c *Connection) armWriteDeadline() {
	tc, ok := c.conn.(interface{ SetWriteDeadline(time.Time) error })
	if !ok {
		return
	}
	_ = tc.SetWriteDeadline(time.Now().Add(writeDeadline))
	// Looked at after the line above: limitWrites stores its deadline
	// and then sets it, so whichever of the two comes last sets that one.
	if by := c.writesEnd.Load(); by != nil {
		_ = tc.SetWriteDeadline(*by)
	}
}

// limitWrites gives everything still to be written to the client, a
// write in progress included, one writeDeadline in all. Each chunk had
// its own, so a client that reads slowly could hold close() for as many
// of them as were queued. The first call counts.
func (c *Connection) limitWrites() {
	by := time.Now().Add(writeDeadline)
	if !c.writesEnd.CompareAndSwap(nil, &by) {
		return
	}
	if tc, ok := c.conn.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = tc.SetWriteDeadline(by)
	}
}

func (c *Connection) close() {
	c.closeOnce.Do(func() {
		c.limitWrites() // before writeMu, which a write may hold
		c.writeMu.Lock()
		// What happened before the close still goes out, as it did when
		// the event's own goroutine wrote it.
		_ = c.drainEventsLocked()
		c.closed = true
		c.writeMu.Unlock()
		// Unregister as listener from all unique services using revHandles
		// (revHandles has one entry per unique service, no dedup needed)
		c.handlesMu.Lock()
		c.closing = true
		listenEnv := c.listenEnv
		svcs := make([]service.Service, 0, len(c.revHandles))
		for svc := range c.revHandles {
			svcs = append(svcs, svc)
		}
		c.handlesMu.Unlock()
		if c.ended != nil {
			close(c.ended)
		}
		for _, svc := range svcs {
			svc.Record().RemoveListener(c)
		}
		// A client that went away between the halves of a restart will
		// not send the start; and none may begin once this has run.
		c.restartMu.Lock()
		c.restartClosed = true
		c.restartMu.Unlock()
		c.releaseRestart()
		// Unregister env listener
		if listenEnv {
			c.server.services.RemoveEnvListener(c)
		}
		c.conn.Close()
	})
}

func (c *Connection) allocHandle(svc service.Service) (uint32, bool) {
	c.handlesMu.Lock()
	// O(1) check if this service already has a handle
	if h, ok := c.revHandles[svc]; ok {
		c.handlesMu.Unlock()
		return h, true
	}
	h := c.nextHandle
	c.nextHandle++
	c.handles[h] = svc
	c.revHandles[svc] = h
	closing := c.closing
	c.handlesMu.Unlock()

	// The service was looked up before the handle went in, and an unload
	// from another client may have removed it since. Unload checks for
	// other clients' handles and removes the service under the graph
	// lock, so looking again under it after inserting settles the race:
	// either unload saw this handle and refused, or the service is gone
	// here and the handle is taken back.
	var present bool
	c.server.services.WithGraphLock(func() {
		present = c.server.services.FindService(svc.Name(), true) == svc
	})
	if !present {
		c.handlesMu.Lock()
		if c.handles[h] == svc {
			delete(c.handles, h)
		}
		if c.revHandles[svc] == h {
			delete(c.revHandles, svc)
		}
		c.handlesMu.Unlock()
		return 0, false
	}

	// Auto-subscribe as listener for service events
	if !closing {
		c.subscribe(svc)
	}
	return h, true
}

func (c *Connection) getService(handle uint32) service.Service {
	c.handlesMu.RLock()
	defer c.handlesMu.RUnlock()
	return c.handles[handle]
}

// swapService points every handle this connection holds for old at
// new, and moves its subscription with them. A reload that changes a
// service's type replaces the object in the set; a handle left on the
// old one would act on a service no longer in the set and never see
// another event.
func (c *Connection) swapService(old, new service.Service) {
	c.handlesMu.Lock()
	h, held := c.revHandles[old]
	held = held && !c.closing
	if held {
		for hh, s := range c.handles {
			if s == old {
				c.handles[hh] = new
			}
		}
		delete(c.revHandles, old)
		c.revHandles[new] = h
	}
	c.handlesMu.Unlock()
	if held {
		old.Record().RemoveListener(c)
		c.subscribe(new)
	}
}

// subscribe adds c as a listener of svc. close() may run between the
// caller's check of c.closing and this call and take its snapshot of the
// services to unsubscribe from without svc; so look again after adding,
// and undo the subscription if close() has started.
func (c *Connection) subscribe(svc service.Service) {
	svc.Record().AddListener(c)
	if c.isClosing() {
		svc.Record().RemoveListener(c)
	}
}

// isClosing reports whether close() has started.
func (c *Connection) isClosing() bool {
	c.handlesMu.RLock()
	defer c.handlesMu.RUnlock()
	return c.closing
}

// findHandle returns the handle for a given service, or 0 and false if not found.
func (c *Connection) findHandle(svc service.Service) (uint32, bool) {
	c.handlesMu.RLock()
	h, ok := c.revHandles[svc]
	c.handlesMu.RUnlock()
	return h, ok
}

// ServiceEvent implements service.ServiceListener.
// Called from service state machine goroutines when state changes occur.
func (c *Connection) ServiceEvent(svc service.Service, event service.ServiceEvent) {
	handle, ok := c.findHandle(svc)
	if !ok {
		return
	}
	// Send v5 event first, then v4 for backwards compatibility. Both
	// go out in one write.
	buf := make([]byte, 0, 2*3+19+17)
	buf = appendPacket(buf, InfoServiceEvent5, EncodeServiceEvent5(handle, uint8(event), svc))
	buf = appendPacket(buf, InfoServiceEvent, EncodeServiceEvent(handle, uint8(event), svc))
	c.queueEvent(buf)
}

// EnvEvent implements service.EnvListener.
// Called when the global environment changes.
func (c *Connection) EnvEvent(varString string, override bool) {
	var buf bytes.Buffer
	if WritePacket(&buf, InfoEnvEvent, EncodeEnvEvent(varString, override)) != nil {
		// Too long for a packet. It used to fail in writePacket, which
		// closes the connection.
		c.abandon()
		return
	}
	c.queueEvent(buf.Bytes())
}

// readIdleTimeout is how long serve waits for a packet before looking
// at the server's context again. A variable for tests.
var readIdleTimeout = 30 * time.Second

// countingReader counts the bytes read through it, so serve can tell a
// timeout between packets from one in the middle of a packet. When the
// first bytes of a packet arrive it calls started, so the rest of the
// packet gets a deadline of its own: the idle one may run out between
// the header read and the payload read with the payload already
// buffered, and Go's poller then reports a timeout without reading.
type countingReader struct {
	r       io.Reader
	n       int
	started func()
}

func (cr *countingReader) Read(p []byte) (int, error) {
	n, err := cr.r.Read(p)
	if cr.n == 0 && n > 0 && cr.started != nil {
		cr.started()
	}
	cr.n += n
	return n, err
}

func (c *Connection) serve() {
	defer c.close()
	c.serveRequests()
}

// serveRequests reads and carries out the client's commands until the
// connection ends. A panic here is PID 1's crash, as on any goroutine:
// the peer is root and a handler changes the service set in several
// steps (a reload moves every connection's handles, then runs the
// queues), so there is no carrying on from the middle of one. The guard
// is deferred here, beneath close(): a handler that panicked holding
// writeMu would otherwise stop the unwinding in close(), for ever, on
// its way to the crash path.
func (c *Connection) serveRequests() {
	defer crashguard.Guard("a control connection")

	for {
		select {
		case <-c.server.ctx.Done():
			return
		default:
		}

		// Set a read deadline so we periodically re-check ctx.Done
		// instead of blocking indefinitely on a dead connection.
		cr := countingReader{r: c.conn}
		if tc, ok := c.conn.(interface{ SetReadDeadline(time.Time) error }); ok {
			tc.SetReadDeadline(time.Now().Add(readIdleTimeout))
			// A client stalled inside a packet for a whole timeout is
			// still dropped below; one whose packet straddled the idle
			// deadline is not.
			cr.started = func() { tc.SetReadDeadline(time.Now().Add(readIdleTimeout)) }
		}
		cmd, payload, err := ReadPacket(&cr)
		if err != nil {
			// A timeout between packets is idleness: loop back to check
			// ctx. A timeout after part of a packet was read is not —
			// the bytes consumed are gone, and carrying on would parse
			// the rest of that packet as a new one (a wall-notice
			// payload holding a shutdown command would run it). The
			// stream can no longer be framed, so the connection ends.
			if netErr, ok := err.(net.Error); ok && netErr.Timeout() && cr.n == 0 {
				continue
			}
			if err != io.EOF {
				c.server.logger.Debug("Control connection read error: %v", err)
			}
			return
		}

		if err := c.dispatch(cmd, payload); err != nil {
			c.server.logger.Debug("Control command dispatch error: %v", err)
			return
		}
	}
}

func (c *Connection) dispatch(cmd uint8, payload []byte) error {
	// Defense-in-depth: even though the control socket is mode 0600, an
	// unauthorized peer (different UID, kernel without SO_PEERCRED, or a
	// non-Unix fd passed via --use-passed-cfd from a less trusted parent)
	// must not be able to issue commands. The socket file mode is the
	// primary boundary; this check exists so a perm/race mistake doesn't
	// hand a non-root user the ability to shut down the system.
	if !c.peerAuthorized {
		return c.writePacket(RplyBadReq, nil)
	}
	switch cmd {
	case CmdQueryVersion:
		return c.handleQueryVersion()
	case CmdFindService:
		return c.handleFindService(payload)
	case CmdLoadService:
		return c.handleLoadService(payload)
	case CmdStartService:
		return c.handleStartService(payload)
	case CmdWakeService:
		return c.handleWakeService(payload)
	case CmdStopService:
		return c.handleStopService(payload)
	case CmdReleaseService:
		return c.handleReleaseService(payload)
	case CmdListServices:
		return c.handleListServices()
	case CmdBootTime:
		return c.handleBootTime()
	case CmdCatLog:
		return c.handleCatLog(payload)
	case CmdServiceStatus:
		return c.handleServiceStatus(payload)
	case CmdShutdown:
		return c.handleShutdown(payload)
	case CmdCloseHandle:
		return c.handleCloseHandle(payload)
	case CmdSetTrigger:
		return c.handleSetTrigger(payload)
	case CmdSignal:
		return c.handleSignal(payload, false)
	case CmdSignalMain:
		return c.handleSignal(payload, true)
	case CmdUnpinService:
		return c.handleUnpinService(payload)
	case CmdReloadService:
		return c.handleReloadService(payload)
	case CmdReloadAll:
		return c.handleReloadAll()
	case CmdStartAll:
		return c.handleStartAll()
	case CmdReloadSignal:
		return c.handleReloadSignal(payload)
	case CmdUnloadService:
		return c.handleUnloadService(payload)
	case CmdSetEnv:
		return c.handleSetEnv(payload)
	case CmdGetAllEnv:
		return c.handleGetAllEnv(payload)
	case CmdResetEnv:
		return c.handleResetEnv(payload)
	case CmdAddDep:
		return c.handleAddDep(payload)
	case CmdRmDep:
		return c.handleRmDep(payload, false)
	case CmdRmDepV7:
		return c.handleRmDep(payload, true)
	case CmdEnableService:
		return c.handleEnableService(payload, false)
	case CmdEnableServiceV7:
		return c.handleEnableService(payload, true)
	case CmdDisableService:
		return c.handleDisableService(payload, false)
	case CmdDisableServiceV7:
		return c.handleDisableService(payload, true)
	case CmdQueryServiceLoadDir:
		return c.handleQueryServiceLoadDir(payload)
	case CmdQueryServiceName:
		return c.handleQueryServiceName(payload)
	case CmdQueryServiceDscDir:
		return c.handleQueryServiceDscDir()
	case CmdListenEnv:
		return c.handleListenEnv()
	case CmdListServices5:
		return c.handleListServices5()
	case CmdServiceStatus5:
		return c.handleServiceStatus5(payload)
	case CmdQueryLoadMech:
		return c.handleQueryLoadMech()
	case CmdQueryDependents:
		return c.handleQueryDependents(payload)
	case CmdQueryDependencies:
		return c.handleQueryDependencies(payload)
	case CmdQueryDescription:
		return c.handleQueryDescription(payload)
	case CmdQueryMetadata:
		return c.handleQueryMetadata(payload)
	case CmdActivateProfile:
		return c.handleActivateProfile(payload)
	case CmdQueryProfile:
		return c.handleQueryProfile()
	case CmdListProfiles:
		return c.handleListProfiles()
	case CmdQueryBundleMembers:
		return c.handleQueryBundleMembers(payload)
	case CmdPauseService:
		return c.handlePauseService(payload)
	case CmdContinueService:
		return c.handleContinueService(payload)
	case CmdOnceService:
		return c.handleOnceService(payload)
	case CmdServiceStatus6:
		return c.handleServiceStatus6(payload)
	case CmdServiceShow:
		return c.handleServiceShow(payload)
	case CmdServiceNeedsReload:
		return c.handleServiceNeedsReload(payload)
	case CmdServiceRusage:
		return c.handleServiceRusage(payload)
	case CmdCleanService:
		return c.handleCleanService(payload)
	case CmdLogLevel:
		return c.handleLogLevel(payload)
	case CmdRunAction:
		return c.handleRunAction(payload)
	case CmdListActions:
		return c.handleListActions(payload)
	case CmdScheduleShutdown:
		return c.handleScheduleShutdown(payload)
	case CmdCancelShutdown:
		return c.handleCancelShutdown()
	case CmdQueryShutdown:
		return c.handleQueryShutdown()
	case CmdWallNotice:
		return c.handleWallNotice(payload)
	case CmdResetFailed:
		return c.handleResetFailed(payload)
	case CmdFreezeService:
		return c.handleFreezeService(payload, true)
	case CmdThawService:
		return c.handleFreezeService(payload, false)
	case CmdJournalQuery:
		return c.handleJournalQuery(payload)
	case CmdJournalSubscribe:
		return c.handleJournalSubscribe(payload)
	case CmdSwitchRoot:
		return c.handleSwitchRoot(payload)
	case CmdSuspend:
		return c.handleSuspend(payload)
	case CmdSuspendUsing:
		return c.handleSuspendUsing(payload)
	default:
		return c.writePacket(RplyBadReq, nil)
	}
}

// handleSwitchRoot parses [newroot_len(2, LE)][newroot_bytes]
// [newinit_len(2, LE)][newinit_bytes] and dispatches to
// c.server.SwitchRootFunc after replying RplyACK (or RplyBadReq
// with the failure text on precheck failure / missing hook).
// The switch itself does not return — the process re-execs — so
// the ACK is the only reply the client will ever see when the
// request succeeds.
func (c *Connection) handleSwitchRoot(payload []byte) error {
	newroot, newinit, err := decodeSwitchRootPayload(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, []byte(err.Error()))
	}
	if c.server.SwitchRootFunc == nil {
		return c.writePacket(RplyBadReq,
			[]byte("switch-root not supported (slinit not running as PID 1 or hook not wired)"))
	}
	if c.server.SwitchRootReady != nil {
		if err := c.server.SwitchRootReady(newroot, newinit); err != nil {
			return c.writePacket(RplyBadReq, []byte(err.Error()))
		}
	}
	if err := c.writePacket(RplyACK, nil); err != nil {
		return err
	}
	// SwitchRootFunc is expected NOT to return on success. If it
	// does return, an error occurred after we already ACKed —
	// nothing more to say to this client (connection is going away).
	_ = c.server.SwitchRootFunc(newroot, newinit)
	return nil
}

// handleSuspend writes the requested power state (default "mem") to
// /sys/power/state. Blocks until the kernel returns — which happens
// on wake for "mem"/"freeze"/"standby", or on failure for
// "disk"/"hibernate" (successful hibernate does not return, the
// process is destroyed with the machine). finit-parity for
// `initctl suspend`.
func (c *Connection) handleSuspend(payload []byte) error {
	state := "mem"
	if len(payload) >= 1 {
		stateLen := int(payload[0])
		if stateLen > 0 && 1+stateLen <= len(payload) {
			state = string(payload[1 : 1+stateLen])
		}
	}
	if c.server.SuspendFunc == nil {
		return c.writePacket(RplyBadReq,
			[]byte("suspend not supported (hook not wired)"))
	}
	if err := c.server.SuspendFunc(state); err != nil {
		return c.writePacket(RplyBadReq, []byte(err.Error()))
	}
	return c.writePacket(RplyACK, nil)
}

// handleSuspendUsing is handleSuspend with the programs to run instead
// of the kernel write (CmdSuspendUsing). Its failures always carry text,
// so a client can tell them from an older daemon's empty RplyBadReq for
// a command it does not know.
func (c *Connection) handleSuspendUsing(payload []byte) error {
	state, using, err := DecodeSuspendUsing(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, []byte(err.Error()))
	}
	if state == "" {
		state = "mem"
	}
	if c.server.SuspendUsingFunc == nil {
		return c.writePacket(RplyBadReq,
			[]byte("suspend with programs not supported (hook not wired)"))
	}
	if err := c.server.SuspendUsingFunc(state, using); err != nil {
		return c.writePacket(RplyBadReq, []byte(err.Error()))
	}
	return c.writePacket(RplyACK, nil)
}

// decodeSwitchRootPayload extracts the two length-prefixed strings
// from a CmdSwitchRoot payload. Returns an error if the layout is
// truncated or lengths exceed the buffer.
func decodeSwitchRootPayload(payload []byte) (newroot, newinit string, err error) {
	if len(payload) < 2 {
		return "", "", fmt.Errorf("switch-root: payload too short (%d < 2)", len(payload))
	}
	nrLen := int(payload[0]) | int(payload[1])<<8
	if 2+nrLen > len(payload) {
		return "", "", fmt.Errorf("switch-root: newroot length %d exceeds payload", nrLen)
	}
	newroot = string(payload[2 : 2+nrLen])
	rest := payload[2+nrLen:]
	if len(rest) < 2 {
		return "", "", fmt.Errorf("switch-root: newinit header truncated")
	}
	niLen := int(rest[0]) | int(rest[1])<<8
	if 2+niLen > len(rest) {
		return "", "", fmt.Errorf("switch-root: newinit length %d exceeds payload", niLen)
	}
	newinit = string(rest[2 : 2+niLen])
	return newroot, newinit, nil
}

// handleFreezeService writes to cgroup.freeze on the target service's
// cgroup v2 directory. `freeze == true` corresponds to CmdFreezeService
// ("1"), false to CmdThawService ("0"). Returns RplyNAK with the OS
// error surfaced via stderr when the cgroup path is missing or the
// write fails (typically means the daemon isn't running on cgroup v2
// or the service has no cgroup path configured).
func (c *Connection) handleFreezeService(payload []byte, freeze bool) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}
	if freeze {
		err = svc.Record().Freeze()
	} else {
		err = svc.Record().Thaw()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit: %v\n", err)
		return c.writePacket(RplyNAK, nil)
	}
	return c.writePacket(RplyACK, nil)
}

// handleCleanService removes a stopped service's directories and fd
// store (`slinitctl clean`): [handle(4)][what(1)].
func (c *Connection) handleCleanService(payload []byte) error {
	if len(payload) != 5 || payload[4] == 0 || payload[4]&^CleanAll != 0 {
		return c.writePacket(RplyBadReq, nil)
	}
	handle, err := DecodeHandle(payload[:4])
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}
	what := payload[4]
	kinds := map[string]bool{
		"runtime":       what&CleanRuntime != 0,
		"state":         what&CleanState != 0,
		"cache":         what&CleanCache != 0,
		"logs":          what&CleanLogs != 0,
		"configuration": what&CleanConfiguration != 0,
	}
	removed, err := c.server.services.CleanService(svc, kinds, what&CleanFDStore != 0)
	if err != nil && len(removed) == 0 {
		return c.writePacket(RplyNAK, []byte(err.Error()))
	}
	body := strings.Join(removed, "\n")
	if err != nil {
		// Some removed, some not: report both rather than hide either.
		body += "\n!" + err.Error()
	}
	return c.writePacket(RplyCleanResult, []byte(body))
}

// handleResetFailed clears startFailed on a single service (payload is a
// 4-byte handle) or on every loaded service (payload is empty — the
// "--all" wire form). Idempotent; returns RplyACK either way.
func (c *Connection) handleResetFailed(payload []byte) error {
	if len(payload) == 0 {
		// --all: iterate every loaded service and clear the flag.
		for _, svc := range c.server.services.ListServices() {
			c.server.services.ResetFailedService(svc)
		}
		return c.writePacket(RplyACK, nil)
	}
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}
	c.server.services.ResetFailedService(svc)
	return c.writePacket(RplyACK, nil)
}

// --- Command handlers ---

func (c *Connection) handleQueryVersion() error {
	payload := getReplyBuf(4)
	binary.LittleEndian.PutUint16(payload[0:], MinCompatVersion)
	binary.LittleEndian.PutUint16(payload[2:], CPVersion)
	err := c.writePacket(RplyCPVersion, payload)
	putReplyBuf(payload)
	return err
}

func (c *Connection) handleFindService(payload []byte) error {
	name, _, err := DecodeServiceName(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	if err := config.ValidateServiceName(name); err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.server.services.FindService(name, false)
	if svc == nil {
		// foo.service is the service foo. A load registers the name;
		// a find loads nothing, and before any load of that name (or
		// on the read-only socket, which never loads) the service is
		// under its own.
		if target, ok := c.suffixTarget(name); ok {
			svc = c.server.services.FindService(target, false)
		}
	}
	if svc == nil {
		return c.writePacket(RplyNoService, nil)
	}

	handle, ok := c.allocHandle(svc)
	if !ok {
		return c.writePacket(RplyNoService, nil)
	}
	reply := getReplyBuf(6)
	reply[0] = uint8(svc.State())
	binary.LittleEndian.PutUint32(reply[1:], handle)
	reply[5] = uint8(svc.TargetState())
	err = c.writePacket(RplyServiceRecord, reply)
	putReplyBuf(reply)
	return err
}

// loadNotFoundSelf reports whether err says that name itself has no
// description, rather than that it failed to parse or that one of its
// dependencies is missing or broken.
func loadNotFoundSelf(name string, err error) bool {
	var notFound *service.ServiceNotFound
	if errors.As(err, &notFound) {
		return notFound.Name == name
	}
	var le *config.ServiceLoadError
	return errors.As(err, &le) && le.ServiceName == name &&
		errors.Is(le.Err, config.ErrServiceNotFound)
}

// missingService names the service whose description was not found when
// loading name failed with err, or "" when err is not a not-found error.
// The chain nests one error per dependency hop ("loading dependency 'mid'
// for service 'wf': ... service 'nosuch': service description not
// found"), so the innermost not-found service is the missing one.
func missingService(err error) string {
	missing := ""
	for e := err; e != nil; e = errors.Unwrap(e) {
		switch t := e.(type) {
		case *service.ServiceNotFound:
			missing = t.Name
		case *config.ServiceLoadError:
			if errors.Is(t.Err, config.ErrServiceNotFound) {
				missing = t.ServiceName
			}
		}
	}
	return missing
}

func (c *Connection) handleLoadService(payload []byte) error {
	name, _, err := DecodeServiceName(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	if err := config.ValidateServiceName(name); err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// A fresh load creates the service and installs its dependency edges,
	// so it goes under the graph lock like the reload path. Same reason
	// the lock is taken here and not in LoadService: the state machine
	// calls LoadService for chain-to while already holding it.
	var svc service.Service
	var loadErr error
	c.server.services.PrepareLoad(name, false)
	c.server.services.WithGraphLock(func() {
		svc, loadErr = c.server.services.LoadService(name)
	})
	if err := loadErr; err != nil {
		// The reply is only an opcode, so the reason — file and line,
		// the missing dependency — is logged here or is lost: slinitctl
		// can say no more than "could not be loaded". dinit logs it the
		// same way ("Could not load service ..."). A request for a name
		// that simply does not exist is the one failure the reply
		// already describes in full, and is left out.
		if !loadNotFoundSelf(name, err) {
			c.server.logger.Error("Could not load service '%s': %v", name, err)
		}
		// Use typed error checks instead of fragile string matching
		var notFound *service.ServiceNotFound
		var loadErr *config.ServiceLoadError
		var parseErr *config.ParseError
		switch {
		case errors.As(err, &notFound), errors.Is(err, config.ErrServiceNotFound):
			// The DirLoader reports a missing description (the
			// service's own or a dependency's) as a ServiceLoadError
			// wrapping ErrServiceNotFound; dinit answers NOSERVICE.
			// When the missing one is a dependency, its name follows as
			// a trailing block (STABILITY.md: a reply may grow one), so
			// slinitctl can name it instead of the service it asked for.
			// Older clients read the opcode alone, as before.
			if m := missingService(err); m != "" && m != name {
				return c.writePacket(RplyNoService, EncodeServiceName(m))
			}
			return c.writePacket(RplyNoService, nil)
		// The reason follows as a trailing block (since 4.14.0;
		// STABILITY.md: a reply may grow one), so slinitctl can say
		// why instead of sending the operator to the log; older
		// clients read the opcode alone.
		case errors.As(err, &parseErr):
			return c.writePacket(RplyServiceDescErr, loadErrorReason(err))
		case errors.As(err, &loadErr):
			return c.writePacket(RplyServiceLoadErr2, loadErrorReason(err))
		default:
			return c.writePacket(RplyServiceLoadErr, loadErrorReason(err))
		}
	}

	handle, ok := c.allocHandle(svc)
	if !ok {
		return c.writePacket(RplyNoService, nil)
	}
	reply := getReplyBuf(6)
	reply[0] = uint8(svc.State())
	binary.LittleEndian.PutUint32(reply[1:], handle)
	reply[5] = uint8(svc.TargetState())
	err = c.writePacket(RplyServiceRecord, reply)
	putReplyBuf(reply)
	return err
}

// sendPreACK sends a PREACK packet if the pre-ack flag (bit 7) is set.
// PREACK acts as a synchronization point for clients tracking service events
// during restart operations — events before PREACK are from old state,
// events after PREACK are from the command being executed.
func (c *Connection) sendPreACK(flags uint8) error {
	if flags&0x80 != 0 {
		return c.writePacket(RplyPreACK, nil)
	}
	return nil
}

func (c *Connection) handleStartService(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// Optional flags byte after handle
	var flags uint8
	if len(payload) >= 5 {
		flags = payload[4]
	}
	pin := flags&0x01 != 0

	// The second half of a restart this client began: once this start
	// has been handled, whatever its answer or its service (a reload may
	// have swapped the service, an unload removed it), the restart is no
	// longer pending.
	defer c.releaseRestart()

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	if c.server.services.IsShuttingDown() {
		return c.writePacket(RplyShuttingDown, nil)
	}

	// The daemon is restarting it already, or has: see handleStopService.
	gen, restarted := c.takeRestart(svc)
	tell := func(e service.ServiceEvent) { c.ServiceEvent(svc, e) }
	if restarted && !pin && c.server.services.RestartProgress(svc, gen, tell) {
		return c.writePacket(RplyACK, nil)
	}

	started := svc.State() == service.StateStarted

	// Masked since it was loaded (slinitctl mask): an explicit start is
	// refused, as systemd refuses one after the mask, though the
	// service stays loaded while others name it. Read from disk, so no
	// reload is needed; a running service is left alone.
	if svc.State() == service.StateStopped && c.maskedOnDisk(svc) {
		return c.writePacket(RplyNoService, nil)
	}

	if svc.Record().IsStopPinned() && !started {
		return c.writePacket(RplyPinnedStopped, nil)
	}

	// refuse-manual-start blocks the direct control-socket path but
	// not the dependency graph. StartService is only invoked here
	// from the control connection, so gating at this call site is
	// exactly the systemd semantics. Read under the graph lock: a
	// reload rewrites it there.
	var refuses bool
	c.server.services.WithGraphLock(func() { refuses = svc.Record().RefusesManualStart() })
	if refuses {
		if started {
			return c.writePacket(RplyAlreadySS, nil)
		}
		return c.writePacket(RplyManualRefused, nil)
	}

	if err := c.sendPreACK(flags); err != nil {
		return err
	}

	// Also on a service already up, as dinit does: what the operator asks for
	// is that it stays up, whatever brought it up. Answering "already started"
	// first dropped that, so disable or a dependent leaving then stopped it,
	// and --pin was lost.
	if !c.server.services.StartServiceUnlessShuttingDown(svc, pin) {
		return c.writePacket(RplyShuttingDown, nil)
	}
	if pin {
		// Persist the pin so a reboot keeps the operator's intent.
		// Errors are logged; a full disk must not fail the start.
		if err := c.server.Pins.Set(svc.Name(), persist.IntentPinnedStarted); err != nil {
			fmt.Fprintf(os.Stderr, "slinit: %v\n", err)
		}
	}
	if started && !restarted {
		return c.writePacket(RplyAlreadySS, nil)
	}
	if started {
		// The restart was over before this start, which only pins it.
		c.server.services.WithGraphLock(func() { tell(service.EventStarted) })
	}
	return c.writePacket(RplyACK, nil)
}

func (c *Connection) handleWakeService(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	var flags uint8
	if len(payload) >= 5 {
		flags = payload[4]
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	if c.server.services.IsShuttingDown() {
		return c.writePacket(RplyShuttingDown, nil)
	}

	if svc.State() == service.StateStarted {
		return c.writePacket(RplyAlreadySS, nil)
	}

	if svc.Record().IsStopPinned() {
		return c.writePacket(RplyNAK, nil)
	}
	if svc.State() == service.StateStopped && c.maskedOnDisk(svc) {
		return c.writePacket(RplyNoService, nil)
	}

	if err := c.sendPreACK(flags); err != nil {
		return err
	}

	if !c.server.services.WakeService(svc) {
		if c.server.services.IsShuttingDown() { // begun since the check above
			return c.writePacket(RplyShuttingDown, nil)
		}
		return c.writePacket(RplyNAK, nil)
	}
	return c.writePacket(RplyACK, nil)
}

func (c *Connection) handleStopService(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// Optional flags byte after handle
	var flags uint8
	if len(payload) >= 5 {
		flags = payload[4]
	}
	pin := flags&0x01 != 0
	force := flags&0x02 != 0
	restart := flags&0x04 != 0

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// As dinit: a restart would start the service again, so it is
	// refused once a shutdown has begun, as a start is.
	if restart && c.server.services.IsShuttingDown() {
		return c.writePacket(RplyShuttingDown, nil)
	}

	if svc.State() == service.StateStopped {
		// A service waiting out its restart delay is STOPPED but still
		// counted active, and the stop below drops that: for a restart,
		// hold the "nothing active" exit until the client's start, as
		// on the main path below (a container exited here, between the
		// halves of `slinitctl restart` of a crash-looping workload);
		// otherwise the stop is one an operator asked for.
		if flags&StopFlagRestarting != 0 && !restart {
			// One that waits out its restart delay is restarted now,
			// with the dependents that wait for it. Not where the start
			// to come is refused.
			var refuses bool
			c.server.services.WithGraphLock(func() { refuses = svc.Record().RefusesManualStart() })
			if !pin && !refuses && !c.maskedOnDisk(svc) && c.restartNow(svc) {
				return c.writePacket(RplyAlreadySS, nil)
			}
			c.holdRestart()
		} else if !restart && (c.server.services.RestartPending(svc) || c.server.services.TriggerStartPending(svc)) {
			// Only a stop that drops something counts: one of a
			// service that is simply down changes nothing.
			c.server.services.MarkOperatorStop()
		}
		// Drop its activation anyway, as dinit's stop always does: a
		// service waiting out its restart delay (after a crash, or in
		// the middle of a restart) is STOPPED but still wanted, and
		// answering "already stopped" alone let it start again.
		c.server.services.StopService(svc)
		// Pin it anyway, as dinit does and as the start side does for a
		// service already up: the operator asked for it to stay down.
		// Answering "already stopped" first dropped the pin, so the next
		// start, a dependent's or start-all's, brought it up.
		if pin {
			c.server.services.PinStopService(svc)
			if err := c.server.Pins.Set(svc.Name(), persist.IntentPinnedStopped); err != nil {
				fmt.Fprintf(os.Stderr, "slinit: %v\n", err)
			}
		}
		return c.writePacket(RplyAlreadySS, nil)
	}

	// A start pin is refused even under force, as dinit does. force used
	// to skip this check, but ForcedStop leaves a start-pinned service
	// up (its stop waits for the unpin), so the request was ACKed, did
	// nothing, and slinitctl --force stop waited for good for a stop that
	// never came. The pin is the operator's recorded intent: unpin it.
	if svc.Record().IsStartPinned() {
		return c.writePacket(RplyPinnedStarted, nil)
	}

	// refuse-manual-stop mirrors refuse-manual-start on the shutdown
	// side. `force` overrides so an operator can still forcibly stop
	// a runaway service if that's really required. Read under the
	// graph lock: a reload rewrites it there.
	var refuses bool
	c.server.services.WithGraphLock(func() { refuses = svc.Record().RefusesManualStop() })
	if !force && refuses {
		return c.writePacket(RplyManualRefused, nil)
	}

	// A restart starts the service again, and a refused manual start
	// refuses that. Refuse the whole restart now, as systemd does, and
	// not after the stop has taken the service and its dependents down
	// and left it there. force overrides refuse-manual-stop only.
	if flags&StopFlagRestarting != 0 || restart {
		var refusesStart bool
		c.server.services.WithGraphLock(func() { refusesStart = svc.Record().RefusesManualStart() })
		if refusesStart {
			return c.writePacket(RplyManualRefused, nil)
		}
	}

	if err := c.sendPreACK(flags); err != nil {
		return err
	}

	// Someone asked for this. If the stop cascades until nothing is
	// running, container mode reports a requested teardown rather than
	// a boot failure. Not for the stop half of a restart: the operator
	// wants the service back, and a crash after it must still read as a
	// failure, not as a stop on request.
	if flags&StopFlagRestarting == 0 && !restart {
		c.server.services.MarkOperatorStop()
	}

	if flags&StopFlagRestarting != 0 || restart {
		// In one go where that can be done: stopped and started as two
		// requests, the service let go of its dependencies in between,
		// and its dependents stayed down.
		if !pin {
			if restart {
				if _, ok := c.server.services.RestartService(svc); ok {
					return c.writePacket(RplyACK, nil)
				}
			} else if (svc.State() != service.StateStarting || !c.maskedOnDisk(svc)) && c.restartNow(svc) {
				// Masked, one that is starting is only stopped: the
				// start to come is refused.
				return c.writePacket(RplyACK, nil)
			}
		}
		c.server.services.MarkRestartingService(svc)
	}
	if flags&StopFlagRestarting != 0 && !restart {
		// The client sends the start itself once the stop is over.
		c.holdRestart()
	}

	if force {
		c.server.services.ForceStopService(svc)
	} else {
		c.server.services.StopService(svc)
	}
	if pin {
		c.server.services.PinStopService(svc)
		if err := c.server.Pins.Set(svc.Name(), persist.IntentPinnedStopped); err != nil {
			fmt.Fprintf(os.Stderr, "slinit: %v\n", err)
		}
	}
	if restart {
		// Re-start the service after stopping (restart operation).
		// The shutdown check again, in one step with the start: one
		// that began since the check above has stopped everything
		// (see StartServiceUnlessShuttingDown).
		if !c.server.services.StartServiceUnlessShuttingDown(svc, pin) {
			return c.writePacket(RplyShuttingDown, nil)
		}
		if pin {
			if err := c.server.Pins.Set(svc.Name(), persist.IntentPinnedStarted); err != nil {
				fmt.Fprintf(os.Stderr, "slinit: %v\n", err)
			}
		}
	}
	return c.writePacket(RplyACK, nil)
}

func (c *Connection) handleReleaseService(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	var flags uint8
	if len(payload) >= 5 {
		flags = payload[4]
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	if svc.State() == service.StateStopped {
		return c.writePacket(RplyAlreadySS, nil)
	}

	if err := c.sendPreACK(flags); err != nil {
		return err
	}

	// release: remove explicit activation, stop only if unrequired
	c.server.services.ReleaseService(svc)
	return c.writePacket(RplyACK, nil)
}

// encodeLocked runs enc on svc under the graph lock. A status encoding
// reads fields the state machine writes holding that lock (start-failed,
// stop reason, exit status); the packet is written after it is released,
// so a slow client cannot hold up the state machine.
func (c *Connection) encodeLocked(enc func(service.Service) []byte, svc service.Service) []byte {
	var b []byte
	c.server.services.WithGraphLock(func() { b = enc(svc) })
	return b
}

// encodeAllLocked is encodeLocked for every loaded service.
func (c *Connection) encodeAllLocked(enc func(service.Service) []byte) [][]byte {
	var out [][]byte
	c.server.services.WithGraphLock(func() {
		for _, svc := range c.server.services.ListServices() {
			out = append(out, enc(svc))
		}
	})
	return out
}

func (c *Connection) handleListServices() error {
	return c.writeServiceList(EncodeSvcInfo)
}

// writeServiceList replies to a list command: one RplySvcInfo per
// service, encoded by encode under the graph lock, then RplyListDone.
// The packets go out in as few writes as writePackets needs rather than
// one write each, which made a list of 1000 services cost 1000 system
// calls.
func (c *Connection) writeServiceList(encode func(service.Service) []byte) error {
	infos := c.encodeAllLocked(encode)
	size := 3 // RplyListDone
	for _, info := range infos {
		size += 3 + len(info)
	}
	buf := make([]byte, 0, size)
	for _, info := range infos {
		if len(info) > MaxPayloadSize {
			// A name too long to frame: send what precedes it, then
			// fail as writePacket always has (closing the connection).
			if err := c.writePackets(buf); err != nil {
				return err
			}
			return c.writePacket(RplySvcInfo, info)
		}
		buf = appendPacket(buf, RplySvcInfo, info)
	}
	return c.writePackets(appendPacket(buf, RplyListDone, nil))
}

func (c *Connection) handleServiceStatus(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	status := c.encodeLocked(EncodeServiceStatus, svc)
	return c.writePacket(RplyServiceStatus, status)
}

func (c *Connection) handleListServices5() error {
	return c.writeServiceList(EncodeSvcInfo5)
}

func (c *Connection) handleServiceStatus5(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	status := c.encodeLocked(EncodeServiceStatus5, svc)
	return c.writePacket(RplyServiceStatus, status)
}

func (c *Connection) handleShutdown(payload []byte) error {
	if len(payload) < 1 {
		return c.writePacket(RplyBadReq, nil)
	}

	shutType := service.ShutdownType(payload[0])
	if !validShutdownType(shutType) {
		return c.writePacket(RplyBadReq, nil)
	}
	// Optional flags byte: absent from every pre-flags client, and from
	// the SysV shims, both of which mean the graceful teardown.
	var flags uint8
	if len(payload) >= 2 {
		flags = payload[1]
	}
	// An immediate shutdown supersedes a scheduled one, as an immediate
	// ScheduleShutdown does, for every type: left armed, the timer fired
	// later on the system a soft-reboot or `remain` kept running, and
	// the scheduled shutdown's /run/nologin, which /run keeps across a
	// soft-reboot, refused non-root logins there.
	c.server.scheduledMu.Lock()
	c.server.clearScheduledLocked()
	c.server.scheduledDeadline = time.Time{}
	c.server.scheduledMessage = ""
	c.server.scheduledMu.Unlock()
	if c.server.ShutdownFunc != nil {
		c.server.ShutdownFunc(shutType, flags)
	}
	return c.writePacket(RplyACK, nil)
}

// validShutdownType reports whether st is one a client may ask for:
// remain through kexec. None is "no shutdown requested", and a byte
// past kexec names nothing; either would reach PID 1's shutdown path
// and be taken there as a halt.
func validShutdownType(st service.ShutdownType) bool {
	return st >= service.ShutdownRemain && st <= service.ShutdownKexec
}

// handleScheduleShutdown schedules a delayed shutdown.
// Payload: [type(1)] [delay_secs(4, big-endian)] [msg_len(2, LE)?] [msg_bytes...?]
// delay_secs == 0 means immediate (same as CmdShutdown).
// The message tail is optional — a 5-byte payload from an older client
// still parses, keeping wire compatibility with pre-message callers.
func (c *Connection) handleScheduleShutdown(payload []byte) error {
	shutType, delay, message, ok := DecodeScheduleShutdown(payload)
	if !ok {
		return c.writePacket(RplyBadReq, nil)
	}
	if err := c.server.ScheduleShutdown(shutType, delay, message); err != nil {
		return c.writePacket(RplyNAK, []byte(err.Error()))
	}
	return c.writePacket(RplyACK, nil)
}

// handleWallNotice broadcasts an operator-supplied message to every
// logged-in user without scheduling a shutdown. Powers LSB-shutdown's
// `-k` warning-only mode. Payload: [msg_len(2, LE)] [msg_bytes...].
func (c *Connection) handleWallNotice(payload []byte) error {
	if len(payload) < 2 {
		return c.writePacket(RplyBadReq, nil)
	}
	msgLen := int(payload[0]) | int(payload[1])<<8
	if msgLen == 0 || len(payload) < 2+msgLen {
		return c.writePacket(RplyBadReq, nil)
	}
	message := string(payload[2 : 2+msgLen])
	if c.server.WallNoticeFunc != nil {
		c.server.WallNoticeFunc(message)
	}
	return c.writePacket(RplyACK, nil)
}

// handleCancelShutdown cancels a pending scheduled shutdown.
func (c *Connection) handleCancelShutdown() error {
	if c.server.CancelShutdown() {
		return c.writePacket(RplyACK, nil)
	}
	// No shutdown was pending.
	return c.writePacket(RplyNAK, nil)
}

// handleQueryShutdown returns info about a pending scheduled shutdown.
// Reply payload: [type(1)] [remaining_secs(4, big-endian)]
// If no shutdown is pending, replies NAK.
func (c *Connection) handleQueryShutdown() error {
	st, remaining, ok := c.server.ScheduledShutdownInfo()
	if !ok {
		return c.writePacket(RplyNAK, nil)
	}

	secs := uint32(remaining.Seconds())
	payload := []byte{
		uint8(st),
		byte(secs >> 24), byte(secs >> 16), byte(secs >> 8), byte(secs),
	}
	return c.writePacket(RplyShutdownStatus, payload)
}

func (c *Connection) handleCloseHandle(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	c.handlesMu.Lock()
	svc := c.handles[handle]
	delete(c.handles, handle)

	// Only remove listener if no other handle references this service
	unlisten := false
	if svc != nil {
		if rh, ok := c.revHandles[svc]; ok && rh == handle {
			// The reverse map pointed to this handle; find another or remove
			var found bool
			for h, s := range c.handles {
				if s == svc {
					c.revHandles[svc] = h
					found = true
					break
				}
			}
			if !found {
				delete(c.revHandles, svc)
				unlisten = true
			}
		}
		// else: revHandles points to a different handle for this service, still referenced
	}
	c.handlesMu.Unlock()
	if unlisten {
		svc.Record().RemoveListener(c)
	}
	return c.writePacket(RplyACK, nil)
}

func (c *Connection) handleSetTrigger(payload []byte) error {
	// Format: handle(4) + triggerValue(1)
	if len(payload) < 5 {
		return c.writePacket(RplyBadReq, nil)
	}

	handle := binary.LittleEndian.Uint32(payload)
	triggerVal := payload[4] != 0

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// Check if it's a triggered service
	triggered, ok := svc.(*service.TriggeredService)
	if !ok {
		return c.writePacket(RplyNAK, nil)
	}

	c.server.services.SetTriggerService(triggered, triggerVal)
	return c.writePacket(RplyACK, nil)
}

// handleReloadSignal sends the service's configured `reload-signal`
// to its main running process. Different from handleReloadService —
// that one re-reads the service description from disk; this one
// tells the running daemon to re-read its own config (the
// nginx-reload / SIGHUP-style operation).
//
// Replies:
//   - RplyBadReq: bad payload or unknown handle
//   - RplyNAK: service has no reload-signal configured
//   - RplySignalNoPID: service is not running
//   - RplySignalErr: kill(2) returned an error
//   - RplyACK: signal sent
func (c *Connection) handleReloadSignal(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// The reload itself (reload-command, then reload-signal, and the
	// propagation to propagates-reload-to) is service/reloadsignal.go's.
	out, err := c.server.services.ReloadSignal(svc)
	switch out {
	case service.ReloadNoPID:
		return c.writePacket(RplySignalNoPID, nil)
	case service.ReloadNotConfigured:
		return c.writePacket(RplyNAK, nil)
	case service.ReloadFailed:
		return c.writePacket(RplySignalErr, []byte(err.Error()))
	}
	return c.writePacket(RplyACK, nil)
}

// replySignal sends sig to svc, with mainOnly to its main process alone, and
// answers with the reply the signal and reload-signal commands share.
func (c *Connection) replySignal(svc service.Service, sig syscall.Signal, mainOnly bool) error {
	send := c.server.services.SignalService
	if mainOnly {
		send = c.server.services.SignalServiceMain
	}
	hasPID, err := send(svc, sig)
	if !hasPID {
		return c.writePacket(RplySignalNoPID, nil)
	}
	if err != nil {
		return c.writePacket(RplySignalErr, []byte(fmt.Sprintf("%v", err)))
	}
	return c.writePacket(RplyACK, nil)
}

func (c *Connection) handleSignal(payload []byte, mainOnly bool) error {
	// Format: handle(4) + signal(4)
	if len(payload) < 8 {
		return c.writePacket(RplyBadReq, nil)
	}

	handle := binary.LittleEndian.Uint32(payload)
	sigNum := int(binary.LittleEndian.Uint32(payload[4:]))

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// ProcessService runs control-command-<SIG> in place of the signal.
	return c.replySignal(svc, syscall.Signal(sigNum), mainOnly)
}

func (c *Connection) handlePauseService(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}
	ps, ok := svc.(*service.ProcessService)
	if !ok {
		return c.writePacket(RplyNAK, nil)
	}
	if c.server.services.PauseService(ps) {
		return c.writePacket(RplyACK, nil)
	}
	return c.writePacket(RplyNAK, nil)
}

func (c *Connection) handleContinueService(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}
	ps, ok := svc.(*service.ProcessService)
	if !ok {
		return c.writePacket(RplyNAK, nil)
	}
	if c.server.services.ContinueService(ps) {
		return c.writePacket(RplyACK, nil)
	}
	return c.writePacket(RplyNAK, nil)
}

func (c *Connection) handleOnceService(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}
	if c.server.services.IsShuttingDown() {
		return c.writePacket(RplyShuttingDown, nil)
	}
	// Refused where `start` is: without this a service pinned stopped
	// was ACKed and stayed down, and one that refuses a manual start, or
	// is masked since it was loaded, was started.
	if svc.State() != service.StateStarted {
		if svc.State() == service.StateStopped && c.maskedOnDisk(svc) {
			return c.writePacket(RplyNoService, nil)
		}
		// Read under the graph lock: a reload rewrites the flag there.
		var pinned, refuses bool
		c.server.services.WithGraphLock(func() {
			pinned = svc.Record().IsStopPinned()
			refuses = svc.Record().RefusesManualStart()
		})
		if pinned {
			return c.writePacket(RplyPinnedStopped, nil)
		}
		if refuses {
			return c.writePacket(RplyManualRefused, nil)
		}
	}
	// Start once: set auto-restart to never, then start
	if !c.server.services.StartOnceService(svc) {
		return c.writePacket(RplyShuttingDown, nil)
	}
	return c.writePacket(RplyACK, nil)
}

func (c *Connection) handleUnpinService(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	c.server.services.UnpinService(svc)
	// Drop any persisted intent — unpin means the operator no longer
	// wants slinit to re-apply pins on the next boot.
	// A pin recorded under the service's other name, from when
	// NAME.service was a service of its own, is this service's too.
	if alt := c.otherName(svc); alt != "" {
		if err := c.server.Pins.Clear(alt); err != nil {
			fmt.Fprintf(os.Stderr, "slinit: %v\n", err)
		}
	}
	if err := c.server.Pins.Clear(svc.Name()); err != nil {
		fmt.Fprintf(os.Stderr, "slinit: %v\n", err)
	}
	return c.writePacket(RplyACK, nil)
}

func (c *Connection) handleBootTime() error {
	ss := c.server.services

	// Under the graph lock: the state machine writes the boot times and
	// each record's start times holding it.
	var info BootTimeInfo
	ss.WithGraphLock(func() { info = bootTimeLocked(ss) })

	return c.writePackets(BootTimePackets(EncodeBootTime(info)))
}

// bootTimeLocked builds the boot-time reply. Caller holds the graph lock.
func bootTimeLocked(ss *service.ServiceSet) BootTimeInfo {
	info := BootTimeInfo{
		KernelUptimeNs: int64(ss.KernelUptime()),
		BootSvcName:    ss.BootServiceName(),
		SoftReboots:    ss.SoftReboots(),
		StartUptimeNs:  int64(ss.StartUptime()),
	}
	if !ss.BootStartTime().IsZero() {
		info.BootStartNs = ss.BootStartTime().UnixNano()
	}
	if !ss.BootReadyTime().IsZero() {
		info.BootReadyNs = ss.BootReadyTime().UnixNano()
	}

	for _, svc := range ss.ListServices() {
		entry := BootTimeEntry{
			Name:    svc.Name(),
			State:   svc.State(),
			SvcType: svc.Type(),
			PID:     int32(svc.PID()),
		}
		rec := svc.Record()
		dur := rec.StartupDuration()
		if dur > 0 {
			entry.StartupNs = int64(dur)
		}
		// Absolute instants for `analyze plot`. A service still starting
		// has a request time but no started time; both stay zero for one
		// that has never been asked to start.
		if t := rec.StartRequestTime(); !t.IsZero() {
			entry.StartReqNs = t.UnixNano()
		}
		if t := rec.StartedTime(); !t.IsZero() {
			entry.StartedNs = t.UnixNano()
		}
		info.Services = append(info.Services, entry)
	}
	return info
}

func (c *Connection) handleCatLog(payload []byte) error {
	crashguard.TestPoint("control-catlog")
	flags, handle, err := DecodeCatLogRequest(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// Read under the graph lock: a reload rewrites them there.
	var logType service.LogType
	var logBuf *service.LogBuffer
	var path string
	c.server.services.WithGraphLock(func() {
		logType, logBuf, path = svc.GetLogType(), svc.GetLogBuffer(), svc.GetLogFile()
	})

	switch logType {
	case service.LogToBuffer:
		if logBuf == nil {
			return c.writePacket(RplyNAK, nil)
		}
		var data []byte
		if flags&CatLogFlagClear != 0 {
			data = logBuf.GetBufferAndClear()
		} else {
			data = logBuf.GetBuffer()
		}
		// log-buffer-size has no upper bound, and the reply is one
		// packet: send the newest output that fits. Anything older is
		// dropped — with --clear the client asked for that — whereas
		// an oversized reply failed to send at all, after --clear had
		// already emptied the buffer.
		return c.writePacket(RplySvcLog, EncodeSvcLog(lastBytes(data, maxSvcLogData)))

	case service.LogToFile, service.LogToJournal:
		// log-type = journal with a logfile writes the file too; without
		// one there is nothing to tail here (slinit-journalctl -u has it).
		// --clear has no sensible semantic for a tail read; refuse.
		if flags&CatLogFlagClear != 0 {
			return c.writePacket(RplyNAK, nil)
		}
		if path == "" {
			return c.writePacket(RplyNAK, nil)
		}
		data, err := readLogFileTail(path, maxSvcLogData)
		if err != nil {
			return c.writePacket(RplyNAK, nil)
		}
		// The file may have grown between Stat and the read.
		return c.writePacket(RplySvcLog, EncodeSvcLog(lastBytes(data, maxSvcLogData)))

	default:
		return c.writePacket(RplyNAK, nil)
	}
}

// maxSvcLogData is the most log a RplySvcLog can carry: one packet,
// less EncodeSvcLog's flags byte and length.
const maxSvcLogData = MaxPayloadSize - 5

// lastBytes returns the last n bytes of b, or all of b if shorter.
func lastBytes(b []byte, n int) []byte {
	if len(b) > n {
		return b[len(b)-n:]
	}
	return b
}

// readLogFileTail returns the last `max` bytes of a file (or whole file if smaller).
// Aligns to the next newline after the seek point so partial first line is dropped.
func readLogFileTail(path string, max int64) ([]byte, error) {
	// Non-blocking, regular files only, and never more than max bytes.
	// os.Open + io.ReadAll read a log path pointing at /dev/zero until
	// PID 1 ran out of memory, and blocked the connection for ever on a
	// FIFO. A symlink to a regular file is still followed, as the log
	// writer follows one (logging.OpenAppend).
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	size := info.Size()

	offset := int64(0)
	if size > max {
		offset = size - max
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, max))
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		if nl := bytes.IndexByte(data, '\n'); nl >= 0 && nl+1 < len(data) {
			data = data[nl+1:]
		}
	}
	return data, nil
}

func (c *Connection) handleReloadService(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// Refuse if service is in a transitional state
	state := svc.State()
	if state != service.StateStopped && state != service.StateStarted {
		return c.writePacket(RplyNAK, nil)
	}

	loader := c.server.services.GetLoader()
	if loader == nil {
		return c.writePacket(RplyNAK, nil)
	}

	// Under the graph lock. A reload applies its dependency changes as a
	// diff — adding before removing, since v2.5.1 — and the whole diff has
	// to be one step as far as the state machine is concerned. The lock
	// cannot go inside the loader: chain-to loads a service from inside
	// the state machine, which already holds it.
	//
	// This does hold the lock across the description's file I/O. dinit is
	// single-threaded and reloads on its main loop, so that is the same
	// property it has, not a regression.
	//
	// The handle may name an object no longer in the set: unloaded, or
	// replaced by another client's type-changing reload whose handle
	// swap has not reached this connection yet. Reloading it put the
	// name back, or replaced the newer object, so it is refused.
	var newSvc service.Service
	var reloadErr error
	gone := false
	c.server.services.PrepareLoad(svc.Name(), true)
	c.server.services.WithGraphLock(func() {
		if c.server.services.FindService(svc.Name(), true) != svc {
			gone = true
			return
		}
		newSvc, reloadErr = loader.ReloadService(svc)
	})
	if !gone && errors.Is(reloadErr, config.ErrServiceMasked) && c.retireMasked(svc) {
		return c.writePacket(RplyACK, nil)
	}
	if gone || reloadErr != nil {
		if reloadErr != nil { // the reply cannot say it
			c.server.logger.Error("Service '%s': not reloaded: %v", svc.Name(), reloadErr)
		}
		return c.writePacket(RplyNAK, nil)
	}

	// If service was replaced (type change), move every connection's
	// handles — this one's and any other client's — to the new object.
	if newSvc != svc {
		c.server.replaceService(svc, newSvc)
	}

	c.server.services.ProcessQueues()
	return c.writePacket(RplyACK, nil)
}

// handleStartAll starts every loaded service that is not already STARTED.
// The sibling of handleReloadAll, and server-side for the same reasons:
// the daemon already knows each service's state and directives, so the
// operator does not pay a round trip per service, and nothing can change
// between deciding and acting.
//
// Three kinds of service are passed over rather than started:
//
//   - STARTING / STOPPING. Transitional, so the request is already in
//     flight or a stop is; reload-all skips these for the same reason.
//   - manual=yes. The directive is documented as refusing every
//     activation path except an explicit `slinitctl start <service>`,
//     and a bulk start is not that. Starting them here would make the
//     directive mean less than it says.
//   - refuse-manual-start. The per-service path answers
//     RplyManualRefused; there is no reason for the bulk path to be more
//     permissive than the single one.
//
// A stop-pinned service is also left alone: the pin is the operator's
// recorded intent and outranks a sweep.
//
// Returns started + skipped. There is no failure count on purpose:
// StartService is fire-and-forget and a start can fail long after this
// returns, so any synchronous number would be zero and misleading.
func (c *Connection) handleStartAll() error {
	if c.server.services.IsShuttingDown() {
		return c.writePacket(RplyShuttingDown, nil)
	}

	var started, skipped uint16

	for _, svc := range c.server.services.ListServices() {
		state := svc.State()
		if state == service.StateStarted {
			skipped++
			continue
		}
		if state != service.StateStopped {
			// STARTING or STOPPING.
			skipped++
			continue
		}
		// Read under the graph lock: a reload rewrites these there.
		rec := svc.Record()
		var skip bool
		c.server.services.WithGraphLock(func() {
			skip = rec.IsManualStart() || rec.RefusesManualStart() || rec.IsStopPinned()
		})
		skip = skip || c.maskedOnDisk(svc) // a mask refuses start-all's start too
		if skip {
			skipped++
			continue
		}

		if !c.server.services.StartServiceUnlessShuttingDown(svc, false) {
			// A shutdown began during the walk; start nothing more.
			break
		}
		started++
	}

	c.server.services.ProcessQueues()

	payload := make([]byte, 4)
	binary.LittleEndian.PutUint16(payload[0:2], started)
	binary.LittleEndian.PutUint16(payload[2:4], skipped)
	return c.writePacket(RplyStartAllResult, payload)
}

// handleReloadAll rescans every currently-loaded service description
// from disk. Mirrors the per-service handleReloadService but in bulk:
// only services in Stopped or Started, with no hook running, can have
// their config swapped safely, so the others are asked again for a moment
// (reloadAllPatience). Returns a summary (uint16 succeeded + uint16 failed
// + uint16 still busy) so the operator sees scope without scrolling the
// daemon log.
//
// Per-connection handle remapping: if a service was replaced (a type
// change between reads), update this connection's handle map so the
// caller's outstanding handle keeps resolving. Other connections that
// hold a stale handle to the old service object are left untouched —
// same trade-off as the single-service handleReloadService, fixing
// it system-wide is a separate concern.
func (c *Connection) handleReloadAll() error {
	loader := c.server.services.GetLoader()
	if loader == nil {
		return c.writePacket(RplyNAK, nil)
	}

	var ok, failed, busy uint16
	giveUp := time.Now().Add(reloadAllPatience)
	todo := c.server.services.ListServices()
wait:
	for {
		var again []service.Service
		last := !time.Now().Before(giveUp)
		for _, svc := range todo {
			switch err := c.reloadOne(loader, svc); {
			case err == nil:
				ok++
			case errors.Is(err, errServiceGone):
			case errors.Is(err, config.ErrServiceBusy) && !last:
				again = append(again, svc)
			case errors.Is(err, config.ErrServiceBusy):
				// The config on disk may be fine, just bad timing.
				c.server.logger.Warn("Service '%s': not reloaded: %v; reload it once that is over", svc.Name(), err)
				busy++
			default:
				// The reply has only the count, and sends its reader here.
				c.server.logger.Error("Service '%s': not reloaded: %v", svc.Name(), err)
				failed++
			}
		}
		c.server.services.ProcessQueues()
		if len(again) == 0 {
			break
		}
		todo = again
		select {
		case <-time.After(50 * time.Millisecond):
		case <-c.server.context().Done(): // Stop waits for this connection
			busy += uint16(len(todo))
			break wait
		case <-c.ended:
			busy += uint16(len(todo))
			break wait
		}
	}

	payload := make([]byte, 6)
	binary.LittleEndian.PutUint16(payload[0:2], ok)
	binary.LittleEndian.PutUint16(payload[2:4], failed)
	binary.LittleEndian.PutUint16(payload[4:6], busy) // since 4.24.0
	return c.writePacket(RplyReloadAllResult, payload)
}

// reloadAllPatience is how long reload-all asks again for the services that
// are in a transition, or have a hook running.
var reloadAllPatience = time.Second

// errServiceGone is a service that was unloaded or replaced since it was listed.
var errServiceGone = errors.New("service is gone")

// reloadOne reloads one service of reload-all's list.
//
// Per service rather than around the whole list: each service's dep diff has
// to be atomic, but holding the lock across a rescan of every description
// would stall the state machine for the length of the scan.
func (c *Connection) reloadOne(loader service.ServiceLoader, svc service.Service) error {
	if state := svc.State(); state != service.StateStopped && state != service.StateStarted {
		return fmt.Errorf("%w: %s", config.ErrServiceBusy, state)
	}
	// The list is a snapshot: a service unloaded or replaced since
	// is skipped, not reloaded back into the set.
	var newSvc service.Service
	err := errServiceGone
	c.server.services.PrepareLoad(svc.Name(), true)
	c.server.services.WithGraphLock(func() {
		if c.server.services.FindService(svc.Name(), true) == svc {
			newSvc, err = loader.ReloadService(svc)
		}
	})
	if errors.Is(err, config.ErrServiceMasked) {
		// Masked since it was loaded: the mask takes effect now, as
		// systemd's does at daemon-reload. Not a failed reload.
		c.retireMasked(svc)
		return nil
	}
	if err == nil && newSvc != svc {
		// Type change: move every connection's handles pointing
		// at the old object.
		c.server.replaceService(svc, newSvc)
	}
	return err
}

// maskedOnDisk reports svc's description masked on disk now.
// suffixTarget is the loader's ServiceSuffixTarget: the service that
// name, ending in ".service", is another name of.
func (c *Connection) suffixTarget(name string) (string, bool) {
	l, ok := c.server.services.GetLoader().(interface {
		ServiceSuffixTarget(string) (string, bool)
	})
	if !ok {
		return "", false
	}
	return l.ServiceSuffixTarget(name)
}

// otherName is svc's name with ".service", when the loader takes that
// for this service: the name a link or a pin made before the two were
// one service may be under. "" when there is none.
func (c *Connection) otherName(svc service.Service) string {
	alt := svc.Name() + ".service"
	if target, ok := c.suffixTarget(alt); ok && target == svc.Name() {
		return alt
	}
	return ""
}

func (c *Connection) maskedOnDisk(svc service.Service) bool {
	m, ok := c.server.services.GetLoader().(interface{ MaskedOnDisk(string) bool })
	return ok && m.MaskedOnDisk(svc.Name())
}

// retireMasked applies a mask to a service loaded before it: a stopped
// one nothing else holds is unloaded, so the next start finds the mask
// and is refused; a running or needed one stays as it is until then, and
// says so. It reports whether the service was unloaded.
func (c *Connection) retireMasked(svc service.Service) bool {
	unloaded := false
	if svc.State() == service.StateStopped {
		unloaded = c.server.services.UnloadServiceIfLone(svc, func(s service.Service) bool {
			return c.server.heldElsewhere(c, s)
		})
	}
	if !unloaded {
		c.server.logger.Notice("Service '%s' is masked; it stays loaded while it runs or is needed, "+
			"and is refused once stopped and unloaded", svc.Name())
		return false
	}
	svc.Record().RemoveListener(c)
	c.handlesMu.Lock()
	for h, s := range c.handles {
		if s == svc {
			delete(c.handles, h)
		}
	}
	delete(c.revHandles, svc)
	c.handlesMu.Unlock()
	c.server.logger.Notice("Service '%s' is masked; unloaded", svc.Name())
	return true
}

func (c *Connection) handleUnloadService(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// Service must be stopped
	if svc.State() != service.StateStopped {
		return c.writePacket(RplyNotStopped, nil)
	}

	// Check and unload as one step under the graph lock: STOPPED, only
	// ordering dependents (HasLoneRef), and no other client holding a
	// handle, as in dinit, where has_lone_ref requires this connection
	// to be the only listener. Checked first and unloaded after, a find
	// from another client in between got a handle to the detached
	// object: a start through it ran a service that was in no list,
	// could not be found, and was not stopped at shutdown.
	if !c.server.unloadIfLone(c, svc) {
		return c.writePacket(RplyNAK, nil)
	}

	svc.Record().RemoveListener(c)

	// Remove all handles pointing to this service
	c.handlesMu.Lock()
	for h, s := range c.handles {
		if s == svc {
			delete(c.handles, h)
		}
	}
	delete(c.revHandles, svc)
	c.handlesMu.Unlock()

	return c.writePacket(RplyACK, nil)
}

func (c *Connection) handleSetEnv(payload []byte) error {
	handle, key, value, isUnset, err := DecodeSetEnv(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	// A key with '=' used to crash PID 1 (see GlobalSetEnv); NUL in
	// either half made every later service start fail.
	if !service.ValidEnvAssignment(key, value) {
		return c.writePacket(RplyBadReq, nil)
	}

	if handle == 0 {
		// Global environment
		if isUnset {
			c.server.services.GlobalUnsetEnv(key)
		} else {
			c.server.services.GlobalSetEnv(key, value)
		}
	} else {
		// Per-service environment
		svc := c.getService(handle)
		if svc == nil {
			return c.writePacket(RplyBadReq, nil)
		}
		if isUnset {
			svc.Record().UnsetEnvVar(key)
		} else {
			svc.Record().SetEnvVar(key, value)
		}
	}
	return c.writePacket(RplyACK, nil)
}

func (c *Connection) handleResetEnv(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	if handle == 0 {
		// Global reset is not yet supported (would require snapshotting
		// the daemon's startup env to know which keys are runtime
		// mutations vs. defaults).
		return c.writePacket(RplyNAK, nil)
	}
	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}
	svc.Record().ResetEnv()
	return c.writePacket(RplyACK, nil)
}

func (c *Connection) handleGetAllEnv(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	if handle == 0 {
		// Global environment
		globalEnv := c.server.services.GlobalEnv()
		env := make(map[string]string, len(globalEnv))
		for _, entry := range globalEnv {
			if k, v, ok := strings.Cut(entry, "="); ok {
				env[k] = v
			}
		}
		reply := EncodeEnvList(env)
		return c.writePacket(RplyEnvList, reply)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	env := svc.Record().GetAllEnv()
	reply := EncodeEnvList(env)
	return c.writePacket(RplyEnvList, reply)
}

func (c *Connection) handleAddDep(payload []byte) error {
	handleFrom, handleTo, depType, err := DecodeDepRequest(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	from := c.getService(handleFrom)
	to := c.getService(handleTo)
	if from == nil || to == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// Reject self-dependencies
	if from == to {
		return c.writePacket(RplyNAK, []byte(service.ErrDependencySelf.Error()))
	}

	if depType > uint8(service.DepPreparedBy) {
		return c.writePacket(RplyBadReq, nil)
	}

	// The circularity check, the append and the depth recalculation all
	// happen under the service-graph lock, which this goroutine does not
	// otherwise hold: every connection gets its own, and the graph is
	// plain slices that the state machine walks. Doing the check here and
	// the add there would also let two opposite add-deps each pass
	// against the pre-add graph and between them build a cycle.
	//
	// Every refusal answers NAK, with its reason (since 4.24.0).
	if err := c.server.services.AddDependency(from, to, service.DependencyType(depType)); err != nil {
		return c.writePacket(RplyNAK, []byte(err.Error()))
	}

	return c.writePacket(RplyACK, nil)
}

// handleRmDep removes a dependency edge (from → to) of the given
// type. When v7 is true the reply carries the target service's
// status (via SERVICESTATUS + dep_exists prefix + v6 buffer) so a
// client can learn whether the removal actually caused the target
// to transition — matches dinit 2b25539's REM_DEP_V7. dep_exists=0
// because after a successful remove the dep never exists; the byte
// is kept for wire symmetry with ENABLE_SERVICE_V7 so tools can share
// their status-parsing path.
func (c *Connection) handleRmDep(payload []byte, v7 bool) error {
	handleFrom, handleTo, depType, err := DecodeDepRequest(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	from := c.getService(handleFrom)
	to := c.getService(handleTo)
	if from == nil || to == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	if depType > uint8(service.DepPreparedBy) {
		return c.writePacket(RplyBadReq, nil)
	}

	// Under the graph lock, for the same reason as handleAddDep: RmDep
	// splices both the source's and the target's slice. The depth
	// recalculation and the queue drain that the release may have queued
	// happen inside, so this is one atomic step.
	if !c.server.services.RemoveDependency(from, to, service.DependencyType(depType)) {
		return c.writePacket(RplyNAK, nil)
	}

	if v7 {
		// Wire: [RplyServiceStatus][dep_exists(1B)][status_v6(22B)].
		// dep_exists is always 0 after a successful remove; kept for
		// wire compatibility with ENABLE_SERVICE_V7 so client code
		// can share the status decoder.
		status := c.encodeLocked(EncodeServiceStatus6, to)
		reply := make([]byte, 1+len(status))
		copy(reply[1:], status)
		return c.writePacket(RplyServiceStatus, reply)
	}
	return c.writePacket(RplyACK, nil)
}

// handleEnableService adds a waits-for dep from a "from" service to the
// target and starts the target. When v7 is true the reply carries the
// target's current status (via SERVICESTATUS + dep_exists prefix + v6
// buffer) so the client learns terminal state from the same round-trip
// that added the dep — matches dinit d7d843b's ENABLE_SERVICE_V7.
func (c *Connection) handleEnableService(payload []byte, v7 bool) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	if c.server.services.IsShuttingDown() {
		return c.writePacket(RplyShuttingDown, nil)
	}

	// Determine "from" service: explicit handle → enable-via → boot service
	var fromSvc service.Service
	if len(payload) > 4 {
		// One that names nothing is an error, as in dinit: the boot
		// service is not what the client asked for.
		if fromHandle, err := DecodeHandle(payload[4:]); err == nil {
			fromSvc = c.getService(fromHandle)
		}
		if fromSvc == nil {
			return c.writePacket(RplyBadReq, nil)
		}
	}
	if fromSvc == nil {
		// Check @meta enable-via on the target service. Read under the
		// graph lock: a reload rewrites it there.
		var fromName string
		c.server.services.WithGraphLock(func() { fromName = svc.Record().EnableVia() })
		if fromName == "" {
			fromName = c.server.services.BootServiceName()
		}
		if fromName == "" {
			return c.writePacket(RplyNAK, nil)
		}
		var loadErr error
		c.server.services.PrepareLoad(fromName, false)
		c.server.services.WithGraphLock(func() {
			fromSvc, loadErr = c.server.services.LoadService(fromName)
		})
		if loadErr != nil || fromSvc == nil {
			return c.writePacket(RplyNAK, nil)
		}
	}

	// Add a waits-for dependency from source to target, and report whether
	// one was already there so v7 clients can fill dinit's dep_exists
	// byte. EnsureWaitsFor documents what counts as "already there" and
	// does all three steps — existence check, circularity check, append —
	// under one graph lock: two concurrent enables of the same service
	// would otherwise both find nothing and both install an edge.
	depExists, depErr := c.server.services.EnsureWaitsFor(fromSvc, svc)
	if depErr != nil {
		return c.writePacket(RplyNAK, nil)
	}

	// Persist by creating a waits-for.d symlink in the source service's
	// load directory, so the dependency survives a daemon restart. Done
	// on every enable, not only when the runtime edge is new: whether
	// the link is there is decided on disk, as dinitctl decides it, so
	// an enable re-run after a failed persist (disk full, read-only)
	// retries it. A failure does not undo the runtime change; as in
	// dinitctl, the service is enabled for now and the client is told
	// the persistent enable failed.
	// An exit waits for the link, and for it to be on the disk.
	persisted := statefile.Begin()
	made, persistErr := persistEnable(c.enableDir(fromSvc), svc, c.otherName(svc))
	if persistErr != nil {
		fmt.Fprintf(os.Stderr, "slinit: enable: persist waits-for.d link: %v\n", persistErr)
	}

	if !depExists {
		// Start it through the new edge, not explicitly: disable removes
		// that edge, and must not end a start the operator asked for. An
		// edge already there starts nothing, so enabling what was stopped
		// on purpose leaves it stopped, as in dinit.
		c.server.services.StartWaitsFor(fromSvc, svc)
	}
	// The link survives a power cut from here on. After the start, which
	// does not wait for the disk.
	for _, dir := range made {
		statefile.SyncDir(dir)
	}
	persisted()

	if persistErr != nil {
		// NAK carrying the reason; slinitctl prints it.
		return c.writePacket(RplyNAK, []byte(fmt.Sprintf(
			"service was enabled for now; persistent enable failed: %v", persistErr)))
	}

	if v7 {
		// Wire: [RplyServiceStatus][dep_exists(1B)][status_v6(22B)]
		status := c.encodeLocked(EncodeServiceStatus6, svc)
		reply := make([]byte, 1+len(status))
		if depExists {
			reply[0] = 1
		}
		copy(reply[1:], status)
		return c.writePacket(RplyServiceStatus, reply)
	}
	return c.writePacket(RplyACK, nil)
}

// handleDisableService removes the persistent waits-for dependency
// from an inferred (or explicit) "from" service to the target,
// and deletes the on-disk waits-for.d symlink.
// When v7 is true the reply carries the target's status inline via
// SERVICESTATUS + dep_exists prefix + v6 buffer — matches
// CmdEnableServiceV7 / CmdRmDepV7 patterns so `slinitctl disable`
// can wait race-free for STOPPED without a follow-up query.
//
// dep_exists is 0 on a successful V7 disable; kept for wire
// symmetry with the enable/rm-dep V7 replies so client status
// decoders can share the same path.
func (c *Connection) handleDisableService(payload []byte, v7 bool) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// Determine "from" service: explicit handle → enable-via → boot service
	var fromSvc service.Service
	if len(payload) > 4 {
		// One that names nothing is an error, as in dinit: the boot
		// service is not what the client asked for.
		if fromHandle, err := DecodeHandle(payload[4:]); err == nil {
			fromSvc = c.getService(fromHandle)
		}
		if fromSvc == nil {
			return c.writePacket(RplyBadReq, nil)
		}
	}
	if fromSvc == nil {
		// Check @meta enable-via on the target service. Read under the
		// graph lock: a reload rewrites it there.
		var fromName string
		c.server.services.WithGraphLock(func() { fromName = svc.Record().EnableVia() })
		if fromName == "" {
			fromName = c.server.services.BootServiceName()
		}
		if fromName == "" {
			return c.writePacket(RplyNAK, nil)
		}
		fromSvc = c.server.services.FindService(fromName, false)
		if fromSvc == nil {
			return c.writePacket(RplyNAK, nil)
		}
	}

	// Remove waits-for dependency from source to target, under the graph
	// lock. That alone is what stops the target, if the edge was all that
	// held it: as in dinit, a request about one edge does not take down what
	// else requires the service, or end a start the operator asked for. The
	// client reads the status below and says so when it stays up. The result
	// is ignored: disabling a service never enabled still removes the symlink.
	c.server.services.RemoveDependency(fromSvc, svc, service.DepWaitsFor)

	// Remove the persisted waits-for.d symlink (if any). A failure other
	// than ENOENT is told to the client, as enable's is: the link enables
	// the service again at the next boot, and a disable that answered
	// success left nobody looking for it.
	if err := persistDisable(c.enableDir(fromSvc), svc, c.otherName(svc)); err != nil {
		fmt.Fprintf(os.Stderr, "slinit: disable: remove waits-for.d link: %v\n", err)
		return c.writePacket(RplyNAK, []byte(fmt.Sprintf(
			"service was disabled for now; its link could not be removed, and enables it again at the next boot: %v", err)))
	}

	if v7 {
		status := c.encodeLocked(EncodeServiceStatus6, svc)
		reply := make([]byte, 1+len(status))
		copy(reply[1:], status)
		return c.writePacket(RplyServiceStatus, reply)
	}
	return c.writePacket(RplyACK, nil)
}

// enableDirFor returns the on-disk directory persistEnable should
// write the enable-symlink into (and persistDisable should remove
// from) for the given fromSvc. Preference order:
//
//  1. First entry of fromSvc's declared `waits-for.d:` list, if any
//     (resolved against ServiceDir when relative). This is the ONLY
//     directory the loader will scan on next boot, so a symlink
//     dropped anywhere else is a silent no-op.
//  2. Falls back to `<ServiceDir>/waits-for.d/` when the service
//     didn't declare `waits-for.d:` — matches the legacy behaviour
//     and the offline path slinitctl uses. Note: without a
//     matching directive in the description, the loader won't
//     scan this on next boot, so the symlink only affects the
//     current process's runtime state.
//
// Returns "" when fromSvc has no ServiceDir (programmatic add), in
// which case both persist functions no-op.
func enableDirFor(fromSvc service.Service) string {
	dir := fromSvc.Record().ServiceDir()
	if dir == "" {
		return ""
	}
	for _, d := range fromSvc.Record().WaitsForDirs() {
		if filepath.IsAbs(d) {
			return d
		}
		return filepath.Join(dir, d)
	}
	return filepath.Join(dir, "waits-for.d")
}

// enableDir is enableDirFor under the graph lock, where a reload
// rewrites what it reads.
func (c *Connection) enableDir(fromSvc service.Service) (dir string) {
	c.server.services.WithGraphLock(func() { dir = enableDirFor(fromSvc) })
	return dir
}

// persistEnable creates a symlink from waitsDir/<to-name> to
// ../<to-name>, so the enable survives a daemon restart. waitsDir is
// the "from" service's enableDir; with none (it was added
// programmatically without loading from disk), the call is a no-op —
// there is no on-disk service description to anchor the link.
//
// It returns the directories it made an entry in, for the caller to sync.
func persistEnable(waitsDir string, toSvc service.Service, otherName string) ([]string, error) {
	if waitsDir == "" {
		return nil, nil
	}
	changed := []string{waitsDir}
	if _, err := os.Lstat(waitsDir); err != nil {
		changed = append(changed, filepath.Dir(waitsDir))
	}
	if err := os.MkdirAll(waitsDir, 0755); err != nil {
		return nil, err
	}
	link := filepath.Join(waitsDir, toSvc.Name())
	if _, err := os.Lstat(link); err == nil {
		return nil, nil // already present
	}
	// Enabled under its other name (a link NAME.service, made when that
	// was a service of its own): one link is enough.
	if otherName != "" {
		if _, err := os.Lstat(filepath.Join(waitsDir, otherName)); err == nil {
			return nil, nil
		}
	}
	target := filepath.Join("..", toSvc.Name())
	if err := os.Symlink(target, link); err != nil {
		return nil, err
	}
	return changed, nil
}

// persistDisable removes the symlink created by persistEnable. ENOENT is
// not an error: the disable still succeeded in memory and an absent link
// is the desired end state.
func persistDisable(waitsDir string, toSvc service.Service, otherName string) error {
	if waitsDir == "" {
		return nil
	}
	defer statefile.Begin()() // an exit waits for this
	removed := false
	defer func() {
		if removed { // and stays so after a power cut
			statefile.SyncDir(waitsDir)
		}
	}()
	link := filepath.Join(waitsDir, toSvc.Name())
	err := os.Remove(link)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	removed = err == nil
	// And the link under its other name: left there, NAME.service kept
	// the service enabled at the next boot, and no disable removed it.
	if otherName != "" {
		err := os.Remove(filepath.Join(waitsDir, otherName))
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		removed = removed || err == nil
	}
	return nil
}

func (c *Connection) handleQueryServiceName(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	return c.writePacket(RplyServiceName, EncodeServiceName(svc.Name()))
}

func (c *Connection) handleQueryDescription(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// Reuse the length-prefixed string encoding from EncodeServiceName.
	// Encoded under the graph lock: a reload rewrites it there.
	return c.writePacket(RplyDescription, c.encodeLocked(func(s service.Service) []byte {
		return EncodeServiceName(s.Record().Description())
	}, svc))
}

func (c *Connection) handleQueryMetadata(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}
	// Encoded under the graph lock: a reload rewrites these there.
	return c.writePacket(RplyMetadata, c.encodeLocked(func(s service.Service) []byte {
		rec := s.Record()
		return EncodeMetadata(rec.Author(), rec.Version(), rec.Usage())
	}, svc))
}

// handleActivateProfile decodes a length-prefixed profile name and
// asks the ServiceSet to swap. Failure to validate ("no service
// declares this profile") comes back as RplyNAK so the client can
// distinguish it from a protocol error.
func (c *Connection) handleActivateProfile(payload []byte) error {
	name, _, err := DecodeServiceName(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	res, aerr := c.server.services.ActivateProfile(name)
	if errors.Is(aerr, service.ErrShuttingDown) {
		return c.writePacket(RplyShuttingDown, nil)
	}
	if aerr != nil {
		return c.writePacket(RplyNAK, []byte(aerr.Error()))
	}
	reply := EncodeActivateResult(res.Active, res.Stopped, res.Started, res.Kept)
	if len(reply) > MaxPayloadSize {
		return c.writePacket(RplyNAK, fmt.Appendf(nil,
			"the profile was activated, but the list of its services is too large for a reply (%d stopped, %d started, %d kept)",
			len(res.Stopped), len(res.Started), len(res.Kept)))
	}
	return c.writePacket(RplyActivateResult, reply)
}

// handleQueryProfile reports which profile is currently active.
// Empty string means "no filter" — a valid state, not an error.
func (c *Connection) handleQueryProfile() error {
	return c.writePacket(RplyProfile, EncodeServiceName(c.server.services.ActiveProfile()))
}

// handleListProfiles enumerates every profile tag declared by any
// loaded service. Reply is a sorted list; empty list is valid when
// no service uses profiles.
func (c *Connection) handleListProfiles() error {
	return c.writePacket(RplyProfileList, EncodeStringList(c.server.services.ListProfiles()))
}

// handleQueryBundleMembers returns the s6-rc-style bundle member list
// stored on the service record. Empty list is a valid reply when the
// service is not a bundle — the client uses that to decide whether to
// render a "Bundle members:" section in `slinitctl status`.
func (c *Connection) handleQueryBundleMembers(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}
	// Encoded under the graph lock: a reload rewrites the list there.
	return c.writePacket(RplyBundleMembers, c.encodeLocked(func(s service.Service) []byte {
		return EncodeStringList(s.Record().BundleMembers())
	}, svc))
}

func (c *Connection) handleQueryServiceDscDir() error {
	loader := c.server.services.GetLoader()
	if loader == nil {
		// No loader configured, return empty list
		reply := make([]byte, 2)
		return c.writePacket(RplyServiceDscDir, reply)
	}

	// Dinit-parity (upstream 044b950 + 1300c63): resolve every directory
	// path against the daemon's working directory before sending it to
	// the client. dinitctl traditionally treated whatever the daemon
	// returned as authoritative and joined relative paths against its
	// OWN cwd, which silently lied when the two processes had different
	// working directories. Doing the Abs() server-side closes the gap
	// for every existing client without a protocol bump.
	rawDirs := loader.ServiceDirs()
	dirs := make([]string, len(rawDirs))
	for i, d := range rawDirs {
		if abs, err := filepath.Abs(d); err == nil {
			dirs[i] = abs
		} else {
			// Abs only fails if Getwd does — keep the raw value so a
			// best-effort answer reaches the client.
			dirs[i] = d
		}
	}
	// Wire format: count(2) + [dirLen(2) + dir(N)]*
	size := 2
	for _, d := range dirs {
		size += 2 + len(d)
	}
	buf := make([]byte, size)
	binary.LittleEndian.PutUint16(buf, uint16(len(dirs)))
	off := 2
	for _, d := range dirs {
		binary.LittleEndian.PutUint16(buf[off:], uint16(len(d)))
		copy(buf[off+2:], d)
		off += 2 + len(d)
	}
	return c.writePacket(RplyServiceDscDir, buf)
}

// handleQueryServiceLoadDir returns the on-disk directory where the
// specific service's description was loaded from (as opposed to
// CmdQueryServiceDscDir which returns the loader's SEARCH-path list).
// Used by `slinitctl disable --dinit-compat` so the client can find
// the waits-for.d/ symlink it needs to remove after a race-free
// CmdRmDepV7 exchange.
//
// Wire reuses RplyServiceDscDir for symmetry with the search-path
// reply — a single directory entry (count=1). Empty dir when the
// service was added programmatically or from a source without an
// on-disk path (count=0).
func (c *Connection) handleQueryServiceLoadDir(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}
	// Read under the graph lock: a reload rewrites it there.
	var dir string
	c.server.services.WithGraphLock(func() { dir = svc.Record().ServiceDir() })
	if dir != "" {
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
	}
	// count(2) + [dirLen(2) + dir(N)]*
	if dir == "" {
		reply := make([]byte, 2) // count=0
		return c.writePacket(RplyServiceDscDir, reply)
	}
	buf := make([]byte, 2+2+len(dir))
	binary.LittleEndian.PutUint16(buf, 1) // count=1
	binary.LittleEndian.PutUint16(buf[2:], uint16(len(dir)))
	copy(buf[4:], dir)
	return c.writePacket(RplyServiceDscDir, buf)
}

func (c *Connection) handleQueryDependents(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// Snapshotted under the graph lock. Iterating the live slice from
	// this goroutine raced with the state machine appending to it.
	dependents := c.server.services.DependentsOf(svc)
	// Allocate handles for each dependent and return them
	// Wire format: count(4) + [handle(4)]*
	// A dependent unloaded since the snapshot gets no handle and is left out.
	buf := make([]byte, 4, 4+4*len(dependents))
	n := 0
	for _, dep := range dependents {
		depHandle, ok := c.allocHandle(dep.From)
		if !ok {
			continue
		}
		buf = binary.LittleEndian.AppendUint32(buf, depHandle)
		n++
	}
	binary.LittleEndian.PutUint32(buf, uint32(n))
	return c.writePacket(RplyDependents, buf)
}

func (c *Connection) handleQueryDependencies(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	deps := c.server.services.DependenciesOf(svc)
	// Wire format: count(4) + [handle(4) + depType(1)]*
	// A dependency unloaded since the snapshot gets no handle and is left out.
	buf := make([]byte, 4, 4+5*len(deps))
	n := 0
	for _, dep := range deps {
		depHandle, ok := c.allocHandle(dep.To)
		if !ok {
			continue
		}
		buf = binary.LittleEndian.AppendUint32(buf, depHandle)
		buf = append(buf, uint8(dep.DepType))
		n++
	}
	binary.LittleEndian.PutUint32(buf, uint32(n))
	return c.writePacket(RplyDependencies, buf)
}

func (c *Connection) handleQueryLoadMech() error {
	loader := c.server.services.GetLoader()
	cwd, _ := os.Getwd()

	var dirs []string
	if loader != nil {
		dirs = loader.ServiceDirs()
	}

	// Wire format: loaderType(1) + cwdLen(4) + cwd(N) + numDirs(4) + [dirLen(4) + dir(N)]*
	size := 1 + 4 + len(cwd) + 4
	for _, d := range dirs {
		size += 4 + len(d)
	}
	buf := make([]byte, size)
	buf[0] = 1 // SSET_TYPE_DIRLOAD
	off := 1
	binary.LittleEndian.PutUint32(buf[off:], uint32(len(cwd)))
	off += 4
	copy(buf[off:], cwd)
	off += len(cwd)
	binary.LittleEndian.PutUint32(buf[off:], uint32(len(dirs)))
	off += 4
	for _, d := range dirs {
		binary.LittleEndian.PutUint32(buf[off:], uint32(len(d)))
		off += 4
		copy(buf[off:], d)
		off += len(d)
	}
	return c.writePacket(RplyLoaderMech, buf)
}

func (c *Connection) handleServiceStatus6(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	status := c.encodeLocked(EncodeServiceStatus6, svc)
	return c.writePacket(RplyServiceStatus, status)
}

// handleServiceShow renders the full systemd-`show`-style key=value
// dump of the service. Reply body is UTF-8 text; the client renders
// it directly. Length is bounded by MaxPayloadSize (65535 bytes) —
// which is comfortably more than the ~4-6KB a fully-configured
// service produces today.
func (c *Connection) handleServiceShow(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}
	var body string
	var freezer func() string
	c.server.services.WithGraphLock(func() {
		body = service.RenderShow(svc)
		freezer = svc.Record().FreezerState()
	})
	body += "FreezerState=" + freezer() + "\n"
	if len(body) > MaxPayloadSize {
		body = body[:MaxPayloadSize]
	}
	return c.writePacket(RplyServiceShow, []byte(body))
}

// handleServiceNeedsReload answers with systemd's NeedDaemonReload=: whether
// the files the service was loaded from are still the same. It looks at each
// and lists the drop-in directories, in this connection's goroutine and with
// no lock held. No line at all when it cannot be told.
func (c *Connection) handleServiceNeedsReload(payload []byte) error {
	handle, err := DecodeHandle(payload)
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}
	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}
	body := ""
	switch changed, known := svc.Record().NeedsReload(); {
	case changed:
		body = "NeedDaemonReload=yes\n"
	case known:
		body = "NeedDaemonReload=no\n"
	}
	return c.writePacket(RplyServiceShow, []byte(body))
}

// handleServiceRusage answers launchd's getrusage in slinit's three
// scopes. The per-service scope reads /proc for the service's main pid,
// because getrusage has no form that can report a process which is
// still running and is not our own.
func (c *Connection) handleServiceRusage(payload []byte) error {
	if len(payload) < 1 {
		return c.writePacket(RplyBadReq, nil)
	}
	var (
		snap *rusage.Snapshot
		err  error
	)
	switch payload[0] {
	case RusageScopeSelf:
		snap, err = rusage.Self()
	case RusageScopeChildren:
		snap, err = rusage.Children()
	case RusageScopeService:
		handle, herr := DecodeHandle(payload[1:])
		if herr != nil {
			return c.writePacket(RplyBadReq, nil)
		}
		svc := c.getService(handle)
		if svc == nil {
			return c.writePacket(RplyBadReq, nil)
		}
		snap, err = rusage.Live(svc.Name(), svc.PID())
	default:
		return c.writePacket(RplyBadReq, nil)
	}
	if err != nil {
		return c.writePacket(RplyBadReq, []byte(err.Error()))
	}
	return c.writePacket(RplyServiceRusage, []byte(rusage.Render(snap)))
}

func (c *Connection) handleListenEnv() error {
	// Under handlesMu, like the closing flag close() sets: close() runs
	// on the Stop goroutine too, so a plain read of listenEnv there
	// raced with this write, and a listener added after close() had
	// looked stayed registered on a dead connection.
	c.handlesMu.Lock()
	add := !c.listenEnv && !c.closing
	if add {
		c.listenEnv = true
		c.server.services.AddEnvListener(c)
	}
	c.handlesMu.Unlock()
	return c.writePacket(RplyACK, nil)
}

// handleRunAction runs an extra-command action on a service.
// Payload: handle(4) + actionNameLen(2) + actionName(N)
func (c *Connection) handleRunAction(payload []byte) error {
	if len(payload) < 6 {
		return c.writePacket(RplyBadReq, nil)
	}
	handle := binary.LittleEndian.Uint32(payload)
	actionName, _, err := DecodeServiceName(payload[4:])
	if err != nil {
		return c.writePacket(RplyBadReq, nil)
	}

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// Read under the graph lock: a reload rewrites the commands there.
	var cmd []string
	var ok bool
	c.server.services.WithGraphLock(func() { cmd, ok = svc.Record().LookupExtraCommand(actionName) })
	if !ok {
		return c.writePacket(RplyNAK, lastBytes([]byte("unknown action: "+actionName), MaxPayloadSize))
	}

	// Execute the action command synchronously and capture output.
	// Only the tail is kept: the reply carries at most one packet of
	// it, and CombinedOutputAdhoc buffered all of it, so an action that
	// printed without end (`yes`) grew PID 1's memory without end.
	// In a process group of its own: in PID 1's, an action that signals
	// its group (`kill 0`, `trap 'kill 0' EXIT`) signalled PID 1 too,
	// which takes SIGTERM as a request to reboot.
	//
	// It runs for as long as it likes, its client gone or not, but not
	// longer than the server: Stop waits for it, so the group is sent a
	// SIGTERM then, and the action a SIGKILL two seconds later (RunAdhoc's
	// WaitDelay).
	execCmd := exec.CommandContext(c.server.context(), cmd[0], cmd[1:]...)
	execCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	execCmd.Cancel = func() error {
		defer crashguard.Guard("control.runAction cancel")
		return syscall.Kill(-execCmd.Process.Pid, syscall.SIGTERM)
	}
	tail := &tailBuffer{max: MaxPayloadSize}
	execCmd.Stdout = tail
	execCmd.Stderr = tail
	execErr := process.RunAdhoc(execCmd)
	output := tail.buf
	if execErr != nil {
		// Return NAK with the error message + any partial output
		msg := fmt.Sprintf("action '%s' failed: %v\n%s", actionName, execErr, string(output))
		return c.writePacket(RplyNAK, lastBytes([]byte(msg), MaxPayloadSize))
	}

	// Return the output (may be empty for actions that produce none)
	// One packet: the end of the output, where a failure is usually
	// reported, rather than no reply at all.
	return c.writePacket(RplyActionOutput, lastBytes(output, MaxPayloadSize))
}

// tailBuffer is an io.Writer that keeps only the last max bytes written,
// in amortised O(1) memory per byte.
type tailBuffer struct {
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	// Called by os/exec's copying goroutine: a panic here is PID 1's.
	defer crashguard.Guard("control.tailBuffer.Write")
	n := len(p)
	if len(p) > t.max {
		p = p[len(p)-t.max:]
	}
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2*t.max {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-t.max:]...)
	}
	return n, nil
}

// handleListActions returns the list of available extra-command actions.
// Payload: handle(4)
func (c *Connection) handleListActions(payload []byte) error {
	if len(payload) < 4 {
		return c.writePacket(RplyBadReq, nil)
	}
	handle := binary.LittleEndian.Uint32(payload)

	svc := c.getService(handle)
	if svc == nil {
		return c.writePacket(RplyBadReq, nil)
	}

	// Read under the graph lock: a reload rewrites the commands there.
	var actions []string
	c.server.services.WithGraphLock(func() { actions = svc.Record().ListExtraActions() })
	result := strings.Join(actions, "\n")
	return c.writePacket(RplyActionList, []byte(result))
}

// holdRestart records that this client began a restart (see
// ServiceSet.BeginClientRestart). A connection holds at most one.
func (c *Connection) holdRestart() {
	c.restartMu.Lock()
	defer c.restartMu.Unlock()
	if c.restartClosed || c.restartHeld {
		return
	}
	c.restartHeld = true
	c.server.services.BeginClientRestart()
}

// restartNow has the daemon restart svc where it can (RestartService), and
// notes that for the start request this client sends next.
func (c *Connection) restartNow(svc service.Service) bool {
	gen, ok := c.server.services.RestartService(svc)
	if ok {
		c.holdRestart()
		c.restartMu.Lock()
		c.restartSvc, c.restartGen = svc, gen
		c.restartMu.Unlock()
	}
	return ok
}

// takeRestart returns what RestartService gave for the restart of svc this
// client asked for, once. A start of another service ends that too.
func (c *Connection) takeRestart(svc service.Service) (gen uint64, ok bool) {
	c.restartMu.Lock()
	defer c.restartMu.Unlock()
	ok = c.restartSvc != nil && c.restartSvc == svc
	gen = c.restartGen
	c.restartSvc = nil
	return gen, ok
}

// releaseRestart ends this client's restart hold, if it has one.
func (c *Connection) releaseRestart() {
	c.restartMu.Lock()
	held := c.restartHeld
	c.restartHeld = false
	c.restartMu.Unlock()
	if held {
		c.server.services.EndClientRestart()
	}
}

// handleLogLevel reads or sets the daemon's log level. Setting it is the
// way to turn on debug output in a running PID 1, where restarting with
// --log-level=debug means a reboot. The change is logged at notice, above
// the default threshold, so the log shows when its own verbosity moved.
func (c *Connection) handleLogLevel(payload []byte) error {
	if len(payload) < 1 {
		return c.writePacket(RplyBadReq, nil)
	}
	lg := c.server.logger
	switch payload[0] {
	case LogLevelQuery:
	case LogLevelSet:
		if len(payload) < 2 {
			return c.writePacket(RplyBadReq, nil)
		}
		level := logging.Level(payload[1])
		if !level.Valid() {
			return c.writePacket(RplyBadReq, nil)
		}
		old := lg.Level()
		lg.SetLevel(level)
		if old != level {
			lg.Notice("Log level changed from %s to %s by a control request", old.Name(), level.Name())
		}
	default:
		return c.writePacket(RplyBadReq, nil)
	}
	return c.writePacket(RplyLogLevel, []byte{byte(lg.Level()), byte(lg.MainLevel())})
}

// maxLoadErrorReason bounds the reason a load-error reply carries.
const maxLoadErrorReason = 2048

// loadErrorReason is a load error's text as a trailing reply block,
// one line, cut at maxLoadErrorReason bytes on a rune boundary.
func loadErrorReason(err error) []byte {
	msg := strings.Join(strings.Fields(strings.ReplaceAll(err.Error(), "\x00", "")), " ")
	if len(msg) > maxLoadErrorReason {
		cut := maxLoadErrorReason
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut] + "..."
	}
	return EncodeServiceName(msg)
}
