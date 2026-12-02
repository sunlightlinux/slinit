package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/unitname"
)

// withTimerHashInputs sets what timerFixedHash reads: the machine-id
// file's content (nil: none), the uid, and the manager's kind.
func withTimerHashInputs(t *testing.T, machineID []byte, uid int, user bool) {
	t.Helper()
	oldPath, oldUID, oldUser := timerMachineIDPath, timerUID, userManager.Load()
	t.Cleanup(func() {
		timerMachineIDPath, timerUID = oldPath, oldUID
		userManager.Store(oldUser)
		timerMachineID.Store(nil)
	})
	timerMachineIDPath = filepath.Join(t.TempDir(), "machine-id")
	if machineID != nil {
		if err := os.WriteFile(timerMachineIDPath, machineID, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	timerUID = func() int { return uid }
	userManager.Store(user)
	timerMachineID.Store(nil)
}

// SipHash-2-4's own test vector (the paper's appendix A): the hash the
// timer's is built on is SipHash-2-4 and nothing else.
func TestSipHash24Vector(t *testing.T) {
	var k [16]byte
	in := make([]byte, 15)
	for i := range k {
		k[i] = byte(i)
	}
	for i := range in {
		in[i] = byte(i)
	}
	if h := unitname.SipHash24(in, k); h != 0xa129ca6149be45e5 {
		t.Fatalf("siphash24 = %#x, want 0xa129ca6149be45e5", h)
	}
}

// The hash is systemd's timer_get_fixed_delay_hash. The composition
// (machine ID, system manager byte, uid, "<name>.timer") was checked
// against systemd 262 itself: a transient user timer with
// RandomizedDelaySec=11d and FixedRandomDelay=yes, and one with
// RandomizedOffsetSec=13d, elapsed exactly where TimerFixedDelay and
// TimerOffset said, to the microsecond. This value pins that result
// for a machine ID of our own (a little-endian machine: the uid is
// hashed in native order, as systemd hashes it).
const wantFstrimSystem = uint64(0x4dd56a1a29d8db20)

func TestTimerFixedHashGolden(t *testing.T) {
	withTimerHashInputs(t, []byte("0123456789abcdef0123456789abcdef\n"), 0, false)
	if h := timerFixedHash("fstrim"); h != wantFstrimSystem {
		t.Fatalf("hash %#x, want %#x", h, wantFstrimSystem)
	}
	if d, want := TimerFixedDelay("fstrim", time.Hour), time.Duration(wantFstrimSystem%3600_000_000)*time.Microsecond; d != want {
		t.Errorf("fixed delay %v, want %v", d, want)
	}
	if o, want := TimerOffset("fstrim", 6*24*time.Hour), time.Duration(wantFstrimSystem%(6*86400_000_000))*time.Microsecond; o != want {
		t.Errorf("offset %v, want %v", o, want)
	}
	if TimerFixedDelay("fstrim", 0) != 0 || TimerOffset("fstrim", 0) != 0 || TimerOffset("fstrim", 500*time.Nanosecond) != 0 {
		t.Error("a span under a microsecond gives a delay")
	}
}

// Every input moves the hash: the name, the uid, the manager's kind and
// the machine ID; the same inputs give the same hash (stable across
// boots, which is the point).
func TestTimerFixedHashInputs(t *testing.T) {
	mid := []byte("0123456789abcdef0123456789abcdef\n")
	withTimerHashInputs(t, mid, 0, false)
	base := timerFixedHash("fstrim")
	if timerFixedHash("fstrim") != base {
		t.Fatal("not stable")
	}
	if timerFixedHash("logrotate") == base {
		t.Error("the name is not hashed")
	}
	withTimerHashInputs(t, mid, 1000, false)
	if timerFixedHash("fstrim") == base {
		t.Error("the uid is not hashed")
	}
	withTimerHashInputs(t, mid, 0, true)
	if timerFixedHash("fstrim") == base {
		t.Error("the manager's kind is not hashed")
	}
	withTimerHashInputs(t, []byte("fedcba9876543210fedcba9876543210\n"), 0, false)
	if timerFixedHash("fstrim") == base {
		t.Error("the machine ID is not hashed")
	}
	// Upper case is the same ID.
	withTimerHashInputs(t, []byte("0123456789ABCDEF0123456789ABCDEF\n"), 0, false)
	if timerFixedHash("fstrim") != base {
		t.Error("an upper-case machine ID hashes differently")
	}
}

// Without a usable machine ID systemd hashes SD_ID128_NULL, and so does
// slinit: missing, "uninitialized", malformed all give that one hash; a
// machine ID written later (first boot) is read then, and kept.
func TestTimerFixedHashNoMachineID(t *testing.T) {
	withTimerHashInputs(t, []byte("00000000000000000000000000000000\n"), 0, false)
	null := timerFixedHash("fstrim")
	for _, content := range [][]byte{nil, []byte("uninitialized\n"), []byte("xyz\n"), []byte(""),
		[]byte("0123456789abcdef0123456789abcdeg\n")} {
		withTimerHashInputs(t, content, 0, false)
		if h := timerFixedHash("fstrim"); h != null {
			t.Errorf("machine-id %q: hash %#x, want the null ID's %#x", content, h, null)
		}
	}
	withTimerHashInputs(t, nil, 0, false)
	timerFixedHash("fstrim")
	if err := os.WriteFile(timerMachineIDPath, []byte("0123456789abcdef0123456789abcdef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if h := timerFixedHash("fstrim"); h != wantFstrimSystem {
		t.Errorf("a machine ID written later is not read: %#x", h)
	}
	os.Remove(timerMachineIDPath)
	if h := timerFixedHash("fstrim"); h != wantFstrimSystem {
		t.Errorf("the machine ID read is not kept: %#x", h)
	}
}

// start-on-calendar-fixed-random-delay: the delay is the stable one,
// never drawn.
func TestTimerJitterFixed(t *testing.T) {
	withTimerHashInputs(t, []byte("0123456789abcdef0123456789abcdef\n"), 0, false)
	old := calendarJitter
	defer func() { calendarJitter = old }()
	calendarJitter = func(time.Duration) time.Duration {
		t.Fatal("a fixed delay was drawn")
		return 0
	}
	want := TimerFixedDelay("fstrim", time.Hour)
	for i := 0; i < 3; i++ {
		if j := timerJitter("fstrim", time.Hour, true); j != want {
			t.Fatalf("jitter %v, want %v", j, want)
		}
	}
	if timerJitter("fstrim", 0, true) != 0 {
		t.Error("a delay without a span")
	}
}
