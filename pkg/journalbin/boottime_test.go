package journalbin

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

func TestBoottimeFieldRoundtrip(t *testing.T) {
	for _, c := range []struct{ boot, mono int64 }{
		{5_000_000, 5_000_000},     // no suspend: offset 0 is a value, not "unknown"
		{3_605_000_000, 5_000_000}, // an hour suspended
		{1_000_000, 5_000_000},     // a time namespace made boottime the smaller
		{1, 0},
	} {
		f := BoottimeField(c.boot, c.mono)
		if f == 0 || f >= 1<<48 {
			t.Fatalf("%v: field %#x", c, f)
		}
		got, ok := BoottimeFromField(f, c.mono)
		if !ok || got != c.boot {
			t.Fatalf("%v: got %d %v", c, got, ok)
		}
	}
	if BoottimeField(0, 5) != 0 || BoottimeField(-1, 5) != 0 {
		t.Fatal("an unknown boottime must stay 0")
	}
	if BoottimeField(1<<50, 0) != 0 {
		t.Fatal("an offset beyond 47 bits must read as unknown")
	}
	if _, ok := BoottimeFromField(0, 5); ok {
		t.Fatal("a zero field must read as unknown")
	}
}

func TestObjectHeaderBoottimeBytes(t *testing.T) {
	var buf [ObjectHeaderSize]byte
	h := ObjectHeader{Type: ObjectEntry, Flags: 0, Boottime: 0x0000_aabb_ccdd_eeff, Size: 1234}
	if err := h.EncodeInto(buf[:]); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf[2:8], []byte{0xff, 0xee, 0xdd, 0xcc, 0xbb, 0xaa}) {
		t.Fatalf("bytes %x", buf[2:8])
	}
	got, _ := DecodeObjectHeader(buf[:])
	if got != h {
		t.Fatalf("%+v != %+v", got, h)
	}
	// Anything that is not an ENTRY keeps six zero bytes.
	d := ObjectHeader{Type: ObjectData, Size: 40}
	_ = d.EncodeInto(buf[:])
	if !bytes.Equal(buf[2:8], make([]byte, 6)) {
		t.Fatalf("DATA header bytes %x", buf[2:8])
	}
}

func TestWriterStoresBoottime(t *testing.T) {
	const boot = "0123456789abcdef0123456789abcdef"
	path := filepath.Join(t.TempDir(), "b.journal")
	w, err := NewWriter(path, boot, "fedcba9876543210fedcba9876543210")
	if err != nil {
		t.Fatal(err)
	}
	evs := []*journal.Event{
		{Ts: 1e15, Mts: 10_000_000_000, Bts: 10_000_000_000, Msg: "a", BootID: boot},          // no suspend
		{Ts: 1e15 + 1e6, Mts: 11_000_000_000, Bts: 3_611_000_000_000, Msg: "b", BootID: boot}, // 1 h suspended
		{Ts: 1e15 + 2e6, Mts: 12_000_000_000, Msg: "c", BootID: boot},                         // not known
	}
	for _, e := range evs {
		if _, err := w.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()
	r, err := OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if r.Header().CompatFlags&CompatFlagBoottime == 0 {
		t.Fatal("new file lacks CompatFlagBoottime")
	}
	var got []int64
	if err := r.Iter(func(e *journal.Event) bool { got = append(got, e.Bts); return true }); err != nil {
		t.Fatal(err)
	}
	want := []int64{10_000_000_000, 3_611_000_000_000, 0}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("got %v want %v", got, want)
	}
}

// A file written before the field existed has six zero bytes there,
// and an entry a writer that does not know the field appended to a new
// file too: both read as "not known", not as "no suspend".
func TestOldEntryReadsAsUnknownBoottime(t *testing.T) {
	const boot = "0123456789abcdef0123456789abcdef"
	path := filepath.Join(t.TempDir(), "o.journal")
	w, err := NewWriter(path, boot, "fedcba9876543210fedcba9876543210")
	if err != nil {
		t.Fatal(err)
	}
	off, err := w.Append(&journal.Event{Ts: 1e15, Mts: 7_000_000_000, Bts: 9_000_000_000, Msg: "x", BootID: boot})
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(make([]byte, 6), int64(off)+2); err != nil { // what v4.21.1 writes
		t.Fatal(err)
	}
	f.Close()
	r, err := OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	e, err := r.ReadEntryAt(off)
	if err != nil {
		t.Fatal(err)
	}
	if e.Bts != 0 || e.Mts != 7_000_000_000 {
		t.Fatalf("Bts %d Mts %d", e.Bts, e.Mts)
	}
}

// The boottime offset sits in the entry's object header, which the
// forward-secure seal covers: changing it, to hide a suspend or
// invent one, fails the verification.
func TestVerifyCoversBoottimeField(t *testing.T) {
	path, key := buildSealedJournal(t, t.TempDir(), 6, 3)
	if res, err := Verify(path, key); err != nil || !res.OK() {
		t.Fatalf("baseline: %+v %v", res, err)
	}
	ent := findObject(t, path, ObjectEntry, false)
	if ent == 0 {
		t.Fatal("no entry")
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var b [1]byte
	if _, err := f.ReadAt(b[:], int64(ent)+4); err != nil {
		t.Fatal(err)
	}
	b[0] ^= 0x10
	if _, err := f.WriteAt(b[:], int64(ent)+4); err != nil {
		t.Fatal(err)
	}
	res, err := Verify(path, key)
	if err == nil && res.OK() {
		t.Fatal("verify accepted a changed boottime field")
	}
}

// A damaged field (a large negative offset) must not become a negative
// boottime that GetBoottimeUsec and -o json would print as valid.
func TestBoottimeFromFieldNeverNonPositive(t *testing.T) {
	for _, f := range []uint64{1, 2, 1 << 20, 1 << 46} {
		if v, ok := BoottimeFromField(f, 5_000_000); ok || v != 0 {
			t.Errorf("field %#x: got %d %v", f, v, ok)
		}
	}
	if v, ok := BoottimeFromField(1<<47+1, 0); !ok || v != 1 {
		t.Errorf("offset +1: got %d %v", v, ok)
	}
}
