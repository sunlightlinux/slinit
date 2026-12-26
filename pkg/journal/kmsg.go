package journal

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// KmsgPath is the kernel ring-buffer device that produces one line
// per kernel log message. Reading it never blocks unless SEEK_END is
// used — the reader positions itself at the tail of the buffer
// (bypassing history that's already been aged out) and then blocks
// on read for new messages, like tail -f on a growing file.
const KmsgPath = "/dev/kmsg"

// KmsgReader consumes /dev/kmsg and emits each kernel message as an
// Event with Transport=kernel. Run in a background goroutine; call
// Stop or cancel the context to shut down cleanly.
//
// Line format per kernel documentation (Documentation/ABI/testing/dev-kmsg):
//
//	PRIORITY,SEQNUM,MICROSECONDS,FLAG[,KEY=VALUE...];MESSAGE
//	 KEY=VALUE (starts with a space; zero or more lines)
//
// Where:
//   - PRIORITY is the combined facility + severity (facility 0 = kern,
//     severity 0..7 as usual)
//   - SEQNUM is monotonic message index
//   - MICROSECONDS is monotonic time since boot × 1000
//   - FLAG is 'c' for a message continued to next line, '-' otherwise
//   - The header's own KEY=VALUE pairs are not used.
//   - MESSAGE is the free-form log text, with what is not printable
//     ASCII in it, and a backslash, as \xNN (kmsgUnescape).
//   - The lines after it that start with a space are the record's
//     dictionary, what the driver attached with dev_printk():
//     SUBSYSTEM=pci, DEVICE=+pci:0000:04:00.0. They belong to the
//     message above them and become its KERNEL_SUBSYSTEM /
//     KERNEL_DEVICE fields, as systemd-journald's _KERNEL_SUBSYSTEM /
//     _KERNEL_DEVICE. They are not messages: emitted as such, they
//     were close to half of the kernel lines of a laptop's boot.
type KmsgReader struct {
	emitter *Emitter
	file    *os.File
	stop    chan struct{}
	done    chan struct{}

	// next is the number the next record should have, 0 before the first.
	next uint64
}

// NewKmsgReader opens /dev/kmsg for reading. Returns an error if the
// device is missing (unusual — kmsg has been available since Linux
// 3.5) or if we lack permission (need CAP_SYSLOG or read access; PID
// 1 has both). Callers that treat kmsg as optional should silently
// ignore ENOENT / EACCES here.
func NewKmsgReader(emitter *Emitter) (*KmsgReader, error) {
	if emitter == nil {
		return nil, errors.New("journal: kmsg reader needs emitter")
	}
	f, err := os.OpenFile(KmsgPath, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("journal: open %s: %w", KmsgPath, err)
	}

	// Default position on /dev/kmsg is the FIRST record still in the
	// kernel's ring buffer — reading from open replays the whole
	// current-boot dmesg and then blocks (EAGAIN → poll) for new
	// entries. This matches systemd-journald's --dmesg behaviour and
	// is what operators expect from `slinit-journalctl -k`.
	//
	// (The prior version seeked to SEEK_END here, which skipped the
	// entire boot log. Slinit starts after the kernel's noisy init
	// phase, so on a static system nothing NEW arrives to fill the
	// -k output — the buffer looked empty.)

	return &KmsgReader{
		emitter: emitter,
		file:    f,
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}, nil
}

