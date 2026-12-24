package journalbin

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// shownEntry is an entry as a reader gave it.
type shownEntry struct {
	off  uint64
	seq  string
	text string
}

func shownAs(off uint64, e *journal.Event) shownEntry {
	return shownEntry{off, e.Fields["_SEQNUM"], fmt.Sprintf("%+v", *e)}
}

// shown is what the readers make of the file, over both of their ways: the
// objects in turn (--file) and the ENTRY_ARRAY chain (-D, the sd API).
func shown(path string) (out []shownEntry) {
	r, err := OpenReader(path)
	if err != nil {
		return nil
	}
	defer r.Close()
	_ = r.IterPicked(nil, func(i EntryInfo, e *journal.Event) bool {
		out = append(out, shownAs(i.Offset, e))
		return true
	})
	offs, err := r.EntryOffsets()
	if err != nil {
		return out
	}
	for _, off := range offs {
		if e, err := r.ReadEntryAt(off); err == nil {
			out = append(out, shownAs(off, e))
		}
	}
	return out
}

type objAt struct {
	off uint64
	ObjectHeader
}

func objectsIn(b []byte) (out []objAt) {
	for off := uint64(HeaderSize); off+ObjectHeaderSize <= uint64(len(b)); {
		oh, err := DecodeObjectHeader(b[off:])
		if err != nil || oh.Size < ObjectHeaderSize || oh.Size > uint64(len(b))-off {
			break
		}
		out = append(out, objAt{off, oh})
		off += AlignUp(oh.Size)
	}
	return out
}

func editHeader(b []byte, edit func(*Header)) {
	h, err := DecodeHeader(b[:HeaderSize])
	if err != nil {
		return
	}
	edit(h)
	_ = h.EncodeInto(b[:HeaderSize])
}

