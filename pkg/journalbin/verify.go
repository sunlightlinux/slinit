package journalbin

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
)

// VerifyResult reports the outcome of a Verify() call.
type VerifyResult struct {
	// SealingEnabled is true when the file was written with FSS
	// (CompatFlagSealed set). If false, Verify short-circuits with
	// no error, and the result is not OK: the flag is unsealed, and
	// clearing it must not turn a verify into a pass.
	SealingEnabled bool
	// TagsChecked is the number of TAG objects successfully verified.
	TagsChecked int
	// FirstBadTagOffset is the file offset of the first TAG whose
	// HMAC did not match the recomputed value. Zero when everything
	// verified cleanly.
	FirstBadTagOffset uint64
	// FirstBadTagSeqnum is the seqnum stored in that bad TAG (for
	// operator-facing "corruption starts around tag N" messages).
	FirstBadTagSeqnum uint64
	// EntriesSealed is how many ENTRY objects lie inside a byte range
	// that a TAG verified.
	EntriesSealed int
	// HiddenEntries is how many of those sealed entries cannot be
	// reached by walking the ENTRY_ARRAY chain.
	//
	// Entry arrays are mutable metadata, rewritten as the journal
	// grows, so they are deliberately outside HMAC scope — which left
	// a gap: zeroing one slot of an array truncates what the
	// array-based query path (EntryOffsets, SeekRealtime, and so
	// `--since`/`--until`) can see, while every TAG still verifies.
	// Measured: 4 of 10 entries vanished from that path with the file
	// reporting "OK (2 tags verified)".
	//
	// The writer links an entry into the array before any TAG can seal
	// it (appendEntryOffsetLocked runs before writeSealTagLocked), so a
	// sealed entry that is unreachable is tampering, not a write race.
	HiddenEntries int
	// ForeignEntries is how many offsets the ENTRY_ARRAY chain names
	// that the object walk did not find as an ENTRY: a forged ENTRY
	// carried inside a sealed payload, say. EntryOffsets, and so
	// MultiReader and SeekRealtime, would return them.
	ForeignEntries int
	// UnsealedTailBytes is how many bytes sit between the last verified
	// TAG and the tail, or the file's end when that comes first: all that
	// a reader may show and nothing seals. A journald killed before its
	// closing TAG leaves such a tail, so they are reportable, not
	// verifiable.
	UnsealedTailBytes uint64
	// NotClosed is true when the file is still being written, or its
	// writer died: it is verified up to where its header says it ends.
	NotClosed bool
	// UnfinishedBytes is how many bytes lie after that end in such a
	// file, which no reader shows: part of an entry, or more.
	UnfinishedBytes uint64
	// EntriesAfterTail is how many whole entries are among them. More than
	// one is what a power cut leaves when the file's end was on the disk
	// before its header was, or a header that was put back. None of those is sealed.
	EntriesAfterTail int
	// DamagedAt is where such a file stops being readable before the end
	// its header gives, after the last seal, or 0: a power cut before all
	// of it was on the disk.
	DamagedAt uint64
	// EntriesPastDamage is how many entries the ENTRY_ARRAY chain names from
	// there on. EntryOffsets returns them, so they can be shown; they are
	// not verified, and lie in UnsealedTailBytes.
	EntriesPastDamage int
}

// OK returns true when the file is sealed, every TAG verified cleanly,
// no sealed entry has been hidden from the ENTRY_ARRAY chain and the
// chain names nothing but the file's ENTRY objects.
func (v VerifyResult) OK() bool {
	return v.SealingEnabled && v.FirstBadTagOffset == 0 && v.HiddenEntries == 0 &&
		v.ForeignEntries == 0
}

