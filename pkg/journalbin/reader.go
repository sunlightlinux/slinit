package journalbin

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// Reader iterates events from a .journal file in on-disk order (which
// equals arrival order — Writer only appends). Concurrent-safe for
// read: multiple Readers can share an *os.File-backed reader by
// calling NewReader on the same path separately.
//
// v1 does NOT bisect (that's B2b — needs ENTRY_ARRAY chain). Iter
// walks every object linearly, filters to ENTRY, and rebuilds the
// journal.Event from item offsets → DATA payloads.
type Reader struct {
	f *os.File
	// src is where the object reads go: f, or a block cache over it
	// while Iter or MultiReader.Iter runs.
	src      io.ReaderAt
	header   *Header
	fileSize uint64

	// During Iter, every DATA payload of at least sharedPayloadMin
	// bytes is read once and shared by the events of every entry that
	// names it; sharedLeft is how many more such bytes may be read.
	shared     map[uint64]string
	sharedLeft uint64
}

// sharedPayloadMin is the smallest DATA payload Iter shares between
// entries. Any number of entries may name one DATA object, and each
// used to get its own copy: 2000 tiny entries naming one 64 KiB payload
// made a 225 KB file hand back 124 MiB, all of it kept by
// slinit-journalctl --file. A smaller payload costs at most
// sharedPayloadMin/16 times the 16-byte item that names it, so it is
// copied, keeping Iter's memory off payloads no entry repeats.
const sharedPayloadMin = 256

// OpenReader opens path read-only and validates the header. Returns
// an error if the file is missing, unreadable, has bad magic, or
// claims an unknown incompat flag.
func OpenReader(path string) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("journalbin: open %s: %w", path, err)
	}
	r, err := NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return r, nil
}

// NewReader is OpenReader for a file already open, which the Reader
// takes over: its Close closes f. On an error f stays the caller's.
func NewReader(f *os.File) (*Reader, error) {
	path := f.Name()
	hdrBuf := make([]byte, HeaderSize)
	if _, err := f.ReadAt(hdrBuf, 0); err != nil {
		return nil, fmt.Errorf("journalbin: read header %s: %w", path, err)
	}
	h, err := DecodeHeader(hdrBuf)
	if err != nil {
		return nil, fmt.Errorf("journalbin: header %s: %w", path, err)
	}
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("journalbin: stat %s: %w", path, err)
	}
	return &Reader{f: f, src: f, header: h, fileSize: uint64(st.Size())}, nil
}

// checkBounds validates that a [off, off+size) window falls within
// the file we opened. Overflow-safe: uses fileSize-off arithmetic
// so a hostile Size near uint64.Max can't sneak past a naive
// off+size > fileSize check. Every read path that trusts a size
// field from disk must call this before allocating.
func (r *Reader) checkBounds(off, size uint64) error {
	if off > r.fileSize {
		return fmt.Errorf("journalbin: offset %d past file end %d: %w",
			off, r.fileSize, ErrObjectBounds)
	}
	if size > r.fileSize-off {
		return fmt.Errorf("journalbin: obj at %d claims size %d past file end %d: %w",
			off, size, r.fileSize, ErrObjectBounds)
	}
	return nil
}

