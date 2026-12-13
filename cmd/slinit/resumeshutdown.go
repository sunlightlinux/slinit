package main

import (
	"fmt"
	"os"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/shutdown"
)

// resumeShutdown is main for the image that finishes a shutdown: it
// hands state to shutdown.Resume. It does not return.
//
// The crash path goes in first, on main and on every other goroutine,
// as main installs it for the image that boots; that place is never
// reached here. Without it a panic in the hook's handling, the unmount
// pass or the sync was the end of PID 1, where the same panic in the
// image that began the shutdown ended in the sync and the reboot call.
// Never a container's: with the container option no shutdown gets as
// far as a fresh image.
func resumeShutdown(state string) {
	if os.Getpid() == 1 {
		crashguard.SetHandler(func(name string, value any, stack []byte) {
			shutdown.GoroutineCrashed(true, false, name, value, stack)
		}, nil)
		defer shutdown.CrashRecovery(true, false)
	}
	if err := shutdown.Resume(state); err != nil {
		fmt.Fprintf(os.Stderr, "slinit: %s: %v\n", shutdown.ResumeArg, err)
	}
	// Not PID 1 (as PID 1 Resume does not come back, whatever the
	// state): a bad argument like any other.
	os.Exit(2)
}
