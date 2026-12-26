package control

import (
	"encoding/binary"
	"math"
	"testing"
)

// A length that is more than the reply holds is an error, also one so long
// that adding the header to it wraps round.
func TestDecodeSvcLogLength(t *testing.T) {
	for _, n := range []uint32{4, 1 << 20, math.MaxUint32 - 4, math.MaxUint32} {
		b := append(make([]byte, 5), "log"...)
		binary.LittleEndian.PutUint32(b[1:], n)
		if _, got, err := DecodeSvcLog(b); err == nil {
			t.Errorf("length %d of 3 bytes: %q", n, got)
		}
	}
}