// Verify walks the TAG chain of a journal file, recomputing each
// tag's HMAC over the covered byte range and comparing to the
// stored value. Returns as soon as a mismatch is found (the first
// tamper point is what an operator needs — everything after that
// tag is unreliable).
//
// The caller supplies the FSS key that was in force at the file's
// original write time. Keys are per-machine (not per-file), so
// operators pass the same /etc/slinit/journal-key that seed'd the
// journald daemon.
//
// Returns an error only for I/O or format failures (missing file,
// corrupt header, TAG object shorter than expected, a header whose
// tail offset or object counts disagree with the objects). A
// clean-verify or a first-bad-tag both surface via VerifyResult, not
// err.
//
// The walk covers the whole file, as the readers do. It used to stop
// at the header's TailObjectOffset, which no TAG seals: pointing it at
// the header made Verify check nothing and pass while the readers
// returned every entry, tampered ones included. Like systemd's
// journal-verify, the tail offset and the object and entry counts
// must then agree with what the walk found.
//
// A file that was not closed is verified up to that tail, where the readers
// stop too. Its writer may have died part way through an entry; and after a
// power cut each page of the file is as it was at the last sync, or newer,
// or missing. So the header may be some entries older than the rest, or the
// rest end before the header's tail. What is lost or left over that way and
// was not sealed yet is only told of, since nothing could prove it. What was
// sealed is an error: a seal after the tail, but for that of one unfinished
// entry, a seal anywhere after damage, fewer seals than the header counts, or
// a sealed entry that is not reached.
//
// A TAG says nothing of the spans before its own, so one of those could be
// taken out whole, seal and all. The numbers of the entries are sealed with
// them, and must follow each other.
func Verify(path string, key *FSSKey) (VerifyResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return VerifyResult{}, fmt.Errorf("journalbin: verify open %s: %w", path, err)
	}
	defer f.Close()
	return VerifyFile(f, key)
}