// Run blocks reading kmsg until ctx is done or Stop is called. Each
// line is parsed and Emit'ed. Errors on individual lines are logged
// to stderr (no facility to plumb to slinit's logger from a package
// this deep) but don't stop the reader — kmsg occasionally emits
// binary noise during firmware handoff and we don't want to give up
// on the whole stream.
func (r *KmsgReader) Run(ctx context.Context) {
	defer close(r.done)

	// Use a scanner with generous buffer — kernel messages can be up
	// to LOG_LINE_MAX (1024 by default) but with continuation lines
	// might extend beyond.
	scanner := newKmsgScanner(r.file)

	// We can't set a read deadline on /dev/kmsg cleanly (it's not a
	// regular socket). Instead poll with a short timeout via
	// nonblocking reads + select on stop channels. The nonblocking
	// file open above means read returns EAGAIN when nothing is
	// available.
	pollTick := time.NewTicker(200 * time.Millisecond)
	defer pollTick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-r.stop:
			return
		default:
		}

		if scanner.Scan() {
			chunk := scanner.Text()
			if n := r.missed(chunk); n > 0 {
				_ = r.emitter.Emit(kmsgMissedEvent(n))
			}
			for _, evt := range parseKmsgRecords(chunk) {
				_ = r.emitter.Emit(evt)
			}
			continue
		}
		if err := scanner.Err(); err != nil {
			// EAGAIN means no data yet; other errors we surface.
			if kmsgRetryable(err) {
				// Reset scanner state — bufio.Scanner won't resume
				// after error unless we reconstitute it.
				scanner = newKmsgScanner(r.file)
				select {
				case <-ctx.Done():
					return
				case <-r.stop:
					return
				case <-pollTick.C:
					continue
				}
			}
			// Stop closed the file under the read: not an error.
			if errors.Is(err, os.ErrClosed) {
				return
			}
			// Non-recoverable read error. Bail so caller sees Run
			// return; caller can restart if desired.
			fmt.Fprintf(os.Stderr, "journal: kmsg read error: %v\n", err)
			return
		}
		// scanner.Scan() returned false with no error → EOF-like
		// state on nonblocking fd. Wait for more data.
		select {
		case <-ctx.Done():
			return
		case <-r.stop:
			return
		case <-pollTick.C:
			scanner = newKmsgScanner(r.file)
		}
	}
}

// missed is how many records were overwritten between the last chunk and
// this one, by the kernel's numbers of them, and takes note of this one's.
// What was gone before the first record read is not counted: after a soft
// reboot that is most of the uptime's.
func (r *KmsgReader) missed(chunk string) (n uint64) {
	for line := range strings.SplitSeq(chunk, "\n") {
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		header, _, ok := strings.Cut(line, ";")
		parts := strings.SplitN(header, ",", 3)
		if !ok || len(parts) < 3 {
			continue
		}
		seq, err := strconv.ParseUint(parts[1], 10, 64)
		if err != nil || seq == math.MaxUint64 {
			continue
		}
		if r.next != 0 && seq > r.next {
			n += seq - r.next
		}
		r.next = seq + 1
	}
	return n
}

// messageJournalMissed is SD_MESSAGE_JOURNAL_MISSED, the MESSAGE_ID
// systemd-journald says the same with.
const messageJournalMissed = "e9bf28e6e834481bb6f48f548ad13606"

func kmsgMissedEvent(n uint64) *Event {
	return &Event{
		Msg:              fmt.Sprintf("Missed %d kernel messages", n),
		Prio:             PriorityWarning,
		SyslogIdentifier: "slinit",
		Fields:           map[string]string{"MESSAGE_ID": messageJournalMissed},
	}
}

// kmsgUnescape undoes the \xNN the kernel writes in /dev/kmsg for a
// backslash, a control character and every byte that is not ASCII, as
// systemd-journald does. A NUL stays as it was written, and so does the
// whole text when the bytes are no UTF-8: the journal's way to the disk
// has no place for those, and the escapes say more than a U+FFFD.
func kmsgUnescape(s string) string {
	if !strings.Contains(s, `\x`) {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && s[i+1] == 'x' {
			if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil && v != 0 {
				b = append(b, byte(v))
				i += 3
				continue
			}
		}
		b = append(b, s[i])
	}
	if !utf8.Valid(b) {
		return s
	}
	return string(b)
}

// kmsgRetryable reports whether Run reads on after a read error. EPIPE
// is the kernel saying records were overwritten before they were read
// (the ring wrapped under a burst of messages); the next read returns
// the oldest record still there, so the reader carries on, as
// systemd-journald does. It used to stop reading /dev/kmsg for the rest
// of the boot.
func kmsgRetryable(err error) bool {
	return errors.Is(err, unix.EAGAIN) || errors.Is(err, io.EOF) || errors.Is(err, unix.EPIPE)
}

