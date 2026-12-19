package shutdown

import (
	"os"
	"path/filepath"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"golang.org/x/sys/unix"
)

// A loop device holds its image open for writing until it is detached,
// and with it the file system the image is on: that one can neither be
// unmounted nor go read-only. `mount -o loop` sets the device to detach
// itself with the unmount; one set up with losetup stays.

// sysBlockPath is where the block devices are listed. For tests.
var sysBlockPath = "/sys/block"

// loopDetachFunc detaches one loop device. For tests.
var loopDetachFunc = loopDetach

// ownsMachineFunc reports whether loop devices are this PID 1's to take
// down. They belong to the machine, not to a namespace: the PID 1 of a
// PID namespace sees the host's in /sys.
var ownsMachineFunc = func() bool { return isInitialPIDNS("/proc/self/ns/pid") }

// isInitialPIDNS reads the PID namespace link. The initial one has a
// fixed inode number (PROC_PID_INIT_INO). A kernel without the link has
// no other namespace to be in.
func isInitialPIDNS(link string) bool {
	ns, err := os.Readlink(link)
	return err != nil || ns == "pid:[4026531836]"
}

// loopDetach writes out dev and asks the kernel to detach it, which it
// does at once for a device not in use and at the last close of one
// that is.
func loopDetach(dev string) error {
	fd, err := unix.Open(dev, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	// Detaching does not write out what is in flight.
	_ = unix.Fsync(fd)
	return unix.IoctlSetInt(fd, unix.LOOP_CLR_FD, 0)
}

// attachedLoops lists the device nodes of the loop devices with an image.
func attachedLoops() []string {
	files, _ := filepath.Glob(filepath.Join(sysBlockPath, "loop*", "loop", "backing_file"))
	var devs []string
	for _, f := range files {
		devs = append(devs, "/dev/"+filepath.Base(filepath.Dir(filepath.Dir(f))))
	}
	return devs
}

// detachLoops detaches the loop devices nobody uses and reports whether
// one is gone. The one / itself is on stays, being in use. Each gets
// umountTimeout: its image can be on a server that is gone. Not in a
// container and not in a PID namespace of its own: the devices in /sys
// are the host's there.
func detachLoops(logger *logging.Logger) bool {
	if inContainerFunc() || !ownsMachineFunc() {
		return false
	}
	devs := attachedLoops()
	if len(devs) == 0 {
		return false
	}
	for _, dev := range devs {
		done := make(chan error, 1)
		detach := loopDetachFunc
		go func() { done <- detach(dev) }()
		timer := time.NewTimer(umountTimeout)
		select {
		case err := <-done:
			if err != nil {
				logger.Debug("Detaching %s: %v", dev, err)
			}
		case <-timer.C:
			logger.Error("Detaching %s timed out after %v, going on without it", dev, umountTimeout)
		}
		timer.Stop()
	}
	left := len(attachedLoops())
	logger.Debug("Detached %d of %d loop device(s)", len(devs)-left, len(devs))
	return left < len(devs)
}
