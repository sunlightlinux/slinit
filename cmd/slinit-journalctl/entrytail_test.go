package main

import (
	"math"
	"math/rand"
	"slices"
	"testing"
)

// The latest n that entryTail keeps are the end of all of them in order,
// whatever n is and however far the entries are out of order.
func TestEntryTailIsTheEndOfAll(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	for _, total := range []int{0, 1, 1023, 1024, 1025, 5000, 9000} {
		for _, n := range []int{1, 100, 511, 512, 513, 3000, 9000, math.MaxInt} {
			for _, jitter := range []int{1, 50, 20000} {
				var tail, all entryTail
				for i := range total {
					e := seqEntry{entryRef{mts: int64(1 + i + rnd.Intn(jitter)), ts: int64(total - i)}, i}
					tail.add(e, n)
					all = append(all, e)
				}
				tail.cut(n)
				all.cut(math.MaxInt)
				if !slices.IsSortedFunc(all, func(a, b seqEntry) int { return int(a.r.mts-b.r.mts)*total*2 + a.seq - b.seq }) {
					t.Fatalf("%d entries, %d apart: not in order", total, jitter)
				}
				if want := all[max(0, len(all)-n):]; !slices.Equal(tail, want) {
					t.Fatalf("the last %d of %d, %d apart: %d entries, not the end of all", n, total, jitter, len(tail))
				}
			}
		}
	}
}
