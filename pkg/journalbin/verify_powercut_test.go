package journalbin

import (
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The kernel writes the pages of a file back in any order between two
// syncs: after a power cut each page has what it had at the last sync, or
// later, or nothing where the file had grown, and the size is any between.
// An honest file must verify whatever came of it, or its loss of sealed
// entries be told; it must never pass for tampered with.
func TestVerifyAfterPowerCut(t *testing.T) {
	const page = 4096
	dir := t.TempDir()
	key, err := NewFSSKey(0, DefaultFSSEpochUsec)
	if err != nil {
		t.Fatal(err)
	}
	live, cut := filepath.Join(dir, "live.journal"), filepath.Join(dir, "cut.journal")
	w, err := NewWriterWithOptions(live, WriterOptions{FSSKey: key, TagEvery: 32})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	var state [][]byte // the file after each entry
	for i := range 110 {
		if _, err := w.Append(tornEvent(i, strings.Repeat("m", i*37%700))); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(live)
		if err != nil {
			t.Fatal(err)
		}
		state = append(state, b)
	}
	rng := rand.New(rand.NewSource(1))
	var warned, sealedLoss int
	for n := range 3000 {
		synced := 31 + rng.Intn(45) // after the first seal, at entry 32
		last := synced + rng.Intn(33)
		size := len(state[synced]) + rng.Intn(len(state[last])-len(state[synced])+1)
		if n%3 == 0 {
			size = len(state[last])
		}
		b := make([]byte, size)
		for at := 0; at < size; at += page {
			from := state[synced+rng.Intn(last-synced+1)]
			if at < len(from) {
				copy(b[at:min(at+page, size)], from[at:])
			}
		}
		if err := os.WriteFile(cut, b, 0o640); err != nil {
			t.Fatal(err)
		}
		// Seals follow entries 32, 64 and 96: is one among what was not synced?
		seals := (last+1)/32 > (synced+1)/32
		res, err := Verify(cut, key)
		if err == nil && res.OK() {
			if !res.NotClosed {
				t.Fatalf("synced %d, last %d: not told as not closed: %+v", synced, last, res)
			}
			if res.EntriesAfterTail > 1 || res.DamagedAt != 0 {
				warned++
			}
			continue
		}
		if !seals {
			t.Fatalf("synced %d, last %d, size %d: an honest file fails: %+v, %v", synced, last, size, res, err)
		}
		sealedLoss++
	}
	// The head of an object can lie across two pages, of which one is missing.
	b := append([]byte(nil), state[40]...)
	if err := os.WriteFile(cut, b, 0o640); err != nil {
		t.Fatal(err)
	}
	at := findObject(t, cut, ObjectEntry, true)
	clear(b[at : at+8])
	if err := os.WriteFile(cut, b, 0o640); err != nil {
		t.Fatal(err)
	}
	if res, err := Verify(cut, key); err != nil || !res.OK() || res.DamagedAt != at {
		t.Errorf("half an object head missing at %d: %+v, %v", at, res, err)
	}
	if warned == 0 || sealedLoss == 0 {
		t.Errorf("%d with a warning, %d with sealed entries lost: the test does not cover them", warned, sealedLoss)
	}
}

// What a header older than its file excuses must not hide what is sealed.
func TestVerifyOldHeaderDoesNotHideSealedEntries(t *testing.T) {
	path, key := buildSealedJournal(t, t.TempDir(), 12, 5)
	tag := findObject(t, path, ObjectTag, false)
	lastTag := findObject(t, path, ObjectTag, true)
	orig, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	online := func(h *Header) { h.State = StateOnline }
	for name, edit := range map[string]func(){
		"tail put before a seal": func() { patchHeader(t, path, func(h *Header) { online(h); h.TailObjectOffset = tag }) },
		"cut before a seal": func() {
			patchHeader(t, path, online)
			if err := os.Truncate(path, int64(lastTag)); err != nil {
				t.Fatal(err)
			}
		},
		"a seal zeroed": func() {
			patchHeader(t, path, online)
			b, _ := os.ReadFile(path)
			clear(b[tag : tag+tagObjectSize])
			if err := os.WriteFile(path, b, 0o640); err != nil {
				t.Fatal(err)
			}
		},
		"entries not linked": func() {
			patchHeader(t, path, func(h *Header) { online(h); h.EntryArrayOffset = 0 })
		},
		"a broken array": func() {
			patchHeader(t, path, func(h *Header) { online(h); h.EntryArrayOffset = tag })
		},
	} {
		if err := os.WriteFile(path, orig, 0o640); err != nil {
			t.Fatal(err)
		}
		edit()
		if res, err := Verify(path, key); err == nil && res.OK() {
			t.Errorf("%s: verified: %+v", name, res)
		}
	}
}
