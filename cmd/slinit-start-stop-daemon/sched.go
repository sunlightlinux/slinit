package main

import (
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Scheduler policy numbers per <linux/sched.h>. SCHED_DEADLINE (6) is
// deliberately not exposed via a name here — it needs runtime/deadline
// tunings that OpenRC does not have a flag for.
const (
	schedOther = 0
	schedFIFO  = 1
	schedRR    = 2
	schedBatch = 3
	schedIdle  = 5
)

// parseSchedPolicy maps a scheduler name to a policy number, or takes the
// number, as OpenRC does.
func parseSchedPolicy(s string) (uint32, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "other", "normal", "0":
		return schedOther, nil
	case "fifo", "1":
		return schedFIFO, nil
	case "rr", "2":
		return schedRR, nil
	case "batch", "3":
		return schedBatch, nil
	case "idle", "5":
		return schedIdle, nil
	}
	return 0, fmt.Errorf("unknown scheduler %q (want other|fifo|rr|batch|idle, or 0|1|2|3|5)", s)
}

// schedPriority is the priority to run with: fifo and rr have none below
// 1, and start there without a --scheduler-priority, as in OpenRC. The
// kernel refuses the 0 they were given.
func schedPriority(policy uint32, given int) uint32 {
	if given == 0 && (policy == schedFIFO || policy == schedRR) {
		return 1
	}
	return uint32(given)
}

// applySched programs a policy + priority on pid via sched_setattr(2).
// FIFO/RR require CAP_SYS_NICE or a sufficient RLIMIT_RTPRIO; kernel
// errors are surfaced to the caller.
func applySched(pid int, policy, priority uint32) error {
	attr := unix.SchedAttr{
		Size:     uint32(unsafe.Sizeof(unix.SchedAttr{})),
		Policy:   policy,
		Priority: priority,
	}
	// sched_setattr(2) sets the nice value of the non-real-time
	// policies too: pass the one --nicelevel just applied, not 0, which
	// undid it as root and failed with EPERM unprivileged.
	switch policy {
	case unix.SCHED_NORMAL, unix.SCHED_BATCH, unix.SCHED_IDLE:
		if prio, err := unix.Getpriority(unix.PRIO_PROCESS, pid); err == nil {
			attr.Nice = int32(20 - prio) // the raw syscall returns 20 - nice
		}
	}
	return unix.SchedSetAttr(pid, &attr, 0)
}