// Close releases the underlying file. Idempotent.
func (r *Reader) Close() error {
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

// Header returns a pointer to the parsed on-disk header. Read-only —
// mutating it does not affect the file.
func (r *Reader) Header() *Header { return r.header }

// EntryOffsets walks the ENTRY_ARRAY chain and returns every entry
// offset in on-disk order (which is arrival order — Writer only
// appends). Empty when the file has no entries. Useful for callers
// that want random access to entries without a linear file scan.
// Entries past the header's tail object offset are not returned: the
// header is written last, so they were never completed.
func (r *Reader) EntryOffsets() ([]uint64, error) {
	end := r.header.TailObjectOffset
	if end < HeaderSize {
		end = ^uint64(0)
	}
	var out []uint64
	if err := walkEntryOffsets(r.f, r.header.EntryArrayOffset, end, func(off uint64) bool {
		out = append(out, off)
		return true
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// SeekRealtime returns the offset of the first ENTRY with realtime
// >= targetUsec. Returns (0, false) if no such entry exists (target
// is past the tail). Uses the ENTRY_ARRAY chain built by the Writer,
// which gives O(N) walk + O(log K) bisect within the array holding
// the target. For B2b we implement the straightforward "walk arrays
// until we find one whose head realtime >= target, then bisect that
// array"; upgrading to a bisect across arrays needs per-array
// realtime metadata that systemd doesn't store either.
//
// Callers wanting `--since`/`--until` semantics call SeekRealtime
// once and iterate forward via readEntryAt on each offset.
func (r *Reader) SeekRealtime(targetUsec uint64) (uint64, bool, error) {
	offsets, err := r.EntryOffsets()
	if err != nil {
		return 0, false, err
	}
	if len(offsets) == 0 {
		return 0, false, nil
	}
	// Bisect on realtime by reading each candidate's ENTRY realtime
	// field (offset within entry = ObjectHeaderSize + 8 seqnum = 24).
	lo, hi := 0, len(offsets)
	for lo < hi {
		mid := (lo + hi) / 2
		rt, err := r.entryRealtimeAt(offsets[mid])
		if err != nil {
			return 0, false, err
		}
		if rt < targetUsec {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == len(offsets) {
		return 0, false, nil
	}
	return offsets[lo], true, nil
}

// entryRealtimeAt reads just the realtime microseconds field from
// the ENTRY at `off` without pulling the whole entry / resolving
// items. Used by SeekRealtime for its bisect loop.
func (r *Reader) entryRealtimeAt(off uint64) (uint64, error) {
	// Layout: ObjectHeader(16) + seqnum(8) + realtime(8) at offset 24.
	var buf [8]byte
	if _, err := r.f.ReadAt(buf[:], int64(off)+int64(ObjectHeaderSize+8)); err != nil {
		return 0, fmt.Errorf("journalbin: read entry realtime at %d: %w", off, err)
	}
	return binary.LittleEndian.Uint64(buf[:]), nil
}

// entryKeyAt reads the realtime, monotonic and boot-id fields of the
// ENTRY at `off`, which follow the 16-byte object header and the
// 8-byte seqnum in that order.
func (r *Reader) entryKeyAt(off uint64) (realtime, monotonic uint64, boot [16]byte, err error) {
	var buf [8 + 8 + 16]byte
	if _, err := r.src.ReadAt(buf[:], int64(off)+int64(ObjectHeaderSize+8)); err != nil {
		return 0, 0, boot, fmt.Errorf("journalbin: read entry key at %d: %w", off, err)
	}
	copy(boot[:], buf[16:32])
	return binary.LittleEndian.Uint64(buf[0:8]), binary.LittleEndian.Uint64(buf[8:16]), boot, nil
}

// EntryKey reads the realtime and monotonic times (µs) and the boot ID
// (32 hex digits) of the ENTRY at off, without resolving its data: what
// a caller looking for particular entries reads before deciding to
// decode one with ReadEntryAt.
func (r *Reader) EntryKey(off uint64) (realtime, monotonic uint64, boot string, err error) {
	if err := r.checkBounds(off, ObjectHeaderSize+8+8+8+16); err != nil {
		return 0, 0, "", err
	}
	rt, mono, b, err := r.entryKeyAt(off)
	if err != nil {
		return 0, 0, "", err
	}
	return rt, mono, encodeUUIDHex(b[:]), nil
}

// ReadEntryAt is the public counterpart to readEntryAt — resolves
// the ENTRY at `off` back into a journal.Event. Used by sd_journal
// API callers that already have offsets from SeekRealtime /
// EntryOffsets and want the full event.
func (r *Reader) ReadEntryAt(off uint64) (*journal.Event, error) {
	if err := r.checkBounds(off, ObjectHeaderSize); err != nil {
		return nil, err
	}
	var hdrBuf [ObjectHeaderSize]byte
	if _, err := r.src.ReadAt(hdrBuf[:], int64(off)); err != nil {
		return nil, fmt.Errorf("journalbin: read object header at %d: %w", off, err)
	}
	oh, err := DecodeObjectHeader(hdrBuf[:])
	if err != nil {
		return nil, err
	}
	if oh.Type != ObjectEntry {
		return nil, fmt.Errorf("journalbin: expected ENTRY at %d, got %s", off, oh.Type)
	}
	if err := r.checkBounds(off, oh.Size); err != nil {
		return nil, err
	}
	return r.readEntryAt(off, oh.Size)
}

// Iter walks the file linearly and calls fn once per ENTRY object,
// yielding the reconstructed journal.Event. Stops when fn returns
// false or the arena ends. Returns an error on I/O or corruption.
func (r *Reader) Iter(fn func(*journal.Event) bool) error {
	return r.IterPicked(nil, func(_ EntryInfo, evt *journal.Event) bool { return fn(evt) })
}

// EntryInfo is what an ENTRY says without its fields: where it is, its
// times in nanoseconds (the format keeps microseconds) and its boot.
type EntryInfo struct {
	Offset  uint64
	Ts, Mts int64
	BootID  string
}

// IterPicked is Iter that asks pick, when it is not nil, about each ENTRY
// first. The fields of an entry are most of the cost of reading it: they
// are read, and fn called, only for those pick says true for.
func (r *Reader) IterPicked(pick func(EntryInfo) bool, fn func(EntryInfo, *journal.Event) bool) error {
	return r.IterLooked(pick, nil, fn)
}

// IterLooked is IterPicked that, when look is not nil, judges each ENTRY
// picked by the few fields look names before it reads them all (look.go).
// fn is called for those look.Match says true for.
func (r *Reader) IterLooked(pick func(EntryInfo) bool, look *Look, fn func(EntryInfo, *journal.Event) bool) error {
	// Bounded by the file size we saw at Open. If a writer is
	// concurrently appending, we simply won't see events past our
	// initial read horizon — the reader semantics match what
	// systemd's sd_journal_next does with a static-file view.
	fileSize := r.fileSize
	// Nor past the header's tail: the header is written last, so what
	// lies beyond it is an append the writer did not finish, torn
	// wherever it died.
	if t := r.header.TailObjectOffset; t >= HeaderSize && t < fileSize {
		fileSize = t
	}

	r.shared, r.sharedLeft = map[uint64]string{}, fileSize
	r.src = newBlockCache(r.f)
	defer func() { r.shared, r.src = nil, r.f }()

	hdrBuf := make([]byte, ObjectHeaderSize)
	var boot [16]byte
	info := EntryInfo{BootID: encodeUUIDHex(boot[:])}
	var quick *looker
	if look != nil {
		quick = newLooker(r, look)
	}
	off := uint64(HeaderSize)
	for off < fileSize {
		if _, err := r.src.ReadAt(hdrBuf, int64(off)); err != nil {
			if err == io.EOF {
				break
			}
			return fmt.Errorf("journalbin: read object header at %d: %w", off, err)
		}
		oh, err := DecodeObjectHeader(hdrBuf)
		if err != nil {
			return fmt.Errorf("journalbin: decode object header at %d: %w", off, err)
		}
		if oh.Size < ObjectHeaderSize {
			return fmt.Errorf("journalbin: object size %d < header size %d at %d",
				oh.Size, ObjectHeaderSize, off)
		}
		// Overflow-safe bounds check. `off + oh.Size` can wrap on a
		// hostile Size near uint64.Max, sneaking past a naive
		// `off+size > fileSize`. Rewriting as `oh.Size > fileSize-off`
		// keeps the arithmetic entirely inside the file-size domain
		// (fileSize-off is guaranteed non-negative because we enter
		// the loop only when off < fileSize).
		if oh.Size > fileSize-off {
			return fmt.Errorf("journalbin: object at %d claims size %d, past file end %d: %w",
				off, oh.Size, fileSize, ErrObjectBounds)
		}
		next := off + AlignUp(oh.Size)
		// Forward-progress guard. AlignUp(oh.Size) can wrap on a huge
		// Size and land next <= off, which would loop the walker
		// forever (fuzz timeout in FuzzJournalBinaryOpenReader
		// surfaced this exact shape). The bounds check above catches
		// the extreme case but not the boundary where AlignUp
		// overflows exactly to (fileSize-off); belt-and-suspenders
		// check ensures the walker always terminates.
		if next <= off {
			return fmt.Errorf("journalbin: object at %d has non-progressing size %d (aligned wrapped)",
				off, oh.Size)
		}

		if oh.Type == ObjectEntry {
			if oh.Size < minEntryObjectSize {
				return fmt.Errorf("journalbin: entry at %d size %d too small for fixed part", off, oh.Size)
			}
			if pick != nil || quick != nil {
				rt, mono, b, err := r.entryKeyAt(off)
				if err != nil {
					return err
				}
				if b != boot {
					boot, info.BootID = b, encodeUUIDHex(b[:])
				}
				info.Offset, info.Ts, info.Mts = off, int64(rt)*1000, int64(mono)*1000
				if pick != nil && !pick(info) {
					off = next
					continue
				}
			}
			if quick != nil {
				if ok, err := quick.passes(info, oh.Size); err != nil {
					return err
				} else if !ok {
					off = next
					continue
				}
			}
			evt, err := r.readEntryAt(off, oh.Size)
			if err != nil {
				return err
			}
			if pick == nil && quick == nil {
				info = EntryInfo{Offset: off, Ts: evt.Ts, Mts: evt.Mts, BootID: evt.BootID}
			}
			if !fn(info, evt) {
				return nil
			}
		}
		off = next
	}
	return nil
}

// readEntryAt reads and reconstructs an event from the ENTRY object
// at `off` with declared `size` bytes. Resolves each item's DATA
// offset and re-parses the KEY=value payload back into
// journal.Event fields.
func (r *Reader) readEntryAt(off, size uint64) (*journal.Event, error) {
	if size < minEntryObjectSize {
		return nil, fmt.Errorf("journalbin: entry at %d size %d too small for fixed part", off, size)
	}
	body := make([]byte, size)
	if _, err := r.src.ReadAt(body, int64(off)); err != nil {
		return nil, fmt.Errorf("journalbin: read entry at %d: %w", off, err)
	}
	oh, err := DecodeObjectHeader(body)
	if err != nil {
		return nil, err
	}
	// Skip common header, then fixed ENTRY fields.
	i := ObjectHeaderSize
	seqnum := binary.LittleEndian.Uint64(body[i : i+8])
	i += 8
	realtimeUsec := binary.LittleEndian.Uint64(body[i : i+8])
	i += 8
	monotonicUsec := binary.LittleEndian.Uint64(body[i : i+8])
	i += 8
	var bootID [16]byte
	copy(bootID[:], body[i:i+16])
	i += 16
	xorHash := binary.LittleEndian.Uint64(body[i : i+8])
	i += 8

	// Items follow: each 16 bytes (offset(8) + hash(8)).
	itemsBytes := body[i:]
	if len(itemsBytes)%16 != 0 {
		return nil, fmt.Errorf("journalbin: entry at %d items region not multiple of 16 (%d bytes)", off, len(itemsBytes))
	}
	nItems := len(itemsBytes) / 16

	evt := &journal.Event{
		Ts:     int64(realtimeUsec) * 1000, // us → ns
		Mts:    int64(monotonicUsec) * 1000,
		BootID: encodeUUIDHex(bootID[:]),
	}
	if bt, ok := BoottimeFromField(oh.Boottime, int64(monotonicUsec)); ok {
		evt.Bts = bt * 1000
	}
	// Recompute xor_hash for integrity check.
	//
	// Every item may name the same large DATA object, and reading it
	// once per item let a 2 MiB file demand 128 GiB. A repeated item
	// is applied once, and the distinct payloads of one entry, which a
	// writer never overlaps, may not add up to more than the file.
	var xorCheck uint64
	applied := make(map[uint64]struct{}, nItems)
	budget := r.fileSize
	for k := 0; k < nItems; k++ {
		dataOff := binary.LittleEndian.Uint64(itemsBytes[k*16 : k*16+8])
		itemHash := binary.LittleEndian.Uint64(itemsBytes[k*16+8 : k*16+16])
		xorCheck ^= itemHash
		if _, ok := applied[dataOff]; ok {
			continue
		}
		applied[dataOff] = struct{}{}
		payload, err := r.dataPayload(dataOff)
		if err != nil {
			return nil, err
		}
		if uint64(len(payload)) > budget {
			return nil, fmt.Errorf("journalbin: entry at %d: DATA payloads exceed the file size: %w",
				off, ErrObjectBounds)
		}
		budget -= uint64(len(payload))
		applyKV(evt, payload)
	}
	if xorCheck != xorHash {
		return nil, fmt.Errorf("journalbin: entry at %d xor_hash %#x != items xor %#x: %w",
			off, xorHash, xorCheck, ErrHashMismatch)
	}
	// Seqnum stashed as freeform for cursor round-trip; sd_journal
	// API surfaces it via GetCursor.
	if evt.Fields == nil {
		evt.Fields = map[string]string{}
	}
	evt.Fields["_SEQNUM"] = strconv.FormatUint(seqnum, 10)
	return evt, nil
}

// dataPayload returns the payload of the DATA object at off, shared
// with every other entry naming it while Iter runs. The shared payloads
// are distinct objects, which a writer never overlaps, so they may not
// add up to more than the file: DATA headers planted every 16 bytes
// inside one large payload would otherwise each be read whole.
func (r *Reader) dataPayload(off uint64) (string, error) {
	if s, ok := r.shared[off]; ok {
		return s, nil
	}
	payload, err := r.readDataPayloadAt(off)
	if err != nil {
		return "", err
	}
	s := string(payload)
	if r.shared == nil || len(s) < sharedPayloadMin {
		return s, nil
	}
	if uint64(len(s)) > r.sharedLeft {
		return "", fmt.Errorf("journalbin: DATA at %d: payloads read exceed the file size: %w",
			off, ErrObjectBounds)
	}
	r.sharedLeft -= uint64(len(s))
	r.shared[off] = s
	return s, nil
}

// readDataPayloadAt fetches a DATA object at `off` and returns its
// KEY=value payload bytes (without the leading DATA header + hash
// chain metadata).
func (r *Reader) readDataPayloadAt(off uint64) ([]byte, error) {
	payloadLen, err := r.dataPayloadLen(off, make([]byte, ObjectHeaderSize))
	if err != nil || payloadLen == 0 {
		return nil, err
	}
	payload := make([]byte, payloadLen)
	if _, err := r.src.ReadAt(payload, int64(off)+int64(dataFixedPart)); err != nil {
		return nil, fmt.Errorf("journalbin: read data payload at %d: %w", off, err)
	}
	return payload, nil
}

// dataPayloadLen checks the DATA object at off and returns the length of its
// payload. hdrBuf, of ObjectHeaderSize bytes, is scratch.
func (r *Reader) dataPayloadLen(off uint64, hdrBuf []byte) (uint64, error) {
	if err := r.checkBounds(off, ObjectHeaderSize); err != nil {
		return 0, err
	}
	if _, err := r.src.ReadAt(hdrBuf, int64(off)); err != nil {
		return 0, fmt.Errorf("journalbin: read data header at %d: %w", off, err)
	}
	oh, err := DecodeObjectHeader(hdrBuf)
	if err != nil {
		return 0, err
	}
	if oh.Type != ObjectData {
		return 0, fmt.Errorf("journalbin: expected DATA at %d, got %s", off, oh.Type)
	}
	if oh.Size < dataFixedPart {
		return 0, fmt.Errorf("journalbin: DATA at %d size %d < fixed %d", off, oh.Size, dataFixedPart)
	}
	// Guard the whole [off, off+oh.Size) window before trusting the
	// declared size to allocate — the item's dataOff comes from an
	// ENTRY item pointer that Iter doesn't validate individually, so
	// a hostile file can point at a bogus DATA header with Size
	// approaching uint64.Max and make(payloadLen) would panic with
	// "makeslice: len out of range" (FuzzJournalBinaryOpenReader
	// find, seed c959fdb198755a8a).
	if err := r.checkBounds(off, oh.Size); err != nil {
		return 0, err
	}
	return oh.Size - dataFixedPart, nil
}

// applyKV takes a "KEY=value" string from a DATA payload and
// writes it back into the correct journal.Event field. Unknown keys
// land in evt.Fields. The fields share kv's memory.
func applyKV(evt *journal.Event, kv string) {
	eq := strings.IndexByte(kv, '=')
	if eq < 0 {
		// Malformed — surface as freeform.
		if evt.Fields == nil {
			evt.Fields = map[string]string{}
		}
		evt.Fields[kv] = ""
		return
	}
	key := kv[:eq]
	value := kv[eq+1:]
	switch key {
	case "MESSAGE":
		evt.Msg = value
	case "PRIORITY":
		if p, err := strconv.Atoi(value); err == nil {
			evt.Prio = journal.Priority(p)
		}
	case "SYSLOG_IDENTIFIER":
		evt.SyslogIdentifier = value
	case "_TRANSPORT":
		evt.Transport = journal.Transport(value)
	case "_SLINIT_UNIT":
		evt.Unit = value
	case "_SLINIT_USER_UNIT":
		evt.UserUnit = value
	case "_PID":
		if n, err := strconv.Atoi(value); err == nil {
			evt.Pid = n
		}
	case "_UID":
		if n, err := strconv.Atoi(value); err == nil {
			evt.Uid = n
		}
	case "_GID":
		if n, err := strconv.Atoi(value); err == nil {
			evt.Gid = n
		}
	case "_COMM":
		evt.Comm = value
	case "_EXE":
		evt.Exe = value
	case "_CMDLINE":
		evt.Cmdline = value
	case "_HOSTNAME":
		evt.Hostname = value
	case "_BOOT_ID":
		evt.BootID = value
	case "_MACHINE_ID":
		evt.MachineID = value
	case "_NAMESPACE":
		evt.Namespace = value
	default:
		if evt.Fields == nil {
			evt.Fields = map[string]string{}
		}
		evt.Fields[key] = value
	}
}

// encodeUUIDHex is the inverse of decodeUUIDHex — 16 bytes to 32
// lowercase hex chars. Used to render the boot_id back onto
// journal.Event.BootID so consumers see the same wire format as
// Phase 1.
func encodeUUIDHex(b []byte) string {
	if len(b) != 16 {
		return ""
	}
	var sb strings.Builder
	sb.Grow(32)
	const hexdigits = "0123456789abcdef"
	for _, x := range b {
		sb.WriteByte(hexdigits[x>>4])
		sb.WriteByte(hexdigits[x&0x0f])
	}
	return sb.String()
}
