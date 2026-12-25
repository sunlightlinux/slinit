package control

import (
	"encoding/json"
	"fmt"
	"io"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/journal"
)

// JournalQueryRequest is the wire form of a CmdJournalQuery payload.
// JSON was chosen over a hand-rolled binary layout because the payload
// is tiny (~200 B typical), fits under MaxPayloadSize by a large margin,
// and stays trivially evolvable — new filter dimensions land as
// additional keys without a protocol version bump. Wire compatibility
// with slinit-journalctl is what pins the JSON tag names, so treat this
// struct as append-only.
type JournalQueryRequest struct {
	// Units is the OR-set of unit names to match. Empty means all units.
	Units []string `json:"units,omitempty"`

	// MinPriority is the highest priority value kept (numerically higher
	// is less urgent). Zero + PrioritySet=false means "no filter";
	// PrioritySet=true is the sentinel that distinguishes "MinPriority=0
	// = keep only emerg" from the default.
	MinPriority int  `json:"min_priority,omitempty"`
	PrioritySet bool `json:"prio_set,omitempty"`
	// PriorityFrom is the lowest priority value kept, the FROM of
	// journalctl's -p FROM..TO (since 4.18.0); 0 is no lower bound.
	// A server older than that ignores the key, so a client that
	// sends it filters the reply again and does not let the server
	// cut it to Limit first.
	PriorityFrom int `json:"prio_from,omitempty"`

	// Since / Until bound the wall-clock time range (Unix nanoseconds).
	// Zero means unbounded on that side.
	Since int64 `json:"since,omitempty"`
	Until int64 `json:"until,omitempty"`

	// Transports is the OR-set of transport tags to keep. Empty = all.
	// Values match journal.Transport constants ("driver", "stdout",
	// "kernel", "native", "syslog").
	Transports []string `json:"transports,omitempty"`

	// Identifiers is the OR-set of SYSLOG_IDENTIFIER values to keep
	// (systemd `-t IDENT`). Match resolves against Event's SyslogID
	// with Unit/Comm fallback per journal.ResolveIdentifier.
	Identifiers []string `json:"identifiers,omitempty"`
	// ExcludeIdentifiers drops events whose resolved identifier is in
	// this set (systemd `-T IDENT`). Applied after Identifiers.
	ExcludeIdentifiers []string `json:"exclude_identifiers,omitempty"`
	// GrepPattern is an RE2 regex the event message must match
	// (systemd `-g PATTERN`). Empty means no grep filter.
	GrepPattern string `json:"grep,omitempty"`
	// GrepInsensitive folds ASCII case for GrepPattern.
	GrepInsensitive bool `json:"grep_i,omitempty"`
	// InvocationID filters events by their SLINIT_INVOCATION_ID
	// field (systemd `--invocation=UUID`). Empty means no filter.
	InvocationID string `json:"invocation_id,omitempty"`
	// Namespace filters events by their Event.Namespace tag
	// (systemd `--namespace=NS`). Empty = no filter.
	Namespace string `json:"namespace,omitempty"`
	BootID    string `json:"boot_id,omitempty"`

	// Matches are journalctl's FIELD=VALUE arguments (since 4.15.0):
	// groups of "FIELD=VALUE" terms, the groups ORed, as "+" separates
	// them on the command line (see pkg/journal/match.go). A server
	// older than 4.15.0 does not know the key and ignores it, so a
	// client that sends matches filters the reply again itself and does
	// not let the server cut it to Limit first.
	Matches [][]string `json:"matches,omitempty"`

	// MatchLimit is Limit for a server that knows it (since 4.15.0).
	// A client that re-filters the reply (matches an older server
	// ignores) sends Limit 0, so an older server cuts nothing before
	// the client's filter, and MatchLimit N, so this one sends only the
	// newest N that pass every filter. Limit, when set, wins.
	MatchLimit int `json:"match_limit,omitempty"`

	// Long asks for an entry larger than a packet in RplyJournalPart
	// pieces (since 4.23.0). Without it, and from an older server, the
	// end of its message is cut.
	Long bool `json:"long,omitempty"`

	// Limit caps the number of matching events returned. Zero or
	// negative means "no cap"; positive limits keep the most recent N.
	Limit int `json:"limit,omitempty"`

	// NoBacklog, on a subscription, sends no buffered entry: only what is
	// logged after the request (since 4.23.0; journalctl -f -n 0). A
	// server that does not know the key sends the backlog, cut to Limit.
	// It does not use the wall clock, which can step back.
	NoBacklog bool `json:"no_backlog,omitempty"`
}

