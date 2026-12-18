package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Linux capability syscall data for version 3 (_LINUX_CAPABILITY_VERSION_3,
// dating from kernel 2.6.26). The header tags which version to use; the
// data is two 32-bit words per set (effective/permitted/inheritable)
// covering caps 0-63.
const linuxCapabilityVersion3 uint32 = 0x20080522

type capUserHeader struct {
	version uint32
	pid     int32
}

type capUserData struct {
	effective   uint32
	permitted   uint32
	inheritable uint32
}

// narrowBoundingSet drops every capability from the calling thread's
// CapBnd that isn't on the keep list. The kernel reports the highest
// supported cap via /proc/sys/kernel/cap_last_cap; reading that file
// is cheap and avoids hardcoding cap-table size as new caps land.
func narrowBoundingSet(keepRaw []string) error {
	keep := make(map[uintptr]bool, len(keepRaw))
	for _, k := range keepRaw {
		n, err := strconv.Atoi(k)
		if err != nil {
			return fmt.Errorf("bounding-cap %q: %w", k, err)
		}
		keep[uintptr(n)] = true
	}
	// PR_CAPBSET_DROP on numbers outside the supported range simply
	// returns EINVAL.
	last := lastCap()
	for cap := uintptr(0); cap <= last; cap++ {
		if keep[cap] {
			continue
		}
		if err := dropBoundingCap(cap); err != nil && err != syscall.EINVAL {
			return fmt.Errorf("PR_CAPBSET_DROP cap=%d: %w", cap, err)
		}
	}
	return nil
}

// capLastCapFile is where the kernel reports its highest capability.
var capLastCapFile = "/proc/sys/kernel/cap_last_cap"

// lastCap is the highest capability the kernel knows. Where /proc cannot
// tell, 40 (CAP_CHECKPOINT_RESTORE, the last as of Linux 5.9) is used: a
// fixed bound left any capability a newer kernel adds in the bounding set.
// lastCapPrimed holds lastCap's value once primeLastCap has read it.
// The runner reads it before entering a chroot: read afterwards, the
// path resolves inside the jail, and a jail the service can write could
// plant a cap_last_cap of 0 so the bounding set is never narrowed.
var (
	lastCapPrimed   uintptr
	lastCapIsPrimed bool
)

func primeLastCap() {
	lastCapPrimed = readLastCap()
	lastCapIsPrimed = true
}

func lastCap() uintptr {
	if lastCapIsPrimed {
		return lastCapPrimed
	}
	return readLastCap()
}

func readLastCap() uintptr {
	b, err := os.ReadFile(capLastCapFile)
	if err != nil {
		return 40
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 8)
	if err != nil {
		return 40
	}
	return uintptr(n)
}

// capRaiseInheritable adds capNum to the calling thread's Inheritable
// set, leaving Effective and Permitted unchanged. This is the
// precondition for PR_CAP_AMBIENT_RAISE: the kernel refuses to raise a
// cap into the ambient set if it isn't already in (Permitted ∩
// Inheritable).
func capRaiseInheritable(capNum uintptr) error {
	return capRaise(capNum, func(d *capUserData, bit uint32) { d.inheritable |= bit })
}

// capRaiseEffective raises capNum into the effective set. It must already
// be in the permitted set — after a run-as drop it is there only because
// PR_SET_KEEPCAPS preserved it.
func capRaiseEffective(capNum uintptr) error {
	return capRaise(capNum, func(d *capUserData, bit uint32) { d.effective |= bit })
}

// dropBoundingCap takes capNum out of the bounding set, and out of the
// inheritable and ambient sets, as systemd's capability_bounding_set_drop
// does: the bounding set limits neither, and what a service run as root
// has in them its exec turns into permitted capabilities again. They are
// not empty with capabilities= and no run-as, or where slinit itself was
// started with some (a container). The two sets are lowered also when the
// bounding set may not be changed (EPERM).
func dropBoundingCap(capNum uintptr) error {
	err := unix.Prctl(unix.PR_CAPBSET_DROP, capNum, 0, 0, 0)
	if err == unix.EINVAL {
		return err // no such capability
	}
	if on, aerr := unix.PrctlRetInt(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_IS_SET, capNum, 0, 0); aerr == nil && on == 1 {
		fmt.Fprintf(os.Stderr, "slinit-runner: warn: capability %d is outside the bounding set: not passed on to the service\n", capNum)
	}
	// The kernel lowers the ambient set with the inheritable one.
	if lerr := capRaise(capNum, func(d *capUserData, bit uint32) { d.inheritable &^= bit }); lerr != nil {
		return lerr
	}
	return err
}

func capRaise(capNum uintptr, set func(*capUserData, uint32)) error {
	hdr := capUserHeader{version: linuxCapabilityVersion3, pid: 0}
	var data [2]capUserData

	// capget — read current sets.
	_, _, errno := syscall.Syscall(syscall.SYS_CAPGET,
		uintptr(unsafe.Pointer(&hdr)),
		uintptr(unsafe.Pointer(&data[0])),
		0)
	if errno != 0 {
		return fmt.Errorf("capget: %w", errno)
	}

	idx := capNum / 32
	bit := uint32(1) << (capNum % 32)
	if idx > 1 {
		return fmt.Errorf("cap number %d out of range", capNum)
	}
	set(&data[idx], bit)

	_, _, errno = syscall.Syscall(syscall.SYS_CAPSET,
		uintptr(unsafe.Pointer(&hdr)),
		uintptr(unsafe.Pointer(&data[0])),
		0)
	if errno != 0 {
		return fmt.Errorf("capset: %w", errno)
	}
	return nil
}
