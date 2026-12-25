package control

import "github.com/sunlightlinux/slinit/internal/crashguard"

// Events are queued, not written, by the goroutine that reports them:
// it holds the scheduling lock (ServiceSet.queueMu), and a client that
// had stopped reading, a `slinitctl` suspended with Ctrl-Z say, held
// every start, stop and process exit up for writeDeadline once its
// socket was full. So did a client slow to read a long reply, as the
// event waited for writeMu behind it.
//
// What a client sees is unchanged:
//
//   - Events keep their order: each is appended to evBuf under evMu by a
//     caller that holds the scheduling lock, and whoever writes takes
//     all of evBuf, under writeMu, and writes it before letting go.
//   - A reply still follows the events reported before it: every write
//     drains evBuf first (drainEventsLocked), under the same hold of
//     writeMu. `slinitctl start` depends on that for a service that
//     starts at once.
//   - A client that takes nothing for writeDeadline is dropped, as is
//     one that lets maxQueuedEvents pile up, or more than its share when
//     maxQueuedTotal waits for all of them. When the connection closes
//     it has one writeDeadline for all that is left (limitWrites).
//
// Lock order: queueMu, then evMu; writeMu, then evMu. evMu is never held
// across I/O or while taking another lock, and nothing takes writeMu
// with queueMu held.

// maxQueuedEvents bounds evBuf, in bytes: some 70000 transitions. A
// variable for the tests.
var maxQueuedEvents = 4 << 20

// maxQueuedTotal bounds what waits for all clients together: 50 that had
// stopped reading took slinit from 30 to over 400 MB before they were
// dropped. Past it, a client with more than queuedShare waiting is dropped
// at its next event; one that reads has next to nothing waiting. Variables
// for the tests.
var (
	maxQueuedTotal int64 = 16 << 20
	queuedShare          = 256 << 10
)

// maxSpareEvents is the largest buffer kept for reuse.
const maxSpareEvents = 64 << 10

// queueEvent queues a run of framed packets for the client and returns
// without waiting for it.
func (c *Connection) queueEvent(pkts []byte) {
	c.evMu.Lock()
	if c.evDead {
		c.evMu.Unlock()
		return
	}
	if n := len(c.evBuf) + len(pkts); n > maxQueuedEvents ||
		n > queuedShare && c.server != nil && c.server.evQueued.Load() > maxQueuedTotal {
		c.evMu.Unlock()
		c.abandon()
		return
	}
	c.setQueuedLocked(append(c.evBuf, pkts...))
	start := !c.evFlushing
	c.evFlushing = true
	c.evMu.Unlock()
	if start {
		crashguard.Go("control.queueEvent/flushEvents", c.flushEvents)
	}
}

// setQueuedLocked replaces evBuf and keeps the server's count of what
// waits. Caller holds evMu.
func (c *Connection) setQueuedLocked(buf []byte) {
	if c.server != nil { // some tests have none
		c.server.evQueued.Add(int64(len(buf) - len(c.evBuf)))
	}
	c.evBuf = buf
}

// abandon gives up on the client: nothing more is queued for it, and the
// socket is closed, which ends a write in progress and serve()'s read,
// and so the connection.
func (c *Connection) abandon() {
	c.evMu.Lock()
	c.evDead = true
	c.setQueuedLocked(nil)
	c.evMu.Unlock()
	_ = c.conn.Close()
}

// flushEvents writes what is queued until nothing is; the next event
// starts another.
func (c *Connection) flushEvents() {
	for {
		c.evMu.Lock()
		if len(c.evBuf) == 0 {
			c.evFlushing = false
			c.evMu.Unlock()
			return
		}
		c.evMu.Unlock()
		c.writeMu.Lock()
		_ = c.drainEventsLocked() // a failure leaves evBuf empty too
		c.writeMu.Unlock()
	}
}

// drainEventsLocked writes the events queued so far. An error, that of a
// connection closed before included, means nothing more can be written.
// Caller holds writeMu.
func (c *Connection) drainEventsLocked() error {
	c.evMu.Lock()
	if c.closed {
		c.evDead = true
		c.setQueuedLocked(nil)
		c.evMu.Unlock()
		return errConnClosed
	}
	if len(c.evBuf) == 0 {
		c.evMu.Unlock()
		return nil
	}
	buf := c.evBuf
	c.setQueuedLocked(c.evSpare[:0])
	c.evMu.Unlock()

	err := c.writeFramedLocked(buf)
	c.evSpare = nil
	if err != nil {
		c.evMu.Lock()
		c.evDead = true
		c.setQueuedLocked(nil)
		c.evMu.Unlock()
	} else if cap(buf) <= maxSpareEvents {
		c.evSpare = buf
	}
	return err
}