// EffectiveLimit is the cut the server applies after the filter:
// Limit, or else MatchLimit; 0 for none.
func (req JournalQueryRequest) EffectiveLimit() int {
	if req.Limit > 0 {
		return req.Limit
	}
	if req.MatchLimit > 0 {
		return req.MatchLimit
	}
	return 0
}

// ToFilter converts the wire request into the journal package's own
// QueryFilter type. The two are kept separate so pkg/control isn't
// pinned to internal journal struct shapes. Exported so slinit-journalctl
// can reuse the same conversion when reading a JSONL file directly
// (--file bypasses the socket path but must apply identical filter
// semantics for bit-identical output).
func (req JournalQueryRequest) ToFilter() journal.QueryFilter {
	f := journal.QueryFilter{
		Units:              req.Units,
		Since:              req.Since,
		Until:              req.Until,
		Identifiers:        req.Identifiers,
		ExcludeIdentifiers: req.ExcludeIdentifiers,
		GrepPattern:        req.GrepPattern,
		GrepInsensitive:    req.GrepInsensitive,
		InvocationID:       req.InvocationID,
		Namespace:          req.Namespace,
		BootID:             req.BootID,
		Matches:            req.Matches,
	}
	if req.PrioritySet {
		f.MinPriority = journal.Priority(req.MinPriority)
		f.PriorityFrom = journal.Priority(req.PriorityFrom)
	} else {
		f.MinPriority = -1 // journal.QueryFilter's "disabled" sentinel
	}
	if len(req.Transports) > 0 {
		f.Transports = make([]journal.Transport, len(req.Transports))
		for i, t := range req.Transports {
			f.Transports[i] = journal.Transport(t)
		}
	}
	return f
}

// journalEntryPayload encodes evt for one RplyJournalEntry packet. The ring
// takes a message up to journal.MaxMessageLen, but a packet carries at most
// MaxPayloadSize bytes, and a write past that failed and closed the
// connection, so one long log line in the ring cut every query that reached
// it short. A message too long for a packet is cut at its end to fit;
// false when even without it the event does not.
func journalEntryPayload(evt *journal.Event) ([]byte, bool) {
	data, err := evt.MarshalJSONL()
	if err != nil {
		return nil, false
	}
	if len(data) <= MaxPayloadSize {
		return data, true
	}
	cut := *evt
	for len(data) > MaxPayloadSize && cut.Msg != "" {
		// A byte of the message is at least a byte of the encoding, so
		// dropping the excess is enough unless the cut splits a rune,
		// whose replacement can encode longer; then it goes round again.
		over := len(data) - MaxPayloadSize
		if over > len(cut.Msg) {
			over = len(cut.Msg)
		}
		cut.Msg = cut.Msg[:len(cut.Msg)-over]
		if data, err = cut.MarshalJSONL(); err != nil {
			return nil, false
		}
	}
	return data, len(data) <= MaxPayloadSize
}

// peerGone reports whether the client has closed the connection, or the
// server has. A client that only ended its requests is still there.
func (c *Connection) peerGone() bool {
	sc, ok := c.conn.(syscall.Conn)
	if !ok {
		return false
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return true
	}
	gone := false
	err = rc.Control(func(fd uintptr) {
		p := []unix.PollFd{{Fd: int32(fd)}} // POLLHUP needs no asking
		n, _ := unix.Poll(p, 0)
		gone = n > 0 && p[0].Revents&(unix.POLLHUP|unix.POLLERR) != 0
	})
	return gone || err != nil
}