// Stop signals Run to return. Idempotent — safe to call multiple
// times. Blocks until Run has fully exited so a caller can rely on
// no more Emit calls happening from this reader after Stop returns.
//
// The file is closed before the wait, not after. Go puts the
// nonblocking fd in its netpoller, so a read parks until the kernel
// logs something instead of returning EAGAIN, and Run never looks at
// r.stop while parked. Closing the file is what wakes it: a slinit
// that was not PID 1 but could read /dev/kmsg (root with -u or -m, a
// privileged container) hung on exit until the next kernel message.
func (r *KmsgReader) Stop() {
	select {
	case <-r.stop:
		// already closed
	default:
		close(r.stop)
	}
	_ = r.file.Close()
	<-r.done
}

// newKmsgScanner returns a scanner whose tokens are whole chunks of
// lines: everything read so far up to the last newline. One read of
// /dev/kmsg returns one record, its dictionary lines included, so a
// token is a record with the lines that belong to it. A line scanner
// handed them over one at a time, and a message could only have been
// joined to its dictionary by holding it back until the next record
// arrived, which for the last message before a quiet spell is never.
func newKmsgScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 64*1024)
	scanner.Split(splitKmsgChunk)
	return scanner
}

// splitKmsgChunk is the bufio.SplitFunc of newKmsgScanner.
func splitKmsgChunk(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// kmsgDictFields maps the dictionary keys the kernel attaches to a
// record to the field they are stored under. Other keys are dropped.
var kmsgDictFields = map[string]string{
	"SUBSYSTEM": "KERNEL_SUBSYSTEM",
	"DEVICE":    "KERNEL_DEVICE",
}

// parseKmsgRecords turns a chunk of /dev/kmsg lines into events: one
// per header line, with the dictionary lines under it (they start with
// a space) as its fields. A dictionary line with no record above it,
// or under one that did not parse, is dropped.
func parseKmsgRecords(chunk string) []*Event {
	var out []*Event
	var cur *Event
	own := false // cur.Fields is cur's own map, not a shared one
	for len(chunk) > 0 {
		line := chunk
		if i := strings.IndexByte(chunk, '\n'); i >= 0 {
			line, chunk = chunk[:i], chunk[i+1:]
		} else {
			chunk = ""
		}
		if line == "" {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			if cur = parseKmsgLine(line); cur != nil {
				out = append(out, cur)
				own = stampKmsgSource(cur, line)
			} else {
				own = false
			}
			continue
		}
		if cur == nil {
			continue
		}
		key, val, ok := strings.Cut(strings.TrimLeft(line, " \t"), "=")
		name := kmsgDictFields[key]
		if !ok || name == "" || len(val) > MaxFieldValueLen {
			continue
		}
		if !own {
			// parseKmsgLine's Fields are the shared map of the
			// facility (FacilityFields): a copy takes the rest.
			f := make(map[string]string, len(cur.Fields)+2)
			for k, v := range cur.Fields {
				f[k] = v
			}
			cur.Fields, own = f, true
		}
		cur.Fields[name] = kmsgUnescape(val)
	}
	return out
}

// parseKmsgLine turns the header line of a /dev/kmsg record into an
// Event. Returns nil for a line that is not one: a dictionary line
// (parseKmsgRecords attaches those) or one that fails to parse.
func parseKmsgLine(line string) *Event {
	if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
		return nil
	}

	// Split header/message on the first ';'.
	semi := strings.IndexByte(line, ';')
	if semi < 0 {
		return nil
	}
	header := line[:semi]
	msg := line[semi+1:]

	// Header is comma-separated: PRIORITY,SEQNUM,USEC,FLAG[,KV...]
	// We only need PRIORITY and USEC.
	parts := strings.Split(header, ",")
	if len(parts) < 3 {
		return nil
	}

	pri64, err := strconv.ParseUint(parts[0], 10, 32)
	if err != nil {
		return nil
	}
	sev := Priority(pri64 & 0x7)
	// The facility is kern for the kernel's own messages; a process
	// that writes to /dev/kmsg gets user unless it names another.
	// systemd-journald records it either way.
	fac := int(pri64 >> 3)

	// USEC is the kernel's own clock; stampKmsgSource records it. The
	// event's Ts, Mts and Bts stay the time the record was read: the
	// binary journal looks entries up by Ts, which has to grow in the
	// order they are written, and a boot's backlog read at start-up is
	// older than what was written before it.
	_ = parts[2]

	e := &Event{
		Prio:      sev,
		Transport: TransportKernel,
		Unit:      "kernel",
		Fields:    FacilityFields(fac),
	}
	if fac != 0 {
		// A process wrote it, as "dracut: ..." or "name[123]: ...".
		var pid string
		if e.SyslogIdentifier, pid, msg = parseSyslogIdent(msg); pid != "" {
			e.Fields = withSyslogPID(e.Fields, pid)
		}
	}
	e.Msg = kmsgUnescape(msg)
	return e
}

