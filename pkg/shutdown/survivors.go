package shutdown

import "github.com/sunlightlinux/slinit/internal/killsweep"

// procRoot is /proc. For tests.
var procRoot = "/proc"

func sweep() killsweep.Sweep {
	return killsweep.Sweep{Proc: procRoot, Self: getpidFunc(), Kill: killFunc}
}