// handleJournalQuery reads a JSON-encoded JournalQueryRequest, resolves
// it against the process-wide journal ring buffer, and streams matching
// events back as RplyJournalEntry packets followed by RplyJournalDone.
//
// The response pattern mirrors CmdListServices5 (multi-packet stream +
// terminal marker). Each RplyJournalEntry carries the raw JSONL bytes
// produced by Event.MarshalJSONL, so clients need only a JSON parser —
// they don't need to link against pkg/journal to decode.
//
// Errors surface as RplyJournalErr with a UTF-8 diagnostic. The client
// (slinit-journalctl) prints them verbatim.
func (c *Connection) handleJournalQuery(payload []byte) error {
	buf := journal.GlobalBuffer()
	if buf == nil {
		return c.writePacket(RplyJournalErr, []byte("journal: no buffer available (SetGlobal not called)"))
	}

	var req JournalQueryRequest
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &req); err != nil {
			return c.writePacket(RplyJournalErr, []byte(fmt.Sprintf("journal: bad request: %v", err)))
		}
	}

	filter := req.ToFilter()
	if err := filter.CompileGrep(); err != nil {
		return c.writePacket(RplyJournalErr, []byte(fmt.Sprintf("journal: bad grep pattern: %v", err)))
	}
	if err := filter.CompileMatches(); err != nil {
		return c.writePacket(RplyJournalErr, []byte(fmt.Sprintf("journal: bad match: %v", err)))
	}
	if err := filter.CompileUnits(); err != nil {
		return c.writePacket(RplyJournalErr, []byte(fmt.Sprintf("journal: bad unit: %v", err)))
	}
	if err := filter.CompileIdentifiers(); err != nil {
		return c.writePacket(RplyJournalErr, []byte(fmt.Sprintf("journal: bad identifier: %v", err)))
	}
	// Before the ring is read: this may be slinit-journald, which has just
	// bound its socket.
	journal.GlobalExpectListener()
	events, _ := buf.QueryUntil(filter, req.EffectiveLimit(), c.peerGone)
	if c.peerGone() {
		return errConnClosed
	}
	for _, evt := range events {
		data, ok := []byte(nil), false
		if req.Long {
			var err error
			data, err = evt.MarshalJSONL()
			ok = err == nil
			for ok && len(data) > MaxPayloadSize {
				if err := c.writePacket(RplyJournalPart, data[:MaxPayloadSize]); err != nil {
					return err
				}
				data = data[MaxPayloadSize:]
			}
		} else {
			data, ok = journalEntryPayload(evt)
		}
		if !ok {
			// One oversized/broken event should not sink the whole
			// stream — skip it and keep going. The dropped counter on
			// the emitter side would surface these; slinit-journalctl
			// users just see "one fewer entry".
			continue
		}
		if err := c.writePacket(RplyJournalEntry, data); err != nil {
			return err
		}
	}
	return c.writePacket(RplyJournalDone, nil)
}