// Kernel timestamps are stored in these fields (microseconds) next to
// the time the record was read, as systemd-journald's
// _SOURCE_MONOTONIC_TIMESTAMP= and _SOURCE_BOOTTIME_TIMESTAMP=.
const (
	SourceMonotonicField = "SOURCE_MONOTONIC_TIMESTAMP"
	SourceBoottimeField  = "SOURCE_BOOTTIME_TIMESTAMP"
)

// kmsgClocks returns CLOCK_MONOTONIC and CLOCK_BOOTTIME in ns, or
// ok=false. A seam for tests.
var kmsgClocks = func() (mono, boot int64, ok bool) {
	m := rawMonotonicNanos()
	b := boottimeNanos()
	return m, b, b != 0
}

// kmsgClockOf says which of CLOCK_MONOTONIC and CLOCK_BOOTTIME the
// kernel timestamp u (ns) is in, given both clocks now (ns). The
// kernel's clock is neither: it is not the timekeeping clocksource,
// drifts against both, and depending on hardware and suspend mode it
// counts the time spent suspended or does not. While the machine has
// not been suspended the two clocks are one and u serves for both.
// Afterwards, a record is read soon after it is logged, so u is near
// the clock the kernel's follows; one ahead of CLOCK_MONOTONIC by more
// than drift explains (1 s and 0.1% of the uptime) is not in it, which also
// catches the records the kernel logs while suspending, read after the
// resume. Same heuristic as systemd-journald's.
func kmsgClockOf(u, m, b int64) (mono, boot bool) {
	if d := b - m; d < int64(time.Second) && d > -int64(time.Second) {
		return true, true
	}
	if u > m+int64(time.Second)+m/1000 {
		return false, true
	}
	if abs64(u-m) <= abs64(u-b) {
		return true, false
	}
	return false, true
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// stampKmsgSource gives a kernel record the kernel's own timestamp
// (the third field of its header line) in the field of the clock it
// appears to be in. It reports whether e.Fields is now e's own map.
func stampKmsgSource(e *Event, line string) bool {
	parts := strings.SplitN(line, ",", 4)
	if len(parts) < 3 {
		return false
	}
	usec, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || usec < 0 || usec > math.MaxInt64/1000 {
		return false
	}
	m, b, ok := kmsgClocks()
	if !ok {
		return false
	}
	mono, boot := kmsgClockOf(usec*1000, m, b)
	f := make(map[string]string, len(e.Fields)+4)
	for k, v := range e.Fields {
		f[k] = v
	}
	if mono {
		f[SourceMonotonicField] = strconv.FormatInt(usec, 10)
	}
	if boot {
		f[SourceBoottimeField] = strconv.FormatInt(usec, 10)
	}
	e.Fields = f
	return true
}
