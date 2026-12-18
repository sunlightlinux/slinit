package journal

import (
	"testing"
	"time"
)

func setKmsgClocks(t *testing.T, m, b int64) {
	t.Helper()
	old := kmsgClocks
	kmsgClocks = func() (int64, int64, bool) { return m, b, true }
	t.Cleanup(func() { kmsgClocks = old })
}

// A record of the boot's backlog is read long after it was logged. Its
// kernel timestamp has to survive, or `-o short-monotonic` shows the
// whole boot log at the time journald started.
func TestKmsgRecordKeepsKernelTimestamp(t *testing.T) {
	const s = int64(time.Second)
	setKmsgClocks(t, 40*s, 40*s) // read at 40 s, never suspended
	got := parseKmsgRecords("6,339,5140900,-;ccp 0000:04:00.2: tee enabled\n SUBSYSTEM=pci\n")
	if len(got) != 1 {
		t.Fatalf("%d events", len(got))
	}
	f := got[0].Fields
	if f[SourceMonotonicField] != "5140900" || f[SourceBoottimeField] != "5140900" {
		t.Fatalf("fields %v", f)
	}
	if f["KERNEL_SUBSYSTEM"] != "pci" || f["SYSLOG_FACILITY"] == "" {
		t.Fatalf("lost the other fields: %v", f)
	}
	// The shared facility map is not written to.
	if _, shared := FacilityFields(0)[SourceMonotonicField]; shared {
		t.Fatal("the shared facility map was modified")
	}
}

func TestKmsgClockOf(t *testing.T) {
	const s = int64(time.Second)
	for _, c := range []struct {
		name       string
		u, m, b    int64
		mono, boot bool
	}{
		{"never suspended", 30 * s, 100 * s, 100*s + s/2, true, true},
		{"kernel clock stops in suspend", 9990 * s, 10000 * s, 13600 * s, true, false},
		{"kernel clock counts suspend", 13590 * s, 10000 * s, 13600 * s, false, true},
		// Logged while suspending, read after the resume: ahead of
		// CLOCK_MONOTONIC by more than drift, so not in it, even
		// though it is nearer to it than to CLOCK_BOOTTIME.
		{"logged while suspending", 10300 * s, 10000 * s, 20000 * s, false, true},
		{"a little ahead soon after the boot", 60*s + s/2, 60 * s, 3660 * s, true, false},
		{"drift ahead of monotonic", 10005 * s, 10000 * s, 13600 * s, true, false},
	} {
		mono, boot := kmsgClockOf(c.u, c.m, c.b)
		if mono != c.mono || boot != c.boot {
			t.Errorf("%s: got mono=%v boot=%v", c.name, mono, boot)
		}
	}
}

func TestKmsgRecordStoresOneFieldAfterSuspend(t *testing.T) {
	const s = int64(time.Second)
	setKmsgClocks(t, 10000*s, 13600*s)
	got := parseKmsgRecords("6,1,9995000000,-;m\n")
	f := got[0].Fields
	if f[SourceMonotonicField] != "9995000000" {
		t.Fatalf("fields %v", f)
	}
	if _, ok := f[SourceBoottimeField]; ok {
		t.Fatalf("both clocks set after a suspend: %v", f)
	}
}