// VerifyFile is Verify for a file already open. It stays the caller's.
func VerifyFile(f *os.File, key *FSSKey) (VerifyResult, error) {
	if key == nil {
		return VerifyResult{}, fmt.Errorf("journalbin: verify needs an FSS key")
	}

	// The size before the header: were the file being written, entries
	// finished in between are then in the header, not after its tail.
	fs := uint64(fileSize(f))
	hdrBuf := make([]byte, HeaderSize)
	if _, err := f.ReadAt(hdrBuf, 0); err != nil {
		return VerifyResult{}, fmt.Errorf("journalbin: verify read header: %w", err)
	}
	h, err := DecodeHeader(hdrBuf)
	if err != nil {
		return VerifyResult{}, err
	}

	// More may have come between the two reads than the size has.
	if h.TailObjectOffset > fs {
		fs = uint64(fileSize(f))
	}

	res := VerifyResult{SealingEnabled: h.CompatFlags&CompatFlagSealed != 0}
	if !res.SealingEnabled {
		return res, nil
	}

	// Walk objects linearly, verifying each TAG we hit.
	// State: prevTagEnd (byte offset of the byte-range start for the
	// NEXT tag we encounter). Starts at HeaderSize — everything after
	// the header up to (but not including) the first TAG's start is
	// what that TAG covers.
	prevTagEnd := uint64(HeaderSize)
	off := uint64(HeaderSize)
	// Entries seen since prevTagEnd; promoted to sealedEntries when the
	// TAG covering them verifies.
	var pendingEntries, sealedEntries []uint64
	walked := map[uint64]struct{}{}
	var nObjects, nEntries uint64
	linked := ^uint64(0)  // up to where the ENTRY_ARRAY chain is followed
	readable := fs        // up to where a reader may show anything
	var lastSeqnum uint64 // of the last sealed entry
	if h.State == StateOnline {
		res.NotClosed = true
		if h.TailObjectOffset < HeaderSize {
			return res, fmt.Errorf("journalbin: verify: tail object offset %d is inside the header", h.TailObjectOffset)
		}
		tail := h.TailObjectOffset
		if fs > tail {
			res.UnfinishedBytes = fs - tail
			n, seals, whole := wholeEntries(f, tail, fs)
			// The seals behind an object that is not whole count too: it
			// took one such object to have them all overlooked.
			torn, err := findSeal(f, whole, fs)
			if err != nil {
				return res, err
			}
			// But for the seal of the one unfinished entry, itself cut off.
			if torn != 0 && !(torn == whole && n <= 1 && seals == 0) {
				return res, fmt.Errorf("journalbin: verify: the file was not closed, and there is a seal at %d after the end %d in its header and damage at %d: "+
					"sealed entries are missing or damaged", torn, tail, whole)
			}
			if seals > 0 && n > 1 || seals > 1 {
				return res, fmt.Errorf("journalbin: verify: the file was not closed, and %d seals and %d entries follow the end %d in its header: "+
					"sealed entries are not shown, as the header is older than they are (after a power cut) or was changed", seals, n, tail)
			}
			res.EntriesAfterTail = n
		}
		end := min(fs, tail)
		at, err := wholeUpTo(f, end)
		if err != nil {
			return res, err
		}
		if at < tail {
			res.DamagedAt = at
			seal, err := findSeal(f, at, fs)
			if err != nil {
				return res, err
			}
			if seal != 0 {
				return res, fmt.Errorf("journalbin: verify: the file was not closed, and there is a seal at %d after damage at %d: sealed entries are missing or damaged",
					seal, at)
			}
		}
		// The readers follow the arrays up to the tail, past any damage.
		readable = end
		fs, linked = at, tail
	}
	for off < fs {
		var ohBuf [ObjectHeaderSize]byte
		if _, err := f.ReadAt(ohBuf[:], int64(off)); err != nil {
			return res, fmt.Errorf("journalbin: verify read obj hdr at %d: %w", off, err)
		}
		oh, err := DecodeObjectHeader(ohBuf[:])
		if err != nil {
			return res, err
		}
		if oh.Size < ObjectHeaderSize {
			return res, fmt.Errorf("journalbin: verify: bad object size %d at %d", oh.Size, off)
		}
		if oh.Size > fs-off {
			return res, fmt.Errorf("journalbin: verify: obj at %d claims size past file end", off)
		}
		nObjects++
		if oh.Type == ObjectEntry {
			nEntries++
			walked[off] = struct{}{}
			pendingEntries = append(pendingEntries, off)
		}
		if oh.Type == ObjectTag {
			// TAG covers [prevTagEnd .. off). Recompute HMAC, compare.
			var tagBody [tagObjectSize - ObjectHeaderSize]byte
			if _, err := f.ReadAt(tagBody[:], int64(off)+int64(ObjectHeaderSize)); err != nil {
				return res, fmt.Errorf("journalbin: verify read tag body at %d: %w", off, err)
			}
			seqnum := binary.LittleEndian.Uint64(tagBody[0:8])
			epoch := int64(binary.LittleEndian.Uint64(tagBody[8:16]))
			storedHMAC := tagBody[16 : 16+FSSSealTagSize]

			key32, err := key.DeriveEpochKey(epoch)
			if err != nil {
				return res, err
			}
			// Reuse the same immutable-only collector the writer uses.
			// Any tamper in an entry body or a data payload changes
			// the HMAC input; tamper in mutable metadata (hash tables,
			// entry arrays) is outside our scope but caught elsewhere
			// (chain walk or Reader.Iter surface it as decode errors).
			digestInput, err := collectHMACInput(f, prevTagEnd, off)
			if err != nil {
				return res, err
			}
			computed := SealHMACBytes(key32, digestInput)
			if !hmacEqual(storedHMAC, computed) {
				res.FirstBadTagOffset = off
				res.FirstBadTagSeqnum = seqnum
				return res, nil
			}
			res.TagsChecked++
			for _, eo := range pendingEntries {
				if lastSeqnum, err = sealedAfter(f, eo, lastSeqnum); err != nil {
					return res, err
				}
			}
			sealedEntries = append(sealedEntries, pendingEntries...)
			pendingEntries = pendingEntries[:0]
			prevTagEnd = off + AlignUp(oh.Size)
		}
		off += AlignUp(oh.Size)
	}

	if uint64(res.TagsChecked) < h.NTags {
		return res, fmt.Errorf("journalbin: verify: the file has %d of the %d seals its header counts: sealed entries are missing or damaged",
			res.TagsChecked, h.NTags)
	}
	// The header is not sealed; it must describe the objects found.
	if res.DamagedAt != 0 {
		// It describes more than there is.
	} else if h.TailObjectOffset != off {
		return res, fmt.Errorf("journalbin: verify: tail object offset %d is not the end of the last object %d",
			h.TailObjectOffset, off)
	} else if h.NObjects != nObjects {
		return res, fmt.Errorf("journalbin: verify: header counts %d objects, file holds %d", h.NObjects, nObjects)
	} else if h.NEntries != nEntries {
		return res, fmt.Errorf("journalbin: verify: header counts %d entries, file holds %d", h.NEntries, nEntries)
	}

	// Anything after the last verified TAG is sealed by nothing. Say how
	// much rather than leaving a clean verdict to imply it was checked.
	if res.DamagedAt == 0 {
		readable = off
	}
	if readable > prevTagEnd {
		res.UnsealedTailBytes = readable - prevTagEnd
	}

	// Reconcile the two enumeration paths. A sealed ENTRY that the
	// array chain cannot reach has been unlinked by someone editing
	// metadata the HMAC does not cover; an offset the chain names that
	// is no ENTRY of the walk was linked in the same way.
	res.EntriesSealed = len(sealedEntries)
	reachable := make(map[uint64]struct{}, res.EntriesSealed)
	if err := walkEntryOffsets(f, h.EntryArrayOffset, linked, func(eo uint64) bool {
		reachable[eo] = struct{}{}
		if res.DamagedAt != 0 && eo >= res.DamagedAt {
			res.EntriesPastDamage++
		} else if _, ok := walked[eo]; !ok {
			res.ForeignEntries++
		}
		return true
	}); err != nil && !res.NotClosed { // there, sealed entries it leaves out are counted below
		// A broken array chain is itself a finding, but it is a
		// decode failure rather than a silent omission, so it goes
		// back as an error the caller already surfaces.
		return res, fmt.Errorf("journalbin: verify walk entry arrays: %w", err)
	}
	for _, eo := range sealedEntries {
		if _, ok := reachable[eo]; !ok {
			res.HiddenEntries++
		}
	}
	return res, nil
}