// tagEveryJournal is a closed, sealed journal of n entries.
func tagEveryJournal(t testing.TB, n, every int) ([]byte, *FSSKey) {
	t.Helper()
	key, err := NewFSSKey(0, DefaultFSSEpochUsec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "orig.journal")
	w, err := NewWriterWithOptions(path, WriterOptions{FSSKey: key, TagEvery: every, MaxSize: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if _, err := w.Append(tornEvent(i, "message "+strconv.Itoa(i)+strings.Repeat(" word", i%5*9))); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b, key
}

// notTold is what a reader shows, or no longer shows, of an edited file that
// Verify passes without a word about it; "" when there is nothing.
func notTold(path string, b []byte, key *FSSKey, orig map[string]string) string {
	res, err := Verify(path, key)
	if err != nil || !res.OK() {
		return ""
	}
	h, err := DecodeHeader(b[:HeaderSize])
	if err != nil {
		return "Verify passes a header that does not decode"
	}
	sealedTo := min(uint64(len(b)), h.TailObjectOffset) - res.UnsealedTailBytes
	seen := map[string]bool{}
	for _, e := range shown(path) {
		if orig[e.seq] == e.text {
			seen[e.seq] = true
		} else if e.off < sealedTo {
			return fmt.Sprintf("entry %s at %d is shown changed, as sealed: %s (%+v)", e.seq, e.off, e.text, res)
		}
	}
	if len(seen) < len(orig) && res.TagsChecked > 0 && res.UnsealedTailBytes == 0 && !(res.NotClosed && (res.UnfinishedBytes > 0 || res.DamagedAt != 0)) {
		return fmt.Sprintf("%d of %d entries are missing: %+v", len(orig)-len(seen), len(orig), res)
	}
	return ""
}

func shownOriginal(t testing.TB, path string, b []byte) map[string]string {
	t.Helper()
	if err := os.WriteFile(path, b, 0o640); err != nil {
		t.Fatal(err)
	}
	orig := map[string]string{}
	for _, e := range shown(path) {
		orig[e.seq] = e.text
	}
	return orig
}

// However a sealed file is edited, an entry a reader shows is the one that was
// sealed, or Verify fails, or counts it among what it did not verify.
func TestVerifyTellsOfEveryEdit(t *testing.T) {
	const entries = 24
	edits := 6000
	if v, err := strconv.Atoi(os.Getenv("VERIFY_EDITS")); err == nil {
		edits = v
	}
	good, key := tagEveryJournal(t, entries, 4)
	path := filepath.Join(t.TempDir(), "edited.journal")
	orig := shownOriginal(t, path, good)
	if len(orig) != entries {
		t.Fatalf("%d entries shown of %d", len(orig), entries)
	}
	if res, err := Verify(path, key); err != nil || !res.OK() || res.UnsealedTailBytes != 0 {
		t.Fatalf("the file as it was: %+v, %v", res, err)
	}
	objs := objectsIn(good)
	of := func(want ObjectType) (out []objAt) {
		for _, o := range objs {
			if o.Type == want {
				out = append(out, o)
			}
		}
		return out
	}
	tags, arrays, datas, ents := of(ObjectTag), of(ObjectEntryArray), of(ObjectData), of(ObjectEntry)
	passed := 0
	for n := range edits {
		rng := rand.New(rand.NewSource(int64(n)))
		b := append([]byte(nil), good...)
		var did []string
		cut := len(b) // last of all
		pick := func(l []objAt) objAt { return l[rng.Intn(len(l))] }
		put := func(off, v uint64) {
			if off+8 <= uint64(len(b)) {
				binary.LittleEndian.PutUint64(b[off:], v)
			}
		}
		offset := func() uint64 {
			switch rng.Intn(5) {
			case 0:
				return 0
			case 1:
				return uint64(len(good))
			case 2:
				return uint64(rng.Intn(len(good)+4096)) &^ 7
			default:
				return pick(objs).off
			}
		}
		if rng.Intn(2) == 0 {
			editHeader(b, func(h *Header) { h.State = StateOnline })
			did = append(did, "marked open")
		}
		for range 1 + rng.Intn(4) {
			what := ""
			switch rng.Intn(13) {
			case 0:
				at := 24 + 8*rng.Intn((HeaderSize-24)/8)
				v := offset()
				if rng.Intn(2) == 0 {
					v = uint64(rng.Intn(40))
				}
				put(uint64(at), v)
				what = fmt.Sprintf("header field at %d = %d", at, v)
			case 1:
				o := pick(objs)
				clear(b[o.off : o.off+ObjectHeaderSize])
				what = fmt.Sprintf("head of %s at %d zeroed", o.Type, o.off)
			case 2:
				o := pick(objs)
				end := min(o.off+uint64(rng.Intn(4096)), uint64(len(b)))
				clear(b[o.off:end])
				what = fmt.Sprintf("%d..%d zeroed", o.off, end)
			case 3: // one object swallows the next few
				i := rng.Intn(len(objs) - 1)
				j := i + 1 + rng.Intn(min(12, len(objs)-i-1))
				put(objs[i].off+8, objs[j].off-objs[i].off)
				if rng.Intn(2) == 0 {
					b[objs[i].off] = byte(rng.Intn(9))
				}
				what = fmt.Sprintf("object at %d reaches to %d as type %d", objs[i].off, objs[j].off, b[objs[i].off])
			case 4:
				o := pick(objs)
				b[o.off] = byte(rng.Intn(9))
				what = fmt.Sprintf("%s at %d made type %d", o.Type, o.off, b[o.off])
			case 5:
				o := pick(datas)
				v := uint64(rng.Intn(int(o.Size) + 32))
				put(o.off+8, v)
				what = fmt.Sprintf("data at %d has size %d, not %d", o.off, v, o.Size)
			case 6:
				o := pick(arrays)
				at := o.off + ObjectHeaderSize + 8*uint64(rng.Intn(int(o.Size-ObjectHeaderSize)/8))
				put(at, offset())
				what = fmt.Sprintf("array at %d, slot at %d changed", o.off, at)
			case 7:
				o := pick(tags)
				b[o.off+uint64(rng.Intn(int(tagObjectSize)))] ^= byte(1 + rng.Intn(255))
				what = fmt.Sprintf("tag at %d changed", o.off)
			case 8:
				o := pick(datas)
				at := o.off + dataFixedPart + uint64(rng.Intn(int(o.Size-dataFixedPart)))
				b[at] ^= 1
				what = fmt.Sprintf("payload of data at %d changed", o.off)
			case 9:
				o := pick(ents)
				b[o.off+uint64(rng.Intn(int(o.Size)))] ^= byte(1 + rng.Intn(255))
				what = fmt.Sprintf("entry at %d changed", o.off)
			case 10:
				cut = max(HeaderSize, int(min(offset(), uint64(len(b)))))
				what = fmt.Sprintf("cut to %d", cut)
			case 11: // seals taken away from one on
				i := rng.Intn(len(tags))
				for _, o := range tags[i:] {
					b[o.off] = byte(rng.Intn(9))
				}
				editHeader(b, func(h *Header) { h.NTags = uint64(i) })
				what = fmt.Sprintf("no seals from number %d on", i+1)
			case 12: // the header made to agree with what is there
				editHeader(b, func(h *Header) {
					h.NObjects, h.NEntries, h.NTags = 0, 0, 0
					h.TailObjectOffset = HeaderSize
					for _, o := range objectsIn(b) {
						h.NObjects++
						h.TailObjectOffset = o.off + AlignUp(o.Size)
						switch o.Type {
						case ObjectEntry:
							h.NEntries++
						case ObjectTag:
							h.NTags++
						}
					}
				})
				what = "header made to agree"
			}
			did = append(did, what)
		}
		b = b[:cut]
		if err := os.WriteFile(path, b, 0o640); err != nil {
			t.Fatal(err)
		}
		if res, err := Verify(path, key); err == nil && res.OK() {
			passed++
		}
		if bad := notTold(path, b, key, orig); bad != "" {
			t.Errorf("edit %d (%s): %s", n, strings.Join(did, "; "), bad)
		}
	}
	if passed < edits/100 {
		t.Errorf("only %d of %d edited files pass Verify: the edits are too coarse to try it", passed, edits)
	}
	t.Logf("%d of %d edited files pass", passed, edits)
}

// Edits thought out, each of which once passed Verify.
func TestVerifyTellsOfPlannedEdits(t *testing.T) {
	good, key := tagEveryJournal(t, 12, 2)
	path := filepath.Join(t.TempDir(), "edited.journal")
	orig := shownOriginal(t, path, good)
	var tags, ents, arrays []objAt
	for _, o := range objectsIn(good) {
		switch o.Type {
		case ObjectTag:
			tags = append(tags, o)
		case ObjectEntry:
			ents = append(ents, o)
		case ObjectEntryArray:
			arrays = append(arrays, o)
		}
	}
	after := func(o objAt) uint64 { return o.off + AlignUp(o.Size) }
	otherText := func(b []byte, text string) {
		at := strings.Index(string(b), text)
		if at < 0 {
			t.Fatalf("no %q in the file", text)
		}
		b[at] = 'M'
	}
	dropSeals := func(b []byte, from int) {
		for _, o := range tags[from:] {
			b[o.off] = byte(ObjectFieldHashTable)
		}
	}
	oldHeader := func(b []byte) { // of when there were three seals
		editHeader(b, func(h *Header) {
			h.State, h.NTags, h.TailObjectOffset = StateOnline, 3, after(tags[2])
			h.NObjects, h.NEntries = 0, 6
			for _, o := range objectsIn(good) {
				if o.off < h.TailObjectOffset {
					h.NObjects++
				}
			}
		})
	}
	for name, edit := range map[string]func([]byte){
		"damage before a changed entry, seals after it": func(b []byte) {
			editHeader(b, func(h *Header) { h.State, h.NTags = StateOnline, 3 })
			clear(b[after(tags[2]) : after(tags[2])+ObjectHeaderSize])
			otherText(b, "message 8")
		},
		"the same, with the seals taken away": func(b []byte) {
			editHeader(b, func(h *Header) { h.State, h.NTags = StateOnline, 3 })
			clear(b[after(tags[2]) : after(tags[2])+ObjectHeaderSize])
			dropSeals(b, 3)
			otherText(b, "message 8")
		},
		"an old header, and damage right after its end": func(b []byte) {
			oldHeader(b)
			clear(b[after(tags[2]) : after(tags[2])+ObjectHeaderSize])
		},
		"an old header, and what follows its end no longer called entries": func(b []byte) {
			oldHeader(b)
			for _, o := range ents[6:] {
				b[o.off] = byte(ObjectFieldHashTable)
			}
		},
		"fewer seals than counted": func(b []byte) {
			dropSeals(b, 3)
			otherText(b, "message 8")
		},
		"a sealed span taken out": func(b []byte) {
			// The third span becomes one object of a kind no seal covers,
			// and the array that named its entries another's.
			at, end := after(tags[1]), after(tags[2])
			b[at] = byte(ObjectFieldHashTable)
			binary.LittleEndian.PutUint64(b[at+8:], end-at)
			var prev, next uint64
			for _, o := range arrays {
				if o.off < at {
					prev = o.off
				} else if next == 0 && o.off > end {
					next = o.off
				}
			}
			binary.LittleEndian.PutUint64(b[prev+ObjectHeaderSize:], next)
			editHeader(b, func(h *Header) {
				h.NObjects, h.NEntries, h.NTags = 0, 0, h.NTags-1
				for _, o := range objectsIn(b) {
					h.NObjects++
					if o.Type == ObjectEntry {
						h.NEntries++
					}
				}
			})
		},
	} {
		b := append([]byte(nil), good...)
		edit(b)
		if err := os.WriteFile(path, b, 0o640); err != nil {
			t.Fatal(err)
		}
		res, err := Verify(path, key)
		if bad := notTold(path, b, key, orig); bad != "" {
			t.Errorf("%s: %s", name, bad)
		}
		if name == "the same, with the seals taken away" {
			if err != nil || !res.OK() || res.EntriesPastDamage != len(ents)-6 {
				t.Errorf("%s: %+v, %v; the entries shown past the damage must be counted", name, res, err)
			}
		} else if err == nil {
			t.Errorf("%s: no error: %+v", name, res)
		}
	}
}

// Two entries can have one number: that of an entry stored by an append that
// failed after it is given to the next. The file is whole.
func TestVerifyTwoEntriesWithOneNumber(t *testing.T) {
	key, err := NewFSSKey(0, DefaultFSSEpochUsec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "x.journal")
	w, err := NewWriterWithOptions(path, WriterOptions{FSSKey: key, TagEvery: 2})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		if i == 3 {
			w.nextSeqnum--
		}
		if _, err := w.Append(tornEvent(i, "x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if res, err := Verify(path, key); err != nil || !res.OK() || res.EntriesSealed != 6 {
		t.Errorf("%+v, %v", res, err)
	}
}
