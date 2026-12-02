package service

import (
	"encoding/binary"
	"encoding/hex"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sunlightlinux/slinit/pkg/unitname"
)

// The stable part of a timer's randomness: systemd's
// timer_get_fixed_delay_hash (src/core/timer.c), which
// FixedRandomDelay= (start-on-calendar-fixed-random-delay) takes the
// randomized delay from and RandomizedOffsetSec=
// (start-on-calendar-randomized-offset) its offset.
//
// systemd hashes, with SipHash-2-4 under a fixed key, the machine ID
// (16 bytes), whether the manager is the system one (1 byte), the
// manager's uid (4 bytes, native order) and the timer unit's name. The
// same is hashed here, the name being the service's with ".timer", so
// a service that loads its foo.timer under slinit gets the delay and
// offset systemd gave foo.timer on the same machine, and they do not
// change from one boot to the next. Without a machine ID (none yet,
// "uninitialized", unreadable) systemd hashes 16 zero bytes, and so
// does slinit: still stable, and the same as systemd's.

var timerHashKey = [16]byte{
	0x51, 0x0a, 0xdb, 0x76, 0x29, 0x51, 0x42, 0xc2,
	0x80, 0x35, 0xea, 0xe6, 0x8e, 0x3a, 0x37, 0xbd,
}

// timerMachineIDPath is read for the hash; a var for tests.
var timerMachineIDPath = "/etc/machine-id"

// timerMachineID caches the machine ID once read: it does not change
// while slinit runs, but may not be there yet when the first timer is
// armed (written on first boot), so a failed read is not cached.
var timerMachineID atomic.Pointer[[16]byte]

// timerUID is the manager's uid, hashed; a var for tests.
var timerUID = os.Getuid

// userManager is set for slinit --user: the hash names the manager.
var userManager atomic.Bool

// SetUserManager says slinit is a user's service manager, not the
// system's (slinit --user).
func SetUserManager(on bool) { userManager.Store(on) }

// readMachineID is sd_id128_get_machine: the 32 hex digits of
// /etc/machine-id; ok is false for none, an empty one, or
// "uninitialized".
func readMachineID(path string) (id [16]byte, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return id, false
	}
	s := strings.TrimRight(string(b), "\n")
	if len(s) != 32 {
		return id, false
	}
	if _, err := hex.Decode(id[:], []byte(s)); err != nil {
		return [16]byte{}, false
	}
	if id == [16]byte{} {
		return id, false // all zeros is SD_ID128_NULL: no machine ID
	}
	return id, true
}

// timerFixedHash is timer_get_fixed_delay_hash for the service name.
func timerFixedHash(name string) uint64 {
	var mid [16]byte
	if p := timerMachineID.Load(); p != nil {
		mid = *p
	} else if id, ok := readMachineID(timerMachineIDPath); ok {
		timerMachineID.Store(&id)
		mid = id
	}
	in := make([]byte, 0, 16+1+4+len(name)+6)
	in = append(in, mid[:]...)
	if userManager.Load() {
		in = append(in, 0)
	} else {
		in = append(in, 1)
	}
	in = binary.NativeEndian.AppendUint32(in, uint32(timerUID()))
	in = append(in, name...)
	in = append(in, ".timer"...)
	return unitname.SipHash24(in, timerHashKey)
}

// timerFixedPart is h modulo span, as systemd takes it: in
// microseconds, the unit of its time spans. Zero for a span under one.
func timerFixedPart(h uint64, span time.Duration) time.Duration {
	us := uint64(span / time.Microsecond)
	if us == 0 {
		return 0
	}
	return time.Duration(h%us) * time.Microsecond
}

// TimerFixedDelay is the delay start-on-calendar-fixed-random-delay
// takes from delay for the service name, the one systemd's
// FixedRandomDelay= gives name.timer on this machine.
func TimerFixedDelay(name string, delay time.Duration) time.Duration {
	if delay <= 0 {
		return 0
	}
	return timerFixedPart(timerFixedHash(name), delay)
}

// TimerOffset is the offset start-on-calendar-randomized-offset adds
// for the service name: systemd's RandomizedOffsetSec=.
func TimerOffset(name string, span time.Duration) time.Duration {
	if span <= 0 {
		return 0
	}
	return timerFixedPart(timerFixedHash(name), span)
}
