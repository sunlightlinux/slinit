package journalbin

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"strconv"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// Look judges an entry by a few of its fields, for a query that wants few of
// the entries: reading an entry whole, a dozen fields each in an object of
// its own, is most of what a query costs, and `-u NAME` did so for every
// entry of the journal.
type Look struct {
	Fields []string // the names of those Match needs
	// Match is given an event with these fields, the times and the boot. The
	// event is used again for the next entry.
	Match func(*journal.Event) bool
}

// looker is a Look at work on one file. An entry is checked as readEntryAt
// checks it, down to every DATA object it names, so that a damaged file ends
// a query at the same place; only the payloads of other fields are not read.
type looker struct {
	r     *Reader
	match func(*journal.Event) bool
	names map[string]bool
	seen  map[uint64]lookedData
	evt   journal.Event
	hdr   [ObjectHeaderSize]byte
	name  []byte // for the first bytes of a payload: the longest name and "="
	body  []byte
	off   []uint64 // of the entry's items, those done
}

// lookedData is a DATA object: most are named by many entries.
type lookedData struct {
	size uint64 // of the payload
	kv   string // the payload, of a field in names
}

// maxLookedData bounds seen. Each message is an object of its own, so it
// fills up, and is begun anew: the few hundred that are used again are soon
// back.
const maxLookedData = 16384

func newLooker(r *Reader, look *Look) *looker {
	l := &looker{r: r, match: look.Match, names: map[string]bool{}, seen: map[uint64]lookedData{}}
	longest := 0
	for _, n := range look.Fields {
		l.names[n] = true
		longest = max(longest, len(n))
	}
	l.name = make([]byte, longest+1)
	return l
}

// passes reports whether the ENTRY of size bytes that info is about passes.
func (l *looker) passes(info EntryInfo, size uint64) (bool, error) {
	off := info.Offset
	if uint64(cap(l.body)) < size {
		l.body = make([]byte, size)
	}
	body := l.body[:size]
	if _, err := l.r.src.ReadAt(body, int64(off)); err != nil {
		return false, fmt.Errorf("journalbin: read entry at %d: %w", off, err)
	}
	items := body[minEntryObjectSize:]
	if len(items)%16 != 0 {
		return false, fmt.Errorf("journalbin: entry at %d items region not multiple of 16 (%d bytes)", off, len(items))
	}
	l.evt = journal.Event{Ts: info.Ts, Mts: info.Mts, BootID: info.BootID}
	l.off = l.off[:0]
	var many map[uint64]struct{} // in place of off, where that would be long
	if len(items) > 64*16 {
		many = make(map[uint64]struct{}, len(items)/16)
	}
	xor, budget := uint64(0), l.r.fileSize
	for ; len(items) > 0; items = items[16:] {
		at := binary.LittleEndian.Uint64(items)
		xor ^= binary.LittleEndian.Uint64(items[8:])
		if many != nil {
			if _, done := many[at]; done {
				continue
			}
			many[at] = struct{}{}
		} else if slices.Contains(l.off, at) {
			continue
		} else {
			l.off = append(l.off, at)
		}
		d, err := l.data(at)
		if err != nil {
			return false, err
		}
		if d.size > budget {
			return false, fmt.Errorf("journalbin: entry at %d: DATA payloads exceed the file size: %w",
				off, ErrObjectBounds)
		}
		budget -= d.size
		if d.kv != "" {
			applyKV(&l.evt, d.kv)
		}
	}
	if want := binary.LittleEndian.Uint64(body[minEntryObjectSize-8:]); xor != want {
		return false, fmt.Errorf("journalbin: entry at %d xor_hash %#x != items xor %#x: %w",
			off, want, xor, ErrHashMismatch)
	}
	if l.names["_SEQNUM"] {
		if l.evt.Fields == nil {
			l.evt.Fields = map[string]string{}
		}
		l.evt.Fields["_SEQNUM"] = strconv.FormatUint(binary.LittleEndian.Uint64(body[ObjectHeaderSize:]), 10)
	}
	return l.match(&l.evt), nil
}

func (l *looker) data(at uint64) (lookedData, error) {
	if d, ok := l.seen[at]; ok {
		return d, nil
	}
	size, err := l.r.dataPayloadLen(at, l.hdr[:])
	if err != nil {
		return lookedData{}, err
	}
	d := lookedData{size: size}
	name := l.name[:min(size, uint64(len(l.name)))]
	if _, err := l.r.src.ReadAt(name, int64(at)+int64(dataFixedPart)); err != nil && len(name) > 0 {
		return lookedData{}, fmt.Errorf("journalbin: read data payload at %d: %w", at, err)
	}
	if eq := bytes.IndexByte(name, '='); eq >= 0 && l.names[string(name[:eq])] {
		if d.kv, err = l.r.dataPayload(at); err != nil {
			return lookedData{}, err
		}
		if len(d.kv) >= sharedPayloadMin {
			return d, nil // the Reader keeps it
		}
	}
	if len(l.seen) >= maxLookedData {
		clear(l.seen)
	}
	l.seen[at] = d
	return d, nil
}