// wholeUpTo is where the first object before end that is not whole is, or
// end. Where a page is missing there are zeros.
func wholeUpTo(f *os.File, end uint64) (uint64, error) {
	off := uint64(HeaderSize)
	for off < end {
		var ohBuf [ObjectHeaderSize]byte
		if end-off < ObjectHeaderSize {
			return off, nil
		}
		if _, err := f.ReadAt(ohBuf[:], int64(off)); err != nil {
			return off, fmt.Errorf("journalbin: verify read obj hdr at %d: %w", off, err)
		}
		oh, err := DecodeObjectHeader(ohBuf[:])
		if err != nil {
			return off, err
		}
		if oh.Type == 0 || oh.Size < ObjectHeaderSize || oh.Size > end-off {
			return off, nil
		}
		off += AlignUp(oh.Size)
	}
	return off, nil
}

// sealedAfter returns the number of the sealed ENTRY at off, which must be the
// next after prev, that of the entry sealed before it. An entry whose storing
// was once reported as failed has the same number as the one after it.
func sealedAfter(f *os.File, off, prev uint64) (uint64, error) {
	var b [8]byte
	if _, err := f.ReadAt(b[:], int64(off)+ObjectHeaderSize); err != nil {
		return 0, fmt.Errorf("journalbin: verify read entry at %d: %w", off, err)
	}
	seqnum := binary.LittleEndian.Uint64(b[:])
	if seqnum != prev+1 && (seqnum != prev || prev == 0) {
		return 0, fmt.Errorf("journalbin: verify: the sealed entry at %d has number %d and the one before it %d: sealed entries are missing",
			off, seqnum, prev)
	}
	return seqnum, nil
}

// findSeal is where the first TAG object in [from..to) is, or 0. It looks at
// every place an object can start: behind an object that is not whole there
// is no saying where the next one begins. Bytes that only look like a TAG,
// in a field of an entry there, are taken for one, on the side of caution.
func findSeal(f *os.File, from, to uint64) (uint64, error) {
	var head [ObjectHeaderSize]byte
	if err := (ObjectHeader{Type: ObjectTag, Size: tagObjectSize}).EncodeInto(head[:]); err != nil {
		return 0, err
	}
	buf := make([]byte, 1<<20)
	for off := AlignUp(from); off < to && to-off >= ObjectHeaderSize; {
		n, err := f.ReadAt(buf[:min(uint64(len(buf)), to-off)], int64(off))
		if err != nil && err != io.EOF {
			return 0, fmt.Errorf("journalbin: verify read at %d: %w", off, err)
		}
		if n < ObjectHeaderSize {
			break
		}
		at := 0
		for ; at+ObjectHeaderSize <= n; at += Alignment {
			if bytes.Equal(buf[at:at+ObjectHeaderSize], head[:]) {
				return off + uint64(at), nil
			}
		}
		off += uint64(at)
	}
	return 0, nil
}

