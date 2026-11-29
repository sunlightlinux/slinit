package main

import (
	"math"
	"testing"
)

func TestParseArgs(t *testing.T) {
	a, err := parseArgs([]string{"4242", "1000", "100", "11", "1700000000", "18446744073709551615", "box"})
	if err != nil {
		t.Fatal(err)
	}
	want := crashArgs{PID: 4242, UID: 1000, GID: 100, Signal: 11, Timestamp: 1700000000,
		RLimit: math.MaxUint64, Hostname: "box", Dumpable: -1, PidFD: -1}
	if a != want {
		t.Fatalf("got %+v, want %+v", a, want)
	}

	// %d and a trailing %F, as systemd's own pattern passes them.
	a, err = parseArgs([]string{"1", "0", "0", "6", "0", "-1", "h", "2", "7"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Dumpable != 2 || a.PidFD != 7 || a.RLimit != math.MaxUint64 {
		t.Fatalf("got %+v", a)
	}

	// A %d or %F the kernel left unexpanded, or nonsense, is absent: it
	// costs the user's read grant, never the record.
	for _, extra := range [][]string{{"%d", "%F"}, {"3", "1"}, {"-1", "x"}} {
		a, err = parseArgs(append([]string{"1", "0", "0", "6", "0", "0", "h"}, extra...))
		if err != nil || a.Dumpable != -1 || a.PidFD != -1 {
			t.Errorf("extra %q: %+v, %v", extra, a, err)
		}
	}

	for _, bad := range [][]string{
		{"1", "0", "0", "6", "0", "0"},                      // too few
		{"0", "0", "0", "6", "0", "0", "h"},                 // pid 0
		{"x", "0", "0", "6", "0", "0", "h"},                 // pid
		{"1", "-1", "0", "6", "0", "0", "h"},                // uid
		{"1", "0", "4294967296", "6", "0", "0", "h"},        // gid overflow
		{"1", "0", "0", "0", "0", "0", "h"},                 // signal 0
		{"1", "0", "0", "65", "0", "0", "h"},                // signal
		{"1", "0", "0", "6", "99999999999999999", "0", "h"}, // usec overflow
		{"1", "0", "0", "6", "0", "lots", "h"},              // rlimit
	} {
		if a, err := parseArgs(bad); err == nil {
			t.Errorf("parseArgs(%q) = %+v, want error", bad, a)
		}
	}
}
