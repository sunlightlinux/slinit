package main

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
	"unsafe"

	"github.com/sunlightlinux/slinit/pkg/process"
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
// CapBnd that isn't on the keep list, up to the highest capability the
// kernel knows (lastCap), so one a newer kernel adds is dropped too.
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

// lastCap is the highest capability the kernel knows, asked of the
// kernel itself: PR_CAPBSET_READ answers EINVAL past the last one. It
// used to come from /proc/sys/kernel/cap_last_cap with 40 when that was
// unreadable, and narrowBoundingSet runs after proc-subset=pid or a
// chroot may have hidden it, leaving a capability a newer kernel adds in
// the bounding set. The prctl needs no /proc and cannot be answered from
// a jail. The answer is kept once found (primeLastCap runs it early),
// so nothing later in the runner changes it.
var (
	capbsetRead = func(n uintptr) error {
		_, err := unix.PrctlRetInt(unix.PR_CAPBSET_READ, n, 0, 0, 0)
		return err
	}
	lastCapPrimed   uintptr
	lastCapIsPrimed bool
)

// capProbeCeiling bounds the probe: capabilities are a 64-bit mask.
const capProbeCeiling = 63

func primeLastCap() {
	if !lastCapIsPrimed {
		lastCapPrimed = probeLastCap()
		lastCapIsPrimed = true
	}
}

func lastCap() uintptr {
	primeLastCap()
	return lastCapPrimed
}

// probeLastCap returns the highest n PR_CAPBSET_READ accepts. A kernel
// that answers nothing (or something other than EINVAL) gets the
// ceiling: narrowBoundingSet ignores EINVAL, so dropping too far is
// harmless and dropping too little is not.
func probeLastCap() uintptr {
	for n := uintptr(0); n <= capProbeCeiling; n++ {
		if err := capbsetRead(n); err != nil {
			if err == unix.EINVAL && n > 0 {
				return n - 1
			}
			return capProbeCeiling
		}
	}
	return capProbeCeiling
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

// droppedCaps are those dropBoundingCap has taken out, also where the
// bounding set kept them (EPERM): dropCredentials does not raise them again.
var droppedCaps = map[uintptr]bool{}

// warnCapLeftOut tells of a capability of the service's that it does not get.
func warnCapLeftOut(capNum uintptr) {
	name := process.CapabilityName(capNum)
	if name == "" {
		name = "number"
	}
	fmt.Fprintf(os.Stderr, "slinit-runner: warn: capability %s (%d) is outside the bounding set: not passed on to the service\n",
		name, capNum)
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
	droppedCaps[capNum] = true
	if on, aerr := unix.PrctlRetInt(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_IS_SET, capNum, 0, 0); aerr == nil && on == 1 {
		warnCapLeftOut(capNum)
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