// wholeEntries counts the ENTRY and TAG objects in [from..to), up to the
// first object that is not whole, which is at end.
func wholeEntries(f *os.File, from, to uint64) (n, seals int, end uint64) {
	off := from
	for off < to {
		var ohBuf [ObjectHeaderSize]byte
		if _, err := f.ReadAt(ohBuf[:], int64(off)); err != nil {
			break
		}
		oh, err := DecodeObjectHeader(ohBuf[:])
		if err != nil || oh.Type == 0 || oh.Size < ObjectHeaderSize || oh.Size > to-off {
			break
		}
		switch oh.Type {
		case ObjectEntry:
			n++
		case ObjectTag:
			seals++
		}
		off += AlignUp(oh.Size)
	}
	return n, seals, off
}

// collectHMACInput reads objects in [from..to) and returns the
// concatenation of their IMMUTABLE bytes: full ENTRY bodies + DATA
// payloads (excluding the mutable hash-chain metadata prefix
// dataFixedPart). Skips hash tables, entry arrays, TAG objects, and
// unused holes — none of which are stable across later Appends.
//
// Same iteration used by both the writer (compute HMAC before writing
// a TAG) and the verifier (recompute HMAC for a TAG we already have),
// so a byte-identical input is guaranteed.
func collectHMACInput(f *os.File, from, to uint64) ([]byte, error) {
	var out []byte
	off := from
	for off < to {
		var ohBuf [ObjectHeaderSize]byte
		if _, err := f.ReadAt(ohBuf[:], int64(off)); err != nil {
			return nil, fmt.Errorf("journalbin: collect hmac read hdr at %d: %w", off, err)
		}
		oh, err := DecodeObjectHeader(ohBuf[:])
		if err != nil {
			return nil, err
		}
		if oh.Size < ObjectHeaderSize {
			return nil, fmt.Errorf("journalbin: collect hmac bad size %d at %d", oh.Size, off)
		}
		// The writer seals objects it has not walked before: a size
		// past the span, as a damaged file can hold, was allocated as
		// is and panicked it with "makeslice: len out of range".
		if oh.Size > to-off {
			return nil, fmt.Errorf("journalbin: collect hmac: object at %d claims size %d past %d: %w",
				off, oh.Size, to, ErrObjectBounds)
		}
		next := off + AlignUp(oh.Size)
		switch oh.Type {
		case ObjectEntry:
			// Whole ENTRY body — immutable after write.
			body := make([]byte, oh.Size)
			if _, err := f.ReadAt(body, int64(off)); err != nil {
				return nil, fmt.Errorf("journalbin: collect hmac read entry at %d: %w", off, err)
			}
			out = append(out, body...)
		case ObjectData:
			// Only the KEY=value payload — the leading fixed part
			// (hash + next_hash + next_field + entry_offset +
			// entry_array_offset + n_entries) is mutable via chain
			// linking.
			if oh.Size > dataFixedPart {
				payload := make([]byte, oh.Size-dataFixedPart)
				if _, err := f.ReadAt(payload, int64(off)+int64(dataFixedPart)); err != nil {
					return nil, fmt.Errorf("journalbin: collect hmac read data payload at %d: %w", off, err)
				}
				out = append(out, payload...)
			}
		default:
			// Hash tables, entry arrays, TAGs, unused: skipped
			// (either mutable or out-of-scope for content integrity).
		}
		off = next
	}
	return out, nil
}

// hmacEqual compares two HMAC outputs in constant time via subtle.
// Kept as a tiny inline function to avoid pulling crypto/subtle
// into the top of the file (used in one place).
func hmacEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := range a {
		v |= a[i] ^ b[i]
	}
	return v == 0
}

// fileSize is a helper that returns the size of an open *os.File or
// 0 on error. Used in bounds checks where a stat failure means
// something worse is wrong upstream — no point propagating.
func fileSize(f *os.File) int64 {
	st, err := f.Stat()
	if err != nil {
		return 0
	}
	return st.Size()
}
