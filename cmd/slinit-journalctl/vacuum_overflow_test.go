package main

import "testing"

// --vacuum-time=600y and --vacuum-size=9000000T wrap int64/Duration and are
// accepted as a small positive value (or a negative one, which the vacuum
// reads as "no limit") instead of being refused.
func TestVacuumArgsOverflowRejected(t *testing.T) {
	if d, err := parseDurationArg("600y"); err == nil {
		t.Errorf("parseDurationArg(600y) = %v, nil error; want an overflow error", d)
	}
	if n, err := parseSizeArg("9000000T"); err == nil {
		t.Errorf("parseSizeArg(9000000T) = %d, nil error; want an overflow error", n)
	}
}