// handleJournalSubscribe streams historical events matching the filter
// (like handleJournalQuery does) and then keeps the connection open,
// pushing every subsequent Emit that matches. Terminates when the
// client closes its end of the socket — detected as a write failure
// on the next RplyJournalEntry attempt.
//
// The subscription buffer is sized at 512 slots; a burst of that many
// events between two select iterations gets dropped for slow readers
// rather than blocking the daemon. That matches systemd-journald's
// "we favor liveness over completeness for follow readers" behavior.
func (c *Connection) handleJournalSubscribe(payload []byte) error {
	var req JournalQueryRequest
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &req); err != nil {
			return c.writePacket(RplyJournalErr, []byte(fmt.Sprintf("journal: bad request: %v", err)))
		}
	}
	filter := req.ToFilter()
	if err := filter.CompileGrep(); err != nil {
		return c.writePacket(RplyJournalErr, []byte(fmt.Sprintf("journal: bad grep pattern: %v", err)))
	}
	if err := filter.CompileMatches(); err != nil {
		return c.writePacket(RplyJournalErr, []byte(fmt.Sprintf("journal: bad match: %v", err)))
	}
	if err := filter.CompileUnits(); err != nil {
		return c.writePacket(RplyJournalErr, []byte(fmt.Sprintf("journal: bad unit: %v", err)))
	}
	if err := filter.CompileIdentifiers(); err != nil {
		return c.writePacket(RplyJournalErr, []byte(fmt.Sprintf("journal: bad identifier: %v", err)))
	}

	// Clear the read deadline set by (*Connection).serve. The
	// dispatch loop stamps a 30s read deadline before every
	// ReadPacket so it can re-check ctx.Done on a wedged connection;
	// that deadline is fine for the request/response commands. It
	// is NOT fine for subscribe: the follow session is one-way
	// (client sends nothing after the initial CmdJournalSubscribe),
	// so the io.Copy(io.Discard, c.conn) below has to block on Read
	// indefinitely until the client actually closes its end. With
	// the deadline still armed, io.Copy trips after 30s with a
	// timeout error, `done` closes, this handler returns, and the
	// connection becomes orphaned — the client sits forever on
	// ReadPacket for events that will never come, and slinit-
	// journalctl -f appears to "hang after ~30s". The deadline is
	// re-armed by the serve loop on the next iteration, which we
	// never reach because subscribe is terminal.
	if tc, ok := c.conn.(interface{ SetReadDeadline(time.Time) error }); ok {
		_ = tc.SetReadDeadline(time.Time{})
	}

	// 1. Subscribe BEFORE reading the backlog. Subscribing after it left
	// a gap: whatever was emitted while the backlog was being written
	// (a slow client blocks the write) was in neither, and a follower
	// silently missed it. An event pushed between the subscription and
	// the backlog query is in both; the backlog's events are remembered
	// so the live loop does not send them twice.
	//
	// A nil channel means no global emitter (test / embedded mode):
	// nothing to follow, which is answered after the backlog, as before.
	ch, cancel := journal.GlobalSubscribe(512)
	if ch != nil {
		defer cancel()
	}

	// 2. Backlog — matches user expectation for `slinit-journalctl -f`
	// (systemd prints last N then follows). Only if a buffer exists.
	var sent map[*journal.Event]struct{}
	if buf := journal.GlobalBuffer(); buf != nil && !req.NoBacklog {
		past, _ := buf.QueryUntil(filter, req.EffectiveLimit(), c.peerGone)
		if c.peerGone() {
			return errConnClosed
		}
		sent = make(map[*journal.Event]struct{}, len(past))
		for _, evt := range past {
			sent[evt] = struct{}{}
			data, ok := journalEntryPayload(evt)
			if !ok {
				continue
			}
			if err := c.writePacket(RplyJournalEntry, data); err != nil {
				return err
			}
		}
	}

	if ch == nil {
		return c.writePacket(RplyJournalErr, []byte("journal: no emitter available"))
	}

	// Watcher goroutine: a follow session is one-way (client sends
	// nothing after the initial CmdJournalSubscribe payload), so we
	// can use a blocking read to detect connection close. When the
	// client hangs up (or the server calls Stop), io.Copy returns
	// and closes done — the main select breaks the fan-out loop so
	// this handler doesn't leak past its connection.
	done := make(chan struct{})
	crashguard.Go("control.handleJournalSubscribe", func() {
		_, _ = io.Copy(io.Discard, c.conn)
		close(done)
	})

	for {
		select {
		case evt, ok := <-ch:
			if !ok {
				return nil
			}
			// Already sent with the backlog. The set is not dropped at
			// the first event that is not in it: one that the filter
			// rejects, or older than the backlog's limit, can come on
			// the channel before one that is.
			if _, dup := sent[evt]; dup {
				delete(sent, evt)
				continue
			}
			if !filter.Match(evt) {
				continue
			}
			data, ok := journalEntryPayload(evt)
			if !ok {
				continue
			}
			if err := c.writePacket(RplyJournalEntry, data); err != nil {
				// Client closed. Return nil (not err) — a follow session
				// ending is normal, not a protocol failure worth logging.
				return nil
			}
		case <-done:
			return nil
		}
	}
}
